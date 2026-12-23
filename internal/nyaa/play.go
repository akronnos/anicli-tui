package nyaa

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/anacrolix/torrent"

	"anicli-tui/internal/transfer"
)

const (
	// Readahead grows with contiguous playback: small right after a seek (a
	// player probing MKV cues near the end should not pull 64 MiB), large
	// once the player streams linearly so the swarm stays ahead of it.
	playMinReadahead int64 = 4 << 20
	playMaxReadahead int64 = 64 << 20
	// headerReadahead covers what ffprobe reads of a file to describe it.
	headerReadahead int64 = 2 << 20
)

// What is played grows on the disk while other things use it too.
var (
	playRoomEvery = 3 * time.Second // between two looks at it
	// playRoomLeft stays free when the rest of an episode doesn't fit: more
	// than its readers can fetch between two looks.
	playRoomLeft int64 = 256 << 20
)

// PlaybackOptions configures an on-demand BitTorrent session that serves
// selected torrent files to external video players.
type PlaybackOptions struct {
	BaseURL         string
	HTTPClient      *http.Client
	TempDir         string             // parent for the ephemeral stage dir (empty = disk with most free space)
	FallbackTempDir string             // disk-backed fallback parent (e.g. <download_dir>/.tmp)
	ExtraPeers      []torrent.PeerInfo // direct peers (tests)
	DisableNet      bool               // disables DHT/trackers (tests)
	Tracker         *transfer.Tracker  // optional stage messages while fetching metadata
	// HeadersOnly fetches just what is read, plus a little ahead, instead of
	// the rest of the open file: for looking at files that won't be played.
	HeadersOnly bool
	// MustFit refuses to open files that don't fit on the disk. Without it
	// they are read for as long as there is room.
	MustFit bool
}

// PlaybackFile is one selected torrent file that can be read with seeking.
type PlaybackFile struct {
	Source      string // Nyaa source (ID, URL, magnet, .torrent path) the file came from
	Path        string // slash path inside the torrent (multi-file torrents include the release folder)
	DisplayPath string // path relative to the release folder
	Size        int64
	Title       string // torrent title
	f           *torrent.File
	sess        *Session
	pb          *Playback
	started     atomic.Bool // fetched for a player

	// Guarded by pb.mu.
	readers int       // open
	whole   bool      // all of it is fetched, not only what its readers are about to read
	kept    bool      // what the stage has of it stays there
	left    int       // which one it was of those the player left; 0 while it is played
	discard bool      // delete its data once its readers close
	dropped time.Time // when its data was deleted, unless it was opened again
}

// Open returns a new, independent seekable reader (one per HTTP request).
// Reads return as soon as the requested chunks arrive, so player seeks cost
// one chunk round-trip instead of a whole verified piece.
func (pf *PlaybackFile) Open(ctx context.Context) (io.ReadSeekCloser, error) {
	if pf == nil || pf.f == nil || pf.sess == nil {
		return nil, errors.New("arquivo do torrent indisponível")
	}
	if err := pf.acquire(); err != nil {
		return nil, err
	}
	// A reader blocked on a piece the stage can no longer store (disk full)
	// ends with that error instead of stalling the player forever.
	r := pf.sess.newSessionReader(ctx, pf.f)
	r.SetResponsive()
	if pf.pb.headersOnly {
		r.SetReadaheadFunc(func(torrent.ReadaheadContext) int64 { return headerReadahead })
	} else {
		r.SetReadaheadFunc(playbackReadahead)
	}
	r.why = pf.pb.stuck
	r.onClose = pf.releaseReader
	return r, nil
}

// acquire makes pf the file being played. Every peer then fetches the rest of
// it at normal priority (max swarm throughput, smooth later seeks) while each
// reader's window keeps what the player needs right now first. Files the
// player left, with no reader open, stop being fetched: what they cached
// stays while there is room, and coming back to them resumes.
func (pf *PlaybackFile) acquire() error {
	pb := pf.pb
	pb.mu.Lock()
	defer pb.mu.Unlock()
	fresh := !pf.played()
	if fresh && pb.mustFit {
		if err := pb.refuse(pf); err != nil {
			return err
		}
	}
	pf.readers++
	pf.discard = false
	pf.kept, pf.left, pf.dropped = true, 0, time.Time{}
	pf.started.Store(!pb.headersOnly)
	if old := pb.current; old != pf {
		pb.current = pf
		if old != nil && old.readers == 0 {
			old.leave()
		}
	}
	if fresh || pb.reach != reachAll {
		pb.fit()
	}
	return nil
}

// releaseReader runs when a reader of pf closes. A file the player has left
// stops being fetched once its last reader closes (a player prefetching the
// next episode keeps reading the previous one for a while).
func (pf *PlaybackFile) releaseReader() {
	pb := pf.pb
	pb.mu.Lock()
	defer pb.mu.Unlock()
	if pf.readers--; pf.readers > 0 {
		return
	}
	if pb.current != pf {
		pf.leave()
	}
	if pf.discard {
		pf.dropData()
	}
	if pb.reach != reachAll {
		pb.fit() // it may make room for the others
	}
}

// played reports whether a player reads pf, or did last. Callers hold pb.mu.
func (pf *PlaybackFile) played() bool { return pf.readers > 0 || pf.pb.current == pf }

// leave stops fetching pf, which is no longer played. Callers hold pb.mu.
func (pf *PlaybackFile) leave() {
	pf.pb.leaves++
	pf.left = pf.pb.leaves
	pf.started.Store(false)
	pf.fetchAll(false)
}

// Discard deletes what the stage holds of the file, now or as soon as its
// open readers close, and stops fetching it. It is for files that won't be
// read again: a piece shared with the next file still counts as complete.
// The other files stay readable.
func (pf *PlaybackFile) Discard() {
	if pf == nil || pf.pb == nil {
		return
	}
	pf.pb.mu.Lock()
	defer pf.pb.mu.Unlock()
	if pf.readers > 0 {
		pf.discard = true
		return
	}
	pf.dropData()
}

// dropData does what Discard says; callers hold pb.mu.
func (pf *PlaybackFile) dropData() {
	pb := pf.pb
	pf.discard = false
	if pb.closed {
		return // Close deletes the whole stage
	}
	if pb.current == pf {
		pb.current = nil
	}
	pf.leave()
	pf.kept, pf.left, pf.dropped = false, 0, time.Now()
	pf.drop()
}

func (pf *PlaybackFile) drop() {
	pf.sess.dropFileData(pf.f.Torrent(), pf.f, func(f *torrent.File) bool {
		return slices.ContainsFunc(pf.pb.Files, func(o *PlaybackFile) bool { return o.f == f && o.kept })
	})
}

// fetchAll has the rest of pf fetched, or only what its readers are about to
// read. Callers hold pb.mu.
func (pf *PlaybackFile) fetchAll(yes bool) {
	if pf.whole == yes {
		return
	}
	pf.whole = yes
	prio := torrent.PiecePriorityNone
	if yes {
		prio = torrent.PiecePriorityNormal
	}
	pf.f.SetPriority(prio)
}

// Started reports whether the file is being fetched for a player: it was
// requested, and the player has not moved on to another file.
func (pf *PlaybackFile) Started() bool { return pf != nil && pf.started.Load() }

// BytesCompleted reports how much of the file is already in the local cache.
func (pf *PlaybackFile) BytesCompleted() int64 {
	if pf == nil || pf.f == nil {
		return 0
	}
	return pf.f.BytesCompleted()
}

func (pf *PlaybackFile) name() string { return path.Base(pf.Path) }

func (pf *PlaybackFile) missing() int64 { return max(0, pf.Size-pf.BytesCompleted()) }

func playbackReadahead(rc torrent.ReadaheadContext) int64 {
	n := rc.CurrentPos - rc.ContiguousReadStartPos
	if n < playMinReadahead {
		return playMinReadahead
	}
	if n > playMaxReadahead {
		return playMaxReadahead
	}
	return n
}

// Playback is a live swarm session serving the selected files of one or more
// torrents. Pieces stay unrequested until a player opens a file. Close drops
// the torrents and deletes the stage directory.
type Playback struct {
	Files     []*PlaybackFile
	sess      *Session
	torrents  []*torrent.Torrent
	closeOnce sync.Once
	done      chan struct{} // closed by Close

	headersOnly, mustFit bool

	// What there is no room for. It is read without mu, which is held while
	// the disk answers.
	refusal atomic.Pointer[error] // why the last file that was refused doesn't fit, while it doesn't
	stopped atomic.Pointer[error] // why nothing more is fetched, while that is so
	sparing atomic.Bool           // only what is played next is fetched

	mu      sync.Mutex
	current *PlaybackFile // the file a player opened last
	refused *PlaybackFile // what refusal is about
	reach   reach
	leaves  int // how many times a file was left
	closed  bool
}

// reach is how much is fetched of the files that are played.
type reach int

const (
	reachAll  reach = iota
	reachNext       // what their readers are about to read
	reachNone       // nothing: they play as far as they are on the disk
)

// OpenPlayback fetches metadata for groups, starts an ephemeral BitTorrent
// session and returns the selected files ready for streaming.
func OpenPlayback(ctx context.Context, groups []GroupedTarget, opts PlaybackOptions) (*Playback, error) {
	if len(groups) == 0 {
		return nil, errors.New("nenhum torrent para reproduzir")
	}
	stageDir, _, err := transfer.CreateReencodeTempDir(transfer.ReencodeOptions{
		TempDir:         opts.TempDir,
		FallbackTempDir: opts.FallbackTempDir,
	}, "anicli-nyaa-play-")
	if err != nil {
		return nil, err
	}
	sess, selections, err := startSessionAndOpenGroups(ctx, stageDir, false, groups, BuildOptions{
		BaseURL:    opts.BaseURL,
		HTTPClient: opts.HTTPClient,
		ExtraPeers: opts.ExtraPeers,
		DisableNet: opts.DisableNet,
		Tracker:    opts.Tracker,
	})
	if err != nil {
		return nil, err // stage dir already removed
	}
	pb := &Playback{sess: sess, headersOnly: opts.HeadersOnly, mustFit: opts.MustFit, done: make(chan struct{})}
	for _, sel := range selections {
		pb.torrents = append(pb.torrents, sel.torrent)
		for _, f := range sel.selectedFiles {
			p := strings.Trim(strings.ReplaceAll(f.Path(), "\\", "/"), "/")
			disp := strings.Trim(strings.ReplaceAll(f.DisplayPath(), "\\", "/"), "/")
			if disp == "" {
				disp = p
			}
			pb.Files = append(pb.Files, &PlaybackFile{
				Source:      sel.group.Source,
				Path:        p,
				DisplayPath: disp,
				Size:        f.Length(),
				Title:       sel.meta.Title,
				f:           f,
				sess:        sess,
				pb:          pb,
			})
		}
	}
	if len(pb.Files) == 0 {
		pb.Close()
		return nil, errors.New("nenhum arquivo selecionado no torrent")
	}
	if !pb.headersOnly {
		go pb.watchRoom(playRoomEvery)
	}
	return pb, nil
}

// watchRoom looks at the disk now and then: an episode takes a while to come,
// and other things fill the disk meanwhile, or make room.
func (p *Playback) watchRoom(every time.Duration) {
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		select {
		case <-p.done:
			return
		case <-tick.C:
			p.mu.Lock()
			p.fit()
			p.mu.Unlock()
		}
	}
}

// room is what still fits where the files go.
func (p *Playback) room() transfer.Room { return transfer.RoomAt(p.sess.StageDir) }

func (p *Playback) noRoom(need int64, room transfer.Room) *transfer.NoRoomError {
	return &transfer.NoRoomError{Dir: filepath.Dir(p.sess.StageDir), Need: need, Room: room}
}

// CheckRoom tells which of files don't fit, each by itself: they are played
// one after the other. It is an error if that is all of them.
func (p *Playback) CheckRoom(files []*PlaybackFile) (warning string, err error) {
	room := p.room()
	large := 0
	var least *PlaybackFile
	for _, f := range files {
		if room.Fits(f.Size) {
			continue
		}
		if large++; least == nil || f.Size < least.Size {
			least = f
		}
	}
	if large == 0 {
		return "", nil
	}
	full := p.noRoom(least.Size, room)
	switch {
	case len(files) == 1:
		return "", fmt.Errorf("%s %w", least.name(), full)
	case large == len(files):
		return "", fmt.Errorf("o menor dos %d arquivos %w", large, full)
	case large == 1:
		return least.name() + " " + full.Error(), nil
	}
	return fmt.Sprintf("%d de %d arquivos não cabem em %s: o menor deles tem %s e %s", large, len(files), full.Dir, transfer.FormatBytes(least.Size), room), nil
}

// tooLarge is the error for a file whose rest doesn't fit, not even once the
// player leaves all others and they are deleted. Callers hold p.mu.
func (p *Playback) tooLarge(pf *PlaybackFile) error {
	need, room := pf.missing(), p.room()
	if room.Fits(need) {
		return nil
	}
	others := int64(0)
	for _, o := range p.Files {
		if o != pf && o.kept {
			others += o.BytesCompleted()
		}
	}
	if room.Fits(need - others) {
		return nil
	}
	err := fmt.Errorf("%s %w", pf.name(), p.noRoom(need, room))
	if others > 0 {
		err = fmt.Errorf("%w, mais %s dos outros arquivos", err, transfer.FormatBytes(others))
	}
	return err
}

// refuse returns tooLarge, which Trouble tells of for as long as it is so.
// Callers hold p.mu.
func (p *Playback) refuse(pf *PlaybackFile) error {
	err := p.tooLarge(pf)
	if err != nil {
		p.refused = pf
		p.refusal.Store(&err)
	} else if p.refused == pf {
		p.refused = nil
		p.refusal.Store(nil)
	}
	return err
}

// makeRoom deletes files that the player left, in the order it left them,
// until need bytes fit. Callers hold p.mu.
func (p *Playback) makeRoom(need int64) transfer.Room {
	for {
		room := p.room()
		if room.Fits(need) {
			return room
		}
		var first *PlaybackFile
		for _, pf := range p.Files {
			if pf.left > 0 && (first == nil || pf.left < first.left) {
				first = pf
			}
		}
		if first == nil {
			return room
		}
		first.dropData()
	}
}

// fit has as much fetched of the files that are played as there is room for.
// Callers hold p.mu.
func (p *Playback) fit() {
	if p.headersOnly || p.closed {
		return
	}
	var need int64
	for _, pf := range p.Files {
		if pf.played() {
			need += pf.missing()
		}
		if time.Since(pf.dropped) < 10*time.Second { // pieces that were on their way or being checked have come in
			pf.drop()
		}
	}
	reach := reachAll
	var stopped *error
	if need > 0 {
		if room := p.makeRoom(need); !room.Fits(need) {
			reach = reachNext
			if room.Bytes < playRoomLeft {
				reach = reachNone
				err := fmt.Errorf("disco quase cheio: só toca o que já baixou. Falta baixar %s em %s e %s", transfer.FormatBytes(need), p.noRoom(need, room).Dir, room)
				stopped = &err
			}
		}
	}
	for _, pf := range p.Files {
		if pf.played() {
			pf.fetchAll(reach == reachAll)
		}
	}
	if (reach == reachNone) != (p.reach == reachNone) {
		for _, t := range p.torrents {
			if reach == reachNone {
				t.DisallowDataDownload()
			} else if p.sess.StorageErr() == nil {
				t.AllowDataDownload()
			}
		}
	}
	p.reach = reach
	p.sparing.Store(reach == reachNext)
	p.stopped.Store(stopped)
	if p.refused != nil {
		_ = p.refuse(p.refused)
	}
}

// stuck is why reads that wait for data end, if that is for lack of room.
func (p *Playback) stuck() error {
	if err := p.sess.StorageErr(); err != nil {
		return err
	}
	if err := p.stopped.Load(); err != nil {
		return *err
	}
	return nil
}

// Trouble tells what keeps files from being played, or "".
func (p *Playback) Trouble() string {
	if p == nil {
		return ""
	}
	if err := p.stuck(); err != nil {
		return err.Error()
	}
	if err := p.refusal.Load(); err != nil {
		return (*err).Error()
	}
	return ""
}

// Status summarizes the swarm and the cached share of files being played.
func (p *Playback) Status() string {
	if p == nil {
		return ""
	}
	var seeders, peers int
	for _, t := range p.torrents {
		st := t.Stats()
		seeders += st.ConnectedSeeders
		peers += st.ActivePeers
	}
	s := fmt.Sprintf("swarm: %d seeders · %d peers", seeders, peers)
	var done, total int64
	for _, f := range p.Files {
		if f.Started() {
			done += f.BytesCompleted()
			total += f.Size
		}
	}
	if total > 0 {
		s += fmt.Sprintf(" · cache %s/%s", transfer.FormatBytes(done), transfer.FormatBytes(total))
	}
	if p.sparing.Load() {
		s += " · disco quase cheio: só vem o trecho que toca"
	}
	return s
}

// Close drops all torrents and removes the stage directory. Safe to call twice.
func (p *Playback) Close() {
	if p == nil {
		return
	}
	p.closeOnce.Do(func() {
		close(p.done)
		p.mu.Lock()
		p.closed = true
		p.mu.Unlock()
		p.sess.Close(true)
	})
}

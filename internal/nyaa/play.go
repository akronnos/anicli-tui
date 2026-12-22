package nyaa

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"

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
	started     atomic.Bool // fetching the whole file in the background
	readers     int         // open readers, guarded by pb.mu
	discard     bool        // delete the cached data once readers close, guarded by pb.mu
}

// Open returns a new, independent seekable reader (one per HTTP request).
// Reads return as soon as the requested chunks arrive, so player seeks cost
// one chunk round-trip instead of a whole verified piece.
func (pf *PlaybackFile) Open(ctx context.Context) (io.ReadSeekCloser, error) {
	if pf == nil || pf.f == nil || pf.sess == nil {
		return nil, errors.New("arquivo do torrent indisponível")
	}
	pf.acquire()
	// A reader blocked on a piece the stage can no longer store (disk full)
	// ends with that error instead of stalling the player forever.
	r := pf.sess.newSessionReader(ctx, pf.f)
	r.SetResponsive()
	if pf.pb != nil && pf.pb.headersOnly {
		r.SetReadaheadFunc(func(torrent.ReadaheadContext) int64 { return headerReadahead })
	} else {
		r.SetReadaheadFunc(playbackReadahead)
	}
	r.onClose = pf.releaseReader
	return r, nil
}

// acquire makes pf the file being played. Every peer then fetches the rest of
// it at normal priority (max swarm throughput, smooth later seeks) while each
// reader's window keeps what the player needs right now first. Files the
// player left, with no reader open, stop being fetched: what they cached
// stays, and coming back to them resumes.
func (pf *PlaybackFile) acquire() {
	pb := pf.pb
	if pb == nil {
		pf.startFetch()
		return
	}
	pb.mu.Lock()
	defer pb.mu.Unlock()
	pf.readers++
	pf.discard = false
	if pb.current != pf {
		pb.current = pf
		for _, other := range pb.Files {
			if other != pf && other.readers == 0 {
				other.stopFetch()
			}
		}
	}
	pf.startFetch()
}

// releaseReader runs when a reader of pf closes. A file the player has left
// stops being fetched once its last reader closes (a player prefetching the
// next episode keeps reading the previous one for a while).
func (pf *PlaybackFile) releaseReader() {
	pb := pf.pb
	if pb == nil {
		return
	}
	pb.mu.Lock()
	defer pb.mu.Unlock()
	pf.readers--
	if pf.readers <= 0 && pb.current != pf {
		pf.readers = 0
		pf.stopFetch()
	}
	if pf.readers <= 0 && pf.discard {
		pf.dropData()
	}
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
	pf.discard = false
	if pf.pb.closed {
		return // Close deletes the whole stage
	}
	if pf.pb.current == pf {
		pf.pb.current = nil
	}
	pf.stopFetch()
	pf.sess.dropFileData(pf.f.Torrent(), pf.f)
}

func (pf *PlaybackFile) startFetch() {
	if pf.pb != nil && pf.pb.headersOnly {
		return
	}
	if pf.started.CompareAndSwap(false, true) {
		pf.f.SetPriority(torrent.PiecePriorityNormal)
	}
}

func (pf *PlaybackFile) stopFetch() {
	if pf.started.CompareAndSwap(true, false) {
		pf.f.SetPriority(torrent.PiecePriorityNone)
	}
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

	headersOnly bool

	mu      sync.Mutex
	current *PlaybackFile // the file a player opened last
	closed  bool
}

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
	pb := &Playback{sess: sess, headersOnly: opts.HeadersOnly}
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
	return pb, nil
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
	if err := p.sess.StorageErr(); err != nil {
		s += " · " + err.Error()
	}
	return s
}

// Close drops all torrents and removes the stage directory. Safe to call twice.
func (p *Playback) Close() {
	if p == nil {
		return
	}
	p.closeOnce.Do(func() {
		p.mu.Lock()
		p.closed = true
		p.mu.Unlock()
		p.sess.Close(true)
	})
}

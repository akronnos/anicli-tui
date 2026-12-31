package nyaa

import (
	"context"
	"fmt"
	"io"
	"math"
	"net/http"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/anacrolix/torrent"

	"anicli-tui/internal/i18n"
	"anicli-tui/internal/transfer"
)

const (
	// Readahead grows with contiguous playback, from what a player that looks
	// something up may need to what keeps the swarm ahead of it. There is more
	// of it at once while all of what is played is fetched (fetchAhead).
	playMinReadahead int64 = 4 << 20
	playMaxReadahead int64 = 64 << 20
	// headerReadahead covers what ffprobe reads of a file to describe it.
	headerReadahead int64 = 2 << 20
	// lookReadahead is of those that only look into a file (Look).
	lookReadahead int64 = 256 << 10
)

// What is played grows on the disk while other things use it too.
var (
	playRoomEvery = 3 * time.Second // between two looks at it
	// playRoomLeft stays free when the rest of an episode doesn't fit: more
	// than its readers can fetch between two looks.
	playRoomLeft int64 = 256 << 20

	playAskEvery = 500 * time.Millisecond // between two looks at whether data comes

	// Of apps that open files only to look into them (PlaybackOptions.Browsed).
	playWanted int64 = 16 << 20    // who reads this much in one go is playing it
	playLinger       = time.Minute // after this long without readers it isn't played any more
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
	// Browsed is for apps that open files to make thumbnails of them, and
	// don't say when they are done: the rest of a file is fetched only while
	// it is being played.
	Browsed bool
	// Whole, if any, tells whether the rest of a file is fetched as it is read.
	// Until it does, only what is read comes, plus a little ahead: for files that
	// are looked at first, several at once, and read whole later.
	Whole func() bool
	// Checked is for who keeps what is read, or tells something by it: only what
	// was checked is given. Some seeds have a damaged copy and don't know it, and
	// what they send is found out once its piece is there. Players would rather
	// have it at once than wait for whole pieces.
	Checked bool
}

// PlaybackFile is one selected torrent file that can be read with seeking.
type PlaybackFile struct {
	Source      string // Nyaa source (ID, URL, magnet, .torrent path) the file came from
	Path        string // slash path inside the torrent (multi-file torrents include the release folder)
	DisplayPath string // path relative to the release folder
	Size        int64
	Title       string // torrent title
	Hash        string // the torrent's info hash
	f           *torrent.File
	piece       int64 // how long the pieces of its torrent are
	sess        *Session
	pb          *Playback
	started     atomic.Bool // fetched for a player

	// Guarded by pb.mu.
	readers []*playReader // open
	closed  time.Time     // when the last one closed
	wanted  bool          // all of it is to be fetched, as it is played and not only looked into
	whole   bool          // all of it is fetched, not only what its readers are about to read
	kept    bool          // what the stage has of it stays there
	left    int           // which one it was of those the player left; 0 while it is played
	discard bool          // delete its data once its readers close
	dropped time.Time     // when its data was deleted, unless it was opened again

	jump time.Time // when a player went elsewhere, while not all is fetched yet (jump.go)
	to   int64     // where to, or -1 until it is known

	// Also those of a file that is there only in part (play_stretch.go).
	last      int64        // where it was played last, unless a reader plays it; or -1
	tail, run int64        // where the last reader ended, and what it had read up to there
	asked     map[int]bool // the pieces that are fetched, unless it is whole
	cut       bool         // a part that was played isn't there any more
}

// Open returns a new, independent seekable reader (one per HTTP request).
// Reads return as soon as the requested chunks arrive, so player seeks cost
// one chunk round-trip instead of a whole verified piece, unless only what was
// checked is wanted.
func (pf *PlaybackFile) Open(ctx context.Context) (io.ReadSeekCloser, error) {
	if pf == nil || pf.f == nil || pf.sess == nil {
		return nil, i18n.Error("the torrent's file isn't available")
	}
	r := pf.newReader()
	if err := pf.acquire(r); err != nil {
		return nil, err
	}
	// A reader blocked on a piece the stage can no longer store (disk full)
	// ends with that error instead of stalling the player forever.
	r.ctx, r.sessionReader = ctx, pf.sess.newSessionReader(ctx, pf.f)
	if !pf.pb.checked {
		r.SetResponsive()
	}
	r.SetReadaheadFunc(r.readahead)
	r.why = pf.pb.stuck
	r.onClose = func() { pf.releaseReader(r) }
	return r, nil
}

// Look reads pf for who only looks into it while another one is played, as for
// a cover: it isn't taken for what is played, and nothing is fetched of it but
// what is read.
func (pf *PlaybackFile) Look(ctx context.Context) (io.ReadCloser, error) {
	pf.pb.mu.Lock()
	short := pf.pb.closed || pf.pb.reach != reachAll
	pf.pb.mu.Unlock()
	if short {
		return nil, i18n.Error("the room there is belongs to what is playing")
	}
	r := pf.sess.newSessionReader(ctx, pf.f)
	r.SetResponsive()
	r.SetReadahead(lookReadahead)
	return r, nil
}

// acquire makes pf the file being played. Every peer then fetches the rest of
// it at normal priority (max swarm throughput, smooth later seeks) while each
// reader's window keeps what the player needs right now first. Files the
// player left, with no reader open, stop being fetched: what they cached
// stays while there is room, and coming back to them resumes.
func (pf *PlaybackFile) acquire(r *playReader) error {
	pb := pf.pb
	pb.mu.Lock()
	defer pb.mu.Unlock()
	fresh := !pf.played()
	if fresh && pb.mustFit {
		if err := pb.refuse(pf); err != nil {
			return err
		}
	}
	pf.readers = append(pf.readers, r)
	pf.discard = false
	pf.kept, pf.left, pf.dropped = true, 0, time.Time{}
	pf.started.Store(!pb.headersOnly)
	pf.wanted = pf.wanted || !pb.browsed && pb.whole()
	if old := pb.current; old != pf {
		pb.current = pf
		if old != nil && len(old.readers) == 0 {
			old.leave()
		}
	}
	if fresh && pf.wanted && !pb.headersOnly {
		pf.to = -1
		pf.hurry()
	}
	if fresh || pb.reach != reachAll {
		pb.fit()
	}
	return nil
}

// releaseReader runs when r, which reads pf, closes. A file the player has
// left stops being fetched once its last reader closes (a player prefetching
// the next episode keeps reading the previous one for a while).
func (pf *PlaybackFile) releaseReader(r *playReader) {
	pb := pf.pb
	pb.mu.Lock()
	defer pb.mu.Unlock()
	if at := r.at.Load(); at >= 0 {
		pf.tail, pf.run = at, r.run
		r.leave()
	}
	pf.readers = slices.DeleteFunc(pf.readers, func(o *playReader) bool { return o == r })
	if len(pf.readers) > 0 {
		return
	}
	pf.closed = time.Now()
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
func (pf *PlaybackFile) played() bool { return len(pf.readers) > 0 || pf.pb.current == pf }

// leave stops fetching pf, which is no longer played. Callers hold pb.mu.
func (pf *PlaybackFile) leave() {
	pf.pb.leaves++
	pf.left = pf.pb.leaves
	pf.wanted = false
	pf.jump = time.Time{}
	pf.started.Store(false)
	pf.fetchAll(false)
	pf.ask(nil)
	// What peers were asked for of it takes room on the line that the next one
	// needs. If that is of the same torrent, jumped sees to it.
	if t := pf.f.Torrent(); !slices.ContainsFunc(pf.pb.Files, func(o *PlaybackFile) bool { return o.f.Torrent() == t && o.played() }) {
		pf.pb.takeBack(t)
	}
}

// want has the rest of pf fetched, now that it is played.
func (pf *PlaybackFile) want() {
	pf.pb.mu.Lock()
	defer pf.pb.mu.Unlock()
	if !pf.wanted && pf.pb.whole() {
		pf.wanted = true
		pf.pb.fit()
	}
}

// letGo leaves the file that a browsing app closed a while ago, and may never
// open again. Callers hold p.mu.
func (p *Playback) letGo() {
	if pf := p.current; p.browsed && pf != nil && len(pf.readers) == 0 && time.Since(pf.closed) > playLinger {
		p.current = nil
		pf.leave()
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
	if len(pf.readers) > 0 {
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
	pf.cut, pf.last, pf.run = false, -1, 0
	pf.drop()
}

func (pf *PlaybackFile) drop() { pf.sess.dropFileData(pf.f.Torrent(), pf.f, pf.pb.keeps) }

// keeps reports whether what the stage has of f stays there. Callers hold
// p.mu.
func (p *Playback) keeps(f *torrent.File) bool {
	return slices.ContainsFunc(p.Files, func(o *PlaybackFile) bool { return o.f == f && o.kept })
}

// fetchAll has the rest of pf fetched, or only what its readers are about to
// read. Callers hold pb.mu.
func (pf *PlaybackFile) fetchAll(yes bool) {
	if pf.whole == yes {
		return
	}
	pf.whole = yes
	var want map[int]bool
	if yes {
		want = make(map[int]bool)
		for i := range pf.f.PieceIndices() {
			want[i] = true
		}
	}
	pf.ask(want)
}

// Started reports whether the file is being fetched for a player: it was
// requested, and the player has not moved on to another file.
func (pf *PlaybackFile) Started() bool { return pf != nil && pf.started.Load() }

// BytesCompleted reports how much of the file is already in the local cache.
func (pf *PlaybackFile) BytesCompleted() int64 {
	if pf == nil || pf.f == nil {
		return 0
	}
	return max(0, pf.f.BytesCompleted()-pf.sess.skips.in(pf.f))
}

func (pf *PlaybackFile) name() string { return path.Base(pf.Path) }

// Playback is a live swarm session serving the selected files of one or more
// torrents. Pieces stay unrequested until a player opens a file. Close drops
// the torrents and deletes the stage directory.
type Playback struct {
	Files     []*PlaybackFile
	sess      *Session
	torrents  []*torrent.Torrent
	closeOnce sync.Once
	done      chan struct{} // closed by Close
	look      chan struct{} // asks for a look at the disk before its time
	jumps     chan struct{} // tells of a jump (jump.go)
	takes     atomic.Int64  // counts when takeBack begins, and when it ends

	headersOnly, mustFit, browsed, checked bool
	whole                                  func() bool // see PlaybackOptions

	parts bool // the disk gives back parts of files, so a stretch of one can be played

	// What there is no room for. It is read without mu, which is held while
	// the disk answers.
	refusal atomic.Pointer[error] // why the last file that was refused doesn't fit, while it doesn't
	stopped atomic.Pointer[error] // why nothing more is fetched, while that is so
	moving  atomic.Bool           // only a stretch of what is played is there
	note    atomic.Value          // what Status says of that: a string

	mu      sync.Mutex
	current *PlaybackFile // the file a player opened last
	refused *PlaybackFile // what refusal is about
	reach   reach
	leaves  int                            // how many times a file was left
	came    map[*torrent.Torrent]int64     // how much data came of each until the last look
	taken   map[*torrent.Torrent]time.Time // when requests were taken back last
	closed  bool
}

// reach is how much is fetched of the files that are played.
type reach int

const (
	reachAll  reach = iota
	reachNext       // what comes next, as far as there is room
	reachNone       // nothing: they play as far as they are on the disk
)

// OpenPlayback fetches metadata for groups, starts an ephemeral BitTorrent
// session and returns the selected files ready for streaming.
func OpenPlayback(ctx context.Context, groups []GroupedTarget, opts PlaybackOptions) (*Playback, error) {
	if len(groups) == 0 {
		return nil, i18n.Error("no torrent to play")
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
	pb := &Playback{
		sess: sess, headersOnly: opts.HeadersOnly, mustFit: opts.MustFit, browsed: opts.Browsed, checked: opts.Checked, whole: opts.Whole,
		parts: !opts.HeadersOnly && freesParts(sess.StageDir),
		done:  make(chan struct{}), look: make(chan struct{}, 1), jumps: make(chan struct{}, 1),
		came: make(map[*torrent.Torrent]int64), taken: make(map[*torrent.Torrent]time.Time),
	}
	if pb.whole == nil {
		pb.whole = func() bool { return true }
	}
	for _, sel := range selections {
		pb.torrents = append(pb.torrents, sel.torrent)
		for _, f := range sel.selectedFiles {
			p := strings.Trim(strings.ReplaceAll(f.Path(), "\\", "/"), "/")
			disp := strings.Trim(strings.ReplaceAll(f.DisplayPath(), "\\", "/"), "/")
			if disp == "" {
				disp = p
			}
			pf := &PlaybackFile{
				Source:      sel.group.Source,
				Path:        p,
				DisplayPath: disp,
				Size:        f.Length(),
				Title:       sel.meta.Title,
				Hash:        sel.torrent.InfoHash().HexString(),
				f:           f,
				piece:       sel.torrent.Info().PieceLength,
				sess:        sess,
				pb:          pb,
				last:        -1,
			}
			pb.Files = append(pb.Files, pf)
		}
	}
	if len(pb.Files) == 0 {
		pb.Close()
		return nil, i18n.Error("no file selected in the torrent")
	}
	go pb.watch(playRoomEvery)
	return pb, nil
}

// watch looks at the disk now and then: an episode takes a while to come, and
// other things fill the disk meanwhile, or make room. If it doesn't fit, only
// so much comes until the next look, so it is looked at more often. It also
// sees to it that data comes.
func (p *Playback) watch(every time.Duration) {
	asks, looks, hurries := time.NewTicker(playAskEvery), time.NewTicker(every/6), time.NewTicker(time.Hour)
	defer asks.Stop()
	defer looks.Stop()
	defer hurries.Stop()
	for skipped := 0; ; {
		select {
		case <-p.done:
			return
		case <-asks.C:
			p.mu.Lock()
			if !p.closed {
				p.letGo()
				p.keepAsking()
			}
			p.mu.Unlock()
			continue
		case <-p.jumps:
			hurries.Reset(jumpEvery)
			continue
		case <-hurries.C:
			p.mu.Lock()
			if p.closed || !p.goOn() {
				hurries.Stop()
			}
			p.mu.Unlock()
			continue
		case <-looks.C:
			if skipped < 5 && !p.moving.Load() {
				skipped++
				continue
			}
		case <-p.look:
		}
		skipped = 0
		p.mu.Lock()
		p.fit()
		p.mu.Unlock()
	}
}

// keepAsking has peers asked again for what is wanted if nothing came since the
// last time. Callers hold p.mu.
func (p *Playback) keepAsking() {
	for _, t := range p.torrents {
		st := t.Stats()
		if n := st.BytesReadUsefulData.Int64(); n != p.came[t] {
			p.came[t] = n
			if time.Since(p.taken[t]) < ringFor {
				for _, pf := range p.Files {
					if pf.f.Torrent() == t && pf.played() && pf.ring() {
						break
					}
				}
			}
			continue
		}
		first, most := -1, torrent.PiecePriorityNone
		for _, pf := range p.Files {
			if pf.f.Torrent() != t || !pf.played() {
				continue
			}
			for i, pc := range pf.pieces() {
				if !pc.Complete && pc.Priority > most {
					first, most = i, pc.Priority
				}
			}
		}
		if first >= 0 {
			askAgain(t.Piece(first))
		}
	}
}

// lookSoon has the disk looked at now that a player went on, if what is there
// has to follow it.
func (p *Playback) lookSoon() {
	if p.moving.Load() {
		select {
		case p.look <- struct{}{}:
		default:
		}
	}
}

// room is what still fits where the files go.
func (p *Playback) room() transfer.Room { return transfer.RoomAt(p.sess.StageDir) }

func (p *Playback) noRoom(what string, need int64, room transfer.Room) *transfer.NoRoomError {
	return &transfer.NoRoomError{What: what, Dir: filepath.Dir(p.sess.StageDir), Need: need, Room: room}
}

// hint tells what would be enough to play an episode that needs need bytes.
func (p *Playback) hint(need int64) string {
	if least := leastRoom(); p.parts && need > least {
		return i18n.F(". With %s free it would play, deleting what was watched", transfer.FormatBytes(least))
	}
	return ""
}

// CheckRoom tells which of files can't be played for lack of room, each by
// itself: they are played one after the other. It is an error if that is all
// of them.
func (p *Playback) CheckRoom(files []*PlaybackFile) (warning string, err error) {
	room := p.room()
	large := 0
	var least *PlaybackFile
	for _, f := range files {
		if room.Fits(f.Size) || p.parts && room.Fits(leastRoom()) {
			continue
		}
		if large++; least == nil || f.Size < least.Size {
			least = f
		}
	}
	if large == 0 {
		return "", nil
	}
	full, hint := p.noRoom(least.name(), least.Size, room), p.hint(least.Size)
	switch {
	case len(files) == 1:
		return "", fmt.Errorf("%w%s", full, hint)
	case large == len(files):
		full.What = i18n.F("the smallest of the %d files", large)
		return "", fmt.Errorf("%w%s", full, hint)
	case large == 1:
		return full.Error() + hint, nil
	}
	return i18n.F("%d of %d files don't fit in %s: the smallest of them has %s, and %s%s", large, len(files), full.Dir, transfer.FormatBytes(least.Size), room, hint), nil
}

// tooLarge is the error for a file that can't be played for lack of room, not
// even once the player leaves all others and they are deleted. Callers hold
// p.mu.
func (p *Playback) tooLarge(pf *PlaybackFile) error {
	room, need := p.room(), pf.missing()
	if room.Fits(need) {
		return nil
	}
	others := int64(0)
	for _, o := range p.Files {
		if o != pf && o.kept {
			others += o.BytesCompleted()
		}
	}
	if room.Fits(need-others) || p.parts && room.Fits(leastRoom()-others-pf.BytesCompleted()) {
		return nil
	}
	err := error(p.noRoom(pf.name(), need, room))
	if others > 0 {
		err = i18n.Errorf("%w, plus %s of the other files", err, transfer.FormatBytes(others))
	}
	return fmt.Errorf("%w%s", err, p.hint(need))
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
// until as much fits as missing tells. That is asked after the disk: what
// comes in between would count as taken and as missing, and cost an episode.
// Callers hold p.mu.
func (p *Playback) makeRoom(missing func() int64) transfer.Room {
	for {
		room := p.room()
		if room.Fits(missing()) {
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
	var played []*PlaybackFile
	cut := false
	for _, pf := range p.Files {
		if pf.played() && pf.wanted {
			played = append(played, pf)
			cut = cut || pf.cut
		}
		if time.Since(pf.dropped) < 10*time.Second { // pieces that were on their way or being checked have come in
			pf.drop()
		}
	}
	var need int64 // what is missing of those
	missing := func() int64 {
		need = 0
		others := int64(0) // of files that are only looked into
		for _, pf := range p.Files {
			switch {
			case !pf.played():
			case pf.wanted:
				need += pf.missing()
			default:
				others += min(pf.missing(), 2*playWanted)
			}
		}
		if cut && need > 0 {
			others += playRoomLeft + playMargin
		}
		return need + others
	}
	// A file that isn't there whole any more goes on being played that way.
	reach, moving, note := reachAll, cut, ""
	var stopped *error
	if missing() > 0 {
		if room := p.makeRoom(missing); need > 0 && (cut || !room.Fits(need)) {
			reach, moving, note = reachNext, p.parts, i18n.T("disk nearly full: only the stretch being played is fetched")
			full := !room.Fits(playRoomLeft)
			if moving {
				st := p.move(played, room)
				switch full = st.full; {
				case st.all:
					note = ""
				case st.each >= playStretch:
					note = i18n.T("it doesn't fit whole: what was played is deleted")
				}
			}
			if full {
				room = p.room()
				reach, note = reachNone, ""
				err := i18n.Errorf("disk nearly full: only what was downloaded plays. %s still to download in %s, and %s", transfer.FormatBytes(need), p.noRoom("", need, room).Dir, room)
				stopped = &err
			}
		}
	}
	if !moving {
		for _, pf := range played {
			for _, r := range pf.readers {
				r.limit.Store(math.MaxInt64)
			}
			if reach != reachAll {
				pf.fetchAll(false)
				pf.ask(nil)
			} else if pf.jump.IsZero() {
				pf.fetchAll(true)
			}
		}
	}
	if stopped != nil {
		p.note.Store("")
		p.stopped.Store(stopped) // before the reads that wait end, which ask for it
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
	for _, pf := range played {
		for _, r := range pf.readers {
			r.fetchAhead()
		}
	}
	p.moving.Store(moving)
	p.stopped.Store(stopped)
	p.note.Store(note)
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
	if note, _ := p.note.Load().(string); note != "" {
		s += " · " + note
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

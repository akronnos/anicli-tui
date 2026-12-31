package nyaa

import (
	"cmp"
	"context"
	"io"
	"iter"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/anacrolix/torrent"

	"anicli-tui/internal/i18n"
	"anicli-tui/internal/transfer"
)

// An episode that doesn't fit on the disk is played all the same: only a
// stretch of it is there, which moves along with the player. Most of it is
// ahead, so that the swarm may be slow for a while. What was played is deleted
// as room is needed, the oldest first: players read some of it again, for one
// when they change the subtitles.

// Tests change these.
var (
	playStretch int64 = 192 << 20 // the least that lets an episode be played
	playBehind  int64 = 200 << 20 // of it, at most this much was played already
	playMargin  int64 = 64 << 20  // free besides playRoomLeft: what may come until the next look
	playStep    int64 = 16 << 20  // after reading this much, the disk is looked at before its time
	playEnds    int64 = 4 << 20   // of each end, what is read whenever the file is opened: headers, the index
)

// leastRoom is what lets an episode be played that doesn't fit.
func leastRoom() int64 { return playRoomLeft + playMargin + playStretch }

// playReader reads a file for a player, and tells where.
type playReader struct {
	*sessionReader
	pf    *PlaybackFile
	at    atomic.Int64              // what it reads next; -1 until it reads
	limit atomic.Int64              // up to where it may have the file fetched
	much  atomic.Int64              // how much is fetched ahead of it at least
	rests atomic.Bool               // the client doesn't know where it reads until it does again
	skip  atomic.Int32              // the skipping that goes with where it was just put (skip.go)
	waits atomic.Bool               // it reads right now
	gone  atomic.Pointer[time.Time] // when it was closed
	plays bool                      // it read enough there to be playing, not looking something up; guarded by pb.mu
	wants bool                      // it read so much in one go that its file is played
	busy  sync.Mutex                // held while it reads
	ctx   context.Context

	pos  int64 // what it reads next, or where it was put
	run  int64 // what it read up to there, without going elsewhere
	put  bool  // it wasn't read from since it was put there
	told int64 // where it was when it last had the disk looked at
}

func (pf *PlaybackFile) newReader() *playReader {
	r := &playReader{pf: pf, put: true}
	r.much.Store(playMinReadahead)
	r.at.Store(-1)
	r.limit.Store(math.MaxInt64)
	return r
}

// readahead is how much r has fetched ahead of it.
func (r *playReader) readahead(rc torrent.ReadaheadContext) int64 {
	if r.at.Load() >= 0 {
		r.pf.sess.skips.reads(r, r.pf.f.Offset()+rc.CurrentPos, skipping(r.skip.Swap(int32(skipNone))))
	}
	if r.pf.pb.headersOnly {
		return headerReadahead
	}
	read := rc.CurrentPos - rc.ContiguousReadStartPos
	return min(max(r.much.Load(), min(read, playMaxReadahead)), r.limit.Load()-rc.CurrentPos)
}

// fetchAhead notes how much is fetched ahead of r at least. Callers hold pb.mu.
func (r *playReader) fetchAhead() {
	switch {
	case !r.pf.wanted || r.pf.pb.reach != reachAll:
		r.much.Store(playMinReadahead)
	case r.plays:
		r.much.Store(playMaxReadahead)
	default:
		r.much.Store(jumpNear)
	}
}

// rest has nothing fetched for r until it reads again, if it doesn't right
// now: most players leave where they were open until they got something from
// where they go. The client would fetch the piece that r is in as soon as what
// others wait for, so it is told that r is at the end. Callers hold pb.mu.
func (r *playReader) rest() {
	if r.at.Load() < 0 || !r.busy.TryLock() {
		return
	}
	defer r.busy.Unlock()
	if !r.rests.Swap(true) {
		_, _ = r.sessionReader.Seek(r.pf.Size, io.SeekStart)
	}
}

// goesTo tells the client that r reads at r.pos, before anything is asked for.
// A piece of which a part is skipped can't be checked. Callers hold pb.mu or
// r.busy.
func (r *playReader) goesTo(how skipping) error {
	pf := r.pf
	if pf.pb.checked || r.pos >= pf.Size || pf.f.Torrent().PieceState(int((pf.f.Offset()+r.pos)/pf.piece)).Complete {
		how = skipNone
	}
	r.rests.Store(false)
	r.skip.Store(int32(how))
	if _, err := r.sessionReader.Seek(r.pos, io.SeekStart); err != nil {
		return err
	}
	if r.skip.Load() != int32(skipNone) { // it was there already
		r.SetReadaheadFunc(r.readahead)
	}
	return nil
}

// looksAgain has the client call readahead. It does by itself when r reads.
func (r *playReader) looksAgain() {
	if r.busy.TryLock() {
		r.SetReadaheadFunc(r.readahead)
		r.busy.Unlock()
	}
}

// fetchTo changes up to where r may have the file fetched. A player that is
// paused doesn't read, so anacrolix has to be told that this is less.
func (r *playReader) fetchTo(limit int64) {
	if r.limit.Swap(limit) > limit {
		r.looksAgain()
	}
}

// Seek only notes where to go on. A deletion that is going on doesn't have to
// know until something is read there.
func (r *playReader) Seek(off int64, whence int) (int64, error) {
	switch whence {
	case io.SeekCurrent:
		off += r.pos
	case io.SeekEnd:
		off += r.pf.Size
	}
	if off < 0 {
		return 0, i18n.Error("position before the start of the file")
	}
	if off != r.pos {
		r.pos, r.put = off, true
	}
	return off, nil
}

// near reports whether who goes from a to b goes on playing. Some players read
// blocks out of order.
func near(a, b int64) bool { return max(a, b)-min(a, b) <= playMinReadahead }

func (r *playReader) Read(b []byte) (int, error) {
	pf := r.pf
	if r.put {
		taken, err := r.start()
		if err != nil {
			return 0, err
		}
		if taken {
			time.Sleep(jumpPause)
		}
	}
	n, err := r.read(b)
	r.pos += int64(n)
	r.run += int64(n)
	r.at.Store(r.pos)
	begins := !r.plays && r.run >= playMinReadahead
	if begins {
		pf.pb.mu.Lock()
		r.plays = true
		r.fetchAhead()
		pf.pb.mu.Unlock()
	}
	if !r.wants && r.run >= playWanted {
		r.wants = true
		pf.want()
	}
	if begins || r.plays && r.pos-r.told >= playStep {
		r.told = r.pos
		pf.pb.lookSoon()
	}
	return n, err
}

// read reads what is there, up to the end of a piece: what comes after that
// may be skipped. It goes on if only takeBack ended it.
func (r *playReader) read(b []byte) (int, error) {
	pf := r.pf
	if left := pf.piece - (pf.f.Offset()+r.pos)%pf.piece; int64(len(b)) > left {
		b = b[:left]
	}
	r.busy.Lock()
	defer r.busy.Unlock()
	r.waits.Store(true)
	defer r.waits.Store(false)
	if r.rests.Load() {
		if err := r.goesTo(skipAll); err != nil {
			return 0, err
		}
	}
	for {
		before := pf.pb.takes.Load()
		n, err := r.sessionReader.Read(b)
		taken := before%2 != 0 || pf.pb.takes.Load() != before
		if n > 0 || err == nil || err == io.EOF || !taken || r.ctx.Err() != nil || pf.pb.stuck() != nil {
			return n, err
		}
		pf.pb.mu.Lock() // which is held until that is over
		closed := pf.pb.closed
		pf.pb.mu.Unlock()
		if closed {
			return 0, err
		}
	}
}

func (r *playReader) Close() error {
	now := time.Now()
	r.gone.CompareAndSwap(nil, &now)
	return r.sessionReader.Close()
}

// start has the file read from where r was put, and reports whether other
// things that peers were asked for were taken back.
func (r *playReader) start() (taken bool, err error) {
	pf := r.pf
	pf.pb.mu.Lock()
	defer pf.pb.mu.Unlock()
	jumps, how := false, skipNone
	switch at := r.at.Load(); {
	case at >= 0 && near(r.pos, at): // it goes on
	case at < 0 && near(r.pos, pf.tail):
		r.run, how = pf.run, skipAlone // it goes on where another one ended
	case pf.last >= 0 && near(r.pos, pf.last):
		r.run, jumps = playMinReadahead, true // it comes back from looking something up
	default:
		r.run = 0
	}
	if r.run < playMinReadahead {
		r.leave()
	} else {
		r.plays = true
	}
	r.fetchAhead()
	r.at.Store(r.pos)
	r.put, r.told = false, r.pos
	if pf.pb.moving.Load() {
		pf.pb.fit()
	}
	if jumps = jumps || r.run == 0; jumps {
		how = skipAll
	}
	if err := r.goesTo(how); err != nil {
		return false, err
	}
	return jumps && pf.jumped(r), nil
}

// leave notes that r doesn't play any more where it is. Another one may go on
// there, or it may come back itself. Callers hold pb.mu.
func (r *playReader) leave() {
	if r.plays {
		r.plays, r.pf.last = false, r.at.Load()
	}
}

// place is one where a file is read, or was.
type place struct {
	r     *playReader // nil: the player let go of the file there
	at    int64
	plays bool  // or it only looks something up
	ahead int64 // how much is to be there ahead of it
}

// places returns where pf is read, and where it was played last unless it is
// played now. Callers hold pb.mu.
func (pf *PlaybackFile) places() (all []place) {
	plays := false
	for _, r := range pf.readers {
		if at := r.at.Load(); at >= 0 {
			all = append(all, place{r: r, at: at, plays: r.plays})
			plays = plays || r.plays
		}
	}
	if !plays && pf.last >= 0 {
		all = append(all, place{at: pf.last, plays: true})
	}
	return all
}

// filePiece is a piece of a torrent as a part of one of its files.
type filePiece struct {
	from, to int64 // in the file
	torrent.PieceState
}

// pieces returns the pieces of pf with their numbers in the torrent.
func (pf *PlaybackFile) pieces() iter.Seq2[int, filePiece] {
	return func(yield func(int, filePiece) bool) {
		from := int64(0)
		for i, s := range pf.f.State() {
			if !yield(pf.f.BeginPieceIndex()+i, filePiece{from, from + s.Bytes, s.PieceState}) {
				return
			}
			from += s.Bytes
		}
	}
}

// missing is what is still to be fetched of pf: once a part of it was deleted,
// only what comes next. Callers hold pb.mu.
func (pf *PlaybackFile) missing() (n int64) {
	if !pf.cut {
		return max(0, pf.Size-pf.BytesCompleted())
	}
	at := pf.Size
	for _, l := range pf.places() {
		at = min(at, l.at)
	}
	for _, p := range pf.pieces() {
		if p.to > at && !p.Complete {
			n += p.to - max(p.from, at)
		}
	}
	return n
}

// reaches returns how far one gets from l by fetching n bytes at most.
// Callers hold pb.mu.
func (pf *PlaybackFile) reaches(l place, n int64) int64 {
	for _, p := range pf.pieces() {
		if p.to <= l.at || p.Complete {
			continue
		}
		if p.from >= l.at+l.ahead {
			break
		}
		if n -= p.to - p.from; n < 0 {
			return p.from
		}
	}
	return l.at + l.ahead
}

// ask has only those pieces fetched, besides what readers are about to read.
func (pf *PlaybackFile) ask(want map[int]bool) {
	if len(want)+len(pf.asked) == 0 {
		return
	}
	t, first, end := pf.f.Torrent(), pf.f.BeginPieceIndex(), pf.f.EndPieceIndex()
	change := func(i int) bool {
		return want[i] != pf.asked[i] && (want[i] || i > first && i < end-1 || !pf.shares(i))
	}
	for i := first; i < end; i++ {
		if !change(i) {
			continue
		}
		from := i
		for i+1 < end && change(i+1) && want[i+1] == want[from] {
			i++
		}
		if want[from] {
			t.DownloadPieces(from, i+1)
		} else {
			t.CancelPieces(from, i+1)
		}
	}
	pf.asked = want
}

// shares reports whether another file has piece i fetched, of which it has a
// part too.
func (pf *PlaybackFile) shares(i int) bool {
	return slices.ContainsFunc(pf.pb.Files, func(o *PlaybackFile) bool {
		return o != pf && o.asked[i] && o.f.Torrent() == pf.f.Torrent()
	})
}

// stretch is what move could do.
type stretch struct {
	each int64 // how much can be there for each player
	all  bool  // that is the rest of what they play
	full bool  // other things take the disk: there is nothing left to delete
}

// move has the stretches of played follow their players: what is farthest from
// the players is deleted to keep some room, and as much is fetched as there is
// room for until the next look at the disk. Callers hold p.mu.
func (p *Playback) move(played []*PlaybackFile, room transfer.Room) stretch {
	if room.Bytes < 0 {
		room.Bytes = math.MaxInt64 / 4 // a disk that doesn't tell is trusted
	}
	each := room.Bytes - playRoomLeft - playMargin
	places := make(map[*PlaybackFile][]place)
	readers, players := int64(0), int64(0)
	for _, pf := range played {
		each += pf.BytesCompleted()
		places[pf] = pf.places()
		n := int64(0)
		for _, l := range places[pf] {
			if readers++; l.plays {
				n++
			}
		}
		players += max(1, n) // one that was just opened will be
	}
	each = max(0, each) / players
	behind := min(playBehind, each/4)
	ahead := each - behind
	all, full := true, false
	for pf, ls := range places {
		pf.fetchAll(false)
		all = all && (len(ls) > 0 || ahead >= pf.Size)
		for i := range ls {
			l := &ls[i]
			l.ahead = min(ahead, playMinReadahead)
			if l.plays {
				l.ahead = ahead
				all = all && l.at+ahead >= pf.Size
			}
			if l.r != nil { // what is deleted isn't to come again
				l.r.fetchTo(min(l.r.limit.Load(), l.at+l.ahead))
			}
		}
	}
	if short := playRoomLeft + playMargin - room.Bytes; short > 0 {
		enough := dropFarthest(places, short, behind)
		room = p.room()
		full = !enough && !room.Fits(playRoomLeft)
	}

	now := max(0, room.Bytes-playRoomLeft) / max(1, readers)
	for pf, ls := range places {
		var next []extent
		for _, l := range ls {
			to := pf.reaches(l, now)
			if l.r != nil {
				l.r.fetchTo(to)
			}
			if l.plays {
				next = append(next, extent{l.at, to})
			}
		}
		want := make(map[int]bool)
		for i, p := range pf.pieces() {
			if !p.Complete && slices.ContainsFunc(next, func(e extent) bool { return p.to > e.from && p.from < e.to }) {
				want[i] = true
			}
		}
		pf.ask(want)
	}
	return stretch{each, all, full}
}

// dropFarthest deletes n bytes of the files, beginning with what their players
// are least likely to read soon, and reports whether there was as much.
func dropFarthest(files map[*PlaybackFile][]place, n, behind int64) bool {
	type piece struct {
		filePiece
		pf   *PlaybackFile
		i    int
		size int64 // of what is there
		far  int64
	}
	var found []piece
	for pf, places := range files {
		for i, p := range pf.pieces() {
			size := p.to - p.from
			if !p.Complete {
				if !inPart(p.PieceState) {
					continue
				}
				size = max(0, size-pf.f.Torrent().PieceBytesMissing(i))
			}
			far := int64(math.MaxInt64)
			for _, l := range places {
				d := p.far(l, behind)
				if l.r == nil {
					d = max(d, 1) // for whom reads elsewhere it can go
				}
				far = min(far, d)
			}
			if p.from < playEnds || p.to > pf.Size-playEnds {
				far = min(far, 1)
			}
			if far > 0 {
				found = append(found, piece{p, pf, i, size, far})
			}
		}
	}
	slices.SortFunc(found, func(a, b piece) int { return cmp.Compare(b.far, a.far) })
	gone := make(map[*PlaybackFile][]int)
	for _, p := range found {
		if n <= 0 {
			break
		}
		n -= p.size
		gone[p.pf] = append(gone[p.pf], p.i)
	}
	for pf, pieces := range gone {
		pf.cut = true
		t := pf.f.Torrent()
		for _, i := range pieces {
			if pf.asked[i] { // before it is missing, or it comes at once
				t.CancelPieces(i, i+1)
				delete(pf.asked, i)
			}
		}
		pf.sess.dropPieces(t, pf.f, pieces, pf.pb.keeps)
	}
	return n <= 0
}

// far says how soon who is at l will want p: the more, the later. What comes
// next is at 0. What was just played comes before what is farther ahead, and
// what was played longer ago comes last.
func (p filePiece) far(l place, behind int64) int64 {
	switch {
	case p.to > l.at && p.from < l.at+max(1, l.ahead):
		return 0
	case p.to > l.at:
		return 1 + behind + p.from - l.at
	case l.at-p.to < behind:
		return 1 + l.at - p.to
	}
	return math.MaxInt64/2 + l.at - p.to
}

// freesParts reports whether the disk of dir gives back parts of a file.
func freesParts(dir string) bool {
	file := filepath.Join(dir, ".holes")
	defer os.Remove(file)
	return os.WriteFile(file, make([]byte, 8<<10), 0o600) == nil && punchHole(file, 0, 4<<10) == nil
}

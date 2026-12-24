package nyaa

import (
	"time"

	"github.com/anacrolix/torrent"
)

// Peers send what they were asked for in that order, and each may have been
// asked for as much as it sends in some seconds. What a player needs after it
// went elsewhere would wait behind all that, and then share the peers with the
// rest of the file. So all of it is taken back, and what comes next is asked
// for first, then more and more of the rest.

// Tests change these.
var (
	jumpFor  = 2 * time.Second // until all of the file is asked for
	jumpRest = time.Second     // before something may be taken back again
)

const (
	jumpEvery       = 50 * time.Millisecond // between two looks at who has nothing to do meanwhile
	jumpMore  int64 = 2 << 20               // what is asked for besides, each time
	jumpNear  int64 = 16 << 20              // who finds this much there doesn't have to wait
	jumpPause       = 15 * time.Millisecond // until the client has seen to all peers
	ringFor         = time.Minute           // how long it may take a peer to confirm that something was taken back
)

// hurry has only what comes next in pf asked for. Callers hold pb.mu.
func (pf *PlaybackFile) hurry() {
	if jumpFor == 0 {
		return
	}
	pf.jump = time.Now()
	select {
	case pf.pb.jumps <- struct{}{}:
	default:
	}
}

// jumped has what comes next for r sent soon, which goes on elsewhere than
// before. It reports whether anything was taken back: r waits for jumpPause
// then. The client tells peers one by one to ask for what is wanted, and who
// was asked for little until now would be asked for all that comes next, and
// take long, unless nothing is wanted. After that, all begin with little.
// Callers hold pb.mu.
func (pf *PlaybackFile) jumped(r *playReader) (taken bool) {
	pb := pf.pb
	if pb.headersOnly || !pf.wanted || pb.reach == reachNone || jumpFor == 0 {
		return false // little is asked for besides what is read, or nothing at all
	}
	pf.to = r.pos
	if l := (place{at: r.pos, ahead: min(jumpNear, pf.Size-r.pos)}); pf.reaches(l, 0) >= l.at+l.ahead {
		return false
	}
	pf.hurry()
	for _, o := range pb.Files {
		for _, other := range o.readers {
			if other != r {
				other.rest()
			}
		}
	}
	pf.fetchAll(false)
	pf.ask(nil)
	return pb.takeBack(pf.f.Torrent())
}

// takeBack takes back all that peers were asked for of t. anacrolix only does
// that when it is to stop, which also ends the reads that wait for data:
// playReader.read has them go on. It doesn't do so too often, as the peers have
// less to do for a moment each time, nor before anything came, and reports
// whether it did. Callers hold p.mu.
func (p *Playback) takeBack(t *torrent.Torrent) bool {
	if p.closed || p.reach == reachNone || p.sess.StorageErr() != nil || time.Since(p.taken[t]) < jumpRest {
		return false
	}
	if st := t.Stats(); st.BytesReadUsefulData.Int64() == 0 {
		return false
	}
	p.takes.Add(1)
	t.DisallowDataDownload()
	t.AllowDataDownload()
	p.takes.Add(1)
	p.taken[t] = time.Now()
	return true
}

// goOn sees to the files that a player jumped in, and reports whether there
// are any. Callers hold p.mu.
func (p *Playback) goOn() (hurry bool) {
	for _, pf := range p.Files {
		if pf.jump.IsZero() {
			continue
		}
		all := p.reach == reachAll && !p.moving.Load()
		if time.Since(pf.jump) >= jumpFor {
			pf.jump = time.Time{}
			if all {
				pf.fetchAll(true)
			}
			continue
		}
		hurry = true
		if pf.to >= 0 && !(all && pf.askMore()) {
			pf.ring()
		}
	}
	return hurry
}

// askMore has a little more of pf fetched: first what follows, then what does
// where it was played before, if the player only looks something up. It
// reports whether there was anything. Callers hold pb.mu.
func (pf *PlaybackFile) askMore() bool {
	type piece struct {
		filePiece
		i int
	}
	var rest []piece
	for i, p := range pf.pieces() {
		if !p.Complete && p.Priority == torrent.PiecePriorityNone && !pf.asked[i] {
			rest = append(rest, piece{p, i})
		}
	}
	more := jumpMore
	for _, from := range []int64{pf.to, max(0, pf.last), 0} {
		for _, p := range rest {
			if more <= 0 {
				return true
			}
			if p.to > from && !pf.asked[p.i] {
				pf.f.Torrent().DownloadPieces(p.i, p.i+1)
				pf.asks(p.i)
				more -= p.to - p.from
			}
		}
	}
	return len(rest) > 0
}

// asks notes that piece i is fetched.
func (pf *PlaybackFile) asks(i int) {
	if pf.asked == nil {
		pf.asked = make(map[int]bool)
	}
	pf.asked[i] = true
}

// ring has the client find something to ask for from peers that have nothing
// to do. It leaves them alone once they confirmed that something was taken
// back, and looks at them again when a piece is wanted that wasn't before: so
// one that nobody is about to read isn't for a moment. Callers hold pb.mu.
func (pf *PlaybackFile) ring() bool {
	bell := -1
	for i, p := range pf.pieces() {
		if !p.Complete && p.Priority == torrent.PiecePriorityNormal && pf.asked[i] {
			bell = i
		}
	}
	if bell < 0 {
		return false
	}
	t := pf.f.Torrent()
	t.CancelPieces(bell, bell+1)
	t.DownloadPieces(bell, bell+1)
	return true
}

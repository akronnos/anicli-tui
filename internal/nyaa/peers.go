package nyaa

import (
	"sync"
	"time"

	"github.com/anacrolix/torrent"
)

// anacrolix forgets the peers that are gone, and asks a tracker for others only
// when that wants to be asked again, often half an hour later. Nothing comes
// until then if all are gone, as they are after the network was away or a long
// pause. Nearly all also hang up once they were told of every piece, which
// can't be taken back: also of those that were deleted since to make room, and
// are to come again. So they are called again once there is something to ask for.

// Tests change these.
var (
	wallClock = func() time.Time { return time.Now().Round(0) } // goes on while the computer sleeps

	callEvery = 250 * time.Millisecond // between two looks at who is gone
	callPause = 5 * time.Second        // before calling one again. It doubles each time, up to
)

const (
	callAlone = time.Minute      // this while nobody is connected, or else
	callOther = 10 * time.Minute // this
	callStay  = time.Minute      // who stayed this long is called without a pause
	callFew   = 4                // are called more often while nobody is connected
	knownMax  = 200              // peers of each torrent
	sleptLong = time.Minute      // who waited for this long has most likely hung up
)

// knownPeers are those that the torrents of a session were connected to.
type knownPeers struct {
	pause time.Duration    // callPause
	clock func() time.Time // wallClock

	// The client holds its lock when it tells of a peer, so nothing may be
	// asked of it while holding this one.
	mu sync.Mutex
	of map[*torrent.Torrent]map[string]*knownPeer // by address
}

type knownPeer struct {
	torrent.PeerInfo
	here   bool
	at     time.Time // when it came, left or was called last
	calls  int       // in a row, until it stays
	stayed bool      // for callStay, and nobody has come back since it left
}

func newKnownPeers(cfg *torrent.ClientConfig) *knownPeers {
	k := &knownPeers{pause: callPause, clock: wallClock, of: make(map[*torrent.Torrent]map[string]*knownPeer)}
	// Who called us did so from another port than the one where it answers.
	called := func(pc *torrent.PeerConn) bool {
		return pc.Torrent() != nil && pc.Discovery != torrent.PeerSourceIncoming && pc.Network != "webrtc"
	}
	cfg.Callbacks.PeerConnAdded = append(cfg.Callbacks.PeerConnAdded, func(pc *torrent.PeerConn) {
		if called(pc) {
			k.came(pc.Torrent(), torrent.PeerInfo{Id: pc.PeerID, Addr: pc.RemoteAddr, Source: pc.Discovery}, time.Now())
		}
	})
	cfg.Callbacks.PeerClosed = append(cfg.Callbacks.PeerClosed, func(pc *torrent.PeerConn) {
		if called(pc) {
			k.left(pc.Torrent(), pc.RemoteAddr.String(), time.Now())
		}
	})
	return k
}

func (k *knownPeers) came(t *torrent.Torrent, who torrent.PeerInfo, now time.Time) {
	k.mu.Lock()
	defer k.mu.Unlock()
	peers, addr := k.of[t], who.Addr.String()
	if peers == nil {
		peers = make(map[string]*knownPeer)
		k.of[t] = peers
	}
	alone := true
	for _, p := range peers {
		alone = alone && !p.here
	}
	p := peers[addr]
	if p == nil {
		if len(peers) >= knownMax {
			forgetOne(peers)
		}
		p = &knownPeer{}
		peers[addr] = p
	}
	p.PeerInfo, p.here, p.at = who, true, now
	if !alone {
		return
	}
	// The network may have been away. Who was called in vain meanwhile isn't
	// to wait for that. This happens once each: some hang up at once every time.
	for _, p := range peers {
		if !p.here && p.stayed {
			p.calls, p.stayed = 0, false
		}
	}
}

// forgetOne forgets who was called in vain most often, or left first.
func forgetOne(peers map[string]*knownPeer) {
	worst := ""
	for addr, p := range peers {
		if w := peers[worst]; !p.here && (w == nil || p.calls > w.calls || p.calls == w.calls && p.at.Before(w.at)) {
			worst = addr
		}
	}
	delete(peers, worst)
}

func (k *knownPeers) left(t *torrent.Torrent, addr string, now time.Time) {
	k.mu.Lock()
	defer k.mu.Unlock()
	p := k.of[t][addr]
	if p == nil || !p.here {
		return
	}
	if now.Sub(p.at) >= callStay {
		p.calls, p.stayed = 0, true
	} else {
		p.calls = max(1, p.calls)
	}
	p.here, p.at = false, now
}

// gone returns who isn't there any more and may be called now.
func (k *knownPeers) gone(t *torrent.Torrent, now time.Time) (who []*knownPeer) {
	k.mu.Lock()
	defer k.mu.Unlock()
	here, most, few := 0, callAlone, callFew
	for _, p := range k.of[t] {
		if p.here {
			here, most = here+1, callOther
		} else if p.calls > 0 && now.Sub(p.at) < 2*k.pause {
			few--
		}
	}
	if here >= defaultEstablishedConnsPerTorrent {
		return nil
	}
	for _, p := range k.of[t] {
		if p.here {
			continue
		}
		waited := now.Sub(p.at)
		if p.calls == 0 || waited >= min(most, k.pause<<min(p.calls-1, 10)) {
			who = append(who, p)
		} else if here == 0 && few > 0 && p.stayed && waited >= 2*k.pause {
			who, few = append(who, p), few-1 // to notice soon when the network is back
		}
	}
	return who
}

// forgive has all who are gone called at once.
func (k *knownPeers) forgive(t *torrent.Torrent) {
	k.mu.Lock()
	defer k.mu.Unlock()
	for _, p := range k.of[t] {
		if !p.here {
			p.calls = 0
		}
	}
}

// call notes that who is called now, and returns that for the client.
func (k *knownPeers) call(who []*knownPeer, now time.Time) (peers []torrent.PeerInfo) {
	k.mu.Lock()
	defer k.mu.Unlock()
	for _, p := range who {
		if !p.here {
			p.calls, p.at = p.calls+1, now
			peers = append(peers, p.PeerInfo)
		}
	}
	return peers
}

// wants reports whether there is something of t to ask for.
func wants(t *torrent.Torrent) bool {
	if t.Complete().Bool() {
		return false
	}
	for i := range t.NumPieces() {
		if t.PieceState(i).Priority > torrent.PiecePriorityNone {
			return true
		}
	}
	return false
}

// callAgain calls peers that are gone when they are needed, until the session
// is closed.
func (s *Session) callAgain(every time.Duration) {
	tick := time.NewTicker(every)
	defer tick.Stop()
	last := s.known.clock()
	for {
		select {
		case <-s.Client.Closed():
			return
		case <-tick.C:
		}
		clock := s.known.clock()
		if clock.Sub(last) >= sleptLong {
			s.wakeUp()
		}
		last = clock
		now := time.Now()
		for _, t := range s.Client.Torrents() {
			if who := s.known.gone(t, now); len(who) > 0 && wants(t) {
				t.AddPeers(s.known.call(who, now))
			}
		}
	}
}

// wakeUp hangs up on everybody after the computer slept. They did so meanwhile,
// or their routers forgot about us, and nothing tells us that.
func (s *Session) wakeUp() {
	for _, t := range s.Client.Torrents() {
		for _, pc := range t.PeerConns() {
			_ = pc.Close()
		}
		s.known.forgive(t)
	}
}

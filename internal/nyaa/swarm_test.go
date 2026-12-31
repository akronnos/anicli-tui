package nyaa_test

import (
	"bufio"
	"context"
	"crypto/sha1"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"
	pp "github.com/anacrolix/torrent/peer_protocol"

	"anicli-tui/internal/nyaa"
)

// farPeer is a seed at the other end of a line: it sends what it was asked for
// in that order, as fast as its line allows, and answers a cancel with a
// reject unless that is already on its way. qBittorrent does the same.
type farPeer struct {
	rate  float64       // bytes a second
	delay time.Duration // each way
	ahead time.Duration // how much of what it sends it has given to the network already
	holes bool          // its disk lost what it had, which it doesn't know: it sends zeros

	ln      net.Listener
	mu      sync.Mutex
	conns   []net.Conn // that began with a greeting
	lost    int        // the first ones of them: nothing gets through any more
	asked   []asked    // in that order
	cancels int
	waiting int // what it still has to send

	away  bool      // takes no calls
	tried time.Time // when it was called last, while away
	gap   time.Duration
}

func farPeers(n int, rate float64, delay, ahead time.Duration) (all []*farPeer) {
	for range n {
		all = append(all, &farPeer{rate: rate, delay: delay, ahead: ahead})
	}
	return all
}

// asked is something that a peer was asked for.
type asked struct {
	at   int64 // in the torrent
	when time.Time
	back bool // and it was taken back
}

// farSwarm is a torrent with those peers.
type farSwarm struct {
	mi    metainfo.MetaInfo
	info  metainfo.Info
	peers []*farPeer
}

// farData is what is at off in the torrent.
func farData(b []byte, off int64) {
	for i := range b {
		at := off + int64(i)
		b[i] = byte(at) ^ byte(at>>8)*31 ^ byte(at>>16)*17 ^ byte(at>>24)
	}
}

func newFarSwarm(t *testing.T, piece int64, files []int64, peers ...*farPeer) *farSwarm {
	t.Helper()
	s := &farSwarm{info: metainfo.Info{Name: "far", PieceLength: piece}, peers: peers}
	var size int64
	for i, n := range files {
		s.info.Files = append(s.info.Files, metainfo.FileInfo{Path: []string{fmt.Sprintf("ep%02d.mkv", i+1)}, Length: n})
		size += n
	}
	b := make([]byte, piece)
	for off := int64(0); off < size; off += piece {
		n := min(piece, size-off)
		farData(b[:n], off)
		h := sha1.Sum(b[:n])
		s.info.Pieces = append(s.info.Pieces, h[:]...)
	}
	s.mi.InfoBytes = bencode.MustMarshal(s.info)
	s.mi.SetDefaults()
	for i, p := range peers {
		var err error
		if p.ln, err = net.Listen("tcp4", fmt.Sprintf("127.0.%d.%d:0", 1+i/250, 1+i%250)); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(p.hangUp)
		go func() {
			for {
				c, err := p.ln.Accept()
				if err != nil {
					return
				}
				go p.serve(c, s)
			}
		}()
	}
	return s
}

// playFar opens the torrents to play them.
func playFar(t *testing.T, opts nyaa.PlaybackOptions, swarms ...*farSwarm) *nyaa.Playback {
	t.Helper()
	opts.DisableNet = true
	if opts.TempDir == "" {
		opts.TempDir = t.TempDir()
	}
	var groups []nyaa.GroupedTarget
	for _, s := range swarms {
		file := filepath.Join(t.TempDir(), "far.torrent")
		f, err := os.Create(file)
		if err == nil {
			err = s.mi.Write(f)
			f.Close()
		}
		if err != nil {
			t.Fatal(err)
		}
		groups = append(groups, nyaa.GroupedTarget{Source: file})
		for _, p := range s.peers {
			opts.ExtraPeers = append(opts.ExtraPeers, torrent.PeerInfo{Addr: p.ln.Addr()})
		}
	}
	pb, err := nyaa.OpenPlayback(t.Context(), groups, opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pb.Close)
	return pb
}

// each calls do with every peer, which nobody changes meanwhile.
func (s *farSwarm) each(do func(i int, p *farPeer)) {
	for i, p := range s.peers {
		p.mu.Lock()
		do(i, p)
		p.mu.Unlock()
	}
}

func (p *farPeer) hangUp() {
	p.ln.Close()
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, c := range p.conns {
		c.Close()
	}
}

// loses has nothing get through any more to and from who is connected now, and
// nobody is told that.
func (p *farPeer) loses() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.lost = len(p.conns)
}

// isAway has it hang up on all and take no more calls, or be there again.
func (p *farPeer) isAway(away bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.away, p.tried, p.gap = away, time.Now(), 0
	for _, c := range p.conns {
		if away {
			_ = c.Close()
		}
	}
}

// waited is the longest time between two calls since it went away. The client
// tries each of them twice, so it is 0 while the last one may not be over.
func (p *farPeer) waited() time.Duration {
	p.mu.Lock()
	defer p.mu.Unlock()
	if time.Since(p.tried) < 100*time.Millisecond {
		return 0
	}
	return p.gap
}

// takes reports whether it takes a call.
func (p *farPeer) takes() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.away {
		now := time.Now()
		p.gap, p.tried = max(p.gap, now.Sub(p.tried)), now
	}
	return !p.away
}

func (p *farPeer) reaches(c net.Conn) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return !slices.Contains(p.conns[:p.lost], c)
}

func (p *farPeer) serve(c net.Conn, s *farSwarm) {
	defer c.Close()
	if !p.takes() {
		return
	}
	ih := s.mi.HashInfoBytes()
	id := [20]byte{'-', 'q', 'B', '5', '3', '1', '0', '-'}
	copy(id[8:], c.LocalAddr().String())
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	res, err := pp.Handshake(ctx, c, &ih, id, pp.NewPeerExtensionBytes(pp.ExtensionBitFast, pp.ExtensionBitLtep))
	if err != nil { // the client tries it encrypted first, which this doesn't know
		return
	}
	p.mu.Lock()
	p.conns = append(p.conns, c)
	p.mu.Unlock()
	type timed struct {
		at  time.Time
		msg pp.Message
	}
	in, out := make(chan timed, 1<<14), make(chan timed, 1<<14)
	go func() { // what is on its way to them
		for {
			select {
			case m := <-out:
				time.Sleep(time.Until(m.at))
				if p.reaches(c) {
					_, _ = c.Write(m.msg.MustMarshalBinary())
				}
			case <-ctx.Done():
				return
			}
		}
	}()

	var mu sync.Mutex  // the order in which things are sent
	free := time.Now() // when all that was sent will be on its way
	send := func(m pp.Message) {
		select {
		case out <- timed{later(free, time.Now()).Add(p.delay), m}:
		case <-ctx.Done():
		}
	}
	mu.Lock()
	send(pp.Message{Type: pp.HaveAll})
	if res.SupportsExtended() {
		send(pp.Message{Type: pp.Extended, ExtendedPayload: bencode.MustMarshal(pp.ExtendedHandshakeMessage{Reqq: 2000, V: "qBittorrent/5.3.1"})})
	}
	mu.Unlock()

	var queue []pp.Message
	note := func(do func()) {
		p.mu.Lock()
		defer p.mu.Unlock()
		do()
		p.waiting = len(queue)
	}
	more := make(chan struct{}, 1)
	go func() { // sends
		for {
			mu.Lock()
			wait := time.Until(free) - p.ahead
			if len(queue) > 0 && wait <= 0 {
				r := queue[0]
				note(func() { queue = queue[1:] })
				b := make([]byte, r.Length)
				if !p.holes {
					farData(b, int64(r.Index)*s.info.PieceLength+int64(r.Begin))
				}
				free = later(free, time.Now()).Add(time.Duration(float64(len(b)) / p.rate * float64(time.Second)))
				send(pp.Message{Type: pp.Piece, Index: r.Index, Begin: r.Begin, Piece: b})
				mu.Unlock()
				continue
			}
			idle := len(queue) == 0
			mu.Unlock()
			if !idle {
				time.Sleep(wait)
				continue
			}
			select {
			case <-more:
			case <-ctx.Done():
				return
			}
		}
	}()
	go func() { // hears what they sent
		for m := range in {
			time.Sleep(time.Until(m.at))
			mu.Lock()
			switch m := m.msg; m.Type {
			case pp.Interested:
				send(pp.Message{Type: pp.Unchoke})
			case pp.Request:
				note(func() {
					queue = append(queue, m)
					p.asked = append(p.asked, asked{at: int64(m.Index)*s.info.PieceLength + int64(m.Begin), when: time.Now()})
				})
				select {
				case more <- struct{}{}:
				default:
				}
			case pp.Cancel:
				i := slices.IndexFunc(queue, func(r pp.Message) bool { return r.Index == m.Index && r.Begin == m.Begin })
				note(func() {
					p.cancels++
					at := int64(m.Index)*s.info.PieceLength + int64(m.Begin)
					for i := len(p.asked) - 1; i >= 0; i-- {
						if p.asked[i].at == at {
							p.asked[i].back = true
							break
						}
					}
					if i >= 0 {
						queue = slices.Delete(queue, i, i+1)
					}
				})
				if i >= 0 {
					send(pp.Message{Type: pp.Reject, Index: m.Index, Begin: m.Begin, Length: m.Length})
				}
			}
			mu.Unlock()
		}
	}()
	defer close(in)
	d := pp.Decoder{R: bufio.NewReader(c), MaxLength: 1 << 20}
	for {
		var m pp.Message
		if d.Decode(&m) != nil {
			return
		}
		if !m.Keepalive && p.reaches(c) {
			in <- timed{time.Now().Add(p.delay), m}
		}
	}
}

func later(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

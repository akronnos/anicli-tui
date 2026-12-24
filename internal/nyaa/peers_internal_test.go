package nyaa

import (
	"fmt"
	"net"
	"slices"
	"testing"
	"time"

	"github.com/anacrolix/torrent"
)

func peerAt(i int) torrent.PeerInfo {
	return torrent.PeerInfo{Addr: &net.TCPAddr{IP: net.IPv4(192, 0, 2, byte(i)), Port: 6881 + i>>8}}
}

type callTest struct {
	*knownPeers
	now time.Time
}

func newCallTest() *callTest {
	return &callTest{newKnownPeers(&torrent.ClientConfig{}), time.Now()}
}

func (c *callTest) come(i int)  { c.came(nil, peerAt(i), c.now) }
func (c *callTest) leave(i int) { c.left(nil, peerAt(i).Addr.String(), c.now) }

// calls returns when who is gone gets called within d, in seconds from now.
func (c *callTest) calls(d time.Duration) (at []int) {
	start := c.now
	for ; c.now.Sub(start) < d; c.now = c.now.Add(time.Second) {
		if who := c.gone(nil, c.now); len(who) > 0 {
			c.call(who, c.now)
			at = append(at, int(c.now.Sub(start)/time.Second))
		}
	}
	return at
}

// Who is gone is called again, less and less often.
func TestWhenPeersAreCalledAgain(t *testing.T) {
	t.Run("who stayed for a while", func(t *testing.T) {
		c := newCallTest()
		c.come(1)
		if at := c.calls(time.Hour); at != nil {
			t.Errorf("called while it is there: %v", at)
		}
		c.leave(1)
		if at := c.calls(time.Minute); !slices.Equal(at, []int{0, 5, 15, 25, 35, 45, 55}) {
			t.Errorf("with nobody else there: called after %v seconds", at)
		}
		c.come(1)
		c.now = c.now.Add(callStay)
		c.leave(1)
		if at := c.calls(4 * time.Second); !slices.Equal(at, []int{0}) {
			t.Errorf("after it stayed once more: called after %v seconds", at)
		}
	})
	t.Run("while others are there", func(t *testing.T) {
		c := newCallTest()
		c.come(1)
		c.come(2)
		c.now = c.now.Add(callStay)
		c.leave(1)
		if at := c.calls(time.Hour); !slices.Equal(at, []int{0, 5, 15, 35, 75, 155, 315, 635, 1235, 1835, 2435, 3035}) {
			t.Errorf("called after %v seconds", at)
		}
		if at := c.calls(24 * time.Hour); len(at) != 24*6 {
			t.Errorf("called %d times in a day", len(at))
		}
		c.come(3)                                    // which says nothing of the first one
		if at := c.calls(time.Minute); len(at) > 1 { // it may be its turn
			t.Errorf("once another one came: called after %v seconds", at)
		}
	})
	t.Run("who hangs up soon", func(t *testing.T) {
		c := newCallTest()
		for i, want := range []int{5, 10, 20, 40, 60, 60} {
			c.come(1)
			c.now = c.now.Add(time.Second)
			c.leave(1)
			if at := c.calls(time.Duration(want+1) * time.Second); !slices.Equal(at, []int{want}) {
				t.Errorf("time %d: called after %v seconds, not %d", i+1, at, want)
			}
		}
	})
	t.Run("while the network is away", func(t *testing.T) {
		const n = 30
		c := newCallTest()
		count := func() (sum int) {
			for _, p := range c.of[nil] {
				sum += p.calls
			}
			return sum
		}
		for i := range n {
			c.come(i)
		}
		c.come(n)
		c.now = c.now.Add(callStay - time.Second)
		c.leave(n) // it never stays
		c.now = c.now.Add(time.Second)
		for i := range n {
			c.leave(i)
		}
		c.calls(30 * time.Second)
		for range 60 { // a few are always tried
			before := count()
			if c.calls(11 * time.Second); count()-before < callFew {
				t.Fatalf("only %d were called in ten seconds", count()-before)
			}
		}
		if sum := count(); sum > n*(5+11+3*2)+60*callFew*2 {
			t.Errorf("%d calls in eleven minutes", sum)
		}
		c.now = c.now.Add(time.Second)
		c.call(c.gone(nil, c.now), c.now)
		c.come(7)
		if who := c.gone(nil, c.now); len(who) != n-1 {
			t.Errorf("once one is back, %d of the others are called", len(who))
		}
		// If they hang up at once, it takes longer each time all the same.
		c.leave(7)
		last, made := 0, 0
		for i := range 40 {
			if who := c.gone(nil, c.now); len(who) > 0 {
				last, made = i, made+len(who)
				c.call(who, c.now)
				for _, p := range who {
					c.came(nil, p.PeerInfo, c.now)
					c.left(nil, p.Addr.String(), c.now)
				}
			}
			c.now = c.now.Add(time.Second)
		}
		if made > 5*n || last < 15 {
			t.Errorf("%d calls to who hangs up at once in 40 seconds, the last after %d", made, last)
		}
	})
	t.Run("nobody while there are enough", func(t *testing.T) {
		c := newCallTest()
		for i := range defaultEstablishedConnsPerTorrent + 1 {
			c.come(i)
		}
		c.now = c.now.Add(callStay)
		c.leave(0)
		if at := c.calls(time.Hour); at != nil {
			t.Errorf("called after %v seconds", at)
		}
		c.leave(1)
		if who := c.gone(nil, c.now); len(who) != 2 {
			t.Errorf("%d are called once there is room", len(who))
		}
	})
	t.Run("who comes meanwhile", func(t *testing.T) {
		c := newCallTest()
		c.come(1)
		c.now = c.now.Add(callStay)
		c.leave(1)
		who := c.gone(nil, c.now)
		c.come(1)
		if got := c.call(who, c.now); len(got) != 0 {
			t.Errorf("called: %v", got)
		}
	})
}

// Of a large swarm, those are kept that are worth calling.
func TestWhichPeersAreForgotten(t *testing.T) {
	c := newCallTest()
	for i := range knownMax {
		c.come(i)
		c.now = c.now.Add(time.Second)
	}
	c.now = c.now.Add(callStay)
	for i := 10; i < 20; i++ { // the first ten and all others stay
		c.leave(i)
		c.now = c.now.Add(time.Second)
	}
	for _, p := range c.of[nil] {
		if !p.here && p.Addr.String() == peerAt(15).Addr.String() {
			p.calls = 3
		}
	}
	for n, want := range []int{15, 10, 11} {
		c.come(knownMax + n)
		if len(c.of[nil]) != knownMax {
			t.Fatalf("%d are known", len(c.of[nil]))
		}
		if _, ok := c.of[nil][peerAt(want).Addr.String()]; ok {
			t.Errorf("after %d more, %d is still known", n+1, want)
		}
	}
	for i := range 10 {
		if _, ok := c.of[nil][peerAt(i).Addr.String()]; !ok {
			t.Errorf("%d is there, and forgotten", i)
		}
	}
}

// Who called us came from a port where nobody answers.
func TestOnlyWhoWasCalledIsCalledAgain(t *testing.T) {
	var got [2]*Session
	var tor [2]*torrent.Torrent
	for i := range got {
		got[i], tor[i], _ = storedTorrent(t, 4)
		tor[i].DownloadAll()
	}
	tor[0].AddPeers(got[1].PeerInfo())
	known := func(i int) (s []string) {
		k := got[i].known
		k.mu.Lock()
		defer k.mu.Unlock()
		for addr, p := range k.of[tor[i]] {
			s = append(s, fmt.Sprint(addr, " ", p.here))
		}
		return s
	}
	for start := time.Now(); len(tor[0].PeerConns()) == 0 || len(tor[1].PeerConns()) == 0; time.Sleep(time.Millisecond) {
		if time.Since(start) > 10*time.Second {
			t.Fatal("they aren't connected")
		}
	}
	at := got[1].PeerInfo()[0].Addr.String()
	if a, b := known(0), known(1); !slices.Equal(a, []string{at + " true"}) || b != nil {
		t.Errorf("who called knows %v, who was called %v", a, b)
	}
	_ = tor[1].PeerConns()[0].Close()
	for start := time.Now(); !slices.Equal(known(0), []string{at + " false"}); time.Sleep(time.Millisecond) {
		if time.Since(start) > 10*time.Second {
			t.Fatalf("after it hung up: %v", known(0))
		}
	}
}

func TestNobodyIsCalledOnceClosed(t *testing.T) {
	s, _, _ := storedTorrent(t, 1)
	ended := make(chan struct{})
	go func() {
		s.callAgain(time.Millisecond)
		close(ended)
	}()
	s.Close(true)
	select {
	case <-ended:
	case <-time.After(10 * time.Second):
		t.Fatal("it goes on")
	}
}

package nyaa_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/anacrolix/torrent"

	"anicli-tui/internal/nyaa"
	"anicli-tui/internal/transfer"
)

// cutOff has the seeder hang up on all peers for which it is so.
func cutOff(seed *torrent.Torrent, on func(*torrent.PeerConn) bool) {
	for _, c := range seed.PeerConns() {
		if on(c) {
			_ = c.Close()
		}
	}
}

func everyone(*torrent.PeerConn) bool { return true }

// hangsUp has the seeder do as other programs do, qBittorrent for one: it hangs
// up at once when it was told of every piece.
func hangsUp(t *testing.T, seed *torrent.Torrent) {
	stop := make(chan struct{})
	t.Cleanup(func() { close(stop) })
	go func() {
		for {
			select {
			case <-stop:
				return
			case <-time.After(time.Millisecond):
				cutOff(seed, func(c *torrent.PeerConn) bool { return c.Stats().RemotePieceCount == seed.NumPieces() })
			}
		}
	}()
}

func (p *playTest) alone() bool { return strings.HasPrefix(p.Status(), "swarm: 0 seeders · 0 peers") }

// Once all came, everybody hangs up. What was deleted to make room comes again
// all the same when the player goes back to it.
func TestGoingBackOnceEverybodyHungUp(t *testing.T) {
	episode := func(i, size int) []byte { return episodes(i, size)[fmt.Sprintf("ep%02d.mkv", i)] }
	for _, c := range []struct {
		name     string
		room     int64
		releases map[string]map[string][]byte
	}{
		{"a file that is larger than the disk", left + 9*mib, map[string]map[string][]byte{
			"Show": {"ep01.mkv": episode(1, 20*mib)},
		}},
		{"a season", 7*mib + mib/2, map[string]map[string][]byte{
			"Show": {"ep01.mkv": episode(1, 3*mib), "ep02.mkv": episode(2, 3*mib), "ep03.mkv": episode(3, 3*mib)},
		}},
		{"a torrent for each episode", 7*mib + mib/2, map[string]map[string][]byte{
			"Show 1": {"ep01.mkv": episode(1, 3*mib)}, "Show 2": {"ep02.mkv": episode(2, 3*mib)}, "Show 3": {"ep03.mkv": episode(3, 3*mib)},
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Cleanup(nyaa.CallPeersAfter(10 * time.Millisecond))
			t.Cleanup(nyaa.LookAtTheDiskEvery(5 * time.Millisecond))
			if len(c.releases["Show"]) == 1 {
				t.Cleanup(nyaa.LeaveFree(left))
				t.Cleanup(nyaa.Stretch(2*mib, 2*mib, mib, 256<<10))
				t.Cleanup(func(old int64) func() { return func() { swarmPieces = old } }(swarmPieces))
				swarmPieces = 64 << 10
			}
			d := newSmallDisk(t, c.room)
			files := make(map[string][]byte)
			var swarms []loopbackSwarm
			for _, sw := range newLoopbackSwarms(t, c.releases) {
				swarms = append(swarms, sw)
				hangsUp(t, sw.seed)
			}
			for _, of := range c.releases {
				for name, data := range of {
					files[name] = data
				}
			}
			p := playSwarms(t, files, d.dir, nyaa.PlaybackOptions{MustFit: true}, swarms...)
			play := func() {
				for i := range p.Files {
					p.play(i)
				}
			}
			play()
			p.until("everybody hung up", p.alone)
			if !slices.ContainsFunc(p.Files, func(f *nyaa.PlaybackFile) bool { return !f.Has(0, 3*mib) }) {
				t.Fatal("nothing was deleted")
			}
			p.Stayed()
			time.Sleep(50 * time.Millisecond)
			if n := p.Calls(); n > 0 || !p.alone() { // who was called in vain has to wait longer when needed
				t.Fatalf("called %d times for nothing, %s", n, p.Status())
			}
			for range 2 { // they hang up again meanwhile
				p.soon("playing it once more", play)
			}
		})
	}
}

// The network goes away for a moment, or for as long as a pause takes.
func TestPeersAreCalledAgainOnceCutOff(t *testing.T) {
	files := episodes(2, 2*mib)
	start := func(t *testing.T) (loopbackSwarm, context.Context, func(least int64)) {
		t.Cleanup(nyaa.CallPeersAfter(10 * time.Millisecond))
		sw := newLoopbackSwarm(t, loopbackRelName, files)
		slow(sw.seed)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		t.Cleanup(cancel)
		return sw, ctx, func(least int64) { // cuts them off once that much was sent
			for ctx.Err() == nil {
				if st := sw.seed.Stats(); st.BytesWrittenData.Int64() >= least {
					cutOff(sw.seed, everyone)
					return
				}
				time.Sleep(time.Millisecond)
			}
		}
	}
	for _, opts := range []nyaa.PlaybackOptions{{}, {HeadersOnly: true}} { // all of a file is wanted, or only what is read
		t.Run(fmt.Sprintf("playing, headers only %v", opts.HeadersOnly), func(t *testing.T) {
			sw, _, cut := start(t)
			p := playSwarms(t, files, t.TempDir(), opts, sw)
			go cut(mib)
			p.soon("it", func() { p.play(0) })
			p.Files[0].Discard()
			cutOff(sw.seed, everyone)
			p.soon("it again", func() { p.play(0) })
		})
	}
	t.Run("downloading", func(t *testing.T) {
		sw, ctx, cut := start(t)
		tracker := transfer.NewTracker("dl", nil)
		go func() {
			cut(mib)
			tracker.Pause()
			time.Sleep(300 * time.Millisecond) // more than it takes to notice
			cutOff(sw.seed, everyone)
			tracker.Resume()
		}()
		dest := t.TempDir()
		prep, err := nyaa.PrepareDownload(ctx, []nyaa.GroupedTarget{{Source: sw.torrentFile}}, filepath.Join(dest, ".anicli-torrents"),
			nyaa.BuildOptions{ExtraPeers: sw.peers, DisableNet: true, Tracker: tracker})
		if err != nil {
			t.Fatal(err)
		}
		placeAndFinish(t, dest, prep)
	})
	t.Run("sending", func(t *testing.T) {
		sw, ctx, cut := start(t)
		prep, err := nyaa.PrepareStream(ctx, []nyaa.GroupedTarget{{Source: sw.torrentFile}}, nyaa.BuildOptions{ExtraPeers: sw.peers, DisableNet: true})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = prep.FinishAndCleanup(context.Background(), nil) }()
		go cut(mib)
		for _, it := range prep.Plan.Items {
			rc, err := it.OpenStream(ctx)
			if err != nil {
				t.Fatal(err)
			}
			got, err := io.ReadAll(rc)
			_ = rc.Close()
			if err != nil || !bytes.Equal(got, files[filepath.Base(it.RelPath)]) {
				t.Fatalf("%s: %d bytes, %v", it.RelPath, len(got), err)
			}
		}
	})
}

// While the computer slept, its peers hung up or their routers forgot about it,
// and nothing tells. It doesn't wait to find out, unless it was a short nap.
func TestWakingUp(t *testing.T) {
	var slept atomic.Int64
	t.Cleanup(nyaa.WallClock(func() time.Time { return time.Now().Round(0).Add(time.Duration(slept.Load())) }))
	t.Cleanup(nyaa.CallPeersAfter(50 * time.Millisecond))
	s := newFarSwarm(t, mib, []int64{200 * mib}, farPeers(3, 4*mib, 5*time.Millisecond, 20*time.Millisecond)...)
	pb := playFar(t, nyaa.PlaybackOptions{}, s)
	r := openFile(t, pb, 0)
	defer r.Close()
	readAt(t, r, 0, 0, mib)
	calls := func(n int) func() bool {
		return func() (ok bool) {
			ok = true
			s.each(func(_ int, p *farPeer) { ok = ok && len(p.conns) == n })
			return ok
		}
	}
	until(t, "all are there", calls(1))
	slept.Add(int64(50 * time.Second))
	time.Sleep(300 * time.Millisecond)
	if !calls(1)() {
		t.Error("it hung up after a nap")
	}
	for i := range int64(2) {
		for _, p := range s.peers {
			p.loses()
		}
		slept.Add(int64(2 * time.Minute))
		until(t, "all are called again", calls(int(i)+2))
		readAt(t, r, 0, 60*mib*(i+1), 2*mib)
	}

	// Also one that was called in vain for a while, which otherwise has to wait
	// longer each time.
	gone := s.peers[0]
	gone.isAway(true)
	until(t, "it is seldom called", func() bool { return gone.waited() > time.Second })
	gone.isAway(false)
	slept.Add(int64(2 * time.Minute))
	at := time.Now()
	until(t, "all are called again", calls(4))
	if took := time.Since(at); took > 1500*time.Millisecond {
		t.Errorf("it was only called after %s", took)
	}
}

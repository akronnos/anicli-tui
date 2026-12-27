package nyaa_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/anacrolix/torrent"
	"golang.org/x/time/rate"

	"anicli-tui/internal/nyaa"
	"anicli-tui/internal/transfer"
)

const mib = 1 << 20

// smallDisk is the disk that what is played goes to: what fits there is its
// size less what its files take.
type smallDisk struct {
	dir  string
	size atomic.Int64
}

func newSmallDisk(t *testing.T, size int64) *smallDisk {
	t.Helper()
	d := &smallDisk{dir: t.TempDir()}
	d.size.Store(size)
	setRoom(t, func(string) transfer.Room { return transfer.Room{Bytes: max(0, d.size.Load()-d.taken(""))} })
	return d
}

// taken is what the files whose names start with name take of the disk. One
// that is renamed meanwhile may be missed, but not twice.
func (d *smallDisk) taken(name string) (most int64) {
	for range 2 {
		var n int64
		_ = filepath.WalkDir(d.dir, func(p string, e os.DirEntry, err error) error {
			if err == nil && !e.IsDir() && strings.HasPrefix(e.Name(), name) {
				n += transfer.OnDisk(p)
			}
			return nil
		})
		most = max(most, n)
	}
	return most
}

// episodes returns n files a little larger than size, so that each shares a
// piece with the next. Pieces are whole blocks of the disk.
func episodes(n, size int) map[string][]byte {
	files := make(map[string][]byte, n)
	for i := 1; i <= n; i++ {
		b := make([]byte, size+i*20<<10)
		rand.New(rand.NewSource(int64(i))).Read(b)
		files[fmt.Sprintf("ep%02d.mkv", i)] = b
	}
	return files
}

type playTest struct {
	*nyaa.Playback
	t     *testing.T
	ctx   context.Context
	files map[string][]byte
	seed  *torrent.Torrent // at the seeder
}

func openPlayback(t *testing.T, files map[string][]byte, dir string, opts nyaa.PlaybackOptions) *playTest {
	t.Helper()
	return playSwarms(t, files, dir, opts, newLoopbackSwarm(t, loopbackRelName, files))
}

// playSwarms plays the files of all those swarms, which have one seeder.
func playSwarms(t *testing.T, files map[string][]byte, dir string, opts nyaa.PlaybackOptions, swarms ...loopbackSwarm) *playTest {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	t.Cleanup(cancel)
	opts.TempDir, opts.DisableNet, opts.ExtraPeers = dir, true, swarms[0].peers
	var groups []nyaa.GroupedTarget
	for _, sw := range swarms {
		groups = append(groups, nyaa.GroupedTarget{Source: sw.torrentFile})
	}
	pb, err := nyaa.OpenPlayback(ctx, groups, opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pb.Close)
	return &playTest{Playback: pb, t: t, ctx: ctx, files: files, seed: swarms[0].seed}
}

func (p *playTest) open(i int) io.ReadSeekCloser {
	p.t.Helper()
	r, err := p.Files[i].Open(p.ctx)
	if err != nil {
		p.t.Fatalf("episode %d: %v", i+1, err)
	}
	return r
}

// rest reads r, which is at the start of episode i or n bytes further, to its end.
func (p *playTest) rest(r io.Reader, i, n int) {
	p.t.Helper()
	want := p.files[p.Files[i].DisplayPath][n:]
	got, err := io.ReadAll(r)
	if err != nil || !bytes.Equal(got, want) {
		p.t.Fatalf("episode %d: read %d of %d bytes: %v", i+1, len(got), len(want), err)
	}
}

func (p *playTest) play(i int) {
	p.t.Helper()
	r := p.open(i)
	p.rest(r, i, 0)
	_ = r.Close()
}

// touch opens episode i and leaves it at once, with a part of it fetched.
func (p *playTest) touch(i int) {
	p.t.Helper()
	r := p.open(i)
	if _, err := io.ReadFull(r, make([]byte, 100)); err != nil {
		p.t.Fatal(err)
	}
	_ = r.Close()
}

func (p *playTest) until(what string, ok func() bool) {
	p.t.Helper()
	for start := time.Now(); !ok(); time.Sleep(2 * time.Millisecond) {
		if time.Since(start) > 15*time.Second {
			p.t.Fatalf("not after 15 s: %s (trouble: %q, %s)", what, p.Trouble(), p.Status())
		}
	}
}

// Episodes that were left stay for as long as there is room. Then the one that
// was left first goes, and comes again if the player goes back to it.
func TestPlayingMakesRoomForTheNextEpisode(t *testing.T) {
	t.Cleanup(nyaa.LookAtTheDiskEvery(5 * time.Millisecond))
	d := newSmallDisk(t, 7*mib+mib/2)
	p := openPlayback(t, episodes(4, 3*mib), d.dir, nyaa.PlaybackOptions{MustFit: true})
	there := func(want ...string) {
		t.Helper()
		for i := range 3 {
			name := fmt.Sprintf("ep%02d", i+1)
			if slices.Contains(want, name) {
				if n := d.taken(name); n < 3*mib {
					t.Fatalf("%s was deleted: %d bytes are left", name, n)
				}
				continue
			}
			p.until(name+" is gone", func() bool { return d.taken(name) <= 64<<10 }) // the last of it may still be checked
		}
		if d.taken("") > d.size.Load() {
			t.Fatalf("%d bytes on a disk of %d", d.taken(""), d.size.Load())
		}
	}
	p.play(0)
	p.play(1)
	there("ep01", "ep02")
	p.play(2)
	there("ep02", "ep03")
	p.play(0)
	there("ep01", "ep03")
	p.play(2) // it is still there, and is now the last one that was opened
	p.play(1)
	there("ep02", "ep03")
	r := p.open(2) // it goes back to one that it left, and another device asks for one more
	p.play(0)
	there("ep01", "ep03")
	p.rest(r, 2, 0)
	_ = r.Close()
	if why := p.Trouble(); why != "" {
		t.Errorf("trouble: %s", why)
	}
}

// Data comes while it is looked whether the rest fits. What comes in between is
// there or missing, not both: an episode would go for it, or a download end.
func TestWhatComesMeanwhileCountsOnce(t *testing.T) {
	t.Cleanup(nyaa.LookAtTheDiskEvery(5 * time.Millisecond))
	files := episodes(2, 3*mib)
	const spare = 128 << 10
	newDisk := func(t *testing.T) *smallDisk {
		return newSmallDisk(t, int64(len(files["ep01.mkv"])+len(files["ep02.mkv"])+spare))
	}
	// each look takes until much more than the disk has to spare has come
	slowly := func(t *testing.T, d *smallDisk) {
		look := transfer.RoomAt
		setRoom(t, func(dir string) transfer.Room {
			for had, start := d.taken(""), time.Now(); d.taken("") < had+3*spare && time.Since(start) < 200*time.Millisecond; {
				time.Sleep(time.Millisecond)
			}
			return look(dir)
		})
	}
	t.Run("playing", func(t *testing.T) {
		d := newDisk(t)
		p := openPlayback(t, files, d.dir, nyaa.PlaybackOptions{MustFit: true})
		p.play(0)
		p.slow()
		slowly(t, d)
		p.play(1)
		if n := d.taken("ep01"); n < 3*mib || p.Trouble() != "" {
			t.Errorf("%d bytes of the first episode are left (trouble: %q)", n, p.Trouble())
		}
	})
	t.Run("downloading", func(t *testing.T) {
		d := newDisk(t)
		sw := newLoopbackSwarm(t, loopbackRelName, files)
		slow(sw.seed)
		slowly(t, d)
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		opts := nyaa.BuildOptions{ExtraPeers: sw.peers, DisableNet: true}
		prep, err := nyaa.PrepareDownload(ctx, []nyaa.GroupedTarget{{Source: sw.torrentFile}}, filepath.Join(d.dir, ".anicli-torrents"), opts)
		if err != nil {
			t.Fatal(err)
		}
		placeAndFinish(t, d.dir, prep)
	})
}

// What a player opens has to fit, once all others are gone. Until it does, it
// is said why it doesn't play.
func TestPlayingRefusesWhatDoesNotFit(t *testing.T) {
	t.Cleanup(nyaa.LookAtTheDiskEvery(5 * time.Millisecond))
	files := episodes(3, mib)
	files["ep02.mkv"] = episodes(1, 4*mib)["ep01.mkv"]
	d := newSmallDisk(t, 3*mib)
	p := openPlayback(t, files, d.dir, nyaa.PlaybackOptions{MustFit: true})

	if w, err := p.CheckRoom(p.Files); err != nil || w != "ep02.mkv doesn't fit in "+d.dir+": it takes 4.0 MiB, and there are 3.0 MiB free" {
		t.Errorf("before playing: %q, %v", w, err)
	}
	d.size.Store(p.Files[0].Size) // the third is a little larger
	if w, err := p.CheckRoom(p.Files); err != nil || w != "2 of 3 files don't fit in "+d.dir+": the smallest of them has 1.1 MiB, and there are 1.0 MiB free" {
		t.Errorf("with room for the first: %q, %v", w, err)
	}
	d.size.Store(3 * mib)
	if w, err := p.CheckRoom(p.Files[2:]); err != nil || w != "" {
		t.Errorf("before playing one that fits: %q, %v", w, err)
	}
	var full *transfer.NoRoomError
	if _, err := p.CheckRoom(p.Files[1:2]); !errors.As(err, &full) || full.Need != p.Files[1].Size || full.Dir != d.dir || !strings.HasPrefix(err.Error(), "ep02.mkv doesn't fit in ") {
		t.Errorf("before playing one that doesn't fit: %v", err)
	}
	d.size.Store(mib)
	if _, err := p.CheckRoom(p.Files); !errors.As(err, &full) || full.Need != p.Files[0].Size || !strings.HasPrefix(err.Error(), "the smallest of the 3 files doesn't fit in ") {
		t.Errorf("before playing when nothing fits: %v", err)
	}
	d.size.Store(3 * mib)

	p.play(0)
	full = nil
	if _, err := p.Files[1].Open(p.ctx); !errors.As(err, &full) || full.Need < 4*mib-16<<10 || full.Need > p.Files[1].Size || full.Dir != d.dir {
		t.Fatalf("opened with %v", err)
	}
	if n := d.taken("ep01"); n < mib {
		t.Errorf("the first episode went for one that doesn't fit: %d bytes are left", n)
	}
	why := p.Trouble()
	if !strings.HasPrefix(why, "ep02.mkv doesn't fit in "+d.dir+": it takes 4.0 MiB, and there are ") || !strings.HasSuffix(why, " MiB free, plus 1.0 MiB of the other files") {
		t.Errorf("trouble: %q", why)
	}
	p.play(2)
	p.until("both others count", func() bool { return strings.HasSuffix(p.Trouble(), " free, plus 2.1 MiB of the other files") })

	d.size.Store(7 * mib)
	p.until("the trouble is over", func() bool { return p.Trouble() == "" })
	p.play(1)

	d.size.Store(d.taken("ep02") + mib/2)
	_, err := p.Files[0].Open(p.ctx) // the second one can go now
	if err != nil {
		t.Errorf("what fits after deleting others: %v", err)
	}
}

// Two devices may play at the same time. What one of them reads isn't deleted
// for the other, who gets what it is about to play until there is room. This is
// how it goes where the disk can't free a part of a file, as in the next two.
func TestPlayingKeepsWhatIsBeingRead(t *testing.T) {
	t.Cleanup(nyaa.NoHoles())
	t.Cleanup(nyaa.LookAtTheDiskEvery(5 * time.Millisecond))
	t.Cleanup(nyaa.LeaveFree(mib))
	d := newSmallDisk(t, 20*mib)
	p := openPlayback(t, episodes(3, 12*mib), d.dir, nyaa.PlaybackOptions{MustFit: true})
	a := p.open(0)
	p.rest(a, 0, 0)
	b := p.open(1)
	if _, err := io.ReadFull(b, make([]byte, 100)); err != nil {
		t.Fatal(err)
	}
	p.until("only what is played next comes", func() bool {
		return strings.HasSuffix(p.Status(), " · disk nearly full: only the stretch being played is fetched")
	})
	time.Sleep(300 * time.Millisecond) // several times what all of it takes
	if n, m := d.taken("ep01"), d.taken("ep02"); n < 12*mib || m > 7*mib || p.Trouble() != "" {
		t.Errorf("%d bytes of the first and %d of the second are there (trouble: %q)", n, m, p.Trouble())
	}
	_ = a.Close()
	p.until("the second one comes whole", func() bool { return p.Files[1].BytesCompleted() == p.Files[1].Size })
	if n := d.taken("ep01"); n > 64<<10 {
		t.Errorf("the first one still takes %d bytes", n)
	}
	if strings.Contains(p.Status(), "full") {
		t.Errorf("status: %s", p.Status())
	}
	p.rest(b, 1, 100)
	_ = b.Close()
}

// Who merges opens what doesn't fit either. All that was left goes for it, and
// it comes as it is read.
func TestPlayingWhatDoesNotFitByItself(t *testing.T) {
	t.Cleanup(nyaa.NoHoles())
	t.Cleanup(nyaa.LookAtTheDiskEvery(5 * time.Millisecond))
	t.Cleanup(nyaa.LeaveFree(mib))
	d := newSmallDisk(t, 10*mib)
	files := episodes(3, 2*mib)
	files["ep03.mkv"] = episodes(1, 12*mib)["ep01.mkv"]
	p := openPlayback(t, files, d.dir, nyaa.PlaybackOptions{})
	p.play(0)
	p.play(1)
	r := p.open(2)
	p.until("the others are gone", func() bool { return d.taken("ep01")+d.taken("ep02") <= 64<<10 })
	if !strings.HasSuffix(p.Status(), "only the stretch being played is fetched") {
		t.Errorf("status: %s", p.Status())
	}
	_ = r.Close()

	p.Files[2].Discard() // nothing needs room any more
	d.size.Store(0)
	p.until("the disk doesn't matter", func() bool { return !strings.Contains(p.Status(), "full") })
	time.Sleep(50 * time.Millisecond)
	if p.Trouble() != "" {
		t.Errorf("trouble with nothing being played: %s", p.Trouble())
	}
}

// Other things may fill the disk while an episode comes. What is there of it
// goes on playing, and the rest comes once there is room again.
func TestPlayingOnADiskThatFillsUp(t *testing.T) {
	t.Cleanup(nyaa.NoHoles())
	t.Cleanup(nyaa.LookAtTheDiskEvery(5 * time.Millisecond))
	t.Cleanup(nyaa.LeaveFree(2 * mib))
	var room atomic.Int64
	room.Store(10 * mib)
	setRoom(t, func(string) transfer.Room { return transfer.Room{Bytes: room.Load()} })
	dir := t.TempDir()
	p := openPlayback(t, episodes(1, 24*mib), dir, nyaa.PlaybackOptions{})
	pf := p.Files[0]
	r := p.open(0) // it doesn't have to fit
	if _, err := io.ReadFull(r, make([]byte, 100)); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond) // what the whole file takes, and more
	if n := pf.BytesCompleted(); n > 6*mib || p.Trouble() != "" {
		t.Fatalf("%d bytes came with room for 10 MiB of 24 (trouble: %q)", n, p.Trouble())
	}

	room.Store(mib)
	const why = "disk nearly full: only what was downloaded plays. "
	p.until("nothing more comes", func() bool { return strings.HasPrefix(p.Trouble(), why) })
	if !strings.HasSuffix(p.Trouble(), " MiB still to download in "+dir+", and there are 1.0 MiB free") {
		t.Errorf("trouble: %s", p.Trouble())
	}
	got, err := io.ReadAll(r)
	if err == nil || err.Error() != p.Trouble() || len(got) < 3*mib || !bytes.Equal(got, p.files["ep01.mkv"][100:100+len(got)]) {
		t.Errorf("it played for %d bytes, then: %v", len(got), err)
	}
	_ = r.Close()
	p.touch(0)

	room.Store(pf.Size) // more than is left
	p.until("the rest comes", func() bool { return pf.BytesCompleted() == pf.Size })
	if p.Trouble() != "" {
		t.Errorf("trouble: %s", p.Trouble())
	}
	room.Store(0)
	time.Sleep(50 * time.Millisecond)
	if p.Trouble() != "" {
		t.Errorf("trouble with an episode that is all there: %s", p.Trouble())
	}
	p.play(0)
}

// The disk is looked at less often than whether data comes. It still is.
func TestTheDiskIsLookedAtWhilePlaying(t *testing.T) {
	t.Cleanup(nyaa.LookAtTheDiskEvery(60 * time.Millisecond))
	t.Cleanup(nyaa.KeepAskingEvery(5 * time.Millisecond))
	d := newSmallDisk(t, 100*mib)
	p := openPlayback(t, episodes(1, 24*mib), d.dir, nyaa.PlaybackOptions{})
	p.slow()
	r := p.open(0)
	defer r.Close()
	p.next(r, 0, 0, 100)
	d.size.Store(0)
	p.until("nothing more comes", func() bool { return p.Trouble() != "" })
}

// A player that waits for data doesn't do so forever once none can come.
func TestPlayingEndsReadsThatWaitWhenTheDiskFillsUp(t *testing.T) {
	t.Cleanup(nyaa.LookAtTheDiskEvery(5 * time.Millisecond))
	var room atomic.Int64
	room.Store(1 << 30)
	setRoom(t, func(string) transfer.Room { return transfer.Room{Bytes: room.Load()} })
	sw := newLoopbackSwarm(t, loopbackRelName, episodes(1, mib))
	pb, err := nyaa.OpenPlayback(t.Context(), []nyaa.GroupedTarget{{Source: sw.torrentFile}},
		nyaa.PlaybackOptions{DisableNet: true, TempDir: t.TempDir(), MustFit: true}) // nobody to get it from
	if err != nil {
		t.Fatal(err)
	}
	defer pb.Close()
	r, err := pb.Files[0].Open(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	done := make(chan error, 1)
	go func() {
		_, err := r.Read(make([]byte, 100))
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("read something: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	room.Store(1000)
	select {
	case err := <-done:
		if err == nil || !strings.HasPrefix(err.Error(), "disk nearly full: ") {
			t.Errorf("the read ended with %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the read still waits")
	}
	again, err := pb.Files[0].Open(t.Context()) // it may ask for what is there
	if err != nil {
		t.Fatalf("what was playing is refused: %v", err)
	}
	_ = again.Close()
}

// Files that are only looked at take next to nothing.
func TestLookingAtHeadersNeedsNoRoom(t *testing.T) {
	t.Cleanup(nyaa.LookAtTheDiskEvery(5 * time.Millisecond))
	setRoom(t, func(string) transfer.Room { return transfer.Room{} })
	p := openPlayback(t, episodes(2, mib), t.TempDir(), nyaa.PlaybackOptions{HeadersOnly: true})
	p.touch(0)
	time.Sleep(50 * time.Millisecond)
	p.touch(1)
	if p.Trouble() != "" {
		t.Errorf("trouble: %s", p.Trouble())
	}
}

// Episodes that are deleted before all of them came can be played again, and
// those next to them, which share a piece, aren't fetched a second time.
func TestDeletedEpisodesComeAgain(t *testing.T) {
	for _, holes := range []bool{true, false} {
		t.Run(fmt.Sprintf("holes %v", holes), func(t *testing.T) {
			if !holes {
				t.Cleanup(nyaa.NoHoles())
			}
			t.Cleanup(nyaa.LookAtTheDiskEvery(5 * time.Millisecond))
			const size = 8 * mib
			d := &smallDisk{dir: t.TempDir()}
			p := openPlayback(t, episodes(5, size), d.dir, nyaa.PlaybackOptions{})
			p.touch(1)
			p.play(2)
			p.touch(3)
			var had [5]int64
			for i, f := range p.Files {
				if had[i] = f.BytesCompleted(); i%2 == 1 && (had[i] == 0 || had[i] == f.Size) {
					t.Skipf("%d bytes of episode %d came: not a part of it", had[i], i+1)
				}
			}
			p.Files[1].Discard()
			p.Files[3].Discard()
			if n := p.Files[2].BytesCompleted(); n != p.Files[2].Size {
				t.Errorf("the one between them lost %d bytes", p.Files[2].Size-n)
			}
			if holes {
				for _, name := range []string{"ep02", "ep04"} {
					p.until(name+" is gone but for what it shares with the third", func() bool { return d.taken(name) <= 16<<10 })
				}
				time.Sleep(200 * time.Millisecond) // what a whole one takes, and more
				if n := d.taken("ep02") + d.taken("ep04"); n > 32<<10 {
					t.Errorf("%d bytes came again by themselves", n)
				}
			} else if a, b := p.Files[1].BytesCompleted(), p.Files[3].BytesCompleted(); a < had[1] || b < had[3] {
				t.Errorf("what can't be deleted counts as missing: %d and %d bytes are there of %d and %d", a, b, had[1], had[3])
			}
			p.play(3)
			p.play(1)
			p.play(2)
			if n := d.taken("ep03"); n > size+mib {
				t.Errorf("the third takes %d bytes", n)
			}

			p.until("the second one is whole", func() bool { return len(wholeFiles(d.dir, "ep02")) == 1 })
			p.Files[1].Discard()
			p.until("the second one is gone but for what it shares", func() bool { return d.taken("ep02") <= 32<<10 })
			p.play(1)
			p.play(2)
		})
	}
}

// What is on its way when an episode is deleted comes a little later, and goes
// too.
func TestPiecesThatComeLateAreDeletedToo(t *testing.T) {
	t.Cleanup(nyaa.LookAtTheDiskEvery(5 * time.Millisecond))
	d := &smallDisk{dir: t.TempDir()}
	p := openPlayback(t, episodes(8, 8*mib), d.dir, nyaa.PlaybackOptions{})
	for i := range p.Files {
		p.touch(i)
		p.Files[i].Discard()
	}
	p.until("all is gone", func() bool { return d.taken("") == 0 })
	time.Sleep(200 * time.Millisecond)
	if n := d.taken(""); n > 0 {
		t.Errorf("%d bytes came later", n)
	}
}

// slow has the seeder send 4 MiB a second, so that much of what is asked for
// is still to come at any time.
func slow(seed *torrent.Torrent) {
	seed.SetRateLimiters(nil, rate.NewLimiter(4*mib, 64<<10))
}

func (p *playTest) slow() { slow(p.seed) }

// soon fails if read takes long.
func (p *playTest) soon(what string, read func()) {
	p.t.Helper()
	start := time.Now()
	read()
	if d := time.Since(start); d > 5*time.Second {
		p.t.Errorf("%s took %v", what, d)
	}
}

// All that was asked of the peers is taken back when the player goes on to
// another episode. They still get asked for what it plays then.
func TestPlayingAnotherEpisodeStartsSoon(t *testing.T) {
	for _, opts := range []nyaa.PlaybackOptions{{}, {HeadersOnly: true}} {
		t.Run(fmt.Sprintf("headers only %v", opts.HeadersOnly), func(t *testing.T) {
			p := openPlayback(t, episodes(4, 16*mib), t.TempDir(), opts)
			p.slow()
			for i := range p.Files {
				p.soon(fmt.Sprintf("episode %d", i+1), func() { p.touch(i) })
			}
		})
	}
}

// anacrolix goes on asking for nothing once all requests were taken back, even
// if a player waits.
func TestPeersAreAskedAgain(t *testing.T) {
	for _, opts := range []nyaa.PlaybackOptions{{}, {HeadersOnly: true}} {
		t.Run(fmt.Sprintf("headers only %v", opts.HeadersOnly), func(t *testing.T) {
			p := openPlayback(t, episodes(1, 200<<10), t.TempDir(), opts)
			p.seed.SetRateLimiters(nil, rate.NewLimiter(1, 64<<10)) // that much, then next to nothing
			r := p.open(0)
			defer r.Close()
			done := make(chan struct{})
			go func() {
				defer close(done)
				_, _ = r.Read(make([]byte, 1)) // this may end it: TakeBack
			}()
			p.until("that much is there", func() bool { return p.Files[0].BytesCompleted() >= 64<<10 })
			p.TakeBack()
			p.seed.SetRateLimiters(nil, nil)
			p.soon("the rest", func() { p.play(0) })
			<-done
		})
	}
}

func wholeFiles(dir, name string) (found []string) {
	_ = filepath.WalkDir(dir, func(p string, e os.DirEntry, err error) error {
		if err == nil && strings.HasPrefix(e.Name(), name) && !strings.HasSuffix(p, ".part") {
			found = append(found, p)
		}
		return nil
	})
	return found
}

// A stream has room for two episodes, not for all: what was sent has to give
// its space back, which it doesn't while something still has the file open.
func TestStreamFreesWhatItSent(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("ANICLI_TMP_DIR", tmp)
	d := &smallDisk{dir: tmp}
	files := episodes(5, mib)
	sw := newLoopbackSwarm(t, loopbackRelName, files)
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	prep, err := nyaa.PrepareStream(ctx, []nyaa.GroupedTarget{{Source: sw.torrentFile}}, nyaa.BuildOptions{ExtraPeers: sw.peers, DisableNet: true})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = prep.FinishAndCleanup(context.Background(), nil) }()
	if len(prep.Plan.Items) != len(files) {
		t.Fatalf("%d items", len(prep.Plan.Items))
	}
	for _, it := range prep.Plan.Items {
		name := filepath.Base(it.RelPath)
		if got := readItem(t, ctx, it); !bytes.Equal(got, files[name]) {
			t.Fatalf("%s: %d bytes, not the right ones", name, len(got))
		}
		if n := d.taken(name); n > 64<<10 {
			t.Errorf("%s still takes %d bytes", name, n)
		}
		open, _ := os.ReadDir("/proc/self/fd")
		for _, e := range open {
			if to, err := os.Readlink("/proc/self/fd/" + e.Name()); err == nil && strings.HasPrefix(to, tmp) && strings.HasSuffix(to, " (deleted)") {
				t.Errorf("after %s, a deleted file still takes its space: %s", name, filepath.Base(to))
			}
		}
	}
}

// browse opens a torrent for an app that looks into files: who reads 6 MiB of
// one is playing it.
func browse(t *testing.T, n, size int, dir string, linger time.Duration) *playTest {
	t.Helper()
	t.Cleanup(nyaa.LookAtTheDiskEvery(time.Hour)) // it doesn't take a look for a file to be fetched
	t.Cleanup(nyaa.KeepAskingEvery(20 * time.Millisecond))
	t.Cleanup(nyaa.Browse(6*mib, linger))
	return openPlayback(t, episodes(n, size), dir, nyaa.PlaybackOptions{Browsed: true, MustFit: true})
}

// look reads n bytes of episode i, and has all come that an app that only
// looks into it has fetched.
func (p *playTest) look(i, n int) {
	p.t.Helper()
	r := p.open(i)
	if _, err := io.ReadFull(r, make([]byte, n)); err != nil {
		p.t.Fatal(err)
	}
	p.until("what is ahead is there", func() bool { return p.Files[i].BytesCompleted() >= int64(n)+4*mib-64<<10 })
	_ = r.Close()
}

// little fails if more was fetched of episode i than an app that only looks
// into it needs.
func (p *playTest) little(i int) {
	p.t.Helper()
	time.Sleep(300 * time.Millisecond) // more would come at once
	if n := p.Files[i].BytesCompleted(); n > 12*mib {
		p.t.Errorf("%d MiB of episode %d were fetched", n/mib, i+1)
	}
}

// Apps make thumbnails of the files in a folder. That doesn't fetch them, but
// playing one does.
func TestBrowsedFilesAreFetchedOncePlayed(t *testing.T) {
	p := browse(t, 3, 40*mib, t.TempDir(), time.Minute)
	r := p.open(0)
	defer r.Close()
	for _, off := range []int64{0, p.Files[0].Size - 1000, 20 * mib} { // what a thumbnail takes
		if _, err := r.Seek(off, io.SeekStart); err != nil {
			t.Fatal(err)
		}
		if _, err := io.ReadFull(r, make([]byte, 1000)); err != nil {
			t.Fatal(err)
		}
	}
	p.touch(1)
	p.little(1)
	p.little(0)

	for off := 20*int64(mib) + 1000; off < 27*mib; off += mib / 2 { // it goes on from there
		if _, err := io.ReadFull(r, make([]byte, mib/2)); err != nil {
			t.Fatal(err)
		}
	}
	whole := func(i int) func() bool {
		return func() bool { return p.Files[i].BytesCompleted() == p.Files[i].Size }
	}
	p.until("the one that is played is there whole", whole(0))
	p.little(1)
	if n := p.Files[2].BytesCompleted(); n > mib {
		t.Errorf("%d MiB came of an episode that nobody opened", n/mib)
	}
	// Players open a file anew at each jump.
	p.slow()
	r2 := p.open(2)
	if _, err := io.ReadFull(r2, make([]byte, 7*mib)); err != nil {
		t.Fatal(err)
	}
	_ = r2.Close()
	p.seed.SetRateLimiters(nil, nil)
	p.touch(2)
	p.until("the one that was played is there whole, too", whole(2))
}

// Nobody says that a file isn't played any more, so that is when nobody read
// it for a while.
func TestBrowsedFilesAreLeftAlone(t *testing.T) {
	p := browse(t, 2, 40*mib, t.TempDir(), 600*time.Millisecond)
	p.slow()
	r := p.open(0)
	if _, err := io.ReadFull(r, make([]byte, 7*mib)); err != nil {
		t.Fatal(err)
	}
	time.Sleep(800 * time.Millisecond) // paused
	if !p.Files[0].Started() {
		t.Error("it was left with a reader open")
	}
	_ = r.Close()
	time.Sleep(200 * time.Millisecond)
	if !p.Files[0].Started() {
		t.Error("it was left as soon as its reader closed")
	}
	p.until("it is left", func() bool { return !p.Files[0].Started() })
	p.seed.SetRateLimiters(nil, nil)
	time.Sleep(200 * time.Millisecond) // what was asked for comes
	n := p.Files[0].BytesCompleted()
	time.Sleep(400 * time.Millisecond)
	if now := p.Files[0].BytesCompleted(); now != n || n > 36*mib {
		t.Errorf("%d MiB were there, now %d MiB", n/mib, now/mib)
	}
	setRoom(t, func(string) transfer.Room { return transfer.Room{Bytes: 1000} })
	if _, err := p.Files[0].Open(p.ctx); err == nil {
		t.Error("it was opened again without looking whether it fits")
	}
	setRoom(t, func(string) transfer.Room { return transfer.Room{Bytes: -1} })
	p.touch(0) // looking into it again doesn't make it one that is played
	time.Sleep(300 * time.Millisecond)
	if now := p.Files[0].BytesCompleted(); now == p.Files[0].Size {
		t.Error("it was fetched whole")
	}
	p.play(0)
	if n := p.Files[1].BytesCompleted(); n > mib {
		t.Errorf("%d MiB came of the other one", n/mib)
	}

	// Players that are told what to play don't open files to look into them.
	p = openPlayback(t, episodes(1, 20*mib), t.TempDir(), nyaa.PlaybackOptions{})
	p.slow()
	p.touch(0)
	time.Sleep(time.Second)
	p.seed.SetRateLimiters(nil, nil)
	p.until("it is there whole", func() bool { return p.Files[0].BytesCompleted() == p.Files[0].Size })
}

// Thumbnails of a whole batch don't fill the disk: what came for them is
// deleted, the oldest first, but not for them what is played.
func TestBrowsingOnASmallDisk(t *testing.T) {
	d := newSmallDisk(t, 44*mib)
	t.Cleanup(nyaa.LeaveFree(2 * mib))
	p := browse(t, 12, 20*mib, d.dir, time.Minute)
	most := int64(0)
	for i := range p.Files {
		p.look(i, 100)
		most = max(most, d.taken(""))
	}
	if most > 40*mib {
		t.Errorf("looking into 12 episodes took %d MiB", most/mib)
	}
	r := p.open(3)
	defer r.Close()
	p.rest(r, 3, 0)
	for i := 4; i < 12; i++ {
		p.look(i, 100)
		if n := p.Files[3].BytesCompleted(); n != p.Files[3].Size {
			t.Fatalf("%d bytes are left of the one that is read", n)
		}
		if n := d.taken(""); n > 44*mib {
			t.Errorf("it all takes %d MiB", n/mib)
		}
	}
}

// Looking into an episode takes its room besides the rest of the one that is
// played.
func TestBrowsingWhileAnotherComes(t *testing.T) {
	d := newSmallDisk(t, 40*mib)
	t.Cleanup(nyaa.LeaveFree(2 * mib))
	p := browse(t, 4, 20*mib, d.dir, time.Minute)
	for i := 1; i < 4; i++ {
		p.look(i, 100)
	}
	p.slow()
	r := p.open(0)
	defer r.Close()
	if _, err := io.ReadFull(r, make([]byte, 7*mib)); err != nil {
		t.Fatal(err)
	}
	if n := p.Files[1].BytesCompleted(); n == 0 {
		t.Fatal("the room of the first was needed already")
	}
	r1 := p.open(3)
	defer r1.Close()
	if n := p.Files[1].BytesCompleted(); n > 64<<10 { // the others keep the pieces they share with it
		t.Errorf("%d bytes are left of the one that was left first", n)
	}
}

// Whoever opens the episode that is played once more, as players do for each
// jump, still plays it: that the disk fills up is noticed.
func TestBrowsedFileOnADiskThatFillsUp(t *testing.T) {
	d := newSmallDisk(t, 200*mib)
	t.Cleanup(nyaa.LeaveFree(2 * mib))
	t.Cleanup(nyaa.NoHoles())
	t.Cleanup(nyaa.LookAtTheDiskEvery(60 * time.Millisecond))
	t.Cleanup(nyaa.Browse(6*mib, time.Minute))
	p := openPlayback(t, episodes(1, 40*mib), d.dir, nyaa.PlaybackOptions{Browsed: true, MustFit: true})
	p.slow()
	r := p.open(0)
	if _, err := io.ReadFull(r, make([]byte, 7*mib)); err != nil {
		t.Fatal(err)
	}
	_ = r.Close()
	r = p.open(0)
	defer r.Close()
	if _, err := r.Seek(30*mib, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(r, make([]byte, 100)); err != nil {
		t.Fatal(err)
	}
	d.size.Store(0)
	p.until("it says that the disk is full", func() bool { return p.Trouble() != "" })
}

// Who only looks into a file beside the one that plays, as for its cover, takes
// nothing away from that one, and has no more fetched than what is read.
func TestLookingBesideWhatIsPlayed(t *testing.T) {
	p := openPlayback(t, episodes(3, 40*mib), t.TempDir(), nyaa.PlaybackOptions{MustFit: true})
	p.slow()
	r := p.open(0)
	if _, err := io.ReadFull(r, make([]byte, 100)); err != nil {
		t.Fatal(err)
	}
	l, err := p.Files[2].Look(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	p.soon("looking", func() {
		got := make([]byte, 64<<10)
		if _, err := io.ReadFull(l, got); err != nil || !bytes.Equal(got, p.files[p.Files[2].DisplayPath][:64<<10]) {
			t.Errorf("it read something else (%v)", err)
		}
	})
	_ = r.Close() // as players do between two requests
	if p.Files[2].Started() || !p.Files[0].Started() {
		t.Errorf("the one that was looked into is fetched: %v, the one that plays: %v", p.Files[2].Started(), p.Files[0].Started())
	}
	p.seed.SetRateLimiters(nil, nil)
	p.until("the one that plays is there whole", func() bool { return p.Files[0].BytesCompleted() == p.Files[0].Size })
	p.little(2)

	p.Close()
	if l, err := p.Files[2].Look(t.Context()); err == nil {
		_ = l.Close()
		t.Error("it can still be looked into after closing")
	}
}

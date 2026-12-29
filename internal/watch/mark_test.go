package watch

import (
	"fmt"
	"math"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"anicli-tui/internal/player"
)

const showDir = "Animes/Letra S/Sousou no Frieren/"

func file(rel string) player.Item { return player.CloudFile(showDir+rel, 600<<20) }

func ep(n int) player.Item { return file(fmt.Sprintf("S1/Frieren - %02d.mkv", n)) }

func eps(from, to int) (out []player.Item) {
	for n := from; n <= to; n++ {
		out = append(out, ep(n))
	}
	return out
}

// marks is a store of an anime, and what it says of it.
type marks struct {
	*Store
	t   *testing.T
	clk *clock
}

func newMarks(t *testing.T) *marks {
	clk := newClock()
	return &marks{newStore(t, clk, "Sousou no Frieren"), t, clk}
}

func (m *marks) mark(its ...player.Item)   { m.clk.wait(time.Minute); m.Mark(m.Of(its...)...) }
func (m *marks) unmark(its ...player.Item) { m.clk.wait(time.Minute); m.Unmark(m.Of(its...)...) }

// play plays it from its start for a bit over so many minutes, of 24.
func (m *marks) play(it player.Item, minutes int) {
	m.t.Helper()
	m.clk.wait(time.Hour)
	sh := m.open(m.t, m.clk, it.Origin, it.Path, it.Source, it.Size, 1440, true)
	sh.play(minutes*60 + 5)
	sh.h.Close()
}

// want compares the episodes watched, and what "Continue watching" says.
func (m *marks) want(watched, status string) {
	m.t.Helper()
	var got []string
	for _, e := range m.Episodes() {
		if e.Watched {
			got = append(got, strings.ReplaceAll(strings.TrimPrefix(e.Label(), "ep "), " ", ""))
		}
	}
	slices.Sort(got)
	if s := strings.Join(got, " "); s != watched {
		m.t.Errorf("watched %q, want %q", s, watched)
	}
	now := ""
	if c := m.Continuing(); len(c) > 0 {
		now = c[0].Status()
	}
	if now != status {
		m.t.Errorf("Go on says %q, want %q", now, status)
	}
}

func TestMarkedByHand(t *testing.T) {
	m := newMarks(t)
	m.mark(eps(1, 5)...)
	m.want("1 2 3 4 5", "Next: ep 6")
	last := m.Continuing()[0].Last
	if last.Target != ep(5).Origin || last.Dir != showDir+"S1" || last.Season != 1 || last.At != m.clk.now() || last.Size != 600<<20 {
		t.Errorf("goes on from %+v", last)
	}
	if len(m.Pending()) != 5 {
		t.Errorf("%d for MAL", len(m.Pending()))
	}
	for n, want := range map[int]bool{1: true, 5: true, 6: false} {
		if m.Watched(ep(n)) != want {
			t.Errorf("ep %d watched: %v", n, !want)
		}
	}

	// The one before it is the last again.
	m.unmark(ep(5))
	m.want("1 2 3 4", "Next: ep 5")
	m.mark(ep(5))

	// One before the last one doesn't move it, one after it does.
	m.mark(ep(8), ep(7))
	m.want("1 2 3 4 5 7 8", "Next: ep 9")
	at := m.Continuing()[0].Last.At
	m.mark(ep(6), ep(8))
	m.want("1 2 3 4 5 6 7 8", "Next: ep 9")
	if now := m.Continuing()[0].Last.At; now != at {
		t.Errorf("played at %v, was at %v", now, at)
	}

	// Taken back, it is as before.
	m.unmark(ep(8), ep(9))
	m.want("1 2 3 4 5 6 7", "Next: ep 8")
	m.unmark(ep(3))
	m.want("1 2 4 5 6 7", "Next: ep 8")
	m.unmark(eps(1, 9)...)
	m.want("", "")
	if len(m.Episodes()) != 0 || len(m.Pending()) != 0 {
		t.Errorf("left %+v", m.Episodes())
	}
	m.mark(ep(2))
	m.want("2", "Next: ep 3")

	// Whatever was marked when, one goes back in the order of the episodes.
	for n := 5; n <= 9; n++ {
		m.mark(ep(n))
	}
	m.mark(ep(3))
	m.unmark(ep(9), ep(6), ep(8), ep(7))
	m.want("2 3 5", "Next: ep 6")
}

func TestMarkedOverWhatWasPlayed(t *testing.T) {
	m := newMarks(t)
	m.play(ep(4), 24)
	m.play(ep(5), 12)
	m.want("4", "Stopped at ep 5, at 12 of 24 min")

	// The one in the middle, and back.
	m.mark(ep(5))
	m.want("4 5", "Next: ep 6")
	if at := m.Continuing()[0].Last.At; at != m.clk.now() {
		t.Errorf("marked at %v, not now", at)
	}
	m.unmark(ep(5))
	m.want("4", "Stopped at ep 5, at 12 of 24 min")
	m.mark(ep(5), ep(6))
	m.want("4 5 6", "Next: ep 7")
	m.unmark(ep(5), ep(6))
	m.want("4", "Stopped at ep 5, at 12 of 24 min")

	// One before it isn't what comes next.
	m.mark(ep(3))
	m.want("3 4", "Stopped at ep 5, at 12 of 24 min")
	m.unmark(ep(4))
	m.want("3", "Stopped at ep 5, at 12 of 24 min")

	// Extras and OVAs don't say how far one is, but where there is nothing
	// else they are what was watched last.
	m.mark(file("OVA/Frieren OVA 1.mkv"))
	m.want("3 OVA1", "Stopped at ep 5, at 12 of 24 min")
	m.mark(file("S2/Frieren - 01.mkv"))
	m.want("3 OVA1 S2ep1", "Next: S2 ep 2")
	m.unmark(file("S2/Frieren - 01.mkv"), ep(3))
	m.want("OVA1", "Stopped at ep 5, at 12 of 24 min")

	m = newMarks(t)
	m.mark(file("OVA/Frieren OVA 1.mkv"))
	m.want("OVA1", "Watched: OVA 1. The next one in the folder follows")
	m.mark(ep(1))
	m.want("1 OVA1", "Next: ep 2")
	m.mark(ep(9), ep(10))
	m.want("1 10 9 OVA1", "Next: ep 11")

	// Two in the middle: the first goes on, and nothing is lost of the other.
	m = newMarks(t)
	m.play(ep(4), 24)
	m.play(ep(8), 10)
	at := m.Continuing()[0].Last.At
	m.play(ep(9), 11)
	m.mark(ep(8))
	if e := m.Of(ep(8))[0]; e.At != at {
		t.Errorf("played at %v, was at %v", e.At, at)
	}
	m.mark(ep(9))
	m.unmark(ep(9), ep(8))
	m.want("4", "Stopped at ep 8, at 10 of 24 min")
	if e := m.Of(ep(9))[0]; int(e.Position/60) != 11 || e.At.IsZero() {
		t.Errorf("left of the other: %+v", e)
	}
}

// What was played to its end and isn't watched after all begins again.
func TestUnmarkedAfterPlaying(t *testing.T) {
	m := newMarks(t)
	m.play(ep(4), 24)
	m.play(ep(5), 24)
	at := m.Continuing()[0].Last.At
	m.SetMAL("Sousou no Frieren", func(Episode) bool { return true }, MALDone)
	m.want("4 5", "Next: ep 6")

	m.unmark(ep(5))
	m.want("4", "Next: ep 5")
	c := m.Continuing()[0]
	if c.Next() || c.Last.Number != "5" || c.Last.Progress() != 0 || c.Last.At != at {
		t.Errorf("goes on from %+v", c.Last)
	}
	m.unmark(ep(4)) // one more back
	m.want("", "Next: ep 4")

	// It isn't watched by a look at its end: what was seen before is over.
	it := ep(4)
	sh := m.open(t, m.clk, it.Origin, it.Path, it.Source, it.Size, 1440, true)
	sh.ahead = 8 << 20
	sh.play(3 * 60)
	sh.seek(13. / 24)
	sh.pos = sh.read
	sh.play(8 * 60)
	sh.h.Close()
	m.want("", "Stopped at ep 4, at 20 of 24 min")

	// Watched again, MAL is told again.
	m.play(ep(4), 24)
	m.want("4", "Next: ep 5")
	if p := m.Pending(); len(p) != 1 {
		t.Errorf("for MAL: %+v", p)
	}

	// All of them at once: the first comes next.
	m.play(ep(5), 24)
	m.mark(ep(6))
	m.unmark(ep(6), ep(4), ep(5))
	m.want("", "Next: ep 4")

	// Marked by hand where it stood, and back: it is still there.
	m.mark(ep(4))
	m.want("4", "Next: ep 5")
	m.unmark(ep(4))
	m.want("", "Next: ep 4")
	m.mark(ep(7))
	m.want("7", "Next: ep 8")
	m.unmark(ep(7))
	m.want("", "Next: ep 4")
}

func TestBackOne(t *testing.T) {
	m := newMarks(t)
	back := func() string {
		c := m.Continuing()
		if len(c) == 0 {
			return "gone"
		}
		e, ok := m.Back(c[0])
		if !ok {
			return "none"
		}
		m.clk.wait(time.Minute)
		m.Unmark(e)
		return e.Label()
	}
	m.mark(ep(1), ep(2))
	m.play(ep(3), 24)
	m.play(ep(4), 24)
	for _, c := range []struct{ undone, watched, status string }{
		{"ep 4", "1 2 3", "Next: ep 4"},
		{"ep 3", "1 2", "Next: ep 3"},
		{"ep 2", "1", "Next: ep 2"},
		{"ep 1", "", "Next: ep 1"},
		{"none", "", "Next: ep 1"},
	} {
		if got := back(); got != c.undone {
			t.Errorf("went back over %q, want %q", got, c.undone)
		}
		m.want(c.watched, c.status)
	}
	m.play(ep(1), 24)
	m.play(ep(2), 10)
	if got := back(); got != "none" {
		t.Errorf("went back over %q in the middle of one", got)
	}
	m.want("1", "Stopped at ep 2, at 10 of 24 min")

	// Where it stopped may be unknown.
	m.clk.wait(time.Minute)
	e := m.Of(ep(3))[0]
	e.Seen, e.At = 300, m.clk.now()
	m.Put(e)
	m.want("1", "Stopped at ep 3")
	if got := back(); got != "none" {
		t.Errorf("went back over %q in the middle of one", got)
	}

	// Only what comes before it, in the same anime.
	m.play(ep(7), 24)
	m.play(ep(3), 24)
	m.unmark(ep(3))
	other := player.CloudFile("Animes/Letra Z/Zeta/Zeta - 02.mkv", 1)
	m.mark(other)
	m.unmark(ep(1))
	m.play(ep(3), 24)
	m.unmark(ep(3))
	for _, c := range m.Continuing() {
		if e, ok := m.Back(c); ok && c.Anime != "Zeta" {
			t.Errorf("%s: goes back over %+v", c.Status(), e)
		}
	}
	m.want("2 7", "Next: ep 3")
}

// The player may still have the file open, at its end.
func TestUnmarkedWhilePlaying(t *testing.T) {
	m := newMarks(t)
	it := ep(5)
	sh := m.open(t, m.clk, it.Origin, it.Path, it.Source, it.Size, 1440, true)
	sh.ahead = 8 << 20 // so it reads to the last minute
	sh.play(22 * 60)
	m.want("5", "Next: ep 6")
	m.events()
	m.unmark(it)
	m.want("", "Next: ep 5")
	sh.play(90)
	if m.want("", "Stopped at ep 5, at 23 of 24 min"); len(m.events()) != 1 {
		t.Error("that isn't told")
	}

	// From the start again, it counts again.
	sh.seek(0)
	sh.play(24 * 60)
	sh.h.Close()
	m.want("5", "Next: ep 6")
	if evs := m.events(); len(evs) != 1 || !evs[0].Finished {
		t.Errorf("told %+v", evs)
	}

	// Marked and taken back in the middle: nothing of it is lost.
	m.clk.wait(time.Hour)
	it = ep(6)
	sh = m.open(t, m.clk, it.Origin, it.Path, it.Source, it.Size, 1440, true)
	sh.ahead = 8 << 20
	sh.play(13 * 60)
	m.mark(it)
	sh.play(10)
	m.want("5 6", "Next: ep 7")
	m.unmark(it)
	sh.play(10)
	m.want("5", "Stopped at ep 6, at 13 of 24 min")
	sh.play(10 * 60)
	sh.h.Close()
	m.want("5 6", "Next: ep 7")
}

// An anime taken out of "Continue watching" comes back when one goes on with it.
func TestMarksOfAnAnimeTakenOut(t *testing.T) {
	m := newMarks(t)
	m.play(ep(5), 24)
	m.clk.wait(time.Minute)
	m.Hide("Sousou no Frieren")
	m.mark(ep(4))
	m.want("4 5", "")
	m.mark(ep(6))
	m.want("4 5 6", "Next: ep 7")
}

// Each anime goes its own way.
func TestMarksOfSeveralAnime(t *testing.T) {
	m := newMarks(t)
	other := player.CloudFile("Animes/Letra M/Mob/Mob - 03.mkv", 1)
	m.play(ep(5), 24)
	m.mark(ep(2), other)
	c := m.Continuing()
	if len(c) != 2 || c[0].Anime != "Mob" || c[0].Status() != "Next: ep 4" || c[1].Status() != "Next: ep 6" || c[1].Watched != 2 {
		t.Errorf("continuing %+v", c)
	}
	m.unmark(other, ep(5))
	m.want("2", "Next: ep 5")
}

// The same file is the same episode wherever it is listed or played from.
func TestMarksFollowTheFile(t *testing.T) {
	m := newMarks(t)
	const rel = "S1/Frieren - 05.mkv"
	backup := player.ContainerFile("gdrive:Animes/Letra S/Frieren.tar.enc", "Sousou no Frieren/"+rel, 1)
	for _, it := range []player.Item{
		backup,
		player.LocalFile("/v/Sousou no Frieren/"+rel, 1),
		player.RemoteFile("gdrive:Videos/Sousou no Frieren/"+rel, 1),
	} {
		m.mark(it)
		if e := m.Continuing()[0].Last; !m.Watched(file(rel)) || !m.Watched(it) || len(m.Episodes()) != 1 || e.Target != it.Origin {
			t.Errorf("%s: %+v", it.Origin, m.Episodes())
		}
		m.unmark(file(rel))
		if m.Watched(it) {
			t.Errorf("%s is still watched", it.Origin)
		}
	}
	tor := player.TorrentFile("123", "[G] Sousou no Frieren", "[G] Sousou no Frieren/Frieren - 05.mkv", 1)
	m.mark(tor)
	if e := m.Continuing()[0].Last; e.Anime != "Sousou no Frieren" || e.Target != "nyaa:123|Frieren - 05.mkv" || m.Watched(file(rel)) || !m.Watched(tor) {
		t.Errorf("torrent: %+v", e)
	}
	if e := m.Of(player.CloudFile(showDir+rel, 0), ep(9)); e[0].Size != 1 || e[1].Watched || e[1].Label() != "ep 9" {
		t.Errorf("of the files: %+v", e)
	}
	if m.Watched(player.CloudFile(showDir+"S1/Frieren - 05.ass", 1)) || (*Store)(nil).Watched(backup) {
		t.Error("what isn't an episode is watched")
	}
}

// What is moved inside its container is still the same episode, for the mark and
// for what was played of it.
func TestMarksFollowWhatIsMoved(t *testing.T) {
	m := newMarks(t)
	at := func(p string) player.Item {
		return player.ContainerFile("gdrive:Animes/Letra S/Frieren.tar.enc", "Sousou no Frieren/"+p, 1)
	}
	old, moved := at("S1/Frieren - 05.mkv"), at("Season 1/Frieren - 05 (v2).mkv")
	moved.Was = old.Path
	m.mark(old)
	if !m.Watched(moved) || m.Watched(at("Season 1/Frieren - 06.mkv")) {
		t.Error("the mark didn't follow the file")
	}
	m.mark(moved)
	if got := m.Episodes(); len(got) != 1 {
		t.Errorf("it is two episodes now: %+v", got)
	}
	m.unmark(moved)
	if m.Watched(old) || m.Watched(moved) {
		t.Error("still watched")
	}
	again := at("S2/Frieren - 05.mkv")
	m.mark(again)
	if again.Was = old.Path; !m.Watched(again) { // what is known at its place comes first
		t.Error("what was marked at its place is lost")
	}
}

// Other processes keep their own store: what was said last counts.
func TestMarksBetweenProcesses(t *testing.T) {
	m := newMarks(t)
	other := &marks{New(m.path, names("Sousou no Frieren")), t, m.clk}
	other.now, other.after = m.clk.now, m.clk.after
	t.Cleanup(func() { _ = other.Flush() })
	sync := func(from *marks) {
		t.Helper()
		time.Sleep(5 * time.Millisecond) // a newer modification time
		if err := from.Flush(); err != nil {
			t.Fatal(err)
		}
		m.clk.wait(lookEvery)
	}
	m.play(ep(4), 24)
	m.play(ep(5), 24)
	m.SetMAL("Sousou no Frieren", func(Episode) bool { return true }, MALSkipped)
	sync(m)
	if other.want("4 5", "Next: ep 6"); len(other.Pending()) != 0 {
		t.Error("asks MAL again")
	}

	other.unmark(ep(5))
	sync(other)
	if m.Watched(ep(5)) {
		t.Error("still watched here")
	}
	m.want("4", "Next: ep 5")

	// Something else written here doesn't bring it back there.
	m.mark(ep(3))
	sync(m)
	other.want("3 4", "Next: ep 5")

	// Watched again here: it is told to MAL again.
	m.play(ep(5), 24)
	sync(m)
	if other.want("3 4 5", "Next: ep 6"); len(other.Pending()) != 2 {
		t.Errorf("for MAL there: %+v", other.Pending())
	}

	// Going back one more, what came next there is forgotten too.
	other.unmark(ep(5))
	sync(other)
	m.want("3 4", "Next: ep 5")
	m.unmark(ep(4))
	sync(m)
	other.want("3", "Next: ep 4")
	if n := len(other.Episodes()); n != 2 {
		t.Errorf("%d there: %+v", n, other.Episodes())
	}
	m.mark(ep(4), ep(5))
	sync(m)
	other.want("3 4 5", "Next: ep 6")
	m.SetMAL("Sousou no Frieren", func(Episode) bool { return true }, MALDone)
	sync(m)
	if p := other.Pending(); len(p) != 0 {
		t.Errorf("MAL was told of %+v", p)
	}

	// What was done at both sides before they met: the last one counts.
	m.unmark(ep(3))
	other.mark(ep(7))
	other.unmark(ep(4))
	sync(m)
	sync(other)
	m.want("5 7", "Next: ep 8")
	other.want("5 7", "Next: ep 8")
	again := New(m.path, nil)
	if n := len(again.Episodes()); n != 2 {
		t.Errorf("%d in the file: %+v", n, again.Episodes())
	}
}

// Another device's clock may be ahead of this one's.
func TestMarksWithClocksApart(t *testing.T) {
	m := newMarks(t)
	m.play(ep(5), 24)
	ahead := m.Episodes()[0]
	ahead.Watched, ahead.Position, ahead.UnwatchedAt = false, 0, m.clk.now().Add(24*time.Hour)
	merge := func(e Episode) { m.mu.Lock(); m.absorb(e); m.mu.Unlock() }
	merge(ahead)
	m.want("", "Next: ep 5")
	m.mark(ep(5))
	merge(ahead)
	m.want("5", "Next: ep 6")
	ahead = m.Episodes()[0]
	m.unmark(ep(5))
	merge(ahead)
	m.want("", "Next: ep 5")
	m.play(ep(5), 24)
	merge(ahead)
	merge(m.Episodes()[0])
	m.want("5", "Next: ep 6")
}

// What older versions wrote has no date of when it was watched.
func TestOldStoreOfWatched(t *testing.T) {
	clk := newClock()
	s := New(filepath.Join(t.TempDir(), "watch.json"), nil)
	s.now = clk.now
	old := Episode{Anime: "Akira", Rel: "ep01.mkv", Number: "1", Watched: true, At: clk.now()}
	if _, err := writeFile(s.path, []byte(`{"episodes":[{"anime":"Akira","rel":"ep01.mkv","ep":"1","target":"","watched":true,"at":"2026-12-21T20:00:00Z"}]}`)); err != nil {
		t.Fatal(err)
	}
	if c := s.Continuing(); len(c) != 1 || c[0].Status() != "Next: ep 2" {
		t.Errorf("read %+v", c)
	}
	s.mu.Lock()
	s.absorb(old)
	s.mu.Unlock()
	if e := s.Episodes()[0]; !e.Watched || math.Abs(e.WatchedAt.Sub(old.At).Seconds()) > 1 {
		t.Errorf("after reading it again: %+v", e)
	}
}

// That something wasn't watched is among the last things learned, also where
// it was played long ago: without it, another process would say again that
// it was.
func TestTrimKeepsWhatWasLearnedLast(t *testing.T) {
	m := newMarks(t)
	m.mark(ep(1))
	m.unmark(ep(1))
	m.mu.Lock()
	for n := range maxEpisodes {
		m.absorb(Episode{Anime: "Long", Rel: fmt.Sprintf("%05d.mkv", n), At: m.clk.now().Add(-time.Duration(n+1) * time.Hour)})
	}
	m.dirty = true
	m.mu.Unlock()
	if err := m.Flush(); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if e := m.eps[m.identify(ep(1)).key()]; len(m.eps) != maxEpisodes || e == nil || e.UnwatchedAt.IsZero() {
		t.Errorf("%d kept, of the one taken back %+v", len(m.eps), e)
	}
}

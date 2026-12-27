package watch

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"anicli-tui/internal/catalog"
	"anicli-tui/internal/mal"
	"anicli-tui/internal/player"
)

// mkvHeader is the start of an MKV that lasts secs.
func mkvHeader(secs float64) []byte {
	el := func(id []byte, body []byte) []byte {
		return append(append(append([]byte{}, id...), 0x80|byte(len(body))), body...)
	}
	dur := make([]byte, 8)
	binary.BigEndian.PutUint64(dur, math.Float64bits(secs*1000)) // in TimecodeScale units (1 ms)
	info := append(el([]byte{0x2A, 0xD7, 0xB1}, []byte{0x0F, 0x42, 0x40}), el([]byte{0x44, 0x89}, dur)...)
	out := el([]byte{0x1A, 0x45, 0xDF, 0xA3}, []byte{0x42, 0x86, 0x81, 0x01})
	out = append(out, 0x18, 0x53, 0x80, 0x67, 0x01, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF) // Segment, size unknown
	return append(out, el([]byte{0x15, 0x49, 0xA9, 0x66}, info)...)
}

// clock is the time the store sees; servers read it from their goroutines.
// It runs what the store asks to run later once its time comes.
type clock struct {
	mu     sync.Mutex
	t      time.Time
	timers []timer
}

type timer struct {
	at time.Time
	f  func()
}

func (c *clock) after(d time.Duration, f func()) {
	c.mu.Lock()
	c.timers = append(c.timers, timer{c.t.Add(d), f})
	c.mu.Unlock()
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) wait(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	var due []func()
	kept := c.timers[:0]
	for _, tm := range c.timers {
		if tm.at.After(c.t) {
			kept = append(kept, tm)
		} else {
			due = append(due, tm.f)
		}
	}
	c.timers = kept
	c.mu.Unlock()
	for _, f := range due {
		f()
	}
}

func newClock() *clock                  { return &clock{t: time.Date(2026, 12, 21, 20, 0, 0, 0, time.UTC)} }
func names(n ...string) func() []string { return func() []string { return n } }

func newStore(t *testing.T, c *clock, known ...string) *Store {
	t.Helper()
	s := New(filepath.Join(t.TempDir(), "watch.json"), names(known...))
	s.now, s.after = c.now, c.after
	t.Cleanup(func() { _ = s.Flush() })
	return s
}

// show is a file a simulated player plays: like mpv, it reads ahead of
// what it shows, fast at first, then as fast as the video plays.
type show struct {
	t         *testing.T
	c         *clock
	s         *Store
	it        player.Item
	http      bool // its reader ends at the end of the file, like an HTTP request's
	h         player.ReadHook
	size      int64
	secs      float64
	header    []byte
	ahead     int64   // how far ahead it reads
	burst     int64   // bytes a second it can read
	speed     float64 // playback speed
	pos, read int64   // bytes shown, bytes read
}

func (s *Store) open(t *testing.T, c *clock, origin, p string, src player.SourceKind, size int64, secs float64, header bool) *show {
	t.Helper()
	sh := &show{t: t, c: c, s: s, size: size, secs: secs, ahead: 150 << 20, burst: 20 << 20, speed: 1}
	if header {
		sh.header = mkvHeader(secs)
	}
	sh.it = player.Item{Name: filepath.Base(p), Origin: origin, Path: p, Size: size, Source: src}
	sh.reopen()
	return sh
}

// overHTTP has its reader end with the file, as an HTTP request does.
func (sh *show) overHTTP() *show {
	sh.h.Close() // before it read anything
	sh.http = true
	sh.reopen()
	return sh
}

func (sh *show) reopen() {
	sh.h = sh.s.Hook(sh.it, !sh.http)
	if sh.h == nil {
		sh.t.Fatalf("%s is not followed", sh.it.Path)
	}
}

func (sh *show) readTo(want int64) {
	if sh.h == nil && sh.read < want {
		sh.reopen()
	}
	for sh.read < want {
		n := min(want-sh.read, 1<<20)
		p := make([]byte, n)
		if sh.read < int64(len(sh.header)) {
			copy(p, sh.header[sh.read:])
		}
		sh.h.Read(sh.read, p)
		sh.read += n
	}
	if sh.http && sh.read >= sh.size && sh.h != nil {
		sh.h.Close()
		sh.h = nil
	}
}

// play shows secs seconds of it.
func (sh *show) play(secs int) {
	rate := float64(sh.size) / sh.secs * sh.speed
	for range secs {
		sh.pos = min(sh.size, sh.pos+int64(rate))
		sh.readTo(min(sh.size, sh.pos+sh.ahead, sh.read+sh.burst))
		sh.c.wait(time.Second)
	}
}

// seek jumps to the fraction at of the file.
func (sh *show) seek(at float64) {
	sh.pos = int64(at * float64(sh.size))
	sh.read = sh.pos
}

func (s *Store) episode(t *testing.T, anime, rel string) Episode {
	t.Helper()
	for _, e := range s.Episodes() {
		if e.Anime == anime && e.Rel == rel {
			return e
		}
	}
	t.Fatalf("no %s / %s in %+v", anime, rel, s.Episodes())
	return Episode{}
}

func (s *Store) events() []Event {
	var out []Event
	for {
		select {
		case ev := <-s.changes:
			out = append(out, ev)
		default:
			return out
		}
	}
}

const frieren = "Animes/Letra S/Sousou no Frieren/S1/[Grp] Sousou no Frieren - 05 (1080p).mkv"

func TestAnEpisodeWatchedToTheEnd(t *testing.T) {
	for _, c := range []struct {
		name   string
		size   int64
		header bool
	}{
		{"big file, duration in its header", 1400 << 20, true},
		{"small file: the read-ahead is half of it", 250 << 20, true},
		{"duration from the reading speed", 600 << 20, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			clk := newClock()
			s := newStore(t, clk, "Sousou no Frieren")
			sh := s.open(t, clk, frieren, frieren, player.SourceAnitsu, c.size, 24*60, c.header)
			sh.play(30)
			if len(s.Episodes()) != 0 {
				t.Fatal("recorded after 30 s")
			}
			sh.play(10 * 60)
			e := s.episode(t, "Sousou no Frieren", "S1/[Grp] Sousou no Frieren - 05 (1080p).mkv")
			if e.Watched || math.Abs(e.Position-630) > 60 || math.Abs(e.Duration-1440) > 100 {
				t.Errorf("after 10.5 min: at %.0f s of %.0f, watched %v", e.Position, e.Duration, e.Watched)
			}
			if e.Season != 1 || e.Number != "5" || e.Dir != "Animes/Letra S/Sousou no Frieren/S1" {
				t.Errorf("episode %+v", e)
			}
			sh.play(9 * 60)
			if e := s.episode(t, e.Anime, e.Rel); e.Watched {
				t.Errorf("watched at %.0f of %.0f", e.Position, e.Duration)
			}
			sh.play(3 * 60)
			sh.h.Close() // at its end
			if e := s.episode(t, e.Anime, e.Rel); !e.Watched || e.Progress() != 1 {
				t.Errorf("not watched at %.0f of %.0f", e.Position, e.Duration)
			}
			evs := s.events()
			if len(evs) != 2 || evs[0].Finished || !evs[1].Finished {
				t.Errorf("events %+v", evs)
			}
		})
	}
}

// An HTTP player that read to the end plays on from what it read, and tells
// nothing more. An SMB app keeps the file open as long as it plays it.
func TestPlayingOnFromWhatItRead(t *testing.T) {
	const size, secs = 250 << 20, 24 * 60 // read to the end at 9.6 min
	ep6 := strings.Replace(frieren, "05", "06", 1)
	t.Run("HTTP, to the end", func(t *testing.T) {
		clk := newClock()
		s := newStore(t, clk, "Sousou no Frieren")
		sh := s.open(t, clk, frieren, frieren, player.SourceAnitsu, size, secs, true).overHTTP()
		sh.play(15 * 60)
		if e := s.episode(t, "Sousou no Frieren", "S1/"+sh.it.Name); e.Watched || sh.h != nil {
			t.Fatalf("at 15 min: %+v", e)
		}
		sh.play(9*60 + 2)
		e := s.episode(t, "Sousou no Frieren", "S1/"+sh.it.Name)
		if !e.Watched || e.Progress() != 1 || len(s.events()) != 2 {
			t.Errorf("at its end: %+v", e)
		}
	})
	t.Run("HTTP, stopped and went on to the next one", func(t *testing.T) {
		clk := newClock()
		s := newStore(t, clk, "Sousou no Frieren")
		sh := s.open(t, clk, frieren, frieren, player.SourceAnitsu, size, secs, true).overHTTP()
		sh.play(12 * 60)
		next := s.open(t, clk, ep6, ep6, player.SourceAnitsu, size, secs, true).overHTTP()
		next.play(60)
		clk.wait(20 * time.Minute)
		e := s.episode(t, "Sousou no Frieren", "S1/"+sh.it.Name)
		if e.Watched || math.Abs(e.Position-720) > 30 {
			t.Errorf("stopped at 12 min: %+v", e)
		}
	})
	t.Run("SMB, stopped after it read to the end", func(t *testing.T) {
		clk := newClock()
		s := newStore(t, clk, "Sousou no Frieren")
		sh := s.open(t, clk, frieren, frieren, player.SourceAnitsu, size, secs, true)
		sh.play(16 * 60)
		sh.h.Close()
		clk.wait(20 * time.Minute)
		e := s.episode(t, "Sousou no Frieren", "S1/"+sh.it.Name)
		if e.Watched || math.Abs(e.Position-960) > 30 {
			t.Errorf("stopped at 16 min: %+v", e)
		}
	})
}

func TestWhatIsNotWatching(t *testing.T) {
	clk := newClock()
	s := newStore(t, clk, "Sousou no Frieren")

	// A thumbnail: the header and a frame a tenth in.
	sh := s.open(t, clk, frieren, frieren, player.SourceAnitsu, 600<<20, 1440, true)
	sh.readTo(1 << 20)
	sh.seek(0.1)
	sh.readTo(sh.read + 3<<20)
	sh.h.Close()
	clk.wait(time.Minute)
	if len(s.Episodes()) != 0 {
		t.Errorf("a thumbnail was recorded")
	}

	// Skipped to the end after a minute.
	sh = s.open(t, clk, frieren, frieren, player.SourceAnitsu, 600<<20, 1440, true)
	sh.play(60)
	sh.seek(0.95)
	sh.play(70)
	if e := s.episode(t, "Sousou no Frieren", "S1/[Grp] Sousou no Frieren - 05 (1080p).mkv"); e.Watched {
		t.Errorf("skipped to its end, and watched: %+v", e)
	}

	// Paused for ten minutes: the pause doesn't count.
	clk.wait(time.Hour)
	ep6 := strings.Replace(frieren, "05", "06", 1)
	sh = s.open(t, clk, ep6, ep6, player.SourceAnitsu, 600<<20, 1440, true)
	sh.play(5 * 60)
	clk.wait(10 * time.Minute)
	sh.play(5 * 60)
	if e := s.episode(t, "Sousou no Frieren", strings.TrimPrefix(ep6, "Animes/Letra S/Sousou no Frieren/")); math.Abs(e.Position-600) > 60 || math.Abs(e.Seen-600) > 60 {
		t.Errorf("after 10 min with a pause: at %.0f, seen %.0f", e.Position, e.Seen)
	}
}

func TestMovingOnToTheNextEpisode(t *testing.T) {
	clk := newClock()
	s := newStore(t, clk, "Sousou no Frieren")
	ep6 := strings.Replace(frieren, "05", "06", 1)
	sh := s.open(t, clk, frieren, frieren, player.SourceAnitsu, 600<<20, 1440, true)
	sh.speed = 1.5 // 16 min to watch it, so it looks unfinished
	sh.play(15 * 60)
	if s.Episodes()[0].Watched {
		t.Fatal("watched before the end")
	}
	sh.h.Close()
	next := s.open(t, clk, ep6, ep6, player.SourceAnitsu, 600<<20, 1440, true)
	next.play(1)
	if e := s.episode(t, "Sousou no Frieren", "S1/[Grp] Sousou no Frieren - 05 (1080p).mkv"); !e.Watched {
		t.Errorf("went on to the next, and ep 5 isn't watched: %+v", e)
	}

	// Going back to the one before doesn't make the later one watched.
	clk.wait(time.Hour)
	ep7 := strings.Replace(frieren, "05", "07", 1)
	sh = s.open(t, clk, ep7, ep7, player.SourceAnitsu, 600<<20, 1440, true)
	sh.play(15 * 60)
	back := s.open(t, clk, frieren, frieren, player.SourceAnitsu, 600<<20, 1440, true)
	back.play(30)
	if e := s.episode(t, "Sousou no Frieren", strings.TrimPrefix(ep7, "Animes/Letra S/Sousou no Frieren/")); e.Watched {
		t.Errorf("ep 7 watched by going back: %+v", e)
	}
}

func TestWatchedOverTwoDays(t *testing.T) {
	clk := newClock()
	file := filepath.Join(t.TempDir(), "watch.json")
	s := New(file, names("Sousou no Frieren"))
	s.now = clk.now
	sh := s.open(t, clk, frieren, frieren, player.SourceAnitsu, 600<<20, 1440, true)
	sh.play(12 * 60)
	sh.h.Close()
	if err := s.Flush(); err != nil {
		t.Fatal(err)
	}

	clk.wait(24 * time.Hour)
	s = New(file, names("Sousou no Frieren")) // the next day, the app opened again
	s.now = clk.now
	t.Cleanup(func() { _ = s.Flush() })
	e := s.Continuing()[0].Last
	if e.Watched || math.Abs(e.Position-720) > 60 {
		t.Fatalf("the next day: %+v", e)
	}
	sh = s.open(t, clk, frieren, frieren, player.SourceAnitsu, 600<<20, 1440, true)
	sh.readTo(1 << 20)
	sh.seek(e.Position / 1440) // where the player stopped
	sh.pos = sh.read
	sh.play(11 * 60)
	sh.h.Close()
	if e := s.Continuing()[0].Last; !e.Watched {
		t.Errorf("not watched after the rest: %+v", e)
	}
}

func TestContinuingAndMAL(t *testing.T) {
	clk := newClock()
	s := newStore(t, clk)
	add := func(anime, rel string, watched bool) {
		clk.wait(time.Minute)
		e := Episode{Anime: anime, Rel: rel, Watched: watched, At: clk.now(), Duration: 1440, Position: 600}
		e.Season, e.Number, e.Kind = 1, strings.TrimSuffix(strings.TrimPrefix(rel, "ep"), ".mkv"), ""
		s.mu.Lock()
		s.absorb(e)
		s.mu.Unlock()
	}
	add("Frieren", "ep04.mkv", true)
	add("Akira", "ep01.mkv", false)
	add("Frieren", "ep05.mkv", true)
	got := s.Continuing()
	if len(got) != 2 || got[0].Anime != "Frieren" || !got[0].Next() || got[0].Watched != 2 || got[1].Next() {
		t.Fatalf("continuing %+v", got)
	}
	if p := s.Pending(); len(p) != 2 {
		t.Errorf("pending %+v", p)
	}
	s.SetMAL("frieren", func(e Episode) bool { n, _ := e.Num(); return n == 4 }, MALDone)
	if p := s.Pending(); len(p) != 1 || p[0].Number != "05" {
		t.Errorf("pending after ep 4 went to MAL: %+v", p)
	}
	s.Hide("Frieren")
	if got := s.Continuing(); len(got) != 1 || got[0].Anime != "Akira" {
		t.Errorf("after hiding: %+v", got)
	}
	add("Frieren", "ep06.mkv", false)
	if got := s.Continuing(); len(got) != 2 || got[0].Last.Number != "06" {
		t.Errorf("played again: %+v", got)
	}

	// Another process writes the same file: nothing is lost.
	if err := s.Flush(); err != nil {
		t.Fatal(err)
	}
	other := New(s.path, nil)
	other.now = clk.now
	clk.wait(time.Minute)
	other.mu.Lock()
	other.absorb(Episode{Anime: "Akira", Rel: "ep01.mkv", Watched: true, At: clk.now()})
	other.absorb(Episode{Anime: "Kage", Rel: "ep01.mkv", At: clk.now()})
	other.dirty = true
	other.mu.Unlock()
	s.SetMAL("frieren", func(Episode) bool { return true }, MALSkipped)
	clk.wait(time.Second)
	if err := other.Flush(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(10 * time.Millisecond) // a newer modification time
	if err := s.Flush(); err != nil {
		t.Fatal(err)
	}
	final := New(s.path, nil)
	var all []string
	for _, e := range final.Episodes() {
		all = append(all, e.Anime+"/"+e.Rel+map[bool]string{true: " ✓"}[e.Watched]+" "+e.MAL)
	}
	want := []string{"Akira/ep01.mkv ✓ ", "Kage/ep01.mkv ", "Frieren/ep06.mkv ", "Frieren/ep05.mkv ✓ skip", "Frieren/ep04.mkv ✓ done"}
	if !slices.Equal(all, want) {
		t.Errorf("merged\n%q\nwant\n%q", all, want)
	}
}

func TestWhichAnimeAndEpisode(t *testing.T) {
	clk := newClock()
	s := newStore(t, clk, "Sousou no Frieren", "Kage no Jitsuryokusha ni Naritakute!")
	for _, c := range []struct {
		origin, p   string
		src         player.SourceKind
		release     string
		anime, rel  string
		season      int
		number, dir string
	}{
		{frieren, frieren, player.SourceAnitsu, "", "Sousou no Frieren", "S1/[Grp] Sousou no Frieren - 05 (1080p).mkv", 1, "5", "Animes/Letra S/Sousou no Frieren/S1"},
		{"remote:gdrive:Animes/Letra K/Kage.tar.enc|Kage no Jitsuryokusha ni Naritakute!/Season 2/Kage - 03.mkv", "Kage no Jitsuryokusha ni Naritakute!/Season 2/Kage - 03.mkv", player.SourceArchive, "",
			"Kage no Jitsuryokusha ni Naritakute!", "Season 2/Kage - 03.mkv", 2, "3", "remote:gdrive:Animes/Letra K/Kage.tar.enc|Kage no Jitsuryokusha ni Naritakute!/Season 2"},
		{"remote:gdrive:Animes/Letra B/Show.tar.enc|Show/E01.mkv", "Show/E01.mkv", player.SourceArchive, "", "Show", "E01.mkv", 0, "1", "remote:gdrive:Animes/Letra B/Show.tar.enc|Show"},
		{"/home/u/Downloads/Anitsu/Other Anime/S2/[Grp] Other - 07.mkv", "/home/u/Downloads/Anitsu/Other Anime/S2/[Grp] Other - 07.mkv", player.SourceLocal, "",
			"Other Anime", "S2/[Grp] Other - 07.mkv", 2, "7", "/home/u/Downloads/Anitsu/Other Anime/S2"},
		{"gdrive:Videos/Letra M/Mob/[G] Mob - 02 [1080p]/ep02.mkv", "gdrive:Videos/Letra M/Mob/[G] Mob - 02 [1080p]/ep02.mkv", player.SourceRclone, "",
			"Mob", "[G] Mob - 02 [1080p]/ep02.mkv", 0, "2", "gdrive:Videos/Letra M/Mob/[G] Mob - 02 [1080p]"},
		{"nyaa:123|[Grp] Sousou no Frieren (BD 1080p)/Sousou no Frieren - 08.mkv", "[Grp] Sousou no Frieren (BD 1080p)/Sousou no Frieren - 08.mkv", player.SourceTorrent, "[Grp] Sousou no Frieren (BD 1080p)",
			"Sousou no Frieren", "[Grp] Sousou no Frieren (BD 1080p)/Sousou no Frieren - 08.mkv", 0, "8", "nyaa:123|[Grp] Sousou no Frieren (BD 1080p)"},
	} {
		s.mu.Lock()
		e := s.identify(player.Item{Origin: c.origin, Path: c.p, Source: c.src, Release: c.release, Size: 1})
		s.mu.Unlock()
		if e.Anime != c.anime || e.Rel != c.rel || e.Season != c.season || e.Number != c.number || e.Dir != c.dir {
			t.Errorf("%s:\n got %q %q S%d E%s in %q\nwant %q %q S%d E%s in %q", c.origin, e.Anime, e.Rel, e.Season, e.Number, e.Dir, c.anime, c.rel, c.season, c.number, c.dir)
		}
	}
	if h := s.Hook(player.Item{Name: "op.flac", Origin: "/x/op.flac", Path: "/x/op.flac", Size: 10}, true); h != nil {
		t.Error("music is followed")
	}
}

func TestProposals(t *testing.T) {
	ptr := func(n int64) *int64 { return &n }
	entries := []catalog.Entry{{Name: "Sousou no Frieren", Path: "Animes/Letra S", MALID: 1, Title: "Sousou no Frieren", Episodes: ptr(28), Year: ptr(2023)}}
	node := func(id int64, title string, eps, year int, season string) mal.AnimeNode {
		return mal.AnimeNode{ID: id, Title: title, NumEpisodes: eps, MediaType: "tv", StartSeason: mal.StartSeason{Year: year, Season: season}}
	}
	inList := func(n mal.AnimeNode, status string, watched int) mal.MatchedAnime {
		return mal.MatchedAnime{AnitsuEntry: &entries[0], Item: mal.UserAnimeItem{Node: n, ListStatus: mal.ListStatus{Status: status, NumEpisodesWatched: watched}}}
	}
	ep := func(season int, n string) Episode {
		return Episode{Anime: "Sousou no Frieren", Rel: "S" + string(rune('0'+season)) + "/" + n, Season: season, Number: n, Watched: true}
	}
	s1 := node(1, "Sousou no Frieren", 28, 2023, "fall")
	s2 := node(2, "Sousou no Frieren 2nd Season", 12, 2026, "winter")
	movie := mal.AnimeNode{ID: 9, Title: "Frieren Movie", MediaType: "movie", NumEpisodes: 1}
	propose := func(matched []mal.MatchedAnime, rel map[int64][]mal.RelatedAnime, eps ...Episode) string {
		var out []string
		for _, p := range Propose(eps, Candidates("Sousou no Frieren", matched, entries, rel)) {
			cov := 0
			for _, e := range eps {
				if p.Covers(e) {
					cov++
				}
			}
			out = append(out, strings.Join([]string{p.Node.Title, map[bool]string{true: "on the list"}[p.InList], itoa(p.From) + "→" + itoa(p.To), p.Status, itoa(cov)}, " "))
		}
		return strings.Join(out, " | ")
	}
	for _, c := range []struct{ got, want string }{
		{propose([]mal.MatchedAnime{inList(s1, mal.StatusWatching, 4)}, nil, ep(1, "5"), ep(1, "4")), "Sousou no Frieren on the list 4→5 watching 2"},
		{propose([]mal.MatchedAnime{inList(s1, mal.StatusWatching, 6)}, nil, ep(1, "5")), ""},
		{propose([]mal.MatchedAnime{inList(s1, mal.StatusWatching, 27)}, nil, ep(1, "28")), "Sousou no Frieren on the list 27→28 completed 1"},
		{propose([]mal.MatchedAnime{inList(s1, mal.StatusCompleted, 28)}, nil, ep(1, "3")), ""},
		{propose(nil, nil, ep(0, "1")), "Sousou no Frieren  0→1 watching 1"},
		// Season 2, in the list.
		{propose([]mal.MatchedAnime{inList(s2, mal.StatusWatching, 0), inList(movie, "", 0), inList(s1, mal.StatusCompleted, 28)}, nil, ep(2, "3")), "Sousou no Frieren 2nd Season on the list 0→3 watching 1"},
		// Numbered on from the first season.
		{propose([]mal.MatchedAnime{inList(s2, mal.StatusWatching, 0), inList(s1, mal.StatusCompleted, 28)}, nil, ep(0, "31")), "Sousou no Frieren 2nd Season on the list 0→3 watching 1"},
		{propose([]mal.MatchedAnime{inList(s2, mal.StatusWatching, 0), inList(s1, mal.StatusCompleted, 28)}, nil, ep(2, "31")), "Sousou no Frieren 2nd Season on the list 0→3 watching 1"},
		// Season 2, not in the list: MAL relates it.
		{propose(nil, map[int64][]mal.RelatedAnime{1: {{MALID: 9, Title: "Frieren Movie", RelationType: "side_story"}, {MALID: 2, Title: "Sousou no Frieren 2nd Season", RelationType: "sequel"}}}, ep(2, "1")), "Sousou no Frieren 2nd Season  0→1 watching 1"},
		{propose(nil, nil, ep(2, "1")), ""}, // nobody knows which it is
	} {
		if c.got != c.want {
			t.Errorf("got  %q\nwant %q", c.got, c.want)
		}
	}
}

func itoa(n int) string { return strconv.Itoa(n) }

type readSeekNopCloser struct{ *bytes.Reader }

func (readSeekNopCloser) Close() error { return nil }

// Players reach the store through player.Streams, whether they read a file
// in one request or in many.
func TestWhatPlayersReadOverHTTP(t *testing.T) {
	for _, chunk := range []int64{0, 2 << 20} {
		clk := newClock()
		s := newStore(t, clk, "Show")
		data := make([]byte, 60<<20)
		copy(data, mkvHeader(150)) // 150 s: 400 KiB a second
		st := player.NewStreams(-1, nil)
		st.SetWatch(s.Hook)
		it := player.Item{Name: "ep01.mkv", Origin: "/v/Show/ep01.mkv", Path: "/v/Show/ep01.mkv", Size: int64(len(data)), Source: player.SourceLocal,
			OpenSeeker: func(context.Context) (io.ReadSeekCloser, error) { return readSeekNopCloser{bytes.NewReader(data)}, nil }}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			st.Serve(w, r, 1, it.Name, it.Size, time.Time{}, func(context.Context) (player.Item, error) { return it, nil })
		}))
		get := func(from, to int64) {
			req, _ := http.NewRequest(http.MethodGet, srv.URL, nil)
			req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", from, to-1))
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
		}
		get(int64(len(data))-1<<20, int64(len(data))) // the index at the end
		var read int64
		for sec := range 140 {
			want := min(int64(len(data)), int64(sec+1)*400<<10+8<<20) // 8 MiB ahead
			for read < want {
				n := want - read
				if chunk > 0 {
					n = min(n, chunk)
				}
				get(read, read+n)
				read += n
			}
			clk.wait(time.Second)
		}
		srv.Close()
		e := s.episode(t, "Show", "ep01.mkv")
		if !e.Watched || e.Duration != 150 || e.Progress() != 1 {
			t.Errorf("chunks of %d: %+v", chunk, e)
		}
	}
}

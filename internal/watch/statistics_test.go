package watch

import (
	"errors"
	"math"
	"path/filepath"
	"testing"
	"time"

	"anicli-tui/internal/player"
)

// The statistics are told, day by day, how long episodes were played and how
// many of them to their end, whatever is known of each: watching one again
// counts, and marking one by hand doesn't.
func TestStatisticsAreToldWhatIsPlayed(t *testing.T) {
	clk := newClock()
	type day struct {
		played time.Duration
		ended  int
	}
	told, broken := map[string]day{}, false
	file := filepath.Join(t.TempDir(), "watch.json")
	open := func() *Store {
		s := New(file, names("Sousou no Frieren"))
		s.now, s.after = clk.now, clk.after
		s.statistics = func(played time.Duration, ended int) error {
			if broken {
				return errors.New("no room")
			}
			d := told[clk.now().Format(time.DateOnly)]
			told[clk.now().Format(time.DateOnly)] = day{d.played + played, d.ended + ended}
			return nil
		}
		return s
	}
	flush := func(s *Store) {
		t.Helper()
		if err := s.Flush(); err != nil {
			t.Fatal(err)
		}
	}
	want := func(date string, minutes float64, ended int) {
		t.Helper()
		if d := told[date]; math.Abs(d.played.Minutes()-minutes) > 1 || d.ended != ended {
			t.Errorf("%s: told of %.1f min and %d to the end, not %.0f and %d", date, d.played.Minutes(), d.ended, minutes, ended)
		}
	}
	// Having read it all, the player plays on for a while and says nothing.
	stop := func(sh *show) {
		sh.h.Close()
		clk.wait(10 * time.Minute)
	}
	const size, secs = 600 << 20, 1440

	s := open()
	sh := s.open(t, clk, frieren, frieren, player.SourceAnitsu, size, secs, true)
	sh.play(30) // a look
	flush(s)
	want("2026-12-21", 0, 0)
	sh.play(4 * 60)
	flush(s)
	broken = true
	sh.play(4 * 60)
	flush(s)
	broken = false
	sh.play(210)
	stop(sh)
	flush(s)
	want("2026-12-21", 12, 0)

	clk.wait(24 * time.Hour)
	s = open()
	sh = s.open(t, clk, frieren, frieren, player.SourceAnitsu, size, secs, true)
	sh.readTo(1 << 20)
	sh.seek(0.5)
	sh.play(11 * 60)
	stop(sh)
	flush(s)
	want("2026-12-22", 11, 1)
	flush(s) // nothing more to tell
	want("2026-12-22", 11, 1)

	clk.wait(24 * time.Hour) // once more, from the beginning
	sh = s.open(t, clk, frieren, frieren, player.SourceAnitsu, size, secs, true)
	sh.play(23 * 60)
	stop(sh)
	flush(s)
	want("2026-12-23", 23, 1)

	clk.wait(24 * time.Hour)
	s.Mark(s.Of(ep(6), ep(7))...)
	flush(s)
	if d, ok := told["2026-12-24"]; ok && d != (day{}) {
		t.Errorf("marking by hand counts as %+v", d)
	}
	var seen float64
	for _, e := range s.Episodes() {
		seen += e.Seen
	}
	if n := len(s.Episodes()); n != 3 || seen < 23*60-60 {
		t.Errorf("%d episodes, %.0f s seen", n, seen)
	}
}

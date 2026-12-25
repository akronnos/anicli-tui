package watch

import (
	"math"
	"testing"
	"time"

	"anicli-tui/internal/player"
)

// An app that keeps the file open reads it to its end long before it shows
// that. Stopped there and opened again later, by the same aniCLI, the episode
// goes on from where it stopped: the time in between wasn't played.
func TestOpenedAgainAfterStopping(t *testing.T) {
	for _, away := range []time.Duration{5 * time.Minute, 25 * time.Minute, 24 * time.Hour} {
		t.Run(away.String(), func(t *testing.T) {
			clk := newClock()
			s := newStore(t, clk, "Sousou no Frieren")
			sh := s.open(t, clk, frieren, frieren, player.SourceAnitsu, 250<<20, 1440, true)
			sh.play(14 * 60) // it read all after 9.6 min
			sh.h.Close()
			e := s.Continuing()[0].Last
			if e.Watched || math.Abs(e.Position-14*60) > 30 {
				t.Fatalf("stopped at %.0f s, watched %v", e.Position, e.Watched)
			}

			again := func() {
				clk.wait(away)
				sh.reopen()
				sh.read = 0
				sh.readTo(256 << 10) // the player looks at the header first
				clk.wait(time.Second)
				sh.seek(e.Position / 1440)
			}
			for _, stop := range []float64{16 * 60, 18 * 60} {
				again()
				sh.readTo(sh.pos + 1<<20)
				if now := s.episode(t, e.Anime, e.Rel); now.Watched || math.Abs(now.Position-e.Position) > 30 {
					t.Fatalf("opened again at %.0f s, it is at %.0f s, watched %v", e.Position, now.Position, now.Watched)
				}
				sh.play(2 * 60)
				sh.h.Close()
				e = s.episode(t, e.Anime, e.Rel)
				if e.Watched || math.Abs(e.Position-stop) > 60 || math.Abs(e.Seen-stop) > 60 {
					t.Fatalf("stopped again: at %.0f s, %.0f s seen, watched %v, not at %.0f s", e.Position, e.Seen, e.Watched, stop)
				}
			}
			again()
			sh.play(5 * 60)
			sh.h.Close()
			if e := s.episode(t, e.Anime, e.Rel); !e.Watched {
				t.Errorf("not watched at its end: at %.0f s, %.0f s seen", e.Position, e.Seen)
			}
		})
	}
}

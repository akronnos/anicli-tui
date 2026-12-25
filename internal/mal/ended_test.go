package mal

import (
	"testing"
	"time"
)

func TestEnded(t *testing.T) {
	for in, want := range map[[2]string]string{
		{AiringFinished, "2026-09-28"}:     "2026-09-28",
		{AiringFinished, "2026-09"}:        "2026-09-01",
		{AiringFinished, "2026"}:           "2026-01-01",
		{AiringFinished, ""}:               "0001-01-01",
		{AiringFinished, "logo"}:           "0001-01-01",
		{"currently_airing", "2026-09-28"}: "0001-01-01",
		{"", "2026-09-28"}:                 "0001-01-01",
	} {
		if got := (AnimeNode{Airing: in[0], EndDate: in[1]}).Ended().Format(time.DateOnly); got != want {
			t.Errorf("%q: %s, want %s", in, got, want)
		}
	}
}

package releases

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"anicli-tui/internal/i18n"
	"anicli-tui/internal/transfer"
	"anicli-tui/internal/watch"
)

// Status says how far w is: what came out, or what that is as yet.
func (w Wait) Status(now time.Time) string {
	switch n := len(w.Out()); {
	case w.State == Got:
		return i18n.T("You have it")
	case n == 1:
		return i18n.T("Out")
	case n > 1:
		return i18n.F("Out: %d releases", n)
	case len(w.Found) > 0:
		var whys []string
		for _, r := range w.Found {
			if why := w.Why(r); !slices.Contains(whys, why) && len(whys) < 3 {
				whys = append(whys, why)
			}
		}
		return i18n.F("For now: %s", strings.Join(whys, "; "))
	case w.Checked.IsZero() && w.Trouble == "":
		return i18n.T("Not looked for yet")
	}
	switch a, begins := w.Anime, w.Anime.begins(); {
	case a.Year == 0:
		return i18n.T("Nothing yet, not even a premiere date")
	case begins.After(now) && a.Month == 0:
		return i18n.F("Nothing yet: premieres in %d", a.Year)
	case begins.After(now):
		return i18n.F("Nothing yet: premieres on %02d/%d", a.Month, a.Year)
	}
	return i18n.T("Nothing yet")
}

// Wants says what will do for w.
func (w Wait) Wants() string {
	out := "BD"
	if w.Web {
		out = i18n.T("BD, or complete WEB")
	}
	if w.Every {
		out += i18n.T(", discs too, without subtitles or in another language")
	}
	if w.Words != "" {
		out += " · " + w.Words
	}
	return out
}

// About says what a release is, in short: "[DB] BD 1080p HEVC dual ·
// 5.7 GiB · S:45 · 3 days ago".
func (r Release) About(now time.Time) string {
	t := r.Facts()
	what := t.Label()
	if g := t.Group(); g != "" {
		what = "[" + g + "] " + what
	}
	var out []string
	if what = strings.TrimSpace(what); what != "" {
		out = append(out, what)
	}
	if r.Size > 0 {
		out = append(out, transfer.FormatBytes(r.Size))
	}
	out = append(out, fmt.Sprintf("S:%d", r.Seeders))
	if !r.Date.IsZero() {
		out = append(out, watch.Ago(r.Date, now))
	}
	switch {
	case r.Says != nil:
		out = append(out, "★ "+r.Says.String())
	case r.SeaDex:
		out = append(out, "★ SeaDex")
	}
	return strings.Join(out, " · ")
}

package releases

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"anicli-tui/internal/transfer"
	"anicli-tui/internal/watch"
)

// Status says how far w is: what came out, or what that is as yet.
func (w Wait) Status(now time.Time) string {
	switch n := len(w.Out()); {
	case w.State == Got:
		return "Você já tem"
	case n == 1:
		return "Saiu"
	case n > 1:
		return fmt.Sprintf("Saiu: %d lançamentos", n)
	case len(w.Found) > 0:
		var whys []string
		for _, r := range w.Found {
			if why := w.Why(r); !slices.Contains(whys, why) && len(whys) < 3 {
				whys = append(whys, why)
			}
		}
		return "Por enquanto: " + strings.Join(whys, "; ")
	case w.Checked.IsZero() && w.Trouble == "":
		return "Ainda não foi procurado"
	}
	switch a, begins := w.Anime, w.Anime.begins(); {
	case a.Year == 0:
		return "Nada ainda, nem data de estreia"
	case begins.After(now) && a.Month == 0:
		return fmt.Sprintf("Nada ainda: estreia em %d", a.Year)
	case begins.After(now):
		return fmt.Sprintf("Nada ainda: estreia em %02d/%d", a.Month, a.Year)
	}
	return "Nada ainda"
}

// Wants says what will do for w.
func (w Wait) Wants() string {
	out := "BD"
	if w.Web {
		out = "BD, ou WEB completo"
	}
	if w.Every {
		out += ", também disco, sem legendas ou em outro idioma"
	}
	if w.Words != "" {
		out += " · " + w.Words
	}
	return out
}

// About says what a release is, in short: "[DB] BD 1080p HEVC dual ·
// 5.7 GiB · S:45 · há 3 dias".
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
	if r.SeaDex {
		out = append(out, "★ SeaDex")
	}
	return strings.Join(out, " · ")
}

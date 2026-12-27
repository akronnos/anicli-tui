package watch

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"anicli-tui/internal/i18n"
)

var kindLabels = map[string]i18n.Text{
	"ova": "OVA", "sp": "Special", "movie": "Movie", "pv": "PV", "cm": "CM",
	"menu": "Menu", "ncop": "NCOP", "nced": "NCED",
}

// Extra reports whether e is no episode: an opening, a trailer, a menu.
func (e Episode) Extra() bool {
	switch e.Kind {
	case "", "ova", "sp", "movie":
		return false
	}
	return true
}

// Label names an episode: "ep 5", "S2 ep 3", "OVA 2", or else its file.
func (e Episode) Label() string {
	season := ""
	if e.Season > 1 {
		season = i18n.T("S##season") + strconv.Itoa(e.Season) + " "
	}
	switch {
	case e.Kind != "":
		return strings.TrimSpace(season + i18n.T(kindLabels[e.Kind]) + " " + e.Number)
	case e.Number != "":
		return season + "ep " + e.Number
	}
	return e.Name()
}

// Status says where an anime being watched stands: what comes next, or
// where it stopped.
func (c Continue) Status() string {
	e := c.Last
	if c.Next() {
		if n, ok := e.Num(); ok {
			next := e
			next.Number = strconv.Itoa(n + 1)
			return i18n.F("Next: %s", next.Label())
		}
		return i18n.F("Watched: %s. The next one in the folder follows", e.Label())
	}
	if e.next() {
		return i18n.F("Next: %s", e.Label())
	}
	out := i18n.F("Stopped at %s", e.Label())
	if e.Duration > 0 && e.Position >= 60 {
		out += i18n.F(", at %d of %d min", int(e.Position/60), int(e.Duration/60+0.5))
	}
	return out
}

// Ago says how long ago t was.
func Ago(t, now time.Time) string {
	d := now.Sub(t)
	switch {
	case d < time.Minute:
		return i18n.T("now")
	case d < time.Hour:
		return i18n.F("%d min ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return i18n.F("%d h ago", int(d.Hours()))
	case d < 48*time.Hour:
		return i18n.T("yesterday")
	case d < 30*24*time.Hour:
		return i18n.F("%d days ago", int(d.Hours()/24))
	}
	return t.Local().Format(i18n.T("2006-01-02##day"))
}

// Describe says what a proposal would change on MAL.
func (p Proposal) Describe() string {
	total := ""
	if p.Node.NumEpisodes > 0 {
		total = i18n.F(" of %d", p.Node.NumEpisodes)
	}
	switch {
	case !p.InList:
		return i18n.F("put %s on the list with %d%s watched", p.Node.Title, p.To, total)
	case p.Status == "completed":
		return i18n.F("%s: %d → %d%s, completed", p.Node.Title, p.From, p.To, total)
	}
	return fmt.Sprintf("%s: %d → %d%s", p.Node.Title, p.From, p.To, total)
}

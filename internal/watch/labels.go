package watch

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

var kindLabels = map[string]string{
	"ova": "OVA", "sp": "Especial", "movie": "Filme", "pv": "PV", "cm": "CM",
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

// Label names an episode: "ep 5", "T2 ep 3", "OVA 2", or else its file.
func (e Episode) Label() string {
	season := ""
	if e.Season > 1 {
		season = "T" + strconv.Itoa(e.Season) + " "
	}
	switch {
	case e.Kind != "":
		return strings.TrimSpace(season + kindLabels[e.Kind] + " " + e.Number)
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
			return "Próximo: " + next.Label()
		}
		return "Visto: " + e.Label() + ". Segue o próximo da pasta"
	}
	if e.next() {
		return "Próximo: " + e.Label()
	}
	out := "Parou no " + e.Label()
	if e.Duration > 0 && e.Position >= 60 {
		out += fmt.Sprintf(", aos %d de %d min", int(e.Position/60), int(e.Duration/60+0.5))
	}
	return out
}

// Ago says how long ago t was.
func Ago(t, now time.Time) string {
	d := now.Sub(t)
	switch {
	case d < time.Minute:
		return "agora"
	case d < time.Hour:
		return fmt.Sprintf("há %d min", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("há %d h", int(d.Hours()))
	case d < 48*time.Hour:
		return "ontem"
	case d < 30*24*time.Hour:
		return fmt.Sprintf("há %d dias", int(d.Hours()/24))
	}
	return t.Local().Format("02/01/06")
}

// Describe says what a proposal would change on MAL.
func (p Proposal) Describe() string {
	total := ""
	if p.Node.NumEpisodes > 0 {
		total = " de " + strconv.Itoa(p.Node.NumEpisodes)
	}
	switch {
	case !p.InList:
		return fmt.Sprintf("pôr %s na lista com %d%s visto(s)", p.Node.Title, p.To, total)
	case p.Status == "completed":
		return fmt.Sprintf("%s: %d → %d%s, completo", p.Node.Title, p.From, p.To, total)
	}
	return fmt.Sprintf("%s: %d → %d%s", p.Node.Title, p.From, p.To, total)
}

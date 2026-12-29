package backup

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/transfer"
)

func count(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

// Summary is one line on an anime: what the backup has of it, or, when it
// has nothing, what there is to have.
func (a Anime) Summary() string {
	var parts []string
	if a.Score > 0 {
		parts = append(parts, fmt.Sprintf("★%d", a.Score))
	}
	if len(a.Containers) == 0 {
		eps, unknown := 0, false
		for _, it := range a.Items {
			eps += it.Want
			unknown = unknown || it.Want == 0
		}
		if len(a.Items) > 1 {
			parts = append(parts, count(len(a.Items), i18n.T("title"), i18n.T("titles")))
		}
		if eps > 0 && !unknown {
			parts = append(parts, strconv.Itoa(eps)+" ep")
		}
		if a.Folder == "" {
			parts = append(parts, i18n.T("not on Anitsu"))
		}
		return strings.Join(parts, " · ")
	}
	eps := 0
	for _, g := range a.Groups {
		eps += len(g.Episodes)
	}
	return strings.Join(append(parts, strconv.Itoa(eps)+" ep", transfer.FormatBytes(a.Size)), " · ")
}

// Gaps are lines on what is missing of an anime that is in the backup.
func (a Anime) Gaps() []string {
	var out []string
	lacks := a.Lacks()
	for _, it := range lacks {
		switch {
		case it.In != nil:
			out = append(out, i18n.F("… %s: %d of %d ep%s", it.Name(), it.Have, it.Want, absent(it.In, it.Want)))
		case it.Want > 0:
			out = append(out, i18n.F("✗ %s (%d ep)", it.Name(), it.Want))
		default:
			out = append(out, "✗ "+it.Name())
		}
	}
	for _, g := range a.Short() {
		out = append(out, i18n.F("… %s: %d of %d ep%s", g.Name(), len(g.Episodes), g.Want, absent(g, g.Want)))
	}
	if slices.ContainsFunc(lacks, func(it Item) bool { return it.In == nil }) {
		for _, g := range a.Unknown() {
			out = append(out, i18n.F("? Unknown season: %s (%d ep)", g.Name(), len(g.Episodes)))
		}
	}
	return out
}

// absent says which episodes are missing, when the numbers tell and they are
// few.
func absent(g *Group, want int) string {
	have := make(map[int]bool)
	first := 0
	for _, e := range g.Episodes {
		n, err := strconv.Atoi(e)
		if err != nil {
			return ""
		}
		have[n] = true
		if first == 0 || n < first {
			first = n
		}
	}
	from := 1
	if first > want { // numbered on from the season before
		from = first
	}
	var gone []string
	for n := from; n < from+want; n++ {
		if !have[n] {
			gone = append(gone, strconv.Itoa(n))
		}
	}
	if len(gone) == 0 || len(gone) > 5 || len(gone) != want-len(g.Episodes) {
		return ""
	}
	return i18n.F(", missing %s", strings.Join(gone, ", "))
}

// Caveat says why something may be there and pass for missing, or nothing.
func (r *Report) Caveat() string {
	switch n := len(r.Unread); n {
	case 0:
		return ""
	case 1:
		return i18n.F("1 container wasn't read (%s): what is in it shows as missing.", r.Unread[0].Name)
	default:
		return i18n.F("%d containers weren't read: what is in them shows as missing.", n)
	}
}

// Slow says which container is taking long, and why, or nothing.
func Slow(cs []Container) string {
	for _, c := range cs {
		if c.Found > 0 {
			return i18n.F("%s is old and has no index: %d files found so far. It is only slow the first time, and goes on from there if you leave.", c.Name, c.Found)
		}
	}
	return ""
}

// Summary is one line on what is there more than once.
func (c Copy) Summary() string {
	if c.Whole {
		return i18n.F("%s in %d identical copies", transfer.FormatBytes(c.Size), len(c.Containers))
	}
	return i18n.F("%s repeated in %d containers", transfer.FormatBytes(c.Size), len(c.Containers))
}

// Summary is one line on a release.
func (r Release) Summary() string { return r.describe() }

func (s *Share) describe() string {
	eps := strconv.Itoa(len(s.Episodes)) + " ep"
	if n := len(s.extras); n > 0 {
		extras := count(n, i18n.T("extra"), i18n.T("extras"))
		if eps += " + " + extras; len(s.Episodes) == 0 { // an OVA by itself
			eps = extras
		}
	}
	parts := []string{eps, transfer.FormatBytes(s.Size)}
	if s.Release != "" {
		parts = append(parts, s.Release)
	}
	return strings.Join(parts, " · ")
}

// ShortTarget is a container's name with its folder in the backup, which
// tells it from another of the same name.
func ShortTarget(target string) string {
	if _, rel, ok := archive.BackupRemoteOf(target); ok {
		target = rel
	}
	return strings.TrimSuffix(target, ".tar.enc")
}

// ShortTargets is ShortTarget for a list of them.
func ShortTargets(ts []string) string {
	names := make([]string, len(ts))
	for i, t := range ts {
		names[i] = ShortTarget(t)
	}
	return i18n.And(names...)
}

// name is the season with how much of it there is.
func (s SeasonFate) name() string {
	if s.Group.Want == 1 && s.Has == 1 { // a film
		return s.Group.Name()
	}
	return i18n.F("%s (%d ep)", s.Group.Name(), s.Has)
}

// Lines say what becomes of what a container has, the losses first: ✗ is
// nowhere else, ! may be missed, ✓ stays in the backup and ? isn't known.
// They don't say "only here": it may be in another that goes too.
func (f Fate) Lines() []string {
	switch {
	case f.Changed:
		return []string{i18n.T("? It changed after it was read, so I don't know what is in it. D reads it again.")}
	case f.Container.Err != "":
		return []string{i18n.F("? Couldn't read what is in it: %s", f.Container.Err)}
	case !f.Container.Read:
		return []string{i18n.T("? It wasn't read yet, so I don't know what is in it. D reads the backup.")}
	}
	var only, some, stay []string
	same := make(map[string][]string) // where -> what
	var places []string
	for _, s := range f.Seasons {
		switch {
		case len(s.Lost) == s.Has:
			only = append(only, s.name())
		case len(s.Lost) > 5:
			some = append(some, i18n.F("✗ %s: you lose %d of them", s.name(), len(s.Lost)))
		case len(s.Lost) > 0:
			some = append(some, i18n.F("✗ %s: you lose ep %s", s.name(), strings.Join(s.Lost, ", ")))
		case s.Other == nil:
			in := ShortTargets(s.In)
			if same[in] == nil {
				places = append(places, in)
			}
			same[in] = append(same[in], s.name())
		default:
			stay = append(stay, i18n.F("✓ %s: another version stays in %s: %s", s.name(), ShortTargets(s.In), s.Other.describe()))
		}
	}
	var out []string
	if len(only) > 0 {
		out = append(out, i18n.F("✗ You lose: %s", i18n.And(only...)))
	}
	out = append(out, some...)
	if f.Extras > 0 {
		out = append(out, i18n.F("! You lose %s (openings, specials, menus)", count(f.Extras, i18n.T("extra"), i18n.T("extras"))))
	}
	if f.Other > 0 {
		out = append(out, i18n.F("! %s aren't video (songs, covers): that wasn't compared", transfer.FormatBytes(f.Other)))
	}
	for _, in := range places {
		out = append(out, i18n.F("✓ Identical in %s: %s", in, i18n.And(same[in]...)))
	}
	if len(f.Seasons) == 0 && f.Kept > 0 {
		out = append(out, i18n.F("✓ Also in %s: %s (openings, specials, menus)", ShortTargets(f.KeptIn), count(f.Kept, i18n.T("extra"), i18n.T("extras"))))
	}
	if out = append(out, stay...); len(out) == 0 {
		out = []string{i18n.T("? No video in it.")}
	}
	return out
}

// Short is what goes for good with a container, in one line.
func (f Fate) Short() string {
	if !f.Container.Read {
		return ""
	}
	var only []string
	for _, s := range f.Seasons {
		if n := len(s.Lost); n > 0 {
			s.Has = n
			only = append(only, s.name())
		}
	}
	if len(only) == 0 {
		return i18n.T("✓ Its episodes are in another one too")
	}
	return i18n.F("✗ Without it, you lose %s", i18n.And(only...))
}

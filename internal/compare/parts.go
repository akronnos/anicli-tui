package compare

import (
	"cmp"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/mux"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/player"
)

// Release is one of those that a source has: what one group made of one
// season. An anime's folder may have several seasons, each of them in more than
// one release.
type Release struct {
	Name     string   // what tells it from others: "[Group] [BD 1080p x265]"
	Season   string   // what its season is called, "" when the source has no other
	Targets  []string // what has its files: a folder, or each of them
	Episodes int      // regular ones
	Videos   int
	Size     int64

	SeasonNo int // which of the source's seasons it is, from 0 on

	group string // who made it, "" when nothing tells
}

// Choice is what of a source is compared: a release, of one season or of
// several.
type Choice struct {
	Name    string
	Seasons []string // none when the source has only one
	Targets []string

	seasons []int
	group   string
}

// Several reports whether a source has more than one release, so that reading
// one of its episodes says nothing of the others.
func Several(rels []Release) bool { return len(Join(rels)) > 1 }

// Join puts together the seasons of one release.
func Join(rels []Release) []Choice {
	var out []Choice
	alone := func(r Release) bool { // the only one of its group in its season
		return !slices.ContainsFunc(rels, func(o Release) bool {
			return o.SeasonNo == r.SeasonNo && o.group == r.group && o.Name != r.Name
		})
	}
	for _, r := range rels {
		at := slices.IndexFunc(out, func(c Choice) bool {
			return c.group == r.group && !slices.Contains(c.seasons, r.SeasonNo) && c.Name == r.Name
		})
		if at < 0 && alone(r) {
			at = slices.IndexFunc(out, func(c Choice) bool {
				return c.group == r.group && !slices.Contains(c.seasons, r.SeasonNo) &&
					!slices.ContainsFunc(rels, func(o Release) bool {
						return slices.Contains(c.seasons, o.SeasonNo) && o.group == c.group && !alone(o)
					})
			})
		}
		if at < 0 {
			at = len(out)
			out = append(out, Choice{Name: r.Name, group: r.group})
		}
		c := &out[at]
		c.seasons = append(c.seasons, r.SeasonNo)
		if r.Season != "" {
			c.Seasons = append(c.Seasons, r.Season)
		}
		c.Targets = append(c.Targets, r.Targets...)
	}
	return out
}

// clip is a video of a source.
type clip struct {
	path   string // within the source
	home   string // the folder of its release, or the one it shares with others
	size   int64
	season int // 0 when nothing states it
	ep     string
	kind   string // "" for a regular episode
	title  string // what a film is told by
	group  string // who made it, by its own name
	tags   string // what its name has in brackets
	extra  bool   // an opening, a trailer: goes with what is around it
}

// is tells whether two clips are the same episode.
func (c clip) is(o clip) bool { return c.ep == o.ep && c.kind == o.kind && c.title == o.title }

// unit is what one group made of one season.
type unit struct {
	clips  []clip
	home   string
	season int
	shared bool // its folder has other releases of the season too
}

var (
	reBrackets = regexp.MustCompile(`\[[^\]]+\]|\([^)]+\)|\{[^}]+\}`)
	// A year, a checksum, a season, an episode, aniCLI's own note: nothing of a
	// release.
	reNoTag  = regexp.MustCompile(`(?i)^.\s*(?:(?:19|20)\d{2}(?:[.\s-]\d{1,2})*|[0-9a-f]{8}|s?\d{1,3}(?:v\d)?|v\d|(?:season|temporada)\s*\d+|deband)?\s*.$`)
	reLeadBy = regexp.MustCompile(`^\s*[\[(]((?:19|20)\d{2})(?:\.\d+)?[\])]`)
	// Folders of what comes with a release, and those that have no episodes.
	reAside  = regexp.MustCompile(`(?i)^(?:ovas?|oads?|specials?|especia(?:l|is)|sps?|extras?|b[oô]nus)$`)
	reAround = regexp.MustCompile(`(?i)^(?:extras?|b[oô]nus|creditless|nc(?:ops?|eds?)?|menus?|pvs?|cms?|trailers?)$`)
	reTheme  = regexp.MustCompile(`(?i)\s-\s(?:op|ed|opening|ending|abertura|encerramento)\b`)
	reNotAll = regexp.MustCompile(`^(?:nc(?:op|ed)|pv|cm|menu)$`)
	reHow    = regexp.MustCompile(`(?i)\b(?:\d{3,4}\s?[pix]|bd|blu-?ray|web|dvd|hdtv|hevc|av1|[xh]\.?26[45])`) // how a release was made
)

// releasesOf tells the releases of a source apart, by the names of its videos
// and folders. title is what the source is called.
func releasesOf(target, title string, items []player.Item) []Release {
	var all, clips []clip
	for _, it := range items {
		c := clipOf(it.Rel, it.Size)
		all = append(all, c)
		if !c.extra {
			clips = append(clips, c)
		}
	}
	if len(clips) == 0 {
		clips = all
	}
	if len(clips) == 0 {
		return nil
	}
	root := path.Dir(clips[0].path)
	for _, c := range clips {
		for root != "." && !strings.HasPrefix(c.path, root+"/") {
			root = path.Dir(root)
		}
	}
	var homes []string
	for i, c := range clips {
		home := path.Dir(c.path)
		for home != root && reAside.MatchString(path.Base(home)) {
			up := path.Dir(home)
			if up == root && !slices.ContainsFunc(clips, func(c clip) bool { return path.Dir(c.path) == root }) {
				break // of the anime, next to its seasons
			}
			home = up
		}
		clips[i].home = home
		if !slices.Contains(homes, home) {
			homes = append(homes, home)
		}
	}
	// "Show 2nd Season/01.mkv" is listed before "Show/01.mkv".
	slices.SortStableFunc(homes, func(a, b string) int {
		return slices.CompareFunc(strings.Split(a, "/"), strings.Split(b, "/"), paths.NaturalCompare)
	})

	var units []unit
	for _, home := range homes {
		units = append(units, unitsOf(home, slices.DeleteFunc(slices.Clone(clips), func(c clip) bool { return c.home != home }))...)
	}
	keys := seasonsOf(units, root)
	var seasons []seasonKey
	for _, k := range keys {
		if !slices.Contains(seasons, k) {
			seasons = append(seasons, k)
		}
	}
	// "Show 2nd Season" comes before "Show [BD]" too.
	first := slices.Clone(seasons)
	slices.SortStableFunc(seasons, func(a, b seasonKey) int {
		at := func(k seasonKey) int {
			return slices.IndexFunc(first, func(o seasonKey) bool { return o.anime == k.anime })
		}
		return cmp.Or(at(a)-at(b), a.no-b.no)
	})

	out := make([]Release, len(units))
	for i, u := range units {
		r := Release{SeasonNo: slices.Index(seasons, keys[i]), Name: u.name(root, title), group: u.group(title)}
		mine := func(p string) bool { return slices.ContainsFunc(u.clips, func(c clip) bool { return c.path == p }) }
		var under []string
		for _, p := range cover(clips, mine, root) {
			under = append(under, p)
			r.Targets = append(r.Targets, TargetOf(target, p))
		}
		var in []clip
		for _, c := range all {
			if slices.ContainsFunc(under, func(p string) bool { return p == "." || c.path == p || strings.HasPrefix(c.path, p+"/") }) {
				in = append(in, c)
				r.Size += c.size
			}
		}
		r.Videos, r.Episodes = len(in), len(regular(in))
		out[i] = r
	}
	if len(seasons) > 1 {
		nameSeasons(out, units, root)
	}
	names := make([]string, len(out))
	for i, r := range out {
		names[i] = r.Name
		if !units[i].shared && slices.ContainsFunc(out, func(o Release) bool {
			return o.SeasonNo == r.SeasonNo && o.Name == r.Name && o.Targets[0] != r.Targets[0]
		}) {
			names[i] = path.Base(units[i].home) // the same is in brackets in both
		}
	}
	for i, n := range names {
		out[i].Name = n
	}
	slices.SortStableFunc(out, func(a, b Release) int { return a.SeasonNo - b.SeasonNo })
	return out
}

func clipOf(p string, size int64) clip {
	c := clip{path: strings.Trim(p, "/"), size: size}
	c.season, c.ep, c.kind = mux.ParseEpisode(c.path)
	name := path.Base(c.path)
	stem := strings.TrimSuffix(name, path.Ext(name))
	if c.ep == "" {
		c.title = strings.ToLower(Query(name))
	}
	c.group, c.tags = strings.ToLower(mux.ReleaseGroup(stem)), tagsOf(stem)
	c.extra = reNotAll.MatchString(c.kind) || reTheme.MatchString(strings.ReplaceAll(stem, "_", " ")) || around(c.path)
	return c
}

// regular are the places in clips of the regular episodes. Of one that is there
// again, corrected, only the first counts.
func regular(clips []clip) []int {
	type episode struct {
		dir, ep string
		season  int
	}
	seen := make(map[episode]bool)
	var out []int
	for i, c := range clips {
		e := episode{path.Dir(c.path), c.ep, c.season}
		if c.ep == "" || c.kind != "" || c.extra || seen[e] {
			continue
		}
		seen[e] = true
		out = append(out, i)
	}
	return out
}

// around tells whether what is at p is in a folder of extras.
func around(p string) bool {
	return slices.ContainsFunc(strings.Split(path.Dir(p), "/"), reAround.MatchString)
}

// unitsOf tells apart what a folder has: by season, and by release where an
// episode is there more than once.
func unitsOf(home string, clips []clip) []unit {
	var seasons []int
	for _, c := range clips {
		if c.season > 0 && !slices.Contains(seasons, c.season) {
			seasons = append(seasons, c.season)
		}
	}
	slices.Sort(seasons)
	switch {
	case len(seasons) == 1: // those that state none are of it too
		for i := range clips {
			clips[i].season = seasons[0]
		}
	case slices.ContainsFunc(clips, func(c clip) bool { return c.season == 0 }):
		seasons = append([]int{0}, seasons...)
	}
	var out []unit
	for _, s := range seasons {
		of := slices.DeleteFunc(slices.Clone(clips), func(c clip) bool { return c.season != s })
		groups := apart([][]clip{of}, func(c clip) string { return c.group })
		groups = apart(groups, func(c clip) string { return c.tags })
		for _, g := range groups {
			out = append(out, unit{clips: g, home: home, season: s, shared: len(groups) > 1})
		}
	}
	return out
}

// apart splits the sets that have an episode more than once by what key says.
func apart(sets [][]clip, key func(clip) string) [][]clip {
	var out [][]clip
	for _, set := range sets {
		twice := slices.ContainsFunc(set, func(c clip) bool {
			return slices.ContainsFunc(set, func(o clip) bool { return c.path != o.path && c.is(o) && key(c) != key(o) })
		})
		if !twice {
			out = append(out, set)
			continue
		}
		var keys []string
		by := make(map[string][]clip)
		for _, c := range set {
			k := key(c)
			if by[k] == nil {
				keys = append(keys, k)
			}
			by[k] = append(by[k], c)
		}
		// What repeats nothing completes the biggest.
		biggest := slices.MaxFunc(keys, func(a, b string) int { return len(by[a]) - len(by[b]) })
		for _, k := range keys {
			again := slices.ContainsFunc(by[k], func(c clip) bool {
				return slices.ContainsFunc(set, func(o clip) bool { return key(o) != k && c.is(o) })
			})
			if k != biggest && !again {
				by[biggest] = append(by[biggest], by[k]...)
				by[k] = nil
			}
		}
		for _, k := range keys {
			if len(by[k]) > 0 {
				out = append(out, by[k])
			}
		}
	}
	return out
}

// place is where the folder of a season is, and the year it begins with.
type place struct{ parent, year string }

// seasonKey is the same for the units of one season.
type seasonKey struct {
	anime struct {
		place
		title string
	}
	no int
}

func seasonsOf(units []unit, root string) []seasonKey {
	titles, first := make(map[place][]string), make(map[place]bool)
	at := func(u unit) (place, string) {
		if u.shared || u.home == root {
			return place{parent: u.home + "/"}, ""
		}
		base := path.Base(u.home)
		year := ""
		if m := reLeadBy.FindStringSubmatch(base); m != nil {
			year = m[1]
		}
		return place{path.Dir(u.home), year}, strings.ToLower(Query(catalog.StripSeasonMarkers(base)))
	}
	for _, u := range units {
		p, t := at(u)
		if t != "" && !slices.Contains(titles[p], t) {
			titles[p] = append(titles[p], t)
		}
		first[p] = first[p] || u.season == 1
	}
	keys := make([]seasonKey, len(units))
	for i, u := range units {
		// A release in the folder of another.
		if j := slices.IndexFunc(units[:i], func(o unit) bool {
			return u.season == o.season && strings.HasPrefix(u.home, o.home+"/") && u.repeats(o)
		}); j >= 0 {
			keys[i] = keys[j]
			continue
		}
		p, t := at(u)
		switch {
		case t == "" && len(titles[p]) == 1: // "[BD 1080p]", next to "[Group] Show"
			t = titles[p][0]
		case p.parent != root && !u.shared:
			// The folder of a season: releases may call the anime differently.
			for j, o := range units[:i] {
				if q, _ := at(o); q == p && o.season == u.season && o.group("") != u.group("") && o.repeats(u) {
					t = keys[j].anime.title
					break
				}
			}
		}
		k := &keys[i]
		k.anime.place, k.anime.title, k.no = p, t, u.season
		if k.no == 0 && first[p] { // only some say that it is the first
			k.no = 1
		}
	}
	return keys
}

// repeats tells whether some episode is in both.
func (u unit) repeats(o unit) bool {
	return slices.ContainsFunc(u.clips, func(c clip) bool { return slices.ContainsFunc(o.clips, c.is) })
}

// nameSeasons says what the season of each release is called.
func nameSeasons(rels []Release, units []unit, root string) {
	names := make(map[int]string)
	for i, r := range rels {
		u := units[i]
		if names[r.SeasonNo] != "" {
			continue
		}
		base := path.Base(u.home)
		parent := path.Dir(u.home)
		only := true // this season is all that the folder above has
		for o := range rels {
			only = only && (rels[o].SeasonNo == r.SeasonNo || !strings.HasPrefix(units[o].home, parent+"/"))
		}
		switch {
		case u.home == root: // files of several seasons in one folder
			base = ""
		case !u.shared && only && parent != root:
			base = path.Base(parent)
		}
		// Without what tells of a release.
		base = strings.ReplaceAll(base, "_", " ")
		bare := reBrackets.ReplaceAllStringFunc(base, func(tag string) string {
			if reNoTag.MatchString(tag) {
				return tag
			}
			return " "
		})
		if tidy(bare) != "" {
			base = bare
		}
		names[r.SeasonNo] = tidy(base)
	}
	for i, r := range rels {
		same := false
		for s, n := range names {
			same = same || s != r.SeasonNo && n == names[r.SeasonNo]
		}
		name := names[r.SeasonNo]
		if s := units[i].season; s > 0 && (same || name == "") {
			name = strings.TrimSpace(name + " " + i18n.F("Season %d", s))
		}
		if name == "" {
			name = i18n.T("Other videos")
		}
		rels[i].Season = name
	}
}

func tidy(s string) string { return strings.Trim(reSpaces.ReplaceAllString(s, " "), " -–") }

// name tells the unit from others by what its folder, or else its files, have
// in brackets. Without any, it is what the folder is called.
func (u unit) name(root, title string) string {
	if at := slices.IndexFunc(u.clips, func(c clip) bool { return c.tags != "" }); at >= 0 {
		// "[OVA]" is all that some folders say.
		if t := tagsOf(path.Base(u.home)); t != "" && !reHow.MatchString(t) && reHow.MatchString(u.clips[at].tags) {
			return u.clips[at].tags
		}
	}
	if u.shared {
		if u.clips[0].tags != "" {
			return u.clips[0].tags
		}
		name := path.Base(u.clips[0].path)
		return strings.TrimSuffix(name, path.Ext(name))
	}
	for d := u.home; d != "."; d = path.Dir(d) {
		if t := tagsOf(path.Base(d)); t != "" {
			return t
		}
		if d == root {
			break
		}
	}
	if t := u.clips[0].tags; t != "" {
		return t
	}
	if t := tagsOf(title); t != "" {
		return t
	}
	if u.home != "." {
		return path.Base(u.home)
	}
	return title
}

// group is who made it: what its files say, or the closest folder that does.
func (u unit) group(title string) string {
	for _, c := range u.clips {
		if c.group != "" {
			return c.group
		}
	}
	for d := u.home; d != "."; d = path.Dir(d) {
		if g := mux.ReleaseGroup(path.Base(d)); g != "" {
			return strings.ToLower(g)
		}
	}
	return strings.ToLower(mux.ReleaseGroup(title))
}

// tagsOf is what a name has in brackets about its release.
func tagsOf(name string) string {
	tags := reBrackets.FindAllString(strings.ReplaceAll(name, "_", " "), -1)
	return strings.Join(slices.DeleteFunc(tags, reNoTag.MatchString), " ")
}

// cover names the files that are mine with as few paths as there can be: a
// folder where all are, and the files where there are others next to them.
func cover(clips []clip, mine func(string) bool, dir string) []string {
	under := func(d string) (some, others bool) {
		for _, c := range clips {
			if d == "." || strings.HasPrefix(c.path, d+"/") {
				some, others = some || mine(c.path), others || !mine(c.path)
			}
		}
		return some, others
	}
	some, others := under(dir)
	switch {
	case !some:
		return nil
	case !others:
		return []string{dir}
	}
	var out, seen []string
	for _, c := range clips {
		rel := c.path
		if dir != "." {
			var in bool
			if rel, in = strings.CutPrefix(rel, dir+"/"); !in {
				continue
			}
		}
		first, _, deeper := strings.Cut(rel, "/")
		child := path.Join(dir, first)
		switch {
		case !deeper && mine(c.path):
			out = append(out, c.path)
		case deeper && !slices.Contains(seen, child):
			seen = append(seen, child)
			out = append(out, cover(clips, mine, child)...)
		}
	}
	return out
}

// TargetOf names what is at p, a path within target.
func TargetOf(target, p string) string {
	t := paths.ParseTarget(target)
	switch {
	case p == ".":
		return target
	case t.Kind == paths.TargetNyaa:
		return paths.FormatNyaaTarget(t.NyaaSource, p)
	case t.Kind == paths.TargetRemotePartial:
		return paths.FormatRemotePartialTarget(t.RemoteArchive, p)
	case archive.IsArchiveName(target):
		return paths.FormatRemotePartialTarget(strings.TrimPrefix(target, "local:"), p)
	case t.Kind == paths.TargetLocal:
		return paths.FormatLocalTarget(filepath.Join(t.LocalPath, filepath.FromSlash(p)))
	}
	src, _, _ := paths.TargetSourceOnly(target)
	return strings.TrimRight(src, "/") + "/" + p
}

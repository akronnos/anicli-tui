package backup

import (
	"context"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"anicli-tui/internal/catalog"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/mux"
	"anicli-tui/internal/seasons"
)

// Group is a season, a film or whatever else an anime has a folder of. The
// same one in several containers is one group.
type Group struct {
	Anime  string        `json:"anime"`  // the anime's folder on Anitsu, or what the container calls it
	Entry  catalog.Entry `json:"-"`      // zero when the anime isn't in the catalog
	Folder string        `json:"folder"` // as the container names it; "" when its files say what it is
	MALID  int64         `json:"mal_id,omitempty"`
	Title  string        `json:"title,omitempty"` // "" when it isn't known what it is
	Want   int           `json:"want,omitempty"`  // episodes there should be; 0 when unknown
	Year   int           `json:"year,omitempty"`
	// Episodes has the numbers of its episodes, or the names of those that
	// have none, such as films.
	Episodes   []string `json:"episodes,omitempty"`
	Extras     int      `json:"extras,omitempty"` // openings, menus, specials
	Size       int64    `json:"size"`
	Containers []string `json:"containers"`
	Shares     []*Share `json:"-"` // what each of them has

	hints []string // what to know it by: the folder, the title in its files
	own   bool     // it is the catalog's own entry
}

// Name is what to call it.
func (g *Group) Name() string {
	if g.Title != "" {
		return g.Title
	}
	// Without the group's name and the quality, unless that is all there is.
	if n := strings.Trim(strings.Join(strings.Fields(reParens.ReplaceAllString(reTags.ReplaceAllString(g.Folder, " "), " ")), " "), " -–."); n != "" {
		return n
	}
	if g.Folder != "" {
		return g.Folder
	}
	if len(g.hints) > 0 {
		return g.hints[0]
	}
	return g.Anime
}

// Inventory is the backup sorted by what it is.
type Inventory struct {
	Containers []Container
	Groups     []*Group
	// Warning says why some seasons may not be recognised.
	Warning string

	index
}

// Identify works out what the containers have. Seasons other than the
// catalog's own are looked up on AniList; offline goes by what was looked up
// before.
func Identify(ctx context.Context, cs []Container, entries []catalog.Entry, offline bool) *Inventory {
	inv := &Inventory{Containers: cs}
	by := byName(entries)
	groups := make(map[string]*Group)
	for _, c := range cs {
		if c.Read {
			for _, g := range sortOut(c, by, entries) {
				inv.merge(groups, g, "")
			}
		}
	}
	inv.lookUp(ctx, offline)
	// The catalog's entry may be the second season (Gochuumon's is): the
	// folder that is said to be another isn't it.
	for _, g := range inv.Groups {
		if g.own && seasons.Stated(g.Folder) > 0 && slices.ContainsFunc(inv.Groups, func(o *Group) bool {
			return o != g && !o.own && o.MALID > 0 && o.MALID == g.MALID && seasons.Stated(o.Folder) != seasons.Stated(g.Folder)
		}) {
			g.own, g.MALID, g.Title, g.Want, g.Year = false, 0, "", 0, 0
		}
	}

	// Seasons under different folder names turn out to be the same.
	all := inv.Groups
	inv.Groups = nil
	groups = make(map[string]*Group)
	years := make(map[string][]int)
	for _, g := range all {
		if name, year := g.called(); year > 0 && !slices.Contains(years[name], year) {
			years[name] = append(years[name], year)
		}
	}
	for _, g := range all {
		key := ""
		if name, year := g.called(); g.MALID > 0 {
			key = strconv.FormatInt(g.MALID, 10)
		} else if key = name; len(years[name]) > 1 { // remakes
			key += "\x00" + strconv.Itoa(year)
		}
		inv.merge(groups, g, key)
	}
	return inv
}

// byName are the anime by the names of their folders, as Normalize gives them.
func byName(entries []catalog.Entry) map[string]catalog.Entry {
	by := make(map[string]catalog.Entry, len(entries))
	for _, e := range entries {
		if k := catalog.Normalize(e.Name); k != "" {
			if _, dup := by[k]; !dup {
				by[k] = e
			}
		}
	}
	return by
}

// called is what the folder of a season that isn't known calls it, and the
// year, or "" when that tells nothing. AniList doesn't have them all: a
// director's cut may be missing.
func (g *Group) called() (name string, year int) {
	if g.MALID > 0 || len(g.hints) == 0 || g.hints[0] != g.Folder || !seasons.Asks(g.Entry, g.Folder) {
		return "", 0
	}
	name, year = seasons.Title(g.Folder)
	return strings.ToLower(g.Anime) + "\x00" + catalog.Normalize(name), year
}

// merge adds g to the group of the same thing, if there is one.
func (inv *Inventory) merge(groups map[string]*Group, g *Group, key string) {
	if key == "" {
		key = strings.ToLower(g.Anime + "\x00" + strings.Join(g.hints, "\x00"))
	}
	old := groups[key]
	if old == nil {
		groups[key] = g
		inv.Groups = append(inv.Groups, g)
		return
	}
	for _, e := range g.Episodes {
		if !slices.Contains(old.Episodes, e) {
			old.Episodes = append(old.Episodes, e)
		}
	}
	for _, c := range g.Containers {
		if !slices.Contains(old.Containers, c) {
			old.Containers = append(old.Containers, c)
		}
	}
	for _, s := range g.Shares {
		if at := slices.IndexFunc(old.Shares, func(o *Share) bool { return o.Container == s.Container }); at >= 0 {
			old.Shares[at].join(s)
		} else {
			old.Shares = append(old.Shares, s)
		}
	}
	old.Extras += g.Extras
	old.Size += g.Size
}

// lookUp finds out which season each group is.
func (inv *Inventory) lookUp(ctx context.Context, offline bool) {
	if offline {
		c, cancel := context.WithCancel(ctx)
		cancel()
		ctx = c
	}
	later := make(map[*Group][]string) // to ask only if the folder's name gives nothing
	var ask []seasons.Of
	var whose []*Group
	for _, g := range inv.Groups {
		if g.Entry.Folder() == "" || len(g.Episodes) == 0 {
			continue
		}
		if own, asks := g.reads(); own {
			g.own, g.MALID, g.Title = true, g.Entry.MALID, g.Entry.Title
			if g.Entry.Episodes != nil {
				g.Want = int(*g.Entry.Episodes)
			}
			g.Year = yearOf(g.Entry)
		} else if len(asks) > 0 {
			ask = append(ask, seasons.Of{Anime: g.Entry, Folder: asks[0]})
			whose = append(whose, g)
			if n := seasons.Stated(g.Folder); n > 1 { // files may leave the season out
				asks = append(asks[:1], slices.DeleteFunc(asks[1:], func(h string) bool { return seasons.Stated(h) != n })...)
			}
			later[g] = asks[1:]
		}
	}
	for len(ask) > 0 {
		found, err := seasons.LookupAll(ctx, ask, !offline)
		if err != nil && !offline {
			inv.Warning = i18n.F("AniList didn't answer, so some seasons may not be recognised: %s", err)
		}
		was := whose
		ask, whose = nil, nil
		for i, s := range found {
			g := was[i]
			if s.Title != "" {
				g.MALID, g.Title, g.Want, g.Year = s.MALID, s.Title, s.Episodes, s.Year
			} else if rest := later[g]; len(rest) > 0 && err == nil {
				ask, whose = append(ask, seasons.Of{Anime: g.Entry, Folder: rest[0]}), append(whose, g)
				later[g] = rest[1:]
			}
		}
	}
}

// reads tells whether a group is the catalog's own entry, or else what to
// look it up by. The folder's word goes before the files'. With neither
// ("Show/01.mkv"), it is the anime whose folder it is in.
func (g *Group) reads() (own bool, asks []string) {
	if len(g.hints) == 0 {
		return true, nil
	}
	named := false // the folder says something, so files alone don't make it the first season
	for i, h := range g.hints {
		isFolder := i == 0 && h == g.Folder
		switch {
		case isFolder && seasons.IsRelease(h):
		case seasons.IsAnime(g.Entry, h):
			if !named {
				return true, nil
			}
		case seasons.Asks(g.Entry, h):
			asks = append(asks, h)
			named = named || isFolder
		}
	}
	return false, asks
}

// filesIn are the paths of what c has in dir, or of all of it.
func filesIn(c Container, dir string) (files []string) {
	for _, f := range c.Files {
		if dir == "" || strings.HasPrefix(f.Path, dir+"/") {
			files = append(files, f.Path)
		}
	}
	return files
}

// sortOut groups a container's videos.
func sortOut(c Container, by map[string]catalog.Entry, entries []catalog.Entry) []*Group {
	type video struct {
		File
		rest []string // folders under the anime's, and the file
	}
	type folder struct {
		anime  string
		entry  catalog.Entry
		videos []video
	}
	tops := make(map[string]*folder)
	var order []*folder
	for _, f := range c.Files {
		segs := strings.Split(f.Path, "/")
		dirs := segs[:len(segs)-1]
		at := slices.IndexFunc(dirs, func(d string) bool { _, ok := by[catalog.Normalize(d)]; return ok })
		key := ""
		if at >= 0 {
			key = strings.Join(dirs[:at+1], "/")
		} else if len(dirs) > 0 {
			key = dirs[0]
		}
		t := tops[key]
		if t == nil {
			t = &folder{}
			switch {
			case at >= 0:
				t.entry = by[catalog.Normalize(dirs[at])]
			default:
				hints := []string{key, titleOf(segs[len(segs)-1]), c.Name}
				t.entry, _ = catalog.MatchVideosByHints(slices.DeleteFunc(hints, func(h string) bool { return h == "" }), filesIn(c, key), entries)
			}
			if t.anime = t.entry.Folder(); t.anime == "" {
				t.anime = nonEmpty(catalog.ExtractCleanAnimeName(key), key, catalog.ExtractCleanAnimeName(c.Name))
			}
			tops[key] = t
			order = append(order, t)
		}
		t.videos = append(t.videos, video{f, segs[at+1:]})
	}

	var out []*Group
	for _, t := range order {
		groups := make(map[string]*Group)
		var ordered []*Group
		films := make(map[string][]string) // folder -> titles of its videos without a number
		numbered := make(map[string]bool)
		for _, v := range t.videos {
			if name := v.rest[len(v.rest)-1]; len(v.rest) > 1 && !isExtra(v.rest) {
				if num, _ := episode(name); num != "" {
					numbered[v.rest[0]] = true
				} else if ti := titleOf(name); !slices.Contains(films[v.rest[0]], ti) {
					films[v.rest[0]] = append(films[v.rest[0]], ti)
				}
			}
		}
		for _, v := range t.videos {
			first, title := "", titleOf(v.rest[len(v.rest)-1])
			if len(v.rest) > 1 {
				first = v.rest[0]
			}
			extra := isExtra(v.rest)
			probe := &Group{Entry: t.entry, Folder: first, hints: []string{first}}
			key := first
			trilogy := len(films[first]) > 1 && !numbered[first] // each film is its own
			if own, asks := probe.reads(); first == "" || trilogy && !own || t.entry.Folder() != "" && !own && len(asks) == 0 {
				key += "\x00" + strings.ToLower(title) // the folder doesn't tell: "Filmes", a fansub's name
			} else if extra {
				title = ""
			}
			g := groups[key]
			if g == nil && extra {
				// Openings and such go with the episodes beside them.
				for _, o := range ordered {
					if o.Folder == first {
						g = o
						break
					}
				}
			}
			if g == nil {
				g = &Group{Anime: t.anime, Entry: t.entry, Folder: first, Containers: []string{c.Target}, Shares: []*Share{{Container: c.Target}}}
				if first != "" && !trilogy {
					g.hints = append(g.hints, first)
				}
				if title != "" && !strings.EqualFold(title, first) {
					g.hints = append(g.hints, title)
				}
				groups[key] = g
				ordered = append(ordered, g)
			} else if title != "" && !extra && len(g.hints) < 2 && !slices.Contains(g.hints, title) {
				g.hints = append(g.hints, title)
			}
			g.Size += v.Size
			if s := g.Shares[0]; extra {
				g.Extras++
				s.extras = append(s.extras, v.File)
			} else {
				s.files = append(s.files, v.File)
			}
		}
		for _, g := range ordered {
			s := g.Shares[0]
			s.Episodes, s.Size, s.Release = numbers(s.files), g.Size, release(s.files)
			g.Episodes = slices.Clone(s.Episodes)
		}
		out = append(out, ordered...)
	}
	return out
}

func nonEmpty(ss ...string) string {
	for _, s := range ss {
		if s != "" {
			return s
		}
	}
	return ""
}

var (
	reExtraDir  = regexp.MustCompile(`(?i)^(?:extras?|specials?|especia(?:l|is)|sps?|menus?|bonus|b[oô]nus|nc ?op.*|nc ?ed.*|creditless|ncs?|openings?.*|endings?.*|aberturas?.*|encerramentos?.*|trailers?|pvs?|cms?|scans?|samples?)$`)
	reExtraFile = regexp.MustCompile(`(?i)(?:^|[\s_\-\[(])(?:abertura|encerramento|opening|ending|menu|preview|sample|trailer|(?:especial|special)[\s_]+\d+)s?(?:$|[\s_\-\])\d.])`)

	reTags    = regexp.MustCompile(`\[[^\]]*\]|\{[^}]*\}|【[^】]*】`)
	reParens  = regexp.MustCompile(`\([^)]*\)`)
	reYearTag = regexp.MustCompile(`^\((?:19|20)\d{2}\)$`)
	reEpisode = regexp.MustCompile(`(?i)(?:\s-)?\s+(?:s\d{1,2}\s?e\d|(?:ep\.?|epis[oó]dio|episode|cap[ií]tulo|#)\s*\d|-\s*\d{1,4}(?:v\d)?(?:\s|$)|\d{2,3}(?:v\d)?(?:\s|$)).*$`)
	reSxx     = regexp.MustCompile(`(?i)\s-?\s*s(\d{1,2})\s?e\d`)
)

type parsed struct{ number, kind string }

var parsedNames sync.Map // file name -> parsed

// episode is mux.ParseEpisode, which is slow, once for each name: the backup
// is gone through again as its containers are read.
func episode(name string) (number, kind string) {
	if p, ok := parsedNames.Load(name); ok {
		p := p.(parsed)
		return p.number, p.kind
	}
	var p parsed
	_, p.number, p.kind = mux.ParseEpisode(name)
	parsedNames.Store(name, p)
	return p.number, p.kind
}

// isExtra reports whether a video isn't an episode or a film, by its path
// under the anime's folder.
func isExtra(rest []string) bool {
	name := rest[len(rest)-1]
	for _, d := range rest[:len(rest)-1] {
		if reExtraDir.MatchString(strings.TrimSpace(reTags.ReplaceAllString(d, " "))) {
			return true
		}
	}
	if reExtraFile.MatchString(reTags.ReplaceAllString(name, " ")) {
		return true
	}
	_, kind := episode(name)
	switch kind {
	case "", "movie", "ova":
		return false
	}
	return true
}

// titleOf is what a video's name says it is of, its season included:
// "Show 2nd Season - 03 [1080p].mkv" gives "Show 2nd Season".
func titleOf(name string) string {
	s := catalog.Undotted(strings.TrimSuffix(name, path.Ext(name)))
	s = reTags.ReplaceAllString(strings.ReplaceAll(s, "_", " "), " ")
	s = reParens.ReplaceAllStringFunc(s, func(p string) string {
		if reYearTag.MatchString(p) {
			return p
		}
		return " "
	})
	s = strings.Join(strings.Fields(s), " ")
	if _, err := strconv.Atoi(s); err == nil { // "01.mkv"
		return ""
	}
	season := ""
	if m := reSxx.FindStringSubmatch(s); m != nil {
		if n, _ := strconv.Atoi(m[1]); n > 1 {
			season = " S" + strconv.Itoa(n)
		}
	}
	// A number right at the start is the title's: "91 Days - 01", "86 - 01".
	if head, rest, ok := strings.Cut(s, " "); ok {
		s = head + reEpisode.ReplaceAllString(" "+rest, "")
	}
	return strings.Trim(s, " -–.") + season
}

// numbers are the episodes that the files of one group are, each once.
func numbers(files []File) []string { return unique(numberOfEach(files)) }

func unique(in []string) (out []string) {
	for _, s := range in {
		if !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

// numberOfEach is the episode that each of the files of one group is. Those without
// a number go by their name.
func numberOfEach(files []File) []string {
	out := make([]string, len(files))
	for i, f := range files {
		num, kind := episode(path.Base(f.Path))
		if num == "" {
			num = strings.ToLower(titleOf(path.Base(f.Path)))
		} else if kind != "" {
			num = kind + num
		}
		out[i] = num
	}
	// "Show 02 Someone 01", "Show 03 Someone 02": the episode is the number
	// after what all the names begin with.
	if byPlace := placed(files); len(unique(byPlace)) > len(unique(out)) {
		return byPlace
	}
	return out
}

func placed(files []File) []string {
	if len(files) < 3 {
		return nil
	}
	var all [][]string
	for _, f := range files {
		n := strings.TrimSuffix(path.Base(f.Path), path.Ext(f.Path))
		all = append(all, strings.Fields(reTags.ReplaceAllString(strings.ReplaceAll(n, "_", " "), " ")))
	}
	at := 0
	for ; at < len(all[0]); at++ {
		if slices.ContainsFunc(all, func(w []string) bool { return at >= len(w) || w[at] != all[0][at] }) {
			break
		}
	}
	var out []string
	for _, w := range all {
		if at >= len(w) {
			return nil
		}
		n, err := strconv.Atoi(w[at])
		if err != nil {
			return nil
		}
		out = append(out, strconv.Itoa(n))
	}
	return out
}

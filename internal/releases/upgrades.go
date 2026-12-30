package releases

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"anicli-tui/internal/backup"
	"anicli-tui/internal/config"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/inspect"
	"anicli-tui/internal/mal"
	"anicli-tui/internal/seadex"
	"anicli-tui/internal/seasons"
	"anicli-tui/internal/transfer"
)

// Upgrades is the backup against the releases that SeaDex recommends.
type Upgrades struct {
	List []Upgrade // what the user rated best first

	Seasons int // how many were looked at: those that were recognised, and weren't dropped
	Best    int // are the best that SeaDex knows already
	Unknown int // aren't on SeaDex
	Closed  int // have something better only on trackers that ask for an account

	unsure []doubt    // what to read for the verdicts that the names can't give (inside.go)
	all    []offering // of every season that was looked at (better.go)
}

// Upgrade is a season or a film that the backup has in a version clearly
// worse than one that SeaDex recommends. A better one that wouldn't be seen
// isn't told of: nearly all differ from SeaDex's favourite.
type Upgrade struct {
	Group *backup.Group
	Own   *backup.Share // the best of those that the backup has
	Mine  Made
	Score int      // the user's; 0 when they gave none
	To    []Better // SeaDex's favourites first
}

// Made is how a version was made, as far as its names and sizes tell, or the
// header of one of its files.
type Made struct {
	Source Source `json:"source,omitempty"`
	Height int    `json:"height,omitempty"`
	Codec  string `json:"codec,omitempty"`
	Size   int64  `json:"episode_size"` // of the episode in the middle, by size
}

// Better is a release for an Upgrade.
type Better struct {
	Made
	Group string
	seadex.Says
	Hash   string
	Target string // "" when it takes an account
	Total  int64
	Files  []seadex.File
	New    bool // it wasn't there when the user could last see what is (better.go)

	smaller smaller
}

// smaller are the episodes of a release that have a smaller picture than the
// rest: some seasons were only ever sold in parts of them on BD.
type smaller struct{ count, of, height int }

const (
	clearly = 1.5 // times as rich, for how it was compressed to be a reason

	seaDexLasts = 3 * 24 * time.Hour
)

// numbered is what is kept of an anime between runs, by its MAL ID.
type numbered struct {
	AniList int64        `json:"anilist,omitempty"` // 0: AniList doesn't have it
	Minutes int          `json:"minutes,omitempty"`
	SeaDex  seadex.Entry `json:"seadex"`
	At      time.Time    `json:"at"` // when SeaDex was asked
}

var upgradesMu sync.Mutex

func upgradesPath() string { return filepath.Join(config.CacheDir(), "seadex.json") }

func loadNumbered() map[int64]numbered {
	out := make(map[int64]numbered)
	if raw, err := os.ReadFile(upgradesPath()); err != nil || json.Unmarshal(raw, &out) != nil {
		return make(map[int64]numbered)
	}
	return out
}

func keep(known map[int64]numbered) {
	if raw, err := json.Marshal(known); err == nil {
		_ = config.WriteFileSecure(upgradesPath(), raw)
	}
}

// FindUpgrades compares the backup with what SeaDex recommends, which it asks
// for again when that was long ago, or with anew. Nothing of the backup is
// opened. With an error, what was known before is still told; without
// anything known, there is nil.
func FindUpgrades(ctx context.Context, r *backup.Report, anew bool) (*Upgrades, error) {
	upgradesMu.Lock() // for the file, and so that nothing is asked for twice
	defer upgradesMu.Unlock()
	groups, scores := ofReport(r)
	known := loadNumbered()
	ids := make([]int64, len(groups))
	for i, g := range groups {
		ids[i] = g.MALID
	}
	err := learn(ctx, ids, known, anew)
	if err != nil && !slices.ContainsFunc(groups, func(g *backup.Group) bool { return !known[g.MALID].At.IsZero() }) {
		return nil, err
	}
	return against(groups, scores, known, loadHeaders()), err
}

// ofReport are the seasons and films of the backup to look at, and what the
// user gave them.
func ofReport(r *backup.Report) (groups []*backup.Group, scores map[int64]int) {
	scores = make(map[int64]int)
	add := func(g *backup.Group) {
		if g != nil && g.MALID > 0 && len(g.Episodes) > 0 && !slices.Contains(groups, g) {
			groups = append(groups, g)
		}
	}
	dropped := make(map[*backup.Group]bool)
	for _, it := range r.List() {
		if it.In == nil {
			continue
		}
		dropped[it.In] = dropped[it.In] || it.ListStatus.Status == mal.StatusDropped
		scores[it.In.MALID] = max(scores[it.In.MALID], it.ListStatus.Score)
		add(it.In)
	}
	for _, g := range r.Others() {
		add(g)
	}
	return slices.DeleteFunc(groups, func(g *backup.Group) bool { return dropped[g] }), scores
}

// learn fills known with what is missing there of the anime with those MAL IDs,
// or is old.
func learn(ctx context.Context, ids []int64, known map[int64]numbered, anew bool) error {
	now := time.Now()
	var old []int64
	for _, id := range ids {
		if k := known[id]; anew || now.Sub(k.At) > seaDexLasts || k.At.After(now) {
			old = append(old, id)
		}
	}
	if len(old) == 0 {
		return nil
	}
	slices.Sort(old)
	// The numbers never change, but the length is only known once it airs.
	nameless := slices.DeleteFunc(slices.Clone(old), func(id int64) bool { return known[id].Minutes > 0 })
	found, numbersErr := seasons.ByMAL(ctx, nameless)
	for id, a := range found {
		k := known[id]
		k.AniList, k.Minutes = a.AniList, a.Minutes
		known[id] = k
	}
	if numbersErr != nil { // what it didn't tell of isn't known not to be there
		old = slices.DeleteFunc(old, func(id int64) bool { return known[id].AniList == 0 })
	}
	var ask []int64
	for _, id := range old {
		if n := known[id].AniList; n > 0 {
			ask = append(ask, n)
		}
	}
	entries, err := seadex.Find(ctx, ask)
	for _, id := range old {
		k := known[id]
		e, ok := entries[k.AniList]
		if !ok && err != nil {
			continue
		}
		k.SeaDex, k.At = e, now
		known[id] = k
	}
	keep(known)
	return errors.Join(numbersErr, err)
}

// against works out which of groups could be better.
func against(groups []*backup.Group, scores map[int64]int, known map[int64]numbered, read headers) *Upgrades {
	out := &Upgrades{}
	for _, g := range groups {
		k := known[g.MALID]
		if k.At.IsZero() { // nobody could be asked
			continue
		}
		out.Seasons++
		if k.AniList > 0 { // else it couldn't be looked for
			out.all = append(out.all, offering{mal: g.MALID, keys: openKeys(k.SeaDex)})
		}
		if len(k.SeaDex.Releases) == 0 {
			out.Unknown++
			continue
		}
		if slices.ContainsFunc(g.Shares, func(s *backup.Share) bool { return isBest(s, k.SeaDex) }) {
			out.Best++
			continue
		}
		own, mine := bestOf(g.Shares, k.Minutes, read)
		up, closed := Upgrade{Group: g, Own: own, Mine: mine, Score: scores[g.MALID]}, false
		unsure := false
		for _, r := range k.SeaDex.Releases {
			b, ok := offer(r, len(own.Files()))
			unsure = unsure || ok && b.Target != "" && mine != mine.worst() && mine.worst().clearlyWorse(b.Made, k.Minutes)
			switch {
			case !ok || !mine.clearlyWorse(b.Made, k.Minutes):
			case b.Target == "":
				closed = true
			case !slices.ContainsFunc(up.To, func(o Better) bool { return o.Target == b.Target }):
				up.To = append(up.To, b)
			}
		}
		if unsure {
			out.unsure = append(out.unsure, doubt{g.MALID, inside{own.Container, middle(own.Files())}})
			out.all[len(out.all)-1].unsure = true
		}
		switch {
		case len(up.To) > 0:
			slices.SortStableFunc(up.To, func(a, b Better) int { return cmp.Compare(a.Place(), b.Place()) })
			out.List = append(out.List, up)
		case closed:
			out.Closed++
		}
	}
	rich := func(u Upgrade) float64 { return u.Mine.richness(known[u.Group.MALID].Minutes, u.To[0].Made) }
	slices.SortStableFunc(out.List, func(a, b Upgrade) int {
		return cmp.Or(cmp.Compare(b.Score, a.Score), cmp.Compare(rich(a), rich(b)), strings.Compare(a.Group.Name(), b.Group.Name()))
	})
	return out
}

// isBest reports whether the episodes of s are those of a release that SeaDex
// has as the best, file by file.
func isBest(s *backup.Share, e seadex.Entry) bool {
	type file struct {
		name string
		size int64
	}
	in := make(map[file]bool)
	for _, r := range e.Releases {
		for _, f := range r.Files {
			if r.Best {
				in[file{strings.ToLower(path.Base(f.Name)), f.Size}] = true
			}
		}
	}
	same := 0
	for _, f := range s.Files() {
		if in[file{strings.ToLower(path.Base(f.Path)), f.Size}] {
			same++
		}
	}
	return same > 0 && 2*same >= len(s.Files())
}

// bestOf is the version that is the best of those that the backup has.
func bestOf(shares []*backup.Share, minutes int, read headers) (own *backup.Share, mine Made) {
	for _, s := range shares {
		if len(s.Files()) == 0 {
			continue
		}
		m := read.made(s)
		if own == nil || mine.clearlyWorse(m, minutes) || !m.clearlyWorse(mine, minutes) && m.richness(minutes, mine) > mine.richness(minutes, m) {
			own, mine = s, m
		}
	}
	return own, mine
}

// middle is the file in the middle, by size: neither an opening that was taken
// for an episode nor one of double length.
func middle(files []backup.File) backup.File {
	files = slices.Clone(files)
	slices.SortStableFunc(files, func(a, b backup.File) int { return cmp.Compare(a.Size, b.Size) })
	return files[len(files)/2]
}

// howMade tells how files, which are the episodes of a version, were made.
func howMade(files []backup.File) Made {
	f := middle(files)
	m := Made{Source: sourceOf(f.Path), Size: f.Size}
	for p := strings.Trim(f.Path, "/"); p != "" && p != "."; p = path.Dir(p) { // the closest that says it
		t := Release{Title: path.Base(p)}.Facts()
		m.Height, m.Codec = cmp.Or(m.Height, t.Height), cmp.Or(m.Codec, t.Codec)
	}
	return m
}

// offer tells how a release was made, unless it has less than half of the
// episodes that the backup has: a special, a volume.
func offer(r seadex.Release, episodes int) (Better, bool) {
	b := Better{Group: r.Group, Says: r.Says(), Hash: strings.ToLower(r.Hash), Target: r.Target(), Files: r.Files}
	files := make([]backup.File, len(r.Files))
	for i, f := range r.Files {
		files[i] = backup.File{Path: f.Name, Size: f.Size}
		b.Total += f.Size
	}
	files = backup.Regular(files)
	if len(files) == 0 || 2*len(files) < episodes {
		return b, false
	}
	b.Made = howMade(files)
	b.smaller.of = len(files)
	for _, f := range files {
		if h := (Release{Title: path.Base(f.Path)}).Facts().Height; h > 0 && h < b.Height && !inspect.SameSize(h, b.Height) {
			b.smaller.count++
			b.smaller.height = max(b.smaller.height, h)
		}
	}
	return b, true
}

// clearlyWorse reports whether anyone would rather have o: its picture is
// larger, it is from a BD and m isn't, or m was compressed until it shows and
// o wasn't as much. What the names don't say counts for m.
func (m Made) clearlyWorse(o Made, minutes int) bool {
	if m.Height > 0 && o.Height > 0 && !inspect.SameSize(m.Height, o.Height) {
		return m.Height < o.Height
	}
	if m.Source != Untold && m.Source != BD && o.Source == BD {
		return true
	}
	if o.Source != Untold && o.Source != BD && m.Source == BD {
		return false
	}
	mine := m.richness(minutes, o)
	o.Codec = cmp.Or(o.Codec, "AVC") // the one that needs the most bits
	return minutes > 0 && mine < inspect.Good && o.richness(minutes, m) >= clearly*mine
}

// richness is inspect.Richness going by the size of the file. Where the names
// don't tell, the picture is as large as that of o and the codec a good one.
func (m Made) richness(minutes int, o Made) float64 {
	if minutes <= 0 {
		return 0
	}
	return inspect.Richness(cmp.Or(m.Codec, "HEVC"), cmp.Or(m.Height, o.Height, 1080), inspect.VideoBitrate(m.Size, float64(minutes*60)))
}

// Gain says what there is to gain: "DVD → BD · 109.0 MiB → 687.2 MiB per ep.".
func (u Upgrade) Gain() string {
	var out []string
	o := u.To[0].Made
	if u.Mine.Height > 0 && o.Height > 0 && !inspect.SameSize(u.Mine.Height, o.Height) {
		out = append(out, strconv.Itoa(u.Mine.Height)+"p → "+strconv.Itoa(o.Height)+"p")
	}
	if u.Mine.Source != Untold && u.Mine.Source != o.Source && o.Source != Untold {
		out = append(out, strings.ToUpper(string(u.Mine.Source)+" → "+string(o.Source)))
	}
	if u.Mine.Codec != "" && o.Codec != "" && u.Mine.Codec != o.Codec && float64(o.Size) < clearly*float64(u.Mine.Size) { // the sizes alone wouldn't tell
		out = append(out, u.Mine.Codec+" → "+o.Codec)
	}
	size := transfer.FormatBytes(u.Mine.Size) + " → " + transfer.FormatBytes(o.Size)
	if len(u.Own.Files()) > 1 {
		size = i18n.F("%s per ep.", size)
	}
	return strings.Join(append(out, size), " · ")
}

// Label tells a release from the others: "★ hchcsen · 1080p HEVC · 38.6 GiB".
// The star is for SeaDex's best; others are "Alt".
func (b Better) Label() string {
	name := cmp.Or(b.Group, "?")
	if b.Best {
		name = "★ " + name
	} else {
		name += " (" + i18n.T("Alt##seadex") + ")"
	}
	out := []string{name}
	var how []string
	if b.Height > 0 {
		how = append(how, strconv.Itoa(b.Height)+"p")
	}
	if b.Codec != "" {
		how = append(how, b.Codec)
	}
	if len(how) > 0 {
		out = append(out, strings.Join(how, " "))
	}
	return strings.Join(append(out, transfer.FormatBytes(b.Total)), " · ")
}

// flaws are what SeaDex warns of that matters to who watches.
var flaws = map[string]i18n.Text{
	"Broken":             "something in it is broken",
	"Incomplete":         "incomplete",
	"YUV444P":            "few devices can play it (4:4:4)",
	"Deband Required":    "the player has to smooth its gradients (deband)",
	"Deband Recommended": "better with the player's deband filter",
}

// Flaws are what to know of a release before taking it: mostly the warnings
// that SeaDex has, and then its other tags.
func (b Better) Flaws() (out []string) {
	if s := b.smaller; s.count > 0 {
		out = append(out, i18n.F("%d of its %d episodes are %dp", s.count, s.of, s.height))
	}
	for _, tag := range slices.Sorted(maps.Keys(flaws)) {
		if slices.Contains(b.Tags, tag) {
			out = append(out, flaws[tag].String())
		}
	}
	for _, tag := range b.Tags {
		if _, told := flaws[tag]; !told {
			out = append(out, seadex.Tag(tag))
		}
	}
	return out
}

// Targets are what to compare to see the difference: the user's own version,
// and up to n of the better ones.
func (u Upgrade) Targets(n int) []string {
	out := []string{u.Own.Target()}
	for _, b := range u.To[:min(n, len(u.To))] {
		out = append(out, b.Target)
	}
	return out
}

// Summary says how the rest of the backup is.
func (u *Upgrades) Summary() string {
	out := []string{i18n.F("%d of the %d seasons in the backup have a clearly better release on SeaDex", len(u.List), u.Seasons)}
	switch {
	case u.Seasons == 0:
		return i18n.T("Nothing in the backup was recognised, so there is nothing to compare.")
	case len(u.List) == 0:
		out[0] = i18n.T("SeaDex has nothing clearly better than what is in the backup")
	}
	if u.Best > 0 {
		out = append(out, i18n.N(u.Best, "is the best there is", "are the best there is"))
	}
	if fine := u.Seasons - len(u.List) - u.Best - u.Unknown - u.Closed; fine > 0 {
		out = append(out, i18n.N(fine, "is fine as it is", "are fine as they are"))
	}
	if u.Closed > 0 {
		out = append(out, i18n.N(u.Closed, "is only better where an account is needed", "are only better where an account is needed"))
	}
	if u.Unknown > 0 {
		out = append(out, i18n.N(u.Unknown, "isn't on SeaDex", "aren't on SeaDex"))
	}
	return strings.Join(out, " · ")
}

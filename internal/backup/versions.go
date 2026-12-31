package backup

import (
	"cmp"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/player"
)

// Share is what one container has of a group.
type Share struct {
	Container string
	Release   string // what tells it from others: "[Group] [BD 1080p]"; "" when nothing does
	Episodes  []string
	Size      int64 // extras included

	files, extras []File
}

// Files are the videos of its episodes.
func (s *Share) Files() []File { return s.files }

// Extras is how many openings, menus, specials and such come with it.
func (s *Share) Extras() int { return len(s.extras) }

// Folder is where its episodes are inside the container, or "" if they are
// all over it.
func (s *Share) Folder() string {
	if len(s.files) == 0 {
		return ""
	}
	dir := path.Dir(s.files[0].Path)
	for _, f := range s.files {
		for dir != "." && !strings.HasPrefix(f.Path, dir+"/") {
			dir = path.Dir(dir)
		}
	}
	if dir == "." {
		return ""
	}
	return dir
}

// Target is what the rest of anicli calls it: its folder, or its file when it
// is a single one, as other films may be beside it.
func (s *Share) Target() string {
	if len(s.files) == 1 {
		return paths.FormatRemotePartialTarget(s.Container, s.files[0].Path)
	}
	return paths.FormatRemotePartialTarget(s.Container, s.Folder())
}

// Regular are the videos among files that aren't openings, menus or specials.
func Regular(files []File) []File {
	return slices.DeleteFunc(slices.Clone(files), func(f File) bool { return !player.IsVideo(f.Path) || isExtra(strings.Split(f.Path, "/")) })
}

// has are the episodes by what they are of the group, so that releases that
// name them differently compare: some number on from the season before, and
// the only film of an entry is that film whatever it is called.
func (s *Share) has(g *Group) []string {
	if g.Want == 1 && len(s.Episodes) == 1 {
		return []string{"1"}
	}
	nums := make([]int, len(s.Episodes))
	first := 0
	for i, e := range s.Episodes {
		n, err := strconv.Atoi(e)
		if err != nil {
			first = 0
			break
		}
		nums[i] = n
		if first == 0 || n < first {
			first = n
		}
	}
	out := slices.Clone(s.Episodes)
	for i, e := range out {
		switch {
		case first > g.Want && g.Want > 0:
			out[i] = strconv.Itoa(nums[i] - first + 1)
		case !reNumbered.MatchString(e):
			out[i] = cmp.Or(catalog.Normalize(e), e)
		}
	}
	return out
}

// reAfterLast is an extra numbered on from the episodes: "14 Especial".
var reAfterLast = regexp.MustCompile(`(?i)(?:^|\s)(\d{2,3})[\s-]+(?:especial|special|ova|oad|extra|b[oô]nus|sp)(?:$|[\s.])`)

// as is the episode that an extra would be, or "": where one release has 13
// episodes and "14 Especial", another has 14.
func (s *Share) as(extra File) string {
	name := reTags.ReplaceAllString(strings.ReplaceAll(path.Base(extra.Path), "_", " "), " ")
	m := reAfterLast.FindStringSubmatch(name)
	if m == nil {
		return ""
	}
	n, _ := strconv.Atoi(m[1])
	for _, e := range s.Episodes {
		if k, err := strconv.Atoi(e); err != nil || k >= n {
			return ""
		}
	}
	return strconv.Itoa(n)
}

// join adds what o, of the same container, has.
func (s *Share) join(o *Share) {
	for _, e := range o.Episodes {
		if !slices.Contains(s.Episodes, e) {
			s.Episodes = append(s.Episodes, e)
		}
	}
	s.Release = cmp.Or(s.Release, o.Release)
	s.Size += o.Size
	s.files = append(s.files, o.files...)
	s.extras = append(s.extras, o.extras...)
}

var (
	reTag     = regexp.MustCompile(`\[[^\]]+\]|\([^)]+\)|\{[^}]+\}`)
	reNotSaid = regexp.MustCompile(`^.(?:(?:19|20)\d{2}(?:\.\d)?|[0-9A-Fa-f]{8}|S\d+)?.$`) // a year, a checksum, a season
)

// release is what the names of the folder or of the files say of a release,
// which is in brackets.
func release(files []File) string {
	if len(files) == 0 {
		return ""
	}
	names := strings.Split(files[0].Path, "/")
	slices.Reverse(names) // the closest folder first, and the file at the end
	for _, n := range append(names[1:], strings.TrimSuffix(names[0], path.Ext(names[0]))) {
		tags := slices.DeleteFunc(reTag.FindAllString(n, -1), reNotSaid.MatchString)
		if len(tags) > 0 {
			return strings.Join(tags, " ")
		}
	}
	return ""
}

// Release is one of the versions the backup has of something. The same files
// may be in several containers.
type Release struct {
	*Share     // of the first container
	Containers []Container
}

// Versions is a season or a film that the backup has in different releases.
type Versions struct {
	Group    *Group
	Releases []Release // the biggest first
}

// Size is the space that all of them take.
func (v Versions) Size() (n int64) {
	for _, r := range v.Releases {
		n += r.Size * int64(len(r.Containers))
	}
	return n
}

type video struct {
	name string
	size int64
}

func (f File) video() video { return video{strings.ToLower(path.Base(f.Path)), f.Size} }

// known is f as other containers may have it: a copy that was made before it was
// renamed has the name that it had.
func (f File) known() []video {
	now, was := f.video(), File{Path: f.Was, Size: f.Size}.video()
	if f.Was == "" || was == now {
		return []video{now}
	}
	return []video{now, was}
}

// same reports whether f and o are copies of one file.
func (f File) same(o File) bool {
	return slices.ContainsFunc(f.known(), func(v video) bool { return slices.Contains(o.known(), v) })
}

// stem is its name without the extension. The tags stay: they may be all that
// tells an extra from another.
func (f File) stem() string {
	return strings.ToLower(strings.TrimSuffix(path.Base(f.Path), path.Ext(f.Path)))
}

// versions finds what is there in more than one release.
func (inv *Inventory) versions() []Versions {
	by := inv.byTarget()
	var out []Versions
	for _, g := range inv.Groups {
		var rels []Release
		for _, s := range g.Shares {
			if len(s.Episodes) == 0 {
				continue
			}
			at := slices.IndexFunc(rels, func(r Release) bool {
				return slices.ContainsFunc(r.files, func(f File) bool {
					return slices.ContainsFunc(s.files, f.same)
				})
			})
			if at < 0 {
				at = len(rels)
				rels = append(rels, Release{Share: s})
			}
			rels[at].Containers = append(rels[at].Containers, by[s.Container])
		}
		again := slices.DeleteFunc(slices.Clone(rels), func(r Release) bool {
			mine := r.has(g)
			return !slices.ContainsFunc(rels, func(o Release) bool {
				return o.Share != r.Share && slices.ContainsFunc(o.has(g), func(e string) bool { return slices.Contains(mine, e) })
			})
		})
		if len(again) > 1 {
			slices.SortStableFunc(again, func(a, b Release) int { return cmp.Compare(b.Size, a.Size) })
			out = append(out, Versions{g, again})
		}
	}
	slices.SortStableFunc(out, func(a, b Versions) int { return cmp.Compare(b.Size(), a.Size()) })
	return out
}

func (inv *Inventory) byTarget() map[string]Container {
	by := make(map[string]Container, len(inv.Containers))
	for _, c := range inv.Containers {
		by[c.Target] = c
	}
	return by
}

// Fate is what becomes of what a container has once it is deleted.
type Fate struct {
	Container Container // not Read when what is in it isn't known
	Changed   bool      // since it was read, that is why
	Seasons   []SeasonFate
	Extras    int      // openings, specials and such that are nowhere else
	Kept      int      // those of them that aren't lost
	KeptIn    []string // the containers that have them
	Other     int64    // the size of what isn't video, such as music
}

// SeasonFate is what becomes of a season, or a film.
type SeasonFate struct {
	Group *Group
	Has   int      // episodes in the container
	Lost  []string // those of them that are nowhere else, in no release
	In    []string // the containers that still have the others
	Other *Share   // the biggest other version that stays; nil when the very same files do
}

// Loses reports whether episodes go for good.
func (f Fate) Loses() bool {
	return slices.ContainsFunc(f.Seasons, func(s SeasonFate) bool { return len(s.Lost) > 0 })
}

// otherMatters is how much that isn't video is worth telling of: headers and
// a cover take less.
const otherMatters = 50 << 20

type index struct {
	once sync.Once
	in   map[video][]string // the containers that have each video, by all the names it is known by
}

func (inv *Inventory) videos() map[video][]string {
	inv.once.Do(func() {
		inv.in = make(map[video][]string)
		for _, c := range inv.Containers {
			for _, f := range c.Files {
				for _, v := range f.known() {
					inv.in[v] = append(inv.in[v], c.Target)
				}
			}
		}
	})
	return inv.in
}

func (c Container) notVideo() int64 {
	n := c.Size
	for _, f := range c.Files {
		n -= f.Size
	}
	return n
}

// After tells what becomes of each of the containers gone when they are all
// deleted: two copies of the same thing can't count on each other. What the
// ones in doubt have doesn't count as being there.
func (inv *Inventory) After(gone, doubt []string) []Fate {
	by, in := inv.byTarget(), inv.videos()
	stays := func(t string) bool { return !slices.Contains(gone, t) && !slices.Contains(doubt, t) }
	left := func(f File) (ts []string) { // the containers that still have this very file
		for _, v := range f.known() {
			for _, t := range in[v] {
				if stays(t) && !slices.Contains(ts, t) {
					ts = append(ts, t)
				}
			}
		}
		return ts
	}
	add := func(to []string, ts ...string) []string {
		for _, t := range ts {
			if !slices.Contains(to, t) {
				to = append(to, t)
			}
		}
		return to
	}
	instead := inv.replacements(stays)
	out := make([]Fate, len(gone))
	for i, target := range gone {
		f := &out[i]
		f.Container = by[target]
		if f.Container.Target = target; !f.Container.Read {
			continue
		}
		copied := true // other containers have all of its videos
		for _, g := range inv.Groups {
			at := slices.IndexFunc(g.Shares, func(s *Share) bool { return s.Container == target })
			if at < 0 {
				continue
			}
			s := g.Shares[at]
			rest := make(map[string][]string)   // episode -> the containers that still have it
			extras := make(map[string][]string) // the same of extras, by name: encoded again, they keep it
			var other *Share
			for _, o := range g.Shares {
				if !stays(o.Container) {
					continue
				}
				if len(o.Episodes) > 0 && (other == nil || o.Size > other.Size) {
					other = o
				}
				for _, e := range o.has(g) {
					rest[e] = append(rest[e], o.Container)
				}
				for _, x := range o.extras {
					extras[x.stem()] = append(extras[x.stem()], o.Container)
					if e := o.as(x); e != "" {
						rest[e] = append(rest[e], o.Container)
					}
				}
			}
			for _, x := range s.extras {
				ts := left(x)
				if len(ts) == 0 {
					copied = false
					ts = extras[x.stem()]
					if e := s.as(x); len(ts) == 0 && e != "" {
						ts = rest[e]
					}
				}
				if len(ts) == 0 {
					_, ts = instead(x)
				}
				if len(ts) == 0 {
					f.Extras++
				} else {
					f.Kept++
					f.KeptIn = add(f.KeptIn, ts...)
				}
			}
			if len(s.Episodes) == 0 {
				continue
			}
			sf, same := SeasonFate{Group: g, Has: len(s.Episodes)}, true
			for _, v := range s.files {
				ts := left(v)
				sf.In = add(sf.In, ts...)
				same = same && len(ts) > 0
			}
			if !same {
				copied = false
				sf.In = nil
				nums := numberOfEach(s.files)
				for j, e := range s.has(g) {
					ts := rest[e]
					for n := 0; n < len(nums) && len(ts) == 0; n++ {
						if nums[n] != s.Episodes[j] {
							continue
						}
						var now video
						if now, ts = instead(s.files[n]); len(ts) > 0 && other == nil {
							other = inv.shareWith(now, ts[0]) // it goes by another season there
						}
					}
					if len(ts) == 0 {
						sf.Lost = append(sf.Lost, s.Episodes[j])
					}
					sf.In = add(sf.In, ts...)
				}
				if len(sf.In) > 0 {
					sf.Other = other
				}
			}
			f.Seasons = append(f.Seasons, sf)
		}
		if f.Other = f.Container.notVideo(); f.Other < otherMatters {
			f.Other = 0
		}
		if copied && slices.ContainsFunc(f.Seasons, func(s SeasonFate) bool {
			return slices.ContainsFunc(s.In, func(t string) bool { d := by[t].notVideo() - f.Other; return -1<<20 < d && d < 1<<20 })
		}) {
			f.Other = 0 // a copy has it too
		}
	}
	return out
}

// Look tells how containers are at this moment, by their targets. It leaves
// out those that aren't there and those it can't see.
type Look func(targets []string) map[string]archive.RemoteEntry

// sure has ask answered without counting on a container that isn't as it was
// when it was read: another device may have deleted it since. Those are in
// doubt. ask returns the containers that its answer counts on.
func (inv *Inventory) sure(look Look, ask func(doubt []string) (in []string)) (doubt []string) {
	by, checked := inv.byTarget(), make(map[string]bool)
	for {
		var todo []string
		for _, t := range ask(doubt) {
			if !checked[t] {
				checked[t] = true
				todo = append(todo, t)
			}
		}
		if len(todo) == 0 {
			return doubt
		}
		now := look(todo)
		for _, t := range todo {
			if e, ok := now[t]; !ok || signature(e) != by[t].sign {
				doubt = append(doubt, t)
			}
		}
	}
}

// Fates is After for containers as they are now, counting only on others that
// are still there. It also returns those it could have counted on if they
// were as when they were read.
func (inv *Inventory) Fates(gone []archive.RemoteEntry, look Look) (fates []Fate, doubt []string) {
	targets := make([]string, len(gone))
	for i, e := range gone {
		targets[i] = e.RemotePath
	}
	doubt = inv.sure(look, func(doubt []string) (in []string) {
		fates = inv.After(targets, doubt)
		for _, f := range fates {
			for _, s := range f.Seasons {
				in = append(in, s.In...)
			}
			in = append(in, f.KeptIn...)
		}
		return in
	})
	for i := range fates {
		if c := fates[i].Container; c.Read && signature(gone[i]) != c.sign {
			c.Read, c.Files = false, nil
			fates[i] = Fate{Container: c, Changed: true}
		}
	}
	return fates, doubt
}

// Loose is something that isn't in the backup, such as a folder on this
// device, as if it were a container of it, for Identify to compare.
func Loose(e archive.RemoteEntry, videos []File) Container {
	return Container{Target: e.RemotePath, Name: e.Name, Size: e.Size, Files: videos, Read: true, sign: signature(e)}
}

// Drop is the inventory without some containers, that were just deleted.
func (inv *Inventory) Drop(gone []string) *Inventory {
	out := &Inventory{Warning: inv.Warning}
	for _, c := range inv.Containers {
		if !slices.Contains(gone, c.Target) {
			out.Containers = append(out.Containers, c)
		}
	}
	for _, g := range inv.Groups {
		k := *g
		k.Shares, k.Containers, k.Episodes, k.Extras, k.Size = nil, nil, nil, 0, 0
		for _, s := range g.Shares {
			if slices.Contains(gone, s.Container) {
				continue
			}
			k.Shares, k.Containers = append(k.Shares, s), append(k.Containers, s.Container)
			for _, e := range s.Episodes {
				if !slices.Contains(k.Episodes, e) {
					k.Episodes = append(k.Episodes, e)
				}
			}
			k.Extras += len(s.extras)
			k.Size += s.Size
		}
		if len(k.Shares) > 0 {
			out.Groups = append(out.Groups, &k)
		}
	}
	return out
}

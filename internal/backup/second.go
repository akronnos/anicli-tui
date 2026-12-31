package backup

import (
	"cmp"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"anicli-tui/internal/archive"
)

// Second tells how much of the backup is at the second place too.
type Second struct {
	Root string
	At   time.Time // when it was looked at; zero if it never was
	Have int       // containers that are there
	Size int64     // that they take
	// Lacks are those that aren't, or are there otherwise: first those of the
	// anime that the user rated best, then the smaller ones.
	Lacks []Lacking
	Need  int64 // what is to be copied of them
	// Damaged are those that a check found something wrong with, in the backup
	// or at the second place.
	Damaged []Damage
	// Videos are those that were damaged before they came into a container: it is
	// whole, but they have to be merged or downloaded again.
	Videos []DamagedVideo
}

// Lacking is a container that the second place doesn't have as it is.
type Lacking struct {
	Container
	Anime string
	Score int   // the user's, 0 if there is none
	Need  int64 // what is to be copied of it
	Old   bool  // another version of it, or a part of it, is there
}

// Damage is a container with something wrong.
type Damage struct {
	Container
	Defect string
	Second bool // it is the one at the second place
}

// DamagedVideo is a video that a check found something wrong with.
type DamagedVideo struct {
	Container
	Video archive.BadVideo
}

var reSign = regexp.MustCompile(`(.+?)\|(-?\d+)\|(\d+)\|`)

// entry is c as the listing told of it, with its parts.
func (c Container) entry() (e archive.RemoteEntry, ok bool) {
	for i, f := range reSign.FindAllStringSubmatch(c.sign, -1) {
		mod, _ := strconv.ParseInt(f[2], 10, 64)
		size, _ := strconv.ParseInt(f[3], 10, 64)
		one := archive.RemoteEntry{Name: path.Base(f[1]), RemotePath: f[1], Size: size, ModTime: time.Unix(mod, 0), IsArchive: true}
		if i == 0 {
			e, ok = one, true
		} else {
			e.Parts = append(e.Parts, one)
		}
	}
	return e, ok
}

// Arrived tells f when each file of the container got where it is, and how
// large it is.
func (c Container) Arrived(f func(at time.Time, size int64)) {
	if e, ok := c.entry(); ok {
		for _, one := range append([]archive.RemoteEntry{e}, e.Parts...) {
			f(one.ModTime, one.Size)
		}
	}
}

// Second compares the backup with the second place at root, as it was when it
// was last looked at.
func (r *Report) Second(root string) *Second {
	s := &Second{Root: strings.TrimSpace(root)}
	place := archive.KnownSecond(root)
	if place != nil {
		s.At = place.At
	}
	type known struct {
		anime       string
		score, best int // of what is in the container, or of anything of its anime
	}
	of := make(map[string]*known)
	for _, g := range r.inv.Groups {
		for _, t := range g.Containers {
			if of[t] == nil {
				of[t] = &known{anime: path.Base(g.Anime)}
			}
			of[t].best = max(of[t].best, r.scores[strings.ToLower(g.Anime)])
		}
	}
	for _, it := range r.items { // all of the user's list, whatever the report is about
		if it.In == nil {
			continue
		}
		for _, t := range it.In.Containers {
			if k := of[t]; k != nil {
				k.score = max(k.score, it.ListStatus.Score)
			}
		}
	}
	checked := archive.CheckedFiles()
	for _, c := range r.inv.Containers {
		e, ok := c.entry()
		if !ok {
			continue
		}
		files := append([]archive.RemoteEntry{e}, e.Parts...)
		var videos []archive.BadVideo
		for _, f := range files {
			was, _ := checked(f)
			videos = append(videos, was.Videos...)
		}
		if c.Read { // else what it has isn't known
			videos = archive.StillThere(videos, func(yield func(string, int64) bool) {
				for _, f := range c.Files {
					if !yield(f.Path, f.Size) {
						return
					}
				}
			})
		}
		for _, v := range videos {
			s.Videos = append(s.Videos, DamagedVideo{c, v})
		}
		for _, f := range files {
			if was, _ := checked(f); was.Defect != "" {
				s.Damaged = append(s.Damaged, Damage{Container: c, Defect: was.Defect})
				break
			}
		}
		lacks := files
		if place != nil {
			lacks = place.Lacks(e)
			for _, f := range place.Of(e) {
				if was, _ := checked(f); was.Defect != "" {
					s.Damaged = append(s.Damaged, Damage{Container: c, Defect: was.Defect, Second: true})
					break
				}
			}
		}
		if len(lacks) == 0 {
			s.Have++
			s.Size += c.Size
			continue
		}
		l := Lacking{Container: c, Old: place != nil && len(place.Of(e)) > 0}
		if k := of[c.Target]; k != nil {
			l.Anime, l.Score = k.anime, cmp.Or(k.score, k.best)
		}
		for _, f := range lacks {
			l.Need += f.Size
		}
		s.Need += l.Need
		s.Lacks = append(s.Lacks, l)
	}
	slices.SortStableFunc(s.Lacks, func(a, b Lacking) int {
		return cmp.Or(cmp.Compare(b.Score, a.Score), cmp.Compare(a.Need, b.Need), cmp.Compare(a.Target, b.Target))
	})
	return s
}

// Targets are the containers that a second copy lacks, in the order in which
// they are best copied.
func (s *Second) Targets() []string {
	out := make([]string, len(s.Lacks))
	for i, l := range s.Lacks {
		out[i] = l.Target
	}
	return out
}

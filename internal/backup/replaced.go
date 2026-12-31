package backup

import (
	"encoding/json"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"anicli-tui/internal/config"
	"anicli-tui/internal/filelock"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/mux"
	"anicli-tui/internal/transfer"
)

// A merge takes the old episodes out of the container that it goes to. The same
// files may be in others, which it leaves alone, and by their names they may look
// like something else: the audio told that a "10.5" was the new one's "S00E01". So
// what took the place of what is kept, by name and size, wherever each is.

type keptReplaced struct {
	Old     string `json:"old"`
	OldSize int64  `json:"old_size"`
	New     string `json:"new"`
	NewSize int64  `json:"new_size"`
}

func (k keptReplaced) old() video { return File{Path: k.Old, Size: k.OldSize}.video() }

func replacedFile() string { return filepath.Join(config.DataDir(), "replaced.json") }

var replacedMu sync.Mutex

func loadReplaced() (all []keptReplaced) {
	if raw, err := os.ReadFile(replacedFile()); err != nil || json.Unmarshal(raw, &all) != nil {
		return nil
	}
	return all
}

// NoteReplaced keeps what a merge took the place of. Without it, deleting an old
// copy would warn of more than it should, so not being able to is no error.
func NoteReplaced(rs []mux.Replaced) {
	if len(rs) == 0 || os.MkdirAll(config.DataDir(), 0o700) != nil {
		return
	}
	replacedMu.Lock()
	defer replacedMu.Unlock()
	for range 50 { // another aniCLI is at it for a moment
		lk, held, err := filelock.Try(replacedFile() + ".lock")
		if held {
			defer lk.Release()
		}
		if held || err != nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	all := loadReplaced()
	for _, r := range rs {
		k := keptReplaced{path.Base(r.Old.Path), r.Old.Size, path.Base(r.New.Path), r.New.Size}
		all = slices.DeleteFunc(all, func(o keptReplaced) bool { return o.old() == k.old() })
		all = append(all, k)
	}
	if raw, err := json.Marshal(all); err == nil {
		_ = config.WriteFileSecure(replacedFile(), raw)
	}
}

// replacements finds the containers that have what merges put in the place of a
// file, and which one that is. It is asked for what would be lost otherwise, and
// only then reads what there is to know, which another merge may just have added to.
func (inv *Inventory) replacements(stays func(target string) bool) func(File) (now video, in []string) {
	newer := sync.OnceValue(func() map[video]video {
		out := make(map[video]video)
		for _, k := range loadReplaced() {
			out[k.old()] = File{Path: k.New, Size: k.NewSize}.video()
		}
		return out
	})
	return func(f File) (video, []string) {
		seen := make(map[video]bool)
		for _, was := range f.known() {
			seen[was] = true
			// What took its place may have been merged again since.
			for v, ok := newer()[was]; ok && !seen[v]; v, ok = newer()[v] {
				seen[v] = true
				var in []string
				for _, t := range inv.videos()[v] {
					if stays(t) && !slices.Contains(in, t) {
						in = append(in, t)
					}
				}
				if len(in) > 0 {
					return v, in
				}
			}
		}
		return video{}, nil
	}
}

// shareWith is what a container has of the season, or whatever it is, of a video.
func (inv *Inventory) shareWith(v video, target string) *Share {
	for _, g := range inv.Groups {
		for _, s := range g.Shares {
			if s.Container == target && slices.ContainsFunc(slices.Concat(s.files, s.extras), func(f File) bool { return slices.Contains(f.known(), v) }) {
				return s
			}
		}
	}
	return nil
}

// Leftover is a container that still has episodes that merges put better ones in
// the place of, in another container.
type Leftover struct {
	Container
	Old  int  // how many of its videos are such
	Only bool // it has nothing else that would be lost with it
}

// Leftovers finds those of rs, which tells what the merge took the place of. It
// finds none as long as the new episodes weren't read in the backup.
func (inv *Inventory) Leftovers(rs []mux.Replaced) (out []Leftover) {
	by, in := inv.byTarget(), inv.videos()
	old := make(map[string]map[video]bool)
	for _, r := range rs {
		was := File{Path: r.Old.Path, Size: r.Old.Size}.video()
		now := in[File{Path: r.New.Path, Size: r.New.Size}.video()]
		if len(now) == 0 {
			continue
		}
		for _, t := range in[was] {
			if slices.Contains(now, t) || by[t].Away {
				continue // where both are, the merge said so
			}
			if old[t] == nil {
				old[t] = make(map[video]bool)
			}
			old[t][was] = true
		}
	}
	var gone []string
	for t := range old {
		gone = append(gone, t)
	}
	slices.Sort(gone)
	for i, f := range inv.After(gone, nil) {
		out = append(out, Leftover{by[gone[i]], len(old[gone[i]]), !f.Loses() && f.Extras == 0 && f.Other == 0})
	}
	return out
}

// Spare are the targets of those that can go without losing anything, and the
// space that they take.
func Spare(ls []Leftover) (targets []string, size int64) {
	for _, l := range ls {
		if l.Only {
			targets, size = append(targets, l.Target), size+l.Size
		}
	}
	return targets, size
}

// LeftBehind says where the old episodes still are: in containers that can go, and
// in those that have something else. Either is "" when there is none.
func LeftBehind(ls []Leftover) (spare, others string) {
	var can, not []string
	for _, l := range ls {
		if name := strings.TrimSuffix(l.Target, ".tar.enc"); l.Only {
			can = append(can, name)
		} else {
			not = append(not, name)
		}
	}
	_, size := Spare(ls)
	switch in := i18n.And(can...); len(can) {
	case 0:
	case 1:
		spare = i18n.F("The old version is still in %s (%s).", in, transfer.FormatBytes(size))
	default:
		spare = i18n.F("The old version is still in %s (%s in all).", in, transfer.FormatBytes(size))
	}
	switch in := i18n.And(not...); len(not) {
	case 0:
	case 1:
		others = i18n.F("The old version is still in %s, which has other things too.", in)
	default:
		others = i18n.F("The old version is still in %s, which have other things too.", in)
	}
	return spare, others
}

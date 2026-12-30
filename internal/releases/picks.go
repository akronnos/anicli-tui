package releases

import (
	"cmp"
	"context"
	"slices"
	"strconv"
	"strings"

	"anicli-tui/internal/backup"
	"anicli-tui/internal/player"
	"anicli-tui/internal/seadex"
)

// Picks are the releases that SeaDex has for the anime with those MyAnimeList
// numbers, the best first. They come from what Upgrades keeps, and it is asked
// again when that is old. With an error, those that it wasn't told of are missing.
func Picks(ctx context.Context, mal []int64) (map[int64][]Better, error) {
	upgradesMu.Lock()
	defer upgradesMu.Unlock()
	known := loadNumbered()
	err := learn(ctx, mal, known, false)
	out := make(map[int64][]Better)
	missing := false
	for _, id := range mal {
		k := known[id]
		missing = missing || k.At.IsZero()
		for _, r := range k.SeaDex.Releases {
			out[id] = append(out[id], pickOf(r))
		}
		slices.SortStableFunc(out[id], func(a, b Better) int { return cmp.Compare(a.Place(), b.Place()) })
	}
	if !missing {
		err = nil
	}
	return out, err
}

// pickOf tells how a release was made, whatever it has.
func pickOf(r seadex.Release) Better {
	b, ok := offer(r, 0)
	if ok {
		return b
	}
	var files []backup.File // nothing but specials
	for _, f := range r.Files {
		if player.IsVideo(f.Name) {
			files = append(files, backup.File{Path: f.Name, Size: f.Size})
		}
	}
	if len(files) > 0 {
		b.Made = howMade(files)
	}
	return b
}

// Name is a title for a release of what, when no site told its own: "[Group] what
// (BD 1080p HEVC)".
func (b Better) Name(what string) string {
	var how []string
	if b.Source != Untold {
		how = append(how, strings.ToUpper(string(b.Source)))
	}
	if b.Height > 0 {
		how = append(how, strconv.Itoa(b.Height)+"p")
	}
	if b.Codec != "" {
		how = append(how, b.Codec)
	}
	out := what
	if b.Group != "" {
		out = "[" + b.Group + "] " + out
	}
	if len(how) > 0 {
		out += " (" + strings.Join(how, " ") + ")"
	}
	return out
}

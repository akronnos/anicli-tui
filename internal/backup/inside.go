package backup

import (
	"slices"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/crypto"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/transfer"
)

// Inside tells whether the videos that are to be deleted inside the container of
// idx are anywhere else, as the backup was when it was last read: "" if none of
// them is a video. loses is false only when all of them are.
func Inside(idx *archive.ArchiveIndex, gone []crypto.TarEntryMeta) (says string, loses bool) {
	return inside(idx, gone, Known())
}

func inside(idx *archive.ArchiveIndex, gone []crypto.TarEntryMeta, all []Container) (says string, loses bool) {
	videos := func(entries []crypto.TarEntryMeta) (out []File) {
		for _, e := range entries {
			if !e.IsDir && transfer.IsVideoFile(e.Path) {
				out = append(out, File{Path: e.Path, Size: e.Size, Was: e.Was})
			}
		}
		return out
	}
	going := videos(gone)
	if len(going) == 0 {
		return "", false
	}
	left := make(map[video]int)
	for _, f := range videos(idx.Entries) {
		left[f.video()]++
	}
	for _, f := range going {
		left[f.video()]--
	}
	for _, c := range all {
		if c.Target != idx.Target {
			for _, f := range c.Files {
				for _, v := range f.known() {
					left[v]++
				}
			}
		}
	}
	only := len(slices.DeleteFunc(slices.Clone(going), func(f File) bool {
		return slices.ContainsFunc(f.known(), func(v video) bool { return left[v] > 0 })
	}))
	switch {
	case only == 0:
		return i18n.Pick(len(going), "✓ The backup has this video somewhere else too.", "✓ The backup has these videos somewhere else too."), false
	case len(all) == 0:
		return i18n.T("? The backup wasn't read yet, so I don't know whether the videos are anywhere else."), true
	case only == len(going):
		return i18n.Pick(only, "✗ This video is nowhere else in the backup.", "✗ These videos are nowhere else in the backup."), true
	}
	return i18n.F("✗ %d of the %d videos are nowhere else in the backup.", only, len(going)), true
}

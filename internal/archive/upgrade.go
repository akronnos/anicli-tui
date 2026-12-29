package archive

import (
	"context"
	"path"
	"slices"
	"strings"

	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/crypto"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/transfer"
)

// Upgrade is Upload with IfExistsAdd for what takes the place of older, files
// that the container has. They are deleted inside it (changes.go) once what is
// new has arrived and was checked, so that it can be undone. If that fails,
// both are there, and the tracker says so.
func Upgrade(ctx context.Context, client *anitsu.Client, plan paths.Plan, opts transfer.StreamOptions, older []crypto.TarEntryMeta) (transfer.StreamResult, error) {
	return upload(ctx, client, plan, opts, IfExistsUpgrade, older)
}

// TakeOut is what is left of an Upgrade when container has all that is new
// already. It returns what to add to the message of that.
func TakeOut(ctx context.Context, container RemoteEntry, older []crypto.TarEntryMeta, opts transfer.StreamOptions, res *transfer.StreamResult) string {
	if len(older) == 0 {
		return ""
	}
	unlock, err := lockContainer(ctx, container.Place(), func() {
		opts.Tracker.SetStage(transfer.StageScanning, i18n.F("Waiting for another upload to %s to end…", container.Name))
	})
	if err != nil {
		notTakenOut(opts.Tracker, err)
		return ""
	}
	defer unlock()
	takeOut(ctx, container, older, opts, res)
	return saysTakenOut(*res)
}

func saysTakenOut(res transfer.StreamResult) string {
	if res.TakenOut == 0 {
		return ""
	}
	return i18n.F("; %d older version(s) taken out, and joining it frees %s", res.TakenOut, transfer.FormatBytes(res.Unused))
}

func notTakenOut(tracker *transfer.Tracker, err error) {
	tracker.Warn(i18n.F("The older versions are still in the container, next to the new ones: %s", err))
}

// without are those of older that aren't at the path of something that is sent:
// that one hides them by itself.
func without(older []crypto.TarEntryMeta, sent []paths.PlannedItem) []crypto.TarEntryMeta {
	at := make(map[string]bool)
	for _, it := range sent {
		at[entryKey(it.RelPath)] = true
	}
	return slices.DeleteFunc(slices.Clone(older), func(e crypto.TarEntryMeta) bool { return at[entryKey(e.Path)] })
}

// takeOut deletes older inside container, which is locked, and notes that in
// res.
func takeOut(ctx context.Context, container RemoteEntry, older []crypto.TarEntryMeta, opts transfer.StreamOptions, res *transfer.StreamResult) {
	if len(older) == 0 {
		return
	}
	opts.Tracker.SetActivity(i18n.F("Taking the older versions out of %s…", container.Name))
	defer opts.Tracker.ClearActivity("")
	edit := EditOptions{DeleteOptions: DeleteOptions{RcloneBin: opts.RcloneBin, RcloneFlags: opts.RcloneFlags}, Password: opts.Password}
	RefreshRemoteListings(ctx)
	now := find(ctx, []string{container.RemotePath}, edit.DeleteOptions, toChange, true)[0]
	err := now.Err
	var idx *ArchiveIndex
	if err == nil {
		idx, err = peekWithParts(ctx, container.RemotePath, PeekOptions{
			Password: opts.Password, RcloneBin: opts.RcloneBin, RcloneFlags: opts.RcloneFlags, KnownSize: now.Entry.Size,
		}, func() (RemoteEntry, error) { return now.Entry, nil })
	}
	var done *Edited
	n := 0
	if err == nil {
		var gone []string
		if gone, n = idx.outdated(older); n == 0 {
			return
		}
		if done, err = idx.planEdit(Edit{Delete: gone}, edit); err == nil {
			done, err = idx.edit(ctx, done, edit)
		}
	}
	if err != nil {
		notTakenOut(opts.Tracker, err)
		return
	}
	res.TakenOut, res.Unused = n, done.Index.Unused()
}

// outdated are the n files of older that the container still has as they were,
// as paths for an Edit: a folder where only a cover would be left goes whole.
func (idx *ArchiveIndex) outdated(older []crypto.TarEntryMeta) (gone []string, n int) {
	going := make(map[string]int64)
	for _, e := range older {
		going[entryKey(e.Path)] = e.Size
	}
	goes := func(e crypto.TarEntryMeta) bool {
		size, ok := going[entryKey(e.Path)]
		return ok && !e.IsDir && size == e.Size
	}
	stays := make(map[string]bool) // the folders that have something else
	for _, e := range idx.Entries {
		if e.IsDir || goes(e) || transfer.IsCoverName(path.Base(e.Path)) {
			continue
		}
		for d := path.Dir(entryKey(e.Path)); d != "." && !stays[d]; d = path.Dir(d) {
			stays[d] = true
		}
	}
	for _, e := range idx.Entries {
		if !goes(e) {
			continue
		}
		n++
		unit := e.Path
		for d := path.Dir(unit); d != "." && !stays[entryKey(d)]; d = path.Dir(d) {
			unit = d
		}
		if !slices.ContainsFunc(gone, func(p string) bool { return strings.EqualFold(p, unit) }) {
			gone = append(gone, unit)
		}
	}
	return gone, n
}

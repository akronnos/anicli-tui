package paths

import (
	"path"
	"strings"
)

// DebandNote ends the name of the folder of a release that the player should
// smooth the gradients of: nothing in its files tells that, and who watches it
// sees the folder.
const DebandNote = "[Deband]"

// Note adds DebandNote to the name of a folder, unless it is there.
func Note(folder string) string {
	folder = SafeName(folder)
	if noted(folder) {
		return folder
	}
	const longest = 150 // of SafeName
	if r := []rune(folder); len(r) > longest-len(DebandNote)-1 {
		folder = strings.TrimRight(string(r[:longest-len(DebandNote)-1]), " .")
	}
	return folder + " " + DebandNote
}

func noted(folder string) bool {
	return strings.HasSuffix(strings.ToLower(folder), strings.ToLower(DebandNote))
}

// Unnoted takes DebandNote off the name of a folder, and tells whether it was
// there.
func Unnoted(folder string) (string, bool) {
	if !noted(folder) {
		return folder, false
	}
	bare := strings.TrimRight(folder[:len(folder)-len(DebandNote)], " ._")
	return bare, bare != ""
}

// notedFolder is the folder in p whose name has the note, with those that it is
// in, or "".
func notedFolder(p string) string {
	segs := strings.Split(p, "/")
	for i, s := range segs[:len(segs)-1] {
		if noted(s) {
			return strings.Join(segs[:i+1], "/")
		}
	}
	return ""
}

// Settled puts the files of a release where some of it is already, as SeaDex may
// have changed its mind about it since, or didn't answer then: a folder without
// the note stays so, rather than have the release twice. has tells whether there
// is a file at a path.
func Settled(items []PlannedItem, has func(p string) bool) []PlannedItem {
	type found struct{ noted, plain bool }
	in := make(map[string]found)
	for _, it := range items {
		if dir := notedFolder(it.RelPath); it.Plain != "" && !in[dir].noted {
			in[dir] = found{has(it.RelPath), in[dir].plain || has(it.Plain)}
		}
	}
	out := items
	for i, it := range items {
		if at := in[notedFolder(it.RelPath)]; it.Plain == "" || at.noted || !at.plain {
			continue
		}
		if len(out) > 0 && &out[0] == &items[0] { // it isn't ours to change
			out = append([]PlannedItem(nil), items...)
		}
		out[i].RelPath, out[i].Plain = it.Plain, ""
	}
	return out
}

// Under puts it under the folder root, wherever it goes.
func (it *PlannedItem) Under(root string) {
	it.RelPath = path.Join(root, strings.TrimLeft(it.RelPath, "/"))
	if it.Plain != "" {
		it.Plain = path.Join(root, strings.TrimLeft(it.Plain, "/"))
	}
}

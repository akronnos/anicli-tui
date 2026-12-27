package archive

import (
	"context"
	"slices"
	"strconv"
	"strings"

	"anicli-tui/internal/i18n"
)

// Trash is what Google Drive keeps of what was deleted, for TrashDays or
// until it is emptied.
type Trash struct {
	Root  string // the remote, or the folder of a shared drive, that EmptyTrash empties it of
	Whole bool   // of a whole account: everything deleted from it, by whatever program
	Crypt bool   // the backup's files are there under names that rclone encrypted
	Files []RemoteEntry
}

// ErrNoTrash says that a remote has no trash that can be emptied from here.
var ErrNoTrash = i18n.Error("only Google Drive's trash can be emptied from here")

// Size is the space it takes.
func (t Trash) Size() (n int64) {
	for _, f := range t.Files {
		n += max(0, f.Size) // Google's own documents have none
	}
	return n
}

// trashedOnly has rclone see what is in the trash, and nothing else.
const trashedOnly = "--drive-trashed-only"

// ListTrash lists the trash that goes with a remote on Google Drive. Parts of
// a container are listed as files of their own: they were deleted as such.
func ListTrash(ctx context.Context, remote, rcloneBin string, rcloneFlags []string) (Trash, error) {
	at, ok := driveOf(ctx, remote, rcloneBin, rcloneFlags)
	if !ok {
		return Trash{}, ErrNoTrash
	}
	t := Trash{Root: at.target, Whole: !at.shared, Crypt: at.crypt}
	// Google empties the trash of a whole account at once. rclone goes through
	// that of a shared drive by itself, from the folder down.
	if t.Whole {
		t.Root, _, _ = splitRcloneRemoteSpec(t.Root)
	}
	return listTrash(ctx, t, rcloneBin, rcloneFlags)
}

func listTrash(ctx context.Context, t Trash, rcloneBin string, rcloneFlags []string) (Trash, error) {
	bin, err := resolveRcloneBin(rcloneBin)
	if err != nil {
		return t, err
	}
	// Not through the listing daemon: other flags would have it start over.
	flags := append(filterReadFlags(rcloneFlags), trashedOnly, "--files-only", "--no-mimetype", "--fast-list")
	items, err := listViaLsjson(ctx, bin, flags, t.Root, true)
	if err != nil {
		return t, err
	}
	t.Files = listedEntries(t.Root, items, ListOptions{IncludeAll: true})
	return t, nil
}

// ReadFlags are the rclone flags to read f with, a file of the trash. rclone
// goes by the path, which several files there may have; their sizes tell them
// apart.
func (t Trash) ReadFlags(f RemoteEntry, rcloneFlags []string) []string {
	flags := append(slices.Clone(rcloneFlags), trashedOnly)
	same := 0
	for _, o := range t.Files {
		if o.RemotePath == f.RemotePath {
			same++
		}
	}
	if same > 1 {
		size := strconv.FormatInt(f.Size, 10) + "B"
		flags = append(flags, "--include", "/"+escapeFilter.Replace(f.Name), "--min-size", size, "--max-size", size)
	}
	return flags
}

var escapeFilter = strings.NewReplacer(`\`, `\\`, `*`, `\*`, `?`, `\?`, `[`, `\[`, `]`, `\]`, `{`, `\{`, `}`, `\}`)

// EmptyTrash deletes for good what is in the trash that t was listed from. If
// something that isn't in t got there since, it leaves all as it is.
func EmptyTrash(ctx context.Context, t Trash, rcloneBin string, rcloneFlags []string) error {
	now, err := listTrash(ctx, t, rcloneBin, rcloneFlags)
	if err != nil {
		return err
	}
	seen := make(map[string]int, len(t.Files))
	for _, f := range t.Files {
		seen[signOf(f)]++
	}
	for _, f := range now.Files {
		if seen[signOf(f)]--; seen[signOf(f)] < 0 {
			return ErrChanged
		}
	}
	return runRcloneSimple(ctx, rcloneBin, rcloneFlags, "cleanup", t.Root)
}

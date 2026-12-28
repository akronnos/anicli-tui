package gdrive

import (
	"context"
	"path"
	"slices"
	"strings"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/config"
	"anicli-tui/internal/i18n"
)

// New is a remote that is to be made for the backup.
type New struct {
	Name   string
	Folder string // of the backup, in it
	Client Client
}

// FolderFor is the folder that a new remote gets unless told otherwise: that
// of the default one, as the backup's are alike.
func FolderFor(s config.Settings) string {
	if _, dir, ok := strings.Cut(s.DefaultRemote, ":"); ok && strings.Trim(dir, "/") != "" {
		return strings.Trim(dir, "/")
	}
	return "Animes"
}

// NameOf is the name that rclone has for the remote of target, or "" where it
// needs none, as for a folder of this device.
func NameOf(target string) string {
	name, _, ok := strings.Cut(target, ":")
	if !ok || strings.Contains(name, "/") {
		return ""
	}
	return name
}

// Whole is a remote as it was typed: one that rclone knows may come without its
// folder.
func Whole(typed, folder string, known []Remote) string {
	typed = strings.TrimSpace(typed)
	if slices.ContainsFunc(known, func(o Remote) bool { return o.Name == typed }) {
		return typed + ":" + folder
	}
	return typed
}

// Missing reports whether target is on a remote that isn't among those that
// rclone knows: the sync takes the list of the remotes to other devices, but not
// the access to them.
func Missing(target string, known []Remote) bool {
	name := NameOf(target)
	return name != "" && !slices.ContainsFunc(known, func(o Remote) bool { return o.Name == name })
}

// Suggest is what a remote that is to be made may be: the first of wanted that
// is missing here, or one more for the backup.
func Suggest(s config.Settings, known []Remote, wanted ...string) New {
	for _, r := range wanted {
		if Missing(r, known) {
			_, folder, _ := strings.Cut(r, ":")
			return New{Name: NameOf(r), Folder: folder}
		}
	}
	return New{Name: FreeName(known), Folder: FolderFor(s)}
}

// Target is where it has the backup, as rclone writes it.
func (n New) Target() string {
	return n.Name + ":" + strings.Trim(path.Clean("/"+strings.TrimSpace(n.Folder)), "/")
}

// Check tells beforehand what would keep it from being made, or from being
// part of the backup that s has.
func (n New) Check(s config.Settings, known []Remote) error {
	if err := CheckName(n.Name, known); err != nil {
		return err
	}
	return n.Join(&s)
}

// Join has s know that the backup is on it too, unless it does already, and keep
// its client for the next ones.
func (n New) Join(s *config.Settings) error {
	if !n.In(*s) {
		if err := s.AddRemote(n.Target()); err != nil {
			return err
		}
	}
	if n.Client != (Client{}) {
		s.GoogleClientID, s.GoogleClientSecret = n.Client.ID, n.Client.Secret
	}
	return nil
}

// In reports whether the backup that s has is on it already.
func (n New) In(s config.Settings) bool { return slices.Contains(s.Remotes(), n.Target()) }

// Doubts tells what may be wrong with it once it is made: that it doesn't
// answer, or that it is on the account of another, or "".
func (r Rclone) Doubts(ctx context.Context, n New, others []string) string {
	if err := r.Answers(ctx, n.Name); err != nil {
		return i18n.F("%s was made, but doesn't answer: %s", n.Name, err)
	}
	others = slices.DeleteFunc(slices.Clone(others), func(o string) bool { return NameOf(o) == n.Name })
	if twin := archive.Twin(ctx, n.Name+":", others, r.Bin, r.Flags); twin != "" {
		return i18n.F("%s seems to be on the same account as %s: their space doesn't add up. To use another account, take it off the backup and make one more", n.Name, twin)
	}
	return ""
}

// Choices are the clients that a new remote can have: the one that s keeps,
// those of the remotes that there are, and those whose files were downloaded,
// maybe to dirs.
func (r Rclone) Choices(ctx context.Context, s config.Settings, dirs ...string) []Known {
	var all []Known
	if c := (Client{s.GoogleClientID, s.GoogleClientSecret}); c.ID != "" {
		all = append(all, Known{Client: c})
	}
	all = append(all, r.Clients(ctx)...)
	return Distinct(append(all, Downloaded(dirs...)...))
}

// From says where a client is from.
func (k Known) From() string {
	switch {
	case k.Remote != "":
		return i18n.F("that of %s", k.Remote)
	case k.File != "":
		return i18n.T("downloaded##client")
	}
	return i18n.T("yours##client")
}

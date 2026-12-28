package config

import (
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"anicli-tui/internal/host"
	"anicli-tui/internal/i18n"
)

// Remotes returns the rclone folders that the backup is spread over, the
// default one first. Each has the same structure ("Letra F", ...).
func (s Settings) Remotes() []string {
	if s.DefaultRemote == "" {
		return cleanRemotes("", s.ExtraRemotes)
	}
	return append([]string{s.DefaultRemote}, cleanRemotes(s.DefaultRemote, s.ExtraRemotes)...)
}

// cleanRemotes drops from extra what is blank, repeated, or the same place
// as another in part.
func cleanRemotes(def string, extra []string) []string {
	var out []string
	for _, r := range extra {
		r = strings.TrimSpace(r)
		if r == "" || def != "" && overlap(def, r) || slices.ContainsFunc(out, func(o string) bool { return overlap(o, r) }) {
			continue
		}
		out = append(out, r)
	}
	return out
}

// overlap reports whether one folder is the other or is inside it.
func overlap(a, b string) bool {
	dir := func(p string) string {
		p = strings.TrimPrefix(p, ":local:") // which is this device too
		if strings.HasSuffix(p, ":") || strings.HasSuffix(p, "/") {
			return p
		}
		return p + "/"
	}
	a, b = dir(a), dir(b)
	return strings.HasPrefix(a, b) || strings.HasPrefix(b, a)
}

// AddRemote adds r to the remotes of the backup.
func (s *Settings) AddRemote(r string) error {
	r = strings.TrimSpace(r)
	name, _, isRemote := strings.Cut(strings.TrimPrefix(r, ":"), ":")
	if r == "" || (!isRemote || strings.Contains(name, "/")) && !strings.HasPrefix(r, "/") {
		return i18n.Error("enter it as remote:folder (e.g. gdrive2:Animes)")
	}
	for _, o := range s.Remotes() {
		switch {
		case o == r:
			return i18n.Errorf("%s is part of the backup already", r)
		case overlap(o, r):
			return i18n.Errorf("%s and %s are the same folder, or one is inside the other", r, o)
		}
	}
	if s.SecondCopy != "" && overlap(s.SecondCopy, r) {
		return i18n.Errorf("the second copy of the backup is in %s (second_copy)", s.SecondCopy)
	}
	if s.DefaultRemote == "" {
		s.DefaultRemote = r
		return nil
	}
	s.ExtraRemotes = append(slices.Clone(s.ExtraRemotes), r)
	return nil
}

// RemoveRemote takes r out of the backup's remotes; its files stay. Without
// the default one, the next takes its place.
func (s *Settings) RemoveRemote(r string) error {
	r = strings.TrimSpace(r)
	all := s.Remotes()
	i := slices.Index(all, r)
	if i < 0 {
		return i18n.Errorf("%s isn't part of the backup", r)
	}
	s.setRemotes(slices.Delete(all, i, i+1))
	return nil
}

// SetDefaultRemote makes r, one of the backup's remotes, the default.
func (s *Settings) SetDefaultRemote(r string) error {
	r = strings.TrimSpace(r)
	all := s.Remotes()
	i := slices.Index(all, r)
	if i < 0 {
		return i18n.Errorf("%s isn't part of the backup", r)
	}
	s.setRemotes(slices.Insert(slices.Delete(all, i, i+1), 0, r))
	return nil
}

// EditDefaultRemote is for a default remote that was typed: one that is part
// of the backup already changes places with the default, and any other
// replaces it.
func (s *Settings) EditDefaultRemote(r string) {
	r = strings.TrimSpace(r)
	if s.SetDefaultRemote(r) != nil {
		s.DefaultRemote = r
		*s = s.Clamped()
	}
}

func (s *Settings) setRemotes(all []string) {
	old := s.DefaultRemote
	s.DefaultRemote, s.ExtraRemotes = "", nil
	if len(all) > 0 {
		s.DefaultRemote, s.ExtraRemotes = all[0], slices.Clone(all[1:])
	}
	// The sync is kept in the default remote unless told otherwise. It stays
	// where it is, or the other devices would no longer find it.
	if old != "" && s.DefaultRemote != "" && old != s.DefaultRemote && (s.SyncRemote == "" || s.SyncRemote == old) {
		s.SyncRemote = SyncFolder(old)
	}
	if s.DefaultRemote != "" && s.SyncRemote == SyncFolder(s.DefaultRemote) {
		s.SyncRemote = ""
	}
}

// SetSecondCopy sets where the second copy of the backup goes, as it was typed:
// "" for nowhere.
func (s *Settings) SetSecondCopy(to string) error {
	to = TypedPath(to)
	name, _, isRemote := strings.Cut(strings.TrimPrefix(to, ":"), ":")
	if to != "" && (!isRemote || strings.Contains(name, "/")) && !strings.HasPrefix(to, "/") {
		return i18n.Error("enter a folder of this device (e.g. /mnt/d/Anime) or of a remote (remote:folder)")
	}
	if len(to) > 1 && !strings.HasSuffix(to, ":/") {
		to = strings.TrimRight(to, "/")
	}
	for _, r := range s.Remotes() {
		if to != "" && overlap(r, to) {
			return i18n.Errorf("%s is the backup's already: the second copy has to be somewhere else", r)
		}
	}
	s.SecondCopy = to
	return nil
}

// SecondCopyNote is what to know about where the second copy goes: that it would
// be lost together with the backup.
func (s Settings) SecondCopyNote() string {
	account := func(p string) string {
		name, _, _ := strings.Cut(p, ":")
		return name
	}
	for _, r := range s.Remotes() {
		if s.SecondCopy != "" && !strings.HasPrefix(s.SecondCopy, "/") && account(r) == account(s.SecondCopy) {
			return i18n.F("%s is of the same account as %s, of the backup: if something happens to it, both are gone.", s.SecondCopy, r)
		}
	}
	return ""
}

// TypedPath is the path that somebody typed or pasted: maybe in quotes, from
// their home folder or as Windows writes it.
func TypedPath(p string) string {
	p = fromWindows(strings.Trim(strings.TrimSpace(p), `"'`))
	if rest, ok := strings.CutPrefix(p, "~/"); ok {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, rest)
		}
	}
	return p
}

// fromWindows returns the folder that Linux has under WSL for one as Windows
// writes it, such as D:\Anime, and any other path as it is.
func fromWindows(p string) string {
	if len(p) < 2 || p[1] != ':' || len(p) > 2 && p[2] != '\\' && p[2] != '/' || !host.WSL() {
		return p
	}
	if c := p[0] | 0x20; c < 'a' || c > 'z' {
		return p
	}
	return path.Clean("/mnt/" + strings.ToLower(p[:1]) + "/" + strings.ReplaceAll(p[2:], `\`, "/"))
}

// SyncFolder is where the sync is with remote as the default one.
func SyncFolder(remote string) string {
	if strings.HasSuffix(remote, ":") {
		return remote + ".anicli"
	}
	return strings.TrimRight(remote, "/") + "/.anicli"
}

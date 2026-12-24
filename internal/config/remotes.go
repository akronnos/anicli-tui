package config

import (
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"anicli-tui/internal/host"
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
		return errors.New("informe como remoto:pasta (ex.: gdrive2:Animes)")
	}
	for _, o := range s.Remotes() {
		switch {
		case o == r:
			return fmt.Errorf("%s já faz parte do backup", r)
		case overlap(o, r):
			return fmt.Errorf("%s e %s são a mesma pasta, ou uma está dentro da outra", r, o)
		}
	}
	if s.SecondCopy != "" && overlap(s.SecondCopy, r) {
		return fmt.Errorf("em %s fica a segunda cópia do backup (second_copy)", s.SecondCopy)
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
		return fmt.Errorf("%s não faz parte do backup", r)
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
		return fmt.Errorf("%s não faz parte do backup", r)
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
		s.SyncRemote = syncFolder(old)
	}
	if s.DefaultRemote != "" && s.SyncRemote == syncFolder(s.DefaultRemote) {
		s.SyncRemote = ""
	}
}

// SetSecondCopy sets where the second copy of the backup goes, as it was typed:
// "" for nowhere.
func (s *Settings) SetSecondCopy(to string) error {
	to = fromWindows(strings.Trim(strings.TrimSpace(to), `"'`))
	if rest, ok := strings.CutPrefix(to, "~/"); ok {
		if home, err := os.UserHomeDir(); err == nil {
			to = filepath.Join(home, rest)
		}
	}
	name, _, isRemote := strings.Cut(strings.TrimPrefix(to, ":"), ":")
	if to != "" && (!isRemote || strings.Contains(name, "/")) && !strings.HasPrefix(to, "/") {
		return errors.New("informe uma pasta deste aparelho (ex.: /mnt/d/Anime) ou de um remoto (remoto:pasta)")
	}
	if len(to) > 1 && !strings.HasSuffix(to, ":/") {
		to = strings.TrimRight(to, "/")
	}
	for _, r := range s.Remotes() {
		if to != "" && overlap(r, to) {
			return fmt.Errorf("%s já é do backup: a segunda cópia precisa ficar em outro lugar", r)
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
			return fmt.Sprintf("%s é da mesma conta que %s, do backup: se algo acontecer com ela, vão os dois.", s.SecondCopy, r)
		}
	}
	return ""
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

// syncFolder is where the sync is with remote as the default one.
func syncFolder(remote string) string {
	if strings.HasSuffix(remote, ":") {
		return remote + ".anicli"
	}
	return strings.TrimRight(remote, "/") + "/.anicli"
}

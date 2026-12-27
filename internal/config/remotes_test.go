package config

import (
	"slices"
	"testing"
)

func TestBackupRemotes(t *testing.T) {
	var s Settings
	for _, r := range []string{"gdrive:Animes", " g2:Animes ", "/mnt/hd/Animes", ":local:/x"} {
		if err := s.AddRemote(r); err != nil {
			t.Fatal(err)
		}
	}
	want := func(remotes ...string) {
		t.Helper()
		if got := s.Remotes(); !slices.Equal(got, remotes) {
			t.Errorf("remotes = %q, want %q", got, remotes)
		}
		if got := s.Clamped().Remotes(); !slices.Equal(got, remotes) {
			t.Errorf("saved = %q, want %q", got, remotes)
		}
	}
	want("gdrive:Animes", "g2:Animes", "/mnt/hd/Animes", ":local:/x")
	for _, bad := range []string{"", "Animes", "Animes/x:y", "g2:Animes", "gdrive:", "gdrive:Animes/Letra A", "/mnt", ":local:/mnt/hd/Animes", "/x/y"} {
		if err := s.AddRemote(bad); err == nil {
			t.Errorf("added %q", bad)
		}
	}
	if err := s.AddRemote("gdrive:Animes2"); err != nil { // another folder, not one inside
		t.Error(err)
	}
	if err := s.SetDefaultRemote("/mnt/hd/Animes"); err != nil {
		t.Fatal(err)
	}
	want("/mnt/hd/Animes", "gdrive:Animes", "g2:Animes", ":local:/x", "gdrive:Animes2")
	if err := s.RemoveRemote("/mnt/hd/Animes"); err != nil {
		t.Fatal(err)
	}
	want("gdrive:Animes", "g2:Animes", ":local:/x", "gdrive:Animes2")
	if s.RemoveRemote("nothing:x") == nil || s.SetDefaultRemote("nothing:x") == nil {
		t.Error("changed a remote that isn't there")
	}
	// Typed as the default: a known one changes places, another replaces it.
	typed := s
	typed.EditDefaultRemote(" g2:Animes ")
	if got := typed.Remotes(); !slices.Equal(got, []string{"g2:Animes", "gdrive:Animes", ":local:/x", "gdrive:Animes2"}) {
		t.Errorf("typed a known one: %q", got)
	}
	typed.EditDefaultRemote("g3:Animes")
	if got := typed.Remotes(); !slices.Equal(got, []string{"g3:Animes", "gdrive:Animes", ":local:/x", "gdrive:Animes2"}) {
		t.Errorf("typed a new one: %q", got)
	}
	// The default one cleared by hand: another takes its place.
	s.DefaultRemote = ""
	if c := s.Clamped(); c.DefaultRemote != "g2:Animes" || !slices.Equal(c.ExtraRemotes, []string{":local:/x", "gdrive:Animes2"}) {
		t.Errorf("without a default: %q, %q", c.DefaultRemote, c.ExtraRemotes)
	}
}

// The second copy can't be a part of the backup, nor the backup one of it.
func TestSecondCopySetting(t *testing.T) {
	t.Setenv("HOME", "/home/me")
	t.Setenv("WSL_DISTRO_NAME", "Arch")
	s := Settings{DefaultRemote: "gdrive:Animes", ExtraRemotes: []string{"/mnt/hd/Animes", "g2:"}}
	for _, c := range []struct{ typed, want string }{
		{" /mnt/d/Anime/ ", "/mnt/d/Anime"},
		{`"D:\My animes"`, "/mnt/d/My animes"},
		{"e:/", "/mnt/e"},
		{"E:", "/mnt/e"},
		{"~/Second", "/home/me/Second"},
		{"other:Anime/", "other:Anime"},
		{"other:", "other:"},
		{":local:/x/", ":local:/x"},
		{"gdrive:Another", "gdrive:Another"},
		{"/", "/"},
		{"", ""},
	} {
		s := s
		if c.typed == "/" {
			s.ExtraRemotes = nil
		}
		if err := s.SetSecondCopy(c.typed); err != nil || s.SecondCopy != c.want || s.Clamped().SecondCopy != c.want {
			t.Errorf("typed %q: %q, %v, want %q", c.typed, s.SecondCopy, err, c.want)
		}
	}
	s.SecondCopy = "other:Anime"
	for _, bad := range []string{"Anime", "Anime/x:y", "gdrive:Animes", "gdrive:Animes/Letra A", "gdrive:", "/mnt/hd", `/mnt/hd/Animes/`, ":local:/mnt/hd/Animes", "g2:Any"} {
		if err := s.SetSecondCopy(bad); err == nil || s.SecondCopy != "other:Anime" {
			t.Errorf("typed %q: %q, %v", bad, s.SecondCopy, err)
		}
	}
	for _, r := range []string{"other:Anime", "other:Anime/Letra A", "other:"} {
		if err := s.AddRemote(r); err == nil {
			t.Errorf("%s was added to the backup, with its second copy there", r)
		}
	}
	for to, want := range map[string]bool{"other:Anime": false, "gdrive:Another": true, "/mnt/hd/Another": false, "": false} {
		s.SecondCopy = to
		if note := s.SecondCopyNote(); (note != "") != want {
			t.Errorf("of %q it says %q", to, note)
		}
	}
}

func TestSyncStaysWhereItIs(t *testing.T) {
	s := Settings{DefaultRemote: "gdrive:Animes", ExtraRemotes: []string{"g2:"}}
	step := func(change func(string) error, r, want string) {
		t.Helper()
		if err := change(r); err != nil {
			t.Fatal(err)
		}
		if s.SyncRemote != want {
			t.Errorf("after %s: sync in %q, want %q", r, s.SyncRemote, want)
		}
	}
	step(s.SetDefaultRemote, "g2:", "gdrive:Animes/.anicli")
	step(s.SetDefaultRemote, "gdrive:Animes", "") // back in the default
	step(s.RemoveRemote, "gdrive:Animes", "gdrive:Animes/.anicli")
	step(s.AddRemote, "g3:Animes", "gdrive:Animes/.anicli")
	s.SyncRemote = "other:sync" // chosen
	step(s.SetDefaultRemote, "g3:Animes", "other:sync")
	s.SyncRemote = "g3:Animes" // chosen, and the default: kept in its .anicli
	step(s.SetDefaultRemote, "g2:", "g3:Animes/.anicli")
	s.SyncRemote = ""
	step(s.SetDefaultRemote, "g3:Animes", "g2:.anicli")
}

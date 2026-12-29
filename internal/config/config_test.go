package config

import (
	"os"
	"reflect"
	"strings"
	"testing"
)

func TestSettingsPersistenceAndPasswordPrecedence(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("ANICLI_CONFIG_DIR", tmp)
	t.Setenv("ANICLI_DATA_DIR", tmp)
	t.Setenv(EnvPasswordVar, "")

	s := DefaultSettings()
	if !s.FFmpegSkipSameCodec {
		t.Fatalf("expected FFmpegSkipSameCodec default true")
	}
	s.DefaultRemote = "gdrive:Animes"
	s.DefaultPassword = "saved-default-pass"
	s.FFmpegSkipSameCodec = false
	s.FFmpegSkipCodecs = []string{"av1", "libaom-av2", "h266", "libvvenc", "av1"}
	s.Threads = 99 // should clamp to 16
	if err := Save(s); err != nil {
		t.Fatal(err)
	}

	info, err := os.Stat(SettingsPath())
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("settings perm = %o, want 0600", perm)
	}

	loaded, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Threads != 16 || loaded.DefaultRemote != "gdrive:Animes" || loaded.FFmpegSkipSameCodec {
		t.Fatalf("unexpected loaded settings: %+v", loaded)
	}
	wantSkip := []string{"AV1", "AV2", "H.266"}
	if strings.Join(loaded.FFmpegSkipCodecs, ",") != strings.Join(wantSkip, ",") {
		t.Fatalf("expected normalized deduplicated FFmpegSkipCodecs %v, got %v", wantSkip, loaded.FFmpegSkipCodecs)
	}

	// Legacy settings JSON without ffmpeg_skip_same_codec must inherit default true.
	if err := WriteFileSecure(SettingsPath(), []byte("{\"default_remote\":\"gdrive:ReZero\"}\n")); err != nil {
		t.Fatal(err)
	}
	legacyLoaded, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if !legacyLoaded.FFmpegSkipSameCodec {
		t.Fatalf("expected legacy config to default FFmpegSkipSameCodec=true")
	}

	// 1. Saved default password
	p, err := ResolvePassword(loaded, PasswordOptions{})
	if err != nil || p != "saved-default-pass" {
		t.Fatalf("expected default password, got (%q, %v)", p, err)
	}
	// 2. ENV var overrides default password
	t.Setenv(EnvPasswordVar, "env-secret")
	p, err = ResolvePassword(loaded, PasswordOptions{})
	if err != nil || p != "env-secret" {
		t.Fatalf("expected env password, got (%q, %v)", p, err)
	}
	// 3. Explicit override beats env
	p, err = ResolvePassword(loaded, PasswordOptions{Override: "modal-pass"})
	if err != nil || p != "modal-pass" {
		t.Fatalf("expected override password, got (%q, %v)", p, err)
	}
	// 4. Stdin beats everything
	p, err = ResolvePassword(loaded, PasswordOptions{
		FromStdin: true,
		Stdin:     strings.NewReader("stdin-secret\n"),
	})
	if err != nil || p != "stdin-secret" {
		t.Fatalf("expected stdin password, got (%q, %v)", p, err)
	}
}

func TestPlayerSettingsClamp(t *testing.T) {
	s := DefaultSettings()
	s.PlayerCmd = "  AUTO "
	s.PlayerBind = " 0.0.0.0 "
	s.PlayerPort = 70000
	c := s.Clamped()
	if c.PlayerCmd != "" || c.PlayerBind != "lan" || c.PlayerPort != 0 {
		t.Fatalf("unexpected clamp %q %q %d", c.PlayerCmd, c.PlayerBind, c.PlayerPort)
	}
	s.PlayerCmd = " mpv --fs "
	s.PlayerBind = "localhost"
	s.PlayerPort = 8899
	c = s.Clamped()
	if c.PlayerCmd != "mpv --fs" || c.PlayerBind != "" || c.PlayerPort != 8899 {
		t.Fatalf("unexpected clamp %q %q %d", c.PlayerCmd, c.PlayerBind, c.PlayerPort)
	}
	s.PlayerBind = "192.168.1.20"
	if c = s.Clamped(); c.PlayerBind != "192.168.1.20" {
		t.Fatalf("explicit bind address must be kept, got %q", c.PlayerBind)
	}

	for _, tc := range []struct{ ip, iface, wantIP, wantIface string }{
		{" 100.82.164.25 ", " tailscale0 ", "100.82.164.25", "tailscale0"},
		{"[fd7a::0001]", "", "fd7a::1", ""},
		{"Auto", "eth0", "", ""},
		{"wlan0", "", "", "wlan0"}, // an interface typed into the IP field
	} {
		s.PlayerShareIP, s.PlayerShareIface = tc.ip, tc.iface
		if c = s.Clamped(); c.PlayerShareIP != tc.wantIP || c.PlayerShareIface != tc.wantIface {
			t.Errorf("share ip %q/%q clamped to %q/%q, want %q/%q", tc.ip, tc.iface, c.PlayerShareIP, c.PlayerShareIface, tc.wantIP, tc.wantIface)
		}
	}
}

func TestOSTFormats(t *testing.T) {
	for in, want := range map[string]string{"": "", "all": "", " Both ": "", "FLAC": OSTFLAC, " mp3 ": OSTMP3} {
		if got, ok := ParseOSTFormat(in); got != want || !ok {
			t.Errorf("%q = %q, %v", in, got, ok)
		}
	}
	if got, ok := ParseOSTFormat("ogg"); got != "" || ok {
		t.Errorf("ogg = %q, %v", got, ok)
	}
	if s := (Settings{OSTFormat: "Flac "}).Clamped(); s.OSTFormat != OSTFLAC {
		t.Errorf("clamped to %q", s.OSTFormat)
	}
	if s := (Settings{OSTFormat: "?"}).Clamped(); s.OSTFormat != "" {
		t.Errorf("clamped to %q", s.OSTFormat)
	}
}

func TestCoverGraphicsValues(t *testing.T) {
	for in, want := range map[string]string{
		"": "auto", " AUTO ": "auto", "off": "off", "Sixel": "sixel",
		"iterm": "iterm2", "iterm2": "iterm2", "kitty": "kitty",
	} {
		if got, ok := NormalizeCoverGraphics(in); !ok || got != want {
			t.Errorf("NormalizeCoverGraphics(%q) = %q, %v; want %q", in, got, ok, want)
		}
	}
	for _, bad := range []string{"sixels", "on", "true", "blocks"} {
		if _, ok := NormalizeCoverGraphics(bad); ok {
			t.Errorf("NormalizeCoverGraphics(%q) must be rejected", bad)
		}
	}
	// Saved settings keep forced modes and drop auto and unknown values.
	for in, want := range map[string]string{"auto": "", "bogus": "", " Kitty ": "kitty", "off": "off", "iterm": "iterm2"} {
		s := DefaultSettings()
		s.CoverGraphics = in
		if got := s.Clamped().CoverGraphics; got != want {
			t.Errorf("Clamped cover_graphics %q = %q, want %q", in, got, want)
		}
	}
}

func TestMuxPresets(t *testing.T) {
	var s Settings
	dual, ok := s.FindMuxPreset(" DUAL ")
	if !ok || !dual.SameSource || len(s.AllMuxPresets()) != 1 {
		t.Fatalf("dual = %+v, %v", dual, ok)
	}
	if s.DeleteMuxPreset("dual") {
		t.Error("deleted the one that comes with the program")
	}

	// Saving over it replaces it in place, and deleting that brings it back.
	changed := dual
	changed.Audio.Default = "por"
	s.SetMuxPreset(MuxPreset{Name: "Subs only", Subs: MuxTracks{Langs: []string{"por"}}})
	before := s.MuxPresets
	s.SetMuxPreset(changed)
	if got, _ := s.FindMuxPreset("dual"); !got.Equal(changed) || got.Equal(dual) || len(s.AllMuxPresets()) != 2 || len(before) != 1 {
		t.Errorf("after saving: %+v", s.AllMuxPresets())
	}
	renamed := changed
	renamed.Name, renamed.Audio.Langs = "another container name", []string{"POR"}
	if !renamed.Equal(changed) {
		t.Error("the name and the case of a language make no difference to what a preset does")
	}
	if !s.DeleteMuxPreset("Dual") || !s.DeleteMuxPreset("subs only") || len(s.MuxPresets) != 0 {
		t.Errorf("left after deleting: %+v", s.MuxPresets)
	}
	if got, _ := s.FindMuxPreset("dual"); !got.Equal(dual) {
		t.Errorf("dual = %+v", got)
	}

	s.MuxPresets = []MuxPreset{{Name: " a "}, {Name: ""}, {Name: "A", SameSource: true}}
	if got := s.Clamped().MuxPresets; len(got) != 1 || got[0].Name != "a" || got[0].SameSource {
		t.Errorf("cleaned = %+v", got)
	}
}

// What was changed elsewhere since the settings were read stays.
func TestSaveChangesKeepsWhatOthersChanged(t *testing.T) {
	t.Setenv("ANICLI_CONFIG_DIR", t.TempDir())
	s := DefaultSettings()
	s.DefaultRemote, s.ExtraRemotes, s.FFmpegSkipCodecs = "main:", []string{"a:", "b:"}, []string{"av1"}
	s.MuxPresets = []MuxPreset{{Name: "x", Audio: MuxTracks{Langs: []string{"ja"}}}}
	if err := Save(s); err != nil {
		t.Fatal(err)
	}
	mine, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	was := mine.Clone()

	theirs := mine.Clone()
	theirs.MuxTag, theirs.PlayerPort, theirs.Sound, theirs.FFmpegSkipCodecs = "x", 4321, false, []string{"HEVC"}
	if err := Save(theirs); err != nil {
		t.Fatal(err)
	}
	mine.PlayerPort, mine.PlayerFirst = 1234, false
	mine.ExtraRemotes[1] = "c:" // in place
	mine.MuxPresets[0].Audio.Langs[0] = "en"
	got, err := SaveChanges(was, mine)
	if err != nil {
		t.Fatal(err)
	}
	want := theirs
	want.PlayerPort, want.PlayerFirst, want.ExtraRemotes, want.MuxPresets = 1234, false, mine.ExtraRemotes, mine.MuxPresets
	if file, err := Load(); err != nil || !reflect.DeepEqual(got.Clone(), want.Clone()) || !reflect.DeepEqual(file.Clone(), got.Clone()) {
		t.Errorf("saved %+v, %v\nwant %+v", file, err, want)
	}

	// Taking all out of a list counts as a change, and having none doesn't.
	was = got.Clone()
	got.ExtraRemotes = got.ExtraRemotes[:0]
	if got, err = SaveChanges(was, got); err != nil || len(got.ExtraRemotes) != 0 {
		t.Errorf("still has %q, %v", got.ExtraRemotes, err)
	}
	was = got.Clone()
	theirs = got.Clone()
	theirs.ExtraRemotes = []string{"d:"}
	if err := Save(theirs); err != nil {
		t.Fatal(err)
	}
	got.ExtraRemotes = []string{}
	if got, err = SaveChanges(was, got); err != nil || len(got.ExtraRemotes) != 1 {
		t.Errorf("a list that was empty before took the other one: %q, %v", got.ExtraRemotes, err)
	}

	// A file that can't be read is written anew.
	if err := os.WriteFile(SettingsPath(), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err = SaveChanges(got, got); err != nil {
		t.Fatal(err)
	}
	if file, err := Load(); err != nil || file.MuxTag != "x" || got.MuxTag != "x" {
		t.Errorf("tag %q, %v", file.MuxTag, err)
	}
}

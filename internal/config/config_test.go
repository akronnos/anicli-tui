package config

import (
	"os"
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

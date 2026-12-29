package cli

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"anicli-tui/internal/anitsu/anitsutest"
	"anicli-tui/internal/auth"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/config"
)

// The format of the OST is a setting and an option.
func TestOSTInOneFormat(t *testing.T) {
	for _, v := range []string{"ANICLI_CACHE_DIR", "ANICLI_CONFIG_DIR", "ANICLI_DATA_DIR"} {
		t.Setenv(v, t.TempDir())
	}
	cloud := anitsutest.Serve(t, map[string][]byte{
		"Animes/Letra S/Show/01.mkv":           make([]byte, 10),
		"OSTs/Animes/S/Show/Album/01.flac":     make([]byte, 8),
		"OSTs/Animes/S/Show/Album/MP3/01.mp3":  make([]byte, 2),
		"OSTs/Animes/S/Show/Album/MP3/Two.mp3": make([]byte, 2),
	})
	entries := []catalog.Entry{{Name: "Show", Path: "Animes/Letra S", Title: "Show"}}
	for _, err := range []error{
		config.Save(config.Settings{BaseURL: cloud.URL}), catalog.SaveCache(entries), catalog.SaveWorldsubCache(entries),
		auth.SaveSession(auth.Session{"access_token": "x", "expires_at": int64(4102444800)}),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	run := func(args ...string) (said string, err error) {
		t.Helper()
		said = printed(t, func() {
			root := NewRootCmd(nil)
			root.SilenceErrors, root.SilenceUsage = true, true
			root.SetArgs(args)
			err = root.ExecuteContext(t.Context())
		})
		return said, err
	}
	songs := func(args ...string) (songs []string) {
		t.Helper()
		out := t.TempDir()
		if _, err := run(append(args, "--no-covers", "-o", out, "Animes/Letra S/Show")...); err != nil {
			t.Errorf("%q: %v", args, err)
		}
		_ = filepath.WalkDir(out, func(p string, d os.DirEntry, err error) error {
			if err == nil && !d.IsDir() && filepath.Ext(p) != ".mkv" {
				songs = append(songs, filepath.Base(p))
			}
			return nil
		})
		slices.Sort(songs)
		return songs
	}
	shown := func() string {
		said, err := run("config", "show")
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(said, "\n") {
			if name, val, _ := strings.Cut(line, "="); strings.TrimSpace(name) == "ost_format" {
				return strings.TrimSpace(val)
			}
		}
		return "nothing"
	}

	all, flac, mp3 := []string{"01.flac", "01.mp3", "Two.mp3"}, []string{"01.flac", "Two.mp3"}, []string{"01.mp3", "Two.mp3"}
	for _, c := range []struct {
		set  string
		args []string
		want []string
	}{
		{"all", []string{"download"}, nil},
		{"all", []string{"download", "--ost"}, all},
		{"all", []string{"download", "--ost-format=flac"}, flac},
		{"flac", []string{"download"}, nil}, // it says how, not that it comes
		{"flac", []string{"download", "--ost"}, flac},
		{"flac", []string{"download", "--ost-format=all"}, all},
		{"flac", []string{"download", "--ost-format=mp3"}, mp3},
		{"flac", []string{"download", "--ost-format=mp3", "--no-ost"}, nil},
		{"mp3", []string{"remote", "extras"}, mp3},
		{"mp3", []string{"remote", "cover", "--ost-format=flac"}, flac},
	} {
		if _, err := run("config", "set", "ost_format", strings.ToUpper(c.set)); err != nil || shown() != c.set {
			t.Errorf("set %s: %v, and shows %s", c.set, err, shown())
		}
		if got := songs(c.args...); !slices.Equal(got, c.want) {
			t.Errorf("with %s, %q brings %q, want %q", c.set, c.args, got, c.want)
		}
	}
	for _, args := range [][]string{{"config", "set", "ost_format", "ogg"}, {"download", "--ost-format=ogg", "Animes/Letra S/Show"}, {"download", "--ost-format=", "Animes/Letra S/Show"}} {
		if _, err := run(args...); err == nil || !strings.Contains(err.Error(), "use all, flac, mp3") {
			t.Errorf("%q: %v", args, err)
		}
	}
	if shown() != "mp3" {
		t.Errorf("it was set to %s", shown())
	}
}

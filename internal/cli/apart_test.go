package cli

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/config"
)

// --per-entry makes a container for each anime: two folders of one go together, and
// don't take the place of each other, or have the second left out. What upload makes
// for each argument goes together only if it has the same name.
func TestPerEntryIsPerAnime(t *testing.T) {
	if _, err := exec.LookPath("rclone"); err != nil {
		t.Skip("rclone isn't available")
	}
	for _, v := range []string{"ANICLI_CACHE_DIR", "ANICLI_CONFIG_DIR", "ANICLI_DATA_DIR"} {
		t.Setenv(v, t.TempDir())
	}
	t.Setenv(config.EnvPasswordVar, "pw")
	entries := []catalog.Entry{{ID: 1, Name: "Show", Path: "Animes/Letra S", Title: "Show"}, {ID: 2, Name: "Other Side", Path: "Animes/Letra O", Title: "Other Side"}}
	if err := errors.Join(catalog.SaveCache(entries), catalog.SaveWorldsubCache(entries)); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	put := func(p string) string {
		p = filepath.Join(dir, p)
		if err := errors.Join(os.MkdirAll(filepath.Dir(p), 0o755), os.WriteFile(p, []byte(p), 0o600)); err != nil {
			t.Fatal(err)
		}
		return filepath.Dir(p)
	}
	s1, s2, other := put("Show/S1/01.mkv"), put("Show/S2/01.mkv"), put("Other Side/01.mkv")
	twin := put("copy/Other Side/02.mkv")
	film, film2 := put("Third Kind/Movie/01.mkv"), put("Fourth Wall/Movie/01.mkv") // folders that don't say of what
	list := filepath.Join(dir, "list.txt")
	if err := os.WriteFile(list, []byte("local:"+s1+"\nlocal:"+other+"\nlocal:"+s2+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		args []string
		want []string // of the remote: the files of each container
	}{
		{[]string{"stream", "local:" + film, "local:" + film2, "--per-entry"}, []string{"Fourth_Wall 1", "Third_Kind 1"}},
		{[]string{"stream", "--list", list, "--per-entry"}, []string{"Other_Side 1", "Show 2"}},
		{[]string{"stream", "--list", list}, []string{filepath.Base(dir) + " 3"}},
		{[]string{"upload", other, s1, twin, "--per-entry"}, []string{"Other_Side 2", "Show 1"}},
		{[]string{"upload", s1}, []string{"Show 1"}},
		{[]string{"stream", "local:" + s1, "local:" + s2}, []string{"Show 2"}},
		{[]string{"upload", s1, "-n", "Mine"}, []string{"Mine 1"}},
	} {
		for _, answer := range []string{"add", "replace", "skip"} {
			remote := t.TempDir()
			root := NewRootCmd(nil)
			root.SetArgs(append(slices.Clone(tc.args), "-r", remote, "--if-exists", answer))
			var err error
			printed(t, func() { err = root.ExecuteContext(t.Context()) })
			if err != nil {
				t.Fatalf("%q, %s: %v", tc.args, answer, err)
			}
			var got []string
			files, _ := filepath.Glob(filepath.Join(remote, "*", "*.tar.enc"))
			for _, f := range files {
				if strings.Contains(f, ".part") {
					continue
				}
				idx, err := archive.Peek(t.Context(), f, archive.PeekOptions{Password: "pw"})
				if err != nil {
					t.Fatal(err)
				}
				got = append(got, fmt.Sprintf("%s %d", strings.TrimSuffix(filepath.Base(f), ".tar.enc"), idx.TotalFiles))
			}
			if slices.Sort(got); !slices.Equal(got, tc.want) {
				t.Errorf("%q, %s: the remote has %q, want %q", tc.args, answer, got, tc.want)
			}
		}
	}
}

// Two containers of one anime, that nothing tells it of but what is in them, go to
// one without taking the place of each other.
func TestPerEntryOfContainers(t *testing.T) {
	if _, err := exec.LookPath("rclone"); err != nil {
		t.Skip("rclone isn't available")
	}
	for _, v := range []string{"ANICLI_CACHE_DIR", "ANICLI_CONFIG_DIR", "ANICLI_DATA_DIR"} {
		t.Setenv(v, t.TempDir())
	}
	t.Setenv(config.EnvPasswordVar, "pw")
	entries := []catalog.Entry{{ID: 1, Name: "Show", Path: "Animes/Letra S", Title: "Show"}}
	if err := errors.Join(catalog.SaveCache(entries), catalog.SaveWorldsubCache(entries)); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) {
		t.Helper()
		root := NewRootCmd(nil)
		root.SetArgs(args)
		var err error
		printed(t, func() { err = root.ExecuteContext(t.Context()) })
		if err != nil {
			t.Fatalf("%q: %v", args, err)
		}
	}
	from, to := t.TempDir(), t.TempDir()
	for name, file := range map[string]string{"AB1": "01.mkv", "CD2": "02.mkv"} {
		dir := filepath.Join(t.TempDir(), "Show")
		if err := errors.Join(os.Mkdir(dir, 0o755), os.WriteFile(filepath.Join(dir, file), []byte(file), 0o600)); err != nil {
			t.Fatal(err)
		}
		run("upload", dir, "-n", name, "-r", from, "--flat")
	}
	run("stream", "remote:"+from+"/AB1.tar.enc", "remote:"+from+"/CD2.tar.enc", "-r", to, "--per-entry", "--if-exists", "replace")
	idx, err := archive.Peek(t.Context(), filepath.Join(to, "Letra S", "Show.tar.enc"), archive.PeekOptions{Password: "pw"})
	if err != nil {
		t.Fatal(err)
	}
	if idx.TotalFiles != 2 {
		t.Errorf("%d files, want those of both", idx.TotalFiles)
	}
}

// Torrents tell their anime by what they are called.
func TestTorrentsApartByTitle(t *testing.T) {
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	if err := catalog.SaveCache([]catalog.Entry{{ID: 1, Name: "Sousou no Frieren", Path: "Animes/Letra S", Title: "Sousou no Frieren"}}); err != nil {
		t.Fatal(err)
	}
	torrent := func(name string) string {
		return fmt.Sprintf("d4:infod6:lengthi1e4:name%d:%s12:piece lengthi16384e6:pieces20:%see", len(name), name, strings.Repeat("x", 20))
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := map[string]string{"/a.torrent": "[G] Sousou no Frieren - 01 [1080p].mkv", "/b.torrent": "[G] Sousou no Frieren - 02 [1080p].mkv", "/c.torrent": "[G] New Thing - 01 [1080p].mkv"}[r.URL.Path]
		if name == "" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/x-bittorrent")
		_, _ = io.WriteString(w, torrent(name))
	}))
	defer srv.Close()
	at := func(p string) string { return "nyaa:" + srv.URL + p }
	var got []string
	for _, b := range apart(t.Context(), []string{at("/a.torrent"), at("/c.torrent"), at("/gone.torrent"), at("/b.torrent"), "Animes/Letra S/Sousou no Frieren"}, config.Settings{NyaaBaseURL: srv.URL}) {
		got = append(got, fmt.Sprintf("%s %d", b.Anime, len(b.Targets)))
	}
	if want := []string{"Sousou no Frieren 3", "New Thing 1", " 1"}; !slices.Equal(got, want) {
		t.Errorf("sorted as %q, want %q", got, want)
	}
}

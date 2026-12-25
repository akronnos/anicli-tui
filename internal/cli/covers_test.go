package cli

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"anicli-tui/internal/albums"
	"anicli-tui/internal/albums/albumstest"
	"anicli-tui/internal/anitsu/anitsutest"
	"anicli-tui/internal/auth"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/config"
)

// "covers" gives the albums of an OST theirs, on the cloud and on this device.
func TestCoversOfOSTs(t *testing.T) {
	for _, v := range []string{"ANICLI_CACHE_DIR", "ANICLI_CONFIG_DIR", "ANICLI_DATA_DIR"} {
		t.Setenv(v, t.TempDir())
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write([]byte("do anime"))
	}))
	defer srv.Close()
	albumstest.Serve(t, &albums.APIURL, map[string][]albumstest.Album{"Show": {{Artist: "Singer", Title: "Blue Sky - Single", Songs: 1, Date: "2020-01"}}})
	song := albumstest.MP3("TALB", "Blue Sky", "TPE1", "Singer")
	cloud := anitsutest.Serve(t, map[string][]byte{"OSTs/Animes/S/Show/Blue Sky/01.mp3": song})
	entries := []catalog.Entry{{Name: "Show", Path: "Animes/Letra S", Title: "Show", Image: srv.URL + "/show.jpg"}}
	for _, err := range []error{
		catalog.SaveCache(entries), catalog.SaveWorldsubCache(entries), config.Save(config.Settings{BaseURL: cloud.URL, DownloadDir: t.TempDir()}),
		auth.SaveSession(auth.Session{"access_token": "x", "expires_at": int64(4102444800)}),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	covers := func(args ...string) {
		t.Helper()
		cmd := newCoversCmd()
		cmd.SetArgs(args)
		cmd.SetContext(t.Context())
		if err := cmd.Execute(); err != nil {
			t.Errorf("%q: %v", args, err)
		}
	}
	read := func(p ...string) string {
		b, _ := os.ReadFile(filepath.Join(p...))
		return string(b)
	}
	dest := t.TempDir()
	covers("OSTs/Animes/S/Show", "-o", dest)
	if a, b := read(dest, "Show", "cover.jpg"), read(dest, "Show", "Blue Sky", "cover.jpg"); a != "do anime" || b != "Blue Sky - Single" {
		t.Errorf("of the cloud: %q and %q", a, b)
	}

	home := t.TempDir()
	album := filepath.Join(home, "Show", "OST", "Blue Sky")
	if err := os.MkdirAll(album, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(album, "01.mp3"), song, 0o644); err != nil {
		t.Fatal(err)
	}
	covers("local:"+filepath.Join(home, "Show"), "-o", dest)
	if got := read(album, "cover.jpg"); got != "Blue Sky - Single" {
		t.Errorf("on this device: %q", got)
	}
	if got := read(home, "Show", "cover.jpg"); strings.Contains(got, "Sky") {
		t.Errorf("the anime got %q", got)
	}
}

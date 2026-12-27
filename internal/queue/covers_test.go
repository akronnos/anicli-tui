package queue

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"anicli-tui/internal/albums"
	"anicli-tui/internal/albums/albumstest"
	"anicli-tui/internal/anitsu/anitsutest"
	"anicli-tui/internal/auth"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/config"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/transfer"
)

// "Covers only" of an OST of the cloud needs a session to see its albums, and
// goes without them when there is none.
func TestRunCoversOfOSTs(t *testing.T) {
	for _, v := range []string{"ANICLI_CACHE_DIR", "ANICLI_CONFIG_DIR", "ANICLI_DATA_DIR"} {
		t.Setenv(v, t.TempDir())
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write([]byte("do anime"))
	}))
	defer srv.Close()
	albumstest.Serve(t, &albums.APIURL, map[string][]albumstest.Album{"Show": {{Artist: "Singer", Title: "Blue Sky - Single", Songs: 1, Date: "2020-01"}}})
	const album = "OSTs/Animes/S/Show/2020.01.01 - Show OP - Blue Sky (ABC-1)"
	cloud := anitsutest.Serve(t, map[string][]byte{album + "/01.mp3": albumstest.MP3("TALB", "Blue Sky", "TPE1", "Singer")})
	env := Env{Settings: config.Settings{BaseURL: cloud.URL}, Catalog: []catalog.Entry{{Name: "Show", Path: "Animes/Letra S", Title: "Show", Image: srv.URL + "/show.jpg"}}}
	run := func() (dest, said string) {
		t.Helper()
		dest = t.TempDir()
		tr := transfer.NewTracker("", nil)
		if err := Run(context.Background(), Job{Kind: Covers, Targets: []string{"OSTs/Animes/S/Show"}, DestDir: dest}, env, tr); err != nil {
			t.Fatal(err)
		}
		if b, err := os.ReadFile(filepath.Join(dest, "Show", "cover.jpg")); string(b) != "do anime" {
			t.Errorf("the anime's cover: %q %v", b, err)
		}
		if n := tr.Snapshot().TotalBytes; n != 0 { // or it would end at 0%
			t.Errorf("counted %d covers as bytes", n)
		}
		return dest, tr.Snapshot().Message
	}
	if dest, said := run(); said != "1 cover(s) saved in "+dest {
		t.Errorf("without a session: %s", said)
	}
	if err := auth.SaveSession(auth.Session{"access_token": "x", "expires_at": int64(4102444800)}); err != nil {
		t.Fatal(err)
	}
	dest, said := run()
	if said != "2 cover(s) saved in "+dest {
		t.Errorf("said %q", said)
	}
	if b, err := os.ReadFile(filepath.Join(dest, "Show", filepath.Base(album), "cover.jpg")); string(b) != "Blue Sky - Single" {
		t.Errorf("the album's cover: %q %v", b, err)
	}
	// An album that has one is done, not failed.
	tr := transfer.NewTracker("", nil)
	mine := filepath.Join(t.TempDir(), "Show", "OST")
	if err := errors.Join(os.MkdirAll(mine, 0o755), os.WriteFile(filepath.Join(mine, "01.mp3"), nil, 0o644), os.WriteFile(filepath.Join(mine, "photo.png"), nil, 0o644)); err != nil {
		t.Fatal(err)
	}
	if err := Run(context.Background(), Job{Kind: Covers, Targets: []string{paths.FormatLocalTarget(mine)}, DestDir: dest}, env, tr); err != nil || tr.Snapshot().Message != "Nothing to save: the albums have covers already" {
		t.Errorf("%v, said %q", err, tr.Snapshot().Message)
	}
}

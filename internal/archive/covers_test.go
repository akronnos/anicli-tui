package archive_test

import (
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/seasons"
	"anicli-tui/internal/seasons/seasonstest"
)

// What is restored gets the covers of its seasons, and keeps those that the
// container has.
func TestRestoreGivesEachSeasonItsCover(t *testing.T) {
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write([]byte(r.URL.Path))
	}))
	defer srv.Close()
	seasonstest.Serve(t, &seasons.APIURL, func(id int64) string { return fmt.Sprintf("%s/%d.png", srv.URL, id) })
	year := int64(2007)
	cat := []catalog.Entry{{ID: 2, MALID: 2167, Name: "CLANNAD", Path: "Animes/Letra C", Title: "Clannad", Image: srv.URL + "/clannad.jpg", Year: &year}}

	path := filepath.Join(t.TempDir(), "CLANNAD.tar.enc")
	want := map[string]string{
		"CLANNAD/[2007] CLANNAD/01.mkv":     "um",
		"CLANNAD/[2007] CLANNAD/cover.jpg":  "do backup",
		"CLANNAD/CLANNAD After Story/1.mkv": "dois",
		"CLANNAD/CLANNAD Movie/1.mkv":       "três",
	}
	files, order := map[string][]byte{}, []string{}
	for p, data := range want {
		files[p], order = []byte(data), append(order, p)
	}
	buildTestArchiveFile(t, path, partsPass, files, order)
	want["CLANNAD/cover.jpg"] = "/clannad.jpg"
	want["CLANNAD/CLANNAD After Story/cover.png"] = "/4181.png"
	want["CLANNAD/CLANNAD Movie/cover.png"] = "/1723.png"
	opts := archive.RestoreOptions{DestDir: t.TempDir(), Password: partsPass, IncludeCovers: true, Catalog: cat}
	for _, own := range []string{"", "CLANNAD/CLANNAD Movie/cover.png"} { // the second time, one of the user's own is there
		if own != "" {
			want[own] = "minha"
			if err := os.WriteFile(filepath.Join(opts.DestDir, filepath.FromSlash(own)), []byte("minha"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := archive.Restore(t.Context(), path, opts); err != nil {
			t.Fatal(err)
		}
		if got := readTree(t, opts.DestDir); !maps.Equal(got, want) {
			t.Errorf("restored %q", got)
		}
	}
}

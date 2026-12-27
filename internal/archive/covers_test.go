package archive_test

import (
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"anicli-tui/internal/albums"
	"anicli-tui/internal/albums/albumstest"
	"anicli-tui/internal/anitsu/anitsutest"
	"anicli-tui/internal/archive"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/paths"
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
		"CLANNAD/[2007] CLANNAD/01.mkv":     "one",
		"CLANNAD/[2007] CLANNAD/cover.jpg":  "of the backup",
		"CLANNAD/CLANNAD After Story/1.mkv": "two",
		"CLANNAD/CLANNAD Movie/1.mkv":       "three",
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
			want[own] = "mine"
			if err := os.WriteFile(filepath.Join(opts.DestDir, filepath.FromSlash(own)), []byte("mine"), 0o644); err != nil {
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

// So do the albums of an OST, whose songs have no picture: what was restored
// tells which they are.
func TestRestoreGivesAlbumsTheirCovers(t *testing.T) {
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write([]byte(r.URL.Path))
	}))
	defer srv.Close()
	seasonstest.Serve(t, &seasons.APIURL, func(id int64) string { return fmt.Sprintf("%s/%d.png", srv.URL, id) })
	store := albumstest.Serve(t, &albums.APIURL, map[string][]albumstest.Album{
		"Clannad": {{Artist: "Lia", Title: "Toki wo Kizamu Uta - Single", Songs: 1, Date: "2008-11"}},
	})
	year := int64(2007)
	cat := []catalog.Entry{{ID: 2, MALID: 2167, Name: "CLANNAD", Path: "Animes/Letra C", Title: "Clannad", Image: srv.URL + "/clannad.jpg", Year: &year}}

	path := filepath.Join(t.TempDir(), "CLANNAD.tar.enc")
	files, order := map[string][]byte{
		"CLANNAD/01.mkv":                              []byte("one"),
		"CLANNAD/OST/Toki/01.mp3":                     albumstest.MP3("TALB", "Toki wo Kizamu Uta", "TPE1", "Lia"),
		"CLANNAD/OST/Other/01.mp3":                    []byte("without anything"),
		"CLANNAD/OST/CLANNAD After Story/More/01.mp3": []byte("without anything"),
		"CLANNAD/OST/With a photo/01.mp3":             albumstest.MP3("TALB", "Toki wo Kizamu Uta", "TPE1", "Lia"),
		"CLANNAD/OST/With a photo/scan.jpg":           []byte("of the backup"),
		"CLANNAD/OST/With a photo inside/01.mp3":      albumstest.MP3("TALB", "Toki wo Kizamu Uta", "APIC", string(make([]byte, 600))),
	}, []string{}
	want := map[string]string{}
	for p, data := range files {
		want[p], order = string(data), append(order, p)
	}
	buildTestArchiveFile(t, path, partsPass, files, order)
	want["CLANNAD/cover.jpg"] = "/clannad.jpg"
	want["CLANNAD/OST/Toki/cover.jpg"] = "Toki wo Kizamu Uta - Single"
	want["CLANNAD/OST/Other/cover.jpg"] = "/clannad.jpg"
	want["CLANNAD/OST/CLANNAD After Story/More/cover.jpg"] = "/4181.png"
	want["CLANNAD/OST/CLANNAD After Story/cover.png"] = "/4181.png" // of a season's folder, wherever it is
	opts := archive.RestoreOptions{DestDir: t.TempDir(), Password: partsPass, IncludeCovers: true, Catalog: cat}
	for range 2 {
		if _, err := archive.Restore(t.Context(), path, opts); err != nil {
			t.Fatal(err)
		}
		got := readTree(t, opts.DestDir)
		for p := range want {
			if got[p] != want[p] {
				t.Errorf("%s has %.40q, not %.40q", p, got[p], want[p])
			}
		}
		for p := range got {
			if _, ok := want[p]; !ok {
				t.Errorf("%s came along: %.40q", p, got[p])
			}
		}
		if t.Failed() {
			return
		}
		// The next time a picture of the user's is there instead, and stays.
		toki := filepath.Join(opts.DestDir, "CLANNAD", "OST", "Toki")
		if err := os.Rename(filepath.Join(toki, "cover.jpg"), filepath.Join(toki, "my photo.png")); err == nil {
			want["CLANNAD/OST/Toki/my photo.png"] = want["CLANNAD/OST/Toki/cover.jpg"]
			delete(want, "CLANNAD/OST/Toki/cover.jpg")
		}
	}
	store.Asked()
	// Without covers nothing is asked.
	opts.DestDir, opts.IncludeCovers = t.TempDir(), false
	if _, err := archive.Restore(t.Context(), path, opts); err != nil {
		t.Fatal(err)
	}
	if got, asked := readTree(t, opts.DestDir), store.Asked(); len(got) != len(files) || len(asked) > 0 {
		t.Errorf("without covers restored %d files, and asked the store %q", len(got), asked)
	}
}

// An OST gets its covers under another name too, and when it comes from a
// folder of this device.
func TestMixedDownloadsGiveAlbumsTheirCovers(t *testing.T) {
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write([]byte(r.URL.Path))
	}))
	defer srv.Close()
	albumstest.Serve(t, &albums.APIURL, map[string][]albumstest.Album{
		"Clannad": {{Artist: "Lia", Title: "Toki wo Kizamu Uta - Single", Songs: 1, Date: "2008-11"}},
	})
	cat := []catalog.Entry{
		{ID: 2, Name: "CLANNAD", Path: "Animes/Letra C", Title: "Clannad", Image: srv.URL + "/clannad.jpg"},
		{ID: 3, Name: "Musicas da Lia", Path: "Animes/Letra M", Title: "Musicas da Lia", Image: srv.URL + "/wrong.jpg"},
	}
	toki := albumstest.MP3("TALB", "Toki wo Kizamu Uta", "TPE1", "Lia")
	cloud := anitsutest.Serve(t, map[string][]byte{"OSTs/Animes/C/CLANNAD (2007)/Toki/01.mp3": toki})
	src := filepath.Join(t.TempDir(), "CLANNAD")
	for _, p := range []string{"01.mkv", "OST/Other/01.mp3", "OST/With a photo/01.mp3", "OST/With a photo/scan.jpg"} {
		p = filepath.Join(src, filepath.FromSlash(p))
		if err := errors.Join(os.MkdirAll(filepath.Dir(p), 0o755), os.WriteFile(p, []byte("here"), 0o644)); err != nil {
			t.Fatal(err)
		}
	}
	const cover = "Toki wo Kizamu Uta - Single"
	for _, c := range []struct {
		target string
		ost    bool
		want   map[string]string
	}{
		{"OSTs/Animes/C/CLANNAD (2007) => Musicas/Da Lia", false, map[string]string{"Musicas/Da Lia/Toki/01.mp3": string(toki), "Musicas/Da Lia/Toki/cover.jpg": cover}},
		{"OSTs/Animes/C/CLANNAD (2007) => Musicas/Da Lia", true, map[string]string{"Musicas/Da Lia/Toki/01.mp3": string(toki), "Musicas/Da Lia/Toki/cover.jpg": cover}},
		{paths.FormatLocalTarget(src), false, map[string]string{
			"CLANNAD/01.mkv": "here", "CLANNAD/cover.jpg": "/clannad.jpg", "CLANNAD/OST/Other/01.mp3": "here", "CLANNAD/OST/Other/cover.jpg": "/clannad.jpg",
			"CLANNAD/OST/With a photo/01.mp3": "here", "CLANNAD/OST/With a photo/scan.jpg": "here",
		}},
	} {
		dest := t.TempDir()
		opts := archive.MixedDownloadOptions{DestDir: dest, IncludeCovers: true, IncludeOST: c.ost, Catalog: cat, Threads: 1, Concurrency: 1}
		if err := archive.DownloadMixed(t.Context(), cloud.Client, []string{c.target}, opts); err != nil {
			t.Fatalf("%s: %v", c.target, err)
		}
		if got := readTree(t, dest); !maps.Equal(got, c.want) {
			t.Errorf("%s (OST %t): %q", c.target, c.ost, got)
		}
	}
	if got := readTree(t, src); len(got) != 4 {
		t.Errorf("the folder it came from has %q", got)
	}
}

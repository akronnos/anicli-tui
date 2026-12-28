package transfer_test

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/seasons"
	"anicli-tui/internal/seasons/seasonstest"
	"anicli-tui/internal/transfer"
)

const (
	reZero  = "Re-Zero kara Hajimeru Isekai Seikatsu"
	reZero2 = "[2020] Re-Zero kara Hajimeru Isekai Seikatsu 2nd Season"
	reZero3 = "[2024] Re-Zero kara Hajimeru Isekai Seikatsu 3rd Season"

	family = 3 // requests that find all that is related to some anime
)

// artServer serves covers whose content is their path, and stands in for
// AniList, which has the one of anime N at /N.png. What fails has none.
func artServer(t *testing.T, fails ...string) (entries []catalog.Entry, aniList *seasonstest.Server) {
	t.Helper()
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if slices.Contains(fails, r.URL.Path) {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write([]byte(r.URL.Path))
	}))
	t.Cleanup(srv.Close)
	year := func(y int64) *int64 { return &y }
	return []catalog.Entry{
		{ID: 1, MALID: 31240, Name: reZero, Path: "Animes/Letra R", Title: "Re:ZERO", Image: srv.URL + "/rezero.jpg", Year: year(2016)},
		{ID: 2, MALID: 2167, Name: "CLANNAD", Path: "Animes/Letra C", Title: "Clannad", Image: srv.URL + "/clannad.jpg", Year: year(2007)},
		{ID: 3, Name: "No ID", Path: "Animes/Letra S", Title: "No ID", Image: srv.URL + "/semid.jpg"},
	}, seasonstest.Serve(t, &seasons.APIURL, func(id int64) string { return fmt.Sprintf("%s/%d.png", srv.URL, id) })
}

// coversOf are the covers in a plan, by path.
func coversOf(p paths.Plan) map[string]string {
	out := map[string]string{}
	for _, it := range p.Items {
		if it.IsCover {
			out[it.RelPath] = string(it.CoverData)
		}
	}
	return out
}

func wantCovers(t *testing.T, got, want map[string]string) {
	t.Helper()
	if !maps.Equal(got, want) {
		t.Errorf("covers %q\nwant %q", got, want)
	}
}

func cloudPlan(entries []catalog.Entry, files ...string) paths.Plan {
	var remote []anitsu.RemoteFile
	for _, f := range files {
		remote = append(remote, anitsu.RemoteFile{RemotePath: f, Size: 10})
	}
	return transfer.BuildPlanWithCovers(context.Background(), remote, entries, true, nil)
}

func TestEachSeasonHasItsOwnCover(t *testing.T) {
	entries, aniList := artServer(t)
	const r, c = "Animes/Letra R/" + reZero, "Animes/Letra C/CLANNAD"
	plan := cloudPlan(entries,
		r+"/[2016] "+reZero+" [BD]/ep1.mkv",
		r+"/[2016] "+reZero+" [BD]/Extras/NCOP.mkv",
		r+"/"+reZero2+"/ep1.mkv", r+"/"+reZero2+"/ep2.mkv",
		r+"/"+reZero2+"/Extras/NCOP.mkv",
		r+"/"+reZero3+"/[BD 1080p]/ep1.mkv",
		r+"/[2031] "+reZero+" 9th Season/ep1.mkv",
		c+"/[BD 1080p]/01.mkv",
		c+"/CLANNAD After Story/01.mkv",
	)
	wantCovers(t, coversOf(plan), map[string]string{
		reZero + "/cover.jpg":                            "/rezero.jpg",
		reZero + "/[2016] " + reZero + " [BD]/cover.jpg": "/rezero.jpg",
		reZero + "/" + reZero2 + "/cover.png":            "/39587.png",
		reZero + "/" + reZero3 + "/cover.png":            "/54857.png",
		"CLANNAD/cover.jpg":                              "/clannad.jpg",
		"CLANNAD/CLANNAD After Story/cover.png":          "/4181.png",
	})
	if n := aniList.Requests.Load(); n > family {
		t.Errorf("asked AniList %d times", n)
	}
	if len(plan.Items) != 9+6 || plan.Items[0].RelPath != "CLANNAD/cover.jpg" {
		t.Errorf("%d items, the first is %s", len(plan.Items), plan.Items[0].RelPath)
	}
}

func TestOneSeasonNeedsOneCover(t *testing.T) {
	entries, aniList := artServer(t)
	const r = "Animes/Letra R/" + reZero
	for name, c := range map[string]struct {
		files []string
		want  map[string]string
		asked int32
	}{
		"the first":            {[]string{r + "/Season 1/ep1.mkv", r + "/ep0.mkv"}, map[string]string{reZero + "/cover.jpg": "/rezero.jpg"}, 0},
		"another":              {[]string{r + "/" + reZero2 + "/ep1.mkv", r + "/" + reZero2 + "/back.jpg"}, map[string]string{reZero + "/cover.jpg": "/rezero.jpg", reZero + "/" + reZero2 + "/cover.png": "/39587.png"}, family},
		"one that has its own": {[]string{r + "/" + reZero2 + "/ep1.mkv", r + "/" + reZero2 + "/Cover.JPEG"}, map[string]string{reZero + "/cover.jpg": "/rezero.jpg"}, family},
		"one that isn't known": {[]string{r + "/Season 1/ep1.mkv", r + "/Season 9/ep1.mkv"}, map[string]string{reZero + "/cover.jpg": "/rezero.jpg"}, family},
		"two in a folder of its": {[]string{r + "/" + reZero + " [BD]/Season 1/[1080p]/ep1.mkv", r + "/" + reZero + " [BD]/Season 2/ep1.mkv"}, map[string]string{
			reZero + "/cover.jpg": "/rezero.jpg", reZero + "/" + reZero + " [BD]/Season 1/cover.jpg": "/rezero.jpg", reZero + "/" + reZero + " [BD]/Season 2/cover.png": "/39587.png",
		}, family},
		"what is in a season is of it": {[]string{r + "/Season 2/" + reZero + "/Season 1/ep1.mkv", r + "/Season 2/Season 3/ep1.mkv"}, map[string]string{
			reZero + "/cover.jpg": "/rezero.jpg", reZero + "/Season 2/cover.png": "/39587.png",
		}, family},
		"of what has no MAL ID": {[]string{"Animes/Letra S/No ID/Season 2/ep1.mkv"}, map[string]string{"No ID/cover.jpg": "/semid.jpg"}, 0},
		"of what isn't in it":   {[]string{"Animes/Letra Z/Zero/Season 2/ep1.mkv"}, map[string]string{}, 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
			for asked := c.asked; asked >= 0; asked -= c.asked + 1 { // what it says is kept
				wantCovers(t, coversOf(cloudPlan(entries, c.files...)), c.want)
				if n := aniList.Requests.Swap(0); n != asked {
					t.Errorf("asked AniList %d times, want %d", n, asked)
				}
			}
		})
	}
}

// An anime inside the folder of another is not a season of that one.
func TestCoverOfAnAnimeInsideAnother(t *testing.T) {
	entries, _ := artServer(t)
	entries = append(entries, catalog.Entry{ID: 9, Name: "Break Time", Path: "Animes/Letra R/" + reZero, Title: "Break Time", Image: strings.Replace(entries[0].Image, "rezero", "break", 1)})
	const inside = "Animes/Letra R/" + reZero + "/Break Time"
	wantCovers(t, coversOf(cloudPlan(entries, inside+"/ep1.mkv")), map[string]string{"Break Time/cover.jpg": "/break.jpg"})
	got := coversOf(cloudPlan(entries, inside+"/ep1.mkv", "Animes/Letra R/"+reZero+"/"+reZero3+"/ep1.mkv"))
	wantCovers(t, got, map[string]string{
		"Break Time/cover.jpg":                "/break.jpg",
		reZero + "/cover.jpg":                 "/rezero.jpg",
		reZero + "/" + reZero3 + "/cover.png": "/54857.png",
	})
}

// Without AniList, or the image, the rest goes on.
func TestSeasonCoversThatFail(t *testing.T) {
	entries, aniList := artServer(t, "/39587.png")
	const r = "Animes/Letra R/" + reZero
	files := []string{r + "/" + reZero2 + "/ep1.mkv", r + "/" + reZero3 + "/ep1.mkv"}
	aniList.Fail.Store(100)
	wantCovers(t, coversOf(cloudPlan(entries, files...)), map[string]string{reZero + "/cover.jpg": "/rezero.jpg"})
	aniList.Fail.Store(0)
	wantCovers(t, coversOf(cloudPlan(entries, files...)), map[string]string{
		reZero + "/cover.jpg":                 "/rezero.jpg",
		reZero + "/" + reZero3 + "/cover.png": "/54857.png",
	})
}

func TestSeasonCoversOutsideTheClouds(t *testing.T) {
	entries, aniList := artServer(t)
	plan := paths.Plan{Items: []paths.PlannedItem{
		{RelPath: "Re Zero/Season 1/ep1.mkv", LocalPath: "x"},
		{RelPath: "Re Zero/Season 2/ep1.mkv", LocalPath: "x"},
		{RelPath: "Re Zero/Season 3", IsDir: true},
	}}
	opts := transfer.PlanExtrasOptions{Catalog: entries, IncludeCovers: true}
	hints := map[string][]string{"Re Zero": {reZero}}
	want := map[string]string{
		"Re Zero/cover.jpg":          "/rezero.jpg",
		"Re Zero/Season 1/cover.jpg": "/rezero.jpg",
		"Re Zero/Season 2/cover.png": "/39587.png",
		"Re Zero/Season 3/cover.png": "/54857.png",
	}
	got := transfer.AttachExtrasForRoots(t.Context(), plan, []string{"Re Zero"}, hints, opts)
	wantCovers(t, coversOf(got), want)
	if !slices.IsSortedFunc(got.Items, paths.ComparePlanned) || len(got.Items) != 7 {
		t.Errorf("%d items, in another order", len(got.Items))
	}
	wantCovers(t, coversOf(transfer.AttachCatalogExtrasToPlan(t.Context(), plan, "Re Zero", &entries[0], opts)), want)

	// What is restored isn't in the plan. A cover that came with it stays.
	opts.ItemPaths = []string{"Re Zero/Season 2/ep1.mkv", "Re Zero/Season 3/ep1.mkv", "Re Zero/Season 3/cover.jpg"}
	delete(want, "Re Zero/Season 1/cover.jpg")
	delete(want, "Re Zero/Season 3/cover.png")
	wantCovers(t, coversOf(transfer.AttachExtrasForRoots(t.Context(), paths.Plan{}, []string{"Re Zero"}, hints, opts)), want)

	// Several at once, one of them a season by itself.
	aniList.Requests.Store(0)
	if err := os.RemoveAll(filepath.Join(os.Getenv("ANICLI_CACHE_DIR"))); err != nil {
		t.Fatal(err)
	}
	opts.ItemPaths = []string{"CLANNAD After Story/01.mkv", "CLANNAD/01.mkv", "CLANNAD 2nd Season/01.mkv", reZero + " 2nd Season [BD]/ep1.mkv", reZero + " 9th Season/ep1.mkv"}
	roots := []string{"CLANNAD", reZero + " 2nd Season [BD]", reZero + " 9th Season", "CLANNAD 2nd Season"}
	hints = map[string][]string{roots[1]: {reZero}, roots[2]: {reZero}, roots[3]: {"CLANNAD"}}
	wantCovers(t, coversOf(transfer.AttachExtrasForRoots(t.Context(), paths.Plan{}, roots, hints, opts)), map[string]string{
		"CLANNAD/cover.jpg":                   "/clannad.jpg",
		"CLANNAD 2nd Season/cover.png":        "/4181.png",
		reZero + " 2nd Season [BD]/cover.png": "/39587.png",
		reZero + " 9th Season/cover.jpg":      "/rezero.jpg",
	})
	if n := aniList.Requests.Load(); n > family {
		t.Errorf("asked AniList %d times", n)
	}
	opts.IncludeCovers, opts.IncludeOST = false, true
	wantCovers(t, coversOf(transfer.AttachExtrasForRoots(t.Context(), plan, []string{"CLANNAD"}, nil, opts)), map[string]string{})
}

func TestDownloadKeepsCoversThatAreThere(t *testing.T) {
	dest := t.TempDir()
	plan := paths.Plan{Items: []paths.PlannedItem{{RelPath: "Show/cover.jpg", IsCover: true, CoverData: []byte("new"), Size: 4}}}
	run := func(force bool) error {
		return transfer.DownloadLocal(t.Context(), nil, plan, transfer.LocalDownloadOptions{DestDir: dest, Force: force, Tracker: transfer.NewTracker("", nil)})
	}
	inShow := func(name string) string {
		data, _ := os.ReadFile(filepath.Join(dest, "Show", name))
		return string(data)
	}
	if err := run(false); err != nil || inShow("cover.jpg") != "new" {
		t.Errorf("saved %q: %v", inShow("cover.jpg"), err)
	}
	if err := os.Remove(filepath.Join(dest, "Show", "cover.jpg")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dest, "Show", "Cover.PNG"), []byte("mine"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := run(false); err != nil || inShow("cover.jpg") != "" || inShow("Cover.PNG") != "mine" {
		t.Errorf("saved %q over mine: %v", inShow("cover.jpg"), err)
	}
	if err := run(true); err != nil || inShow("cover.jpg") != "new" {
		t.Errorf("--force saved %q: %v", inShow("cover.jpg"), err)
	}

	// One that didn't fit isn't left cut short.
	if _, err := os.Stat("/dev/full"); err != nil {
		t.Skip("no /dev/full")
	}
	full := filepath.Join(dest, "Show", "cover.jpg")
	if err := errors.Join(os.Remove(full), os.Symlink("/dev/full", full)); err != nil {
		t.Fatal(err)
	}
	err := run(true)
	if _, statErr := os.Lstat(full); err == nil || !errors.Is(statErr, fs.ErrNotExist) {
		t.Errorf("a disk that is full: %v, and it is there: %v", err, statErr == nil)
	}
}

func TestDownloadSeasonCovers(t *testing.T) {
	entries, aniList := artServer(t)
	const r = "Animes/Letra R/" + reZero
	dest := t.TempDir()
	var last string
	saved, err := transfer.DownloadCoversOnly(t.Context(), nil, []string{
		r + "/" + reZero2, r + "/" + reZero3 + "/ep1.mkv", "Animes/Letra C/CLANNAD/CLANNAD After Story.mkv",
		"gdrive:Animes/Letra C/CLANNAD 2nd Season",
	}, entries, dest, func(done, total int, name string) { last = fmt.Sprintf("%d/%d", done, total) })
	if err != nil || saved != 5 || last != "5/5" {
		t.Errorf("saved %d, %s, %v", saved, last, err)
	}
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	aniList.Requests.Store(0)
	if saved, err := transfer.DownloadCoversOnly(t.Context(), nil, []string{"Animes/Letra C/CLANNAD/CLANNAD After Story.mkv"}, entries, dest, nil); err != nil || saved != 1 || aniList.Requests.Load() != 0 {
		t.Errorf("of a file: saved %d, asked AniList %d times, %v", saved, aniList.Requests.Load(), err)
	}
	for i := range entries {
		entries[i].Image = ""
	}
	if _, err := transfer.DownloadCoversOnly(t.Context(), nil, []string{r}, entries, dest, nil); err == nil {
		t.Error("found a cover for an anime without one")
	}
	got := map[string]string{}
	err = filepath.WalkDir(dest, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(p)
		rel, _ := filepath.Rel(dest, p)
		got[filepath.ToSlash(rel)] = string(data)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	wantCovers(t, got, map[string]string{
		reZero + "/cover.jpg":                 "/rezero.jpg",
		reZero + "/" + reZero2 + "/cover.png": "/39587.png",
		reZero + "/" + reZero3 + "/cover.png": "/54857.png",
		"CLANNAD/cover.jpg":                   "/clannad.jpg",
		"CLANNAD 2nd Season/cover.png":        "/4181.png",
	})
}

// Where a film and a series have one title, the files tell whose cover it is.
func TestCoverOfAFilmOrASeries(t *testing.T) {
	entries, _ := artServer(t)
	one, many := int64(1), int64(12)
	film, series := entries[0], entries[1]
	film.Name, film.Title, film.MALID, film.Type, film.Episodes, film.Fame = "[2010] UBW Movie", "UBW", 0, "Movie", &one, 1
	series.Name, series.Title, series.MALID, series.Type, series.Episodes, series.Fame = "[2014] UBW", "UBW", 0, "TV", &many, 2
	opts := transfer.PlanExtrasOptions{Catalog: []catalog.Entry{film, series}, IncludeCovers: true}
	for _, c := range []struct {
		files []string
		want  string
	}{
		{[]string{"UBW/UBW - 01.mkv", "UBW/UBW - 02.mkv"}, "/clannad.jpg"},
		{[]string{"UBW/UBW.mkv", "Other/Other - 01.mkv", "Other/Other - 02.mkv"}, "/rezero.jpg"}, // only its own folder counts
	} {
		var items []paths.PlannedItem
		for _, f := range c.files {
			items = append(items, paths.PlannedItem{RelPath: f, LocalPath: "x"})
		}
		there, beside := opts, opts
		there.ItemPaths, beside.Others = c.files, items
		for how, got := range map[string]paths.Plan{
			"by root":           transfer.AttachExtrasForRoots(t.Context(), paths.Plan{Items: items}, []string{"UBW"}, nil, opts),
			"by the plan":       transfer.AttachCatalogExtrasToPlan(t.Context(), paths.Plan{Items: items}, "UBW", nil, opts),
			"there already":     transfer.AttachExtrasForRoots(t.Context(), paths.Plan{}, []string{"UBW"}, nil, there),
			"in the other plan": transfer.AttachExtrasForRoots(t.Context(), paths.Plan{}, []string{"UBW"}, nil, beside),
		} {
			if covers := coversOf(got); covers["UBW/cover.jpg"] != c.want {
				t.Errorf("%s, %q: %v, want %s", how, c.files, covers, c.want)
			}
		}
	}
}

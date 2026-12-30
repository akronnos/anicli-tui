package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"anicli-tui/internal/backup"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/compare"
	"anicli-tui/internal/config"
	"anicli-tui/internal/mux"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/releases"
	"anicli-tui/internal/releases/releasestest"
	"anicli-tui/internal/seadex"
	"anicli-tui/internal/seadex/seadextest"
	"anicli-tui/internal/seasons"
	"anicli-tui/internal/seasons/seasonstest"
	"anicli-tui/internal/tosho"
)

func twoAnime() []catalog.Entry {
	year, eps, rzYear, rzEps := int64(2009), int64(13), int64(2016), int64(25)
	return []catalog.Entry{{ID: 5, MALID: 5680, Name: "K-ON!", Path: "Animes/Letra K", Title: "K-ON!", Year: &year, Episodes: &eps},
		{ID: 1, MALID: 31240, Name: "Re-Zero kara Hajimeru Isekai Seikatsu", Path: "Animes/Letra R", Title: "Re:Zero kara Hajimeru Isekai Seikatsu", Year: &rzYear, Episodes: &rzEps}}
}

func TestCompareAsksSeaDex(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not found")
	}
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	t.Setenv("ANICLI_CONFIG_DIR", t.TempDir())
	seasonstest.Serve(t, &seasons.APIURL)
	sites := releasestest.Serve(t, releasestest.Addresses{Feed: &tosho.FeedURL, Arm: &releases.ArmURL, AniZip: &releases.AniZipURL})
	hidden := releasestest.Torrent{Title: "[koala] Keion (BD)", Size: 9 << 30, Seeders: 12, Only: "nyaa"}
	sites.Post(hidden, releasestest.Torrent{Title: "[Popular] K-ON! [1080p]", Files: 13, Size: 9 << 30, Seeders: 900, At: time.Now(), Only: "nyaa"})
	settings, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	settings.NyaaBaseURL = sites.URL
	if err := config.Save(settings); err != nil {
		t.Fatal(err)
	}
	if err := catalog.SaveCache(twoAnime()); err != nil {
		t.Fatal(err)
	}

	// The user has another release that SeaDex knows.
	dir := filepath.Join(t.TempDir(), "K-ON! (2009)")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	have := filepath.Join(dir, "K-ON! - 01 [alt].mkv")
	if out, err := exec.Command("ffmpeg", "-nostdin", "-v", "error", "-f", "lavfi", "-i", "testsrc2=s=320x180:d=1", "-c:v", "libx264", "-preset", "ultrafast", have).CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	is, err := os.Stat(have)
	if err != nil {
		t.Fatal(err)
	}
	files := []seadex.File{{Name: filepath.Base(have), Size: is.Size()}}
	srv := seadextest.Serve(t, seadex.Entry{AniList: seasonstest.AniList(5680), Releases: []seadex.Release{
		{Group: "alt", Tracker: "Nyaa", URL: "https://nyaa.si/view/9999", Hash: strings.Repeat("cd", 20), Files: files},
		{Group: "koala", Best: true, Tracker: "Nyaa", URL: "https://nyaa.si/view/1000", Hash: hidden.Hash(), Tags: []string{"Deband Recommended"}, Files: []seadex.File{{Name: "K-ON! - 01.mkv", Size: 7}}},
		{Group: "closed", Best: true, Tracker: "AB", URL: "/torrents.php?id=1", Files: []seadex.File{{Name: "01.mkv", Size: 8}}}}})

	run := func(args ...string) string {
		t.Helper()
		root := NewRootCmd(nil)
		root.SetArgs(append([]string{"compare"}, args...))
		var err error
		out := printed(t, func() { err = root.ExecuteContext(t.Context()) })
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	out := run("--query", "Popular", "--top", "0", "local:"+dir)
	best, alt, popular := strings.Index(out, "[koala] Keion (BD)\n      Nyaa · 9.0 GiB · 12 seeders · SeaDex: Best, Deband recommended\n"), strings.Index(out, "SeaDex: Alt\n"), strings.Index(out, "[Popular]")
	if best < 0 || alt < best || popular < alt {
		t.Errorf("the list:\n%s", out)
	}
	if !strings.Contains(out, "\n   SeaDex: Alt\n") { // what the user has
		t.Errorf("the source:\n%s", out)
	}

	var got struct {
		Sources []struct {
			SeaDex *seadex.Says `json:"seadex"`
		} `json:"sources"`
	}
	if err := json.Unmarshal([]byte(run("--json", "local:"+dir)), &got); err != nil || len(got.Sources) != 1 || got.Sources[0].SeaDex == nil || got.Sources[0].SeaDex.Best {
		t.Errorf("%+v, %v", got, err)
	}
	if n := len(srv.Asked()); n != 1 {
		t.Errorf("asked %d times", n)
	}
}

// The note goes into the names of folders, from which much is recognised.
func TestTheDebandNoteChangesNothing(t *testing.T) {
	entries := twoAnime()
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	seasonstest.Serve(t, &seasons.APIURL)
	for _, folder := range []string{
		"[koala] K-ON! (BD 1080p HEVC FLAC)", "K-ON! (2009)", "K-ON! S01", "[Grp] Re Zero kara Hajimeru Isekai Seikatsu 3rd Season [BD 1080p][Dual-Audio]",
		"[2024] Re Zero kara Hajimeru Isekai Seikatsu 3rd Season", "Re-Zero kara Hajimeru Isekai Seikatsu", "[uba] BD 1080p", "Season 2",
	} {
		what := func(folder string) (out []any) {
			for _, top := range []string{"K-ON!", "Re-Zero kara Hajimeru Isekai Seikatsu", ""} {
				var files []backup.File
				var names []string
				for i := range 12 {
					p := strings.TrimPrefix(fmt.Sprintf("%s/%s/%02d.mkv", top, folder, i+1), "/")
					files, names = append(files, backup.File{Path: p, Size: 5}), append(names, p)
				}
				for _, g := range backup.Identify(t.Context(), []backup.Container{{Target: "x", Name: "x", Read: true, Files: files}}, entries, false).Groups {
					out = append(out, g.MALID, g.Title, g.Episodes)
				}
				season, number, kind := mux.ParseEpisode(names[3])
				out = append(out, season, number, kind)
				if e, ok := catalog.MatchVideosByHints([]string{folder}, names, entries); ok {
					out = append(out, e.ID)
				}
				for _, e := range catalog.MatchFolders(entries, []string{"Animes/Letra K/" + top + "/" + folder}) {
					out = append(out, e.ID)
				}
			}
			return append(out, releases.Read(folder), seasons.IsRelease(folder), seasons.Stated(folder), compare.SeasonsOf("local:/x/"+folder, ""), mux.ReleaseGroup(folder))
		}
		if a, b := what(folder), what(paths.Note(folder)); !reflect.DeepEqual(a, b) {
			at := 0
			for reflect.DeepEqual(a[at], b[at]) && at < min(len(a), len(b))-1 {
				at++
			}
			t.Errorf("%s: %+v without the note, %+v with it", folder, a[at], b[at])
		}
	}
}

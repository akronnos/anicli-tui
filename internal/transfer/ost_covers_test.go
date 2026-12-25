package transfer_test

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"anicli-tui/internal/albums"
	"anicli-tui/internal/albums/albumstest"
	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/anitsu/anitsutest"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/transfer"
)

const (
	rzOST  = "OSTs/Animes/R/" + reZero
	rzName = "Re Zero kara Hajimeru Isekai Seikatsu"
	rzJP   = "Re:ゼロから始める異世界生活"
)

// picture is a JPEG of that shape. No two of other shades are the same.
func picture(t *testing.T, w, h int, shade uint8) []byte {
	t.Helper()
	img := image.NewGray(image.Rect(0, 0, w, h))
	for i := range img.Pix {
		img.Pix[i] = shade
	}
	img.SetGray(0, 0, color.Gray{Y: shade + 100})
	var out bytes.Buffer
	if err := jpeg.Encode(&out, img, nil); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

// writeAll makes files in a folder.
func writeAll(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for rel, data := range files {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := errors.Join(os.MkdirAll(filepath.Dir(p), 0o755), os.WriteFile(p, []byte(data), 0o644)); err != nil {
			t.Fatal(err)
		}
	}
}

// jpegsIn has the contents of all the .jpg in a folder.
func jpegsIn(root string) map[string]string {
	out := map[string]string{}
	_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && path.Ext(p) == ".jpg" {
			data, _ := os.ReadFile(p)
			rel, _ := filepath.Rel(root, p)
			out[filepath.ToSlash(rel)] = string(data)
		}
		return nil
	})
	return out
}

// another is an anime whose cover is served as "/<cover>.jpg".
func another(entries []catalog.Entry, name, cover string) catalog.Entry {
	return catalog.Entry{Name: name, Path: "Animes/Letra " + name[:1], Title: name, Image: strings.Replace(entries[0].Image, "rezero", cover, 1)}
}

// sells is what the store has of Re:Zero.
var sells = map[string][]albumstest.Album{
	rzJP: {
		{Artist: "MYTH & ROID", Title: "TVアニメ「" + rzJP + "」エンディングテーマ「STYX HELIX」 - EP", Songs: 4, Date: "2016-05"},
		{Artist: "鈴木このみ", Title: "TVアニメ「" + rzJP + "」オープニングテーマ「Redo」 - EP", Songs: 5, Date: "2016-05"},
		{Artist: "末廣健一郎", Title: "TVアニメ「" + rzJP + "」サウンドトラック", Songs: 21, Date: "2016-10"},
		{Artist: "末廣健一郎", Title: "TVアニメ「" + rzJP + "」2nd season サウンドトラック", Songs: 3, Date: "2020-10"},
		{Artist: "Somebody", Title: "Redo (From \"" + rzJP + "\") - Single", Songs: 5, Date: "2016-05"},
	},
	"nonoc": {
		{Artist: "nonoc", Title: "Memento - EP", Songs: 4, Date: "2020-09"},
	},
}

func rzEntries(t *testing.T) []catalog.Entry {
	entries, _ := artServer(t)
	entries[0].AltTitles = []string{rzJP}
	return entries
}

// The albums of Re:Zero come without pictures, as whoever released them left
// them out: those that the store has get their own cover, and the others that
// of their season.
func TestAlbumsWithoutACoverGetOne(t *testing.T) {
	entries := rzEntries(t)
	store := albumstest.Serve(t, &albums.APIURL, sells)
	front, scan, inside := picture(t, 300, 300, 10), picture(t, 600, 300, 20), albumstest.MP3("TALB", "Own", "APIC", strings.Repeat("x", 600))
	song := func(album, artist, year string) []byte {
		return albumstest.MP3("TALB", album, "TPE1", artist, "TYER", year)
	}
	const s1, s2 = rzOST + "/" + reZero, rzOST + "/" + reZero + " 2nd Season"
	files := map[string][]byte{
		s1 + "/[Nipponsei] " + rzName + " ED Single - STYX HELIX [MYTH & ROID]/01 - STYX HELIX.mp3":  song("STYX HELIX", "MYTH & ROID", "2016"),
		s1 + "/[Nipponsei] " + rzName + " ED Single - STYX HELIX [MYTH & ROID]/02 - TV Size.mp3":     nil,
		s1 + "/[Nipponsei] " + rzName + " ED Single - STYX HELIX [MYTH & ROID]/03 - TV Size.mp3":     nil,
		s1 + "/[Nipponsei] " + rzName + " ED Single - STYX HELIX [MYTH & ROID]/04 - Instr.mp3":       nil,
		s1 + "/[Nipponsei] " + rzName + " ED Single - STYX HELIX [MYTH & ROID]/Nipponsei - read.txt": []byte("hi"),
		s1 + "/[Nipponsei] " + rzName + " Original Soundtrack 2/01 - Eiyuu no Takt.mp3":              song("Re:Zero kara Hajimeru Isekai Seikatsu Original Soundtrack 2", "Suehiro Kenichirou", "2016"),

		s2 + "/[Nipponsei] " + rzName + " 2nd Season Original Soundtrack/CD1/01 - Chikai.mp3":                  song("Re:Zero kara Hajimeru Isekai Seikatsu 2nd Season Original Soundtrack", "Suehiro Kenichirou", "2020"),
		s2 + "/[Nipponsei] " + rzName + " 2nd Season Original Soundtrack/CD1/02 - Majo.mp3":                    nil,
		s2 + "/[Nipponsei] " + rzName + " 2nd Season Original Soundtrack/CD2/01 - Utage.mp3":                   song("Re:Zero kara Hajimeru Isekai Seikatsu 2nd Season Original Soundtrack", "Suehiro Kenichirou", "2020"),
		s2 + "/[Nipponsei] " + rzName + " 2nd Season ED Single - Memento [nonoc]/01 - Memento.mp3":             song("Memento", "nonoc", "2020"),
		s2 + "/[Nipponsei] " + rzName + " 2nd Season ED Single - Memento [nonoc]/02 - Memento.mp3":             nil,
		s2 + "/[Nipponsei] " + rzName + " 2nd Season ED Single - Memento [nonoc]/03 - Memento.mp3":             nil,
		s2 + "/[Nipponsei] " + rzName + " 2nd Season ED Single - Memento [nonoc]/04 - Memento.mp3":             nil,
		s2 + "/[Nipponsei] " + rzName + " 2nd Season Unknown Single - Nothing [Nobody Known]/01 - Nothing.mp3": song("Nothing", "Nobody Known", "2020"),

		rzOST + "/With one/folder.jpg":                                    front,
		rzOST + "/With one/01.mp3":                                        song("Redo", "Suzuki Konomi", "2016"),
		rzOST + "/With one/MP3/01.mp3":                                    song("Redo", "Suzuki Konomi", "2016"),
		rzOST + "/2016.05.25 - Scanned (KICM-1) mp3/01.mp3":               song("Redo", "Suzuki Konomi", "2016"),
		rzOST + "/2016.05.25 - Scanned (KICM-1) mp3/Scans/Booklet 01.jpg": picture(t, 300, 300, 30),
		rzOST + "/2016.05.25 - Scanned (KICM-1) mp3/Scans/Cover Back.jpg": picture(t, 300, 300, 40),
		rzOST + "/2016.05.25 - Scanned (KICM-1) mp3/Scans/Cover.jpg":      scan,
		rzOST + "/2016.05.25 - Scanned (KICM-1) mp3/Scans/Front.jpg":      picture(t, 290, 300, 50),
		rzOST + "/Inside/01.mp3":                                          inside,
	}
	cloud := anitsutest.Serve(t, files)
	client := cloud.Client
	opts := transfer.PlanExtrasOptions{Client: client, Catalog: entries, IncludeCovers: true}
	build := func(opts transfer.PlanExtrasOptions, target string) paths.Plan {
		t.Helper()
		found, err := client.ResolveTargets(t.Context(), []string{target}, nil)
		if err != nil {
			t.Fatal(err)
		}
		cloud.Reads.Store(0)
		store.Asked()
		return transfer.BuildPlanWithExtras(t.Context(), found, opts)
	}
	plan := build(opts, rzOST)
	want := map[string]string{
		reZero + "/" + reZero + "/[Nipponsei] " + rzName + " ED Single - STYX HELIX [MYTH & ROID]/cover.jpg":                          "TVアニメ「" + rzJP + "」エンディングテーマ「STYX HELIX」 - EP",
		reZero + "/" + reZero + "/[Nipponsei] " + rzName + " Original Soundtrack 2/cover.jpg":                                         "/rezero.jpg",
		reZero + "/" + reZero + " 2nd Season/[Nipponsei] " + rzName + " 2nd Season Original Soundtrack/CD1/cover.jpg":                 "TVアニメ「" + rzJP + "」2nd season サウンドトラック",
		reZero + "/" + reZero + " 2nd Season/[Nipponsei] " + rzName + " 2nd Season Original Soundtrack/CD2/cover.jpg":                 "TVアニメ「" + rzJP + "」2nd season サウンドトラック",
		reZero + "/" + reZero + " 2nd Season/[Nipponsei] " + rzName + " 2nd Season ED Single - Memento [nonoc]/cover.jpg":             "Memento - EP",
		reZero + "/" + reZero + " 2nd Season/[Nipponsei] " + rzName + " 2nd Season Unknown Single - Nothing [Nobody Known]/cover.jpg": "/39587.png",
		reZero + "/With one/MP3/cover.jpg":                      string(front),
		reZero + "/2016.05.25 - Scanned (KICM-1) mp3/cover.jpg": string(picture(t, 290, 300, 50)),
	}
	wantCovers(t, coversOf(plan), want)
	if len(plan.Items) != len(files)+len(want) || !plan.Items[0].IsCover {
		t.Errorf("%d items for %d files, the first is %s", len(plan.Items), len(files), plan.Items[0].RelPath)
	}
	if got := store.Asked(); len(got) == 0 || got[0] != rzJP || slices.Contains(got, "Own") {
		t.Errorf("asked the store %q", got)
	}

	// Again, the store isn't asked, even for what it doesn't have.
	wantCovers(t, coversOf(build(opts, rzOST)), want)
	if got := store.Asked(); len(got) > 0 {
		t.Errorf("asked the store again: %q", got)
	}

	// Without covers nothing is read or asked.
	opts.IncludeCovers = false
	wantCovers(t, coversOf(build(opts, rzOST)), map[string]string{})
	if n, got := cloud.Reads.Load(), store.Asked(); n > 0 || len(got) > 0 {
		t.Errorf("read %d files, and asked the store %q", n, got)
	}

	// One album is of the same anime, and the season that the folder over it says.
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	opts.IncludeCovers = true
	wantCovers(t, coversOf(build(opts, s2+"/[Nipponsei] "+rzName+" 2nd Season Unknown Single - Nothing [Nobody Known]")), map[string]string{
		reZero + "/" + reZero + " 2nd Season/[Nipponsei] " + rzName + " 2nd Season Unknown Single - Nothing [Nobody Known]/cover.jpg": "/39587.png",
	})
}

// A store that doesn't answer is no reason to go without covers, nor to
// remember that it had none.
func TestAlbumCoversWithoutTheStore(t *testing.T) {
	entries := rzEntries(t)
	const album = "[Nipponsei] " + rzName + " OP Single - Redo [Suzuki Konomi]"
	files := map[string][]byte{}
	for _, n := range []string{"1", "2", "3", "4", "5"} {
		files[rzOST+"/"+album+"/0"+n+".mp3"] = albumstest.MP3("TALB", "Redo", "TPE1", "Suzuki Konomi", "TYER", "2016")
	}
	client := anitsutest.Serve(t, files).Client
	found, err := client.ResolveTargets(t.Context(), []string{rzOST}, nil)
	if err != nil {
		t.Fatal(err)
	}
	store := albumstest.Serve(t, &albums.APIURL, sells)
	opts := transfer.PlanExtrasOptions{Client: client, Catalog: entries, IncludeCovers: true}
	store.Fail.Store(1)
	wantCovers(t, coversOf(transfer.BuildPlanWithExtras(t.Context(), found, opts)), map[string]string{reZero + "/" + album + "/cover.jpg": "/rezero.jpg"})
	wantCovers(t, coversOf(transfer.BuildPlanWithExtras(t.Context(), found, opts)), map[string]string{reZero + "/" + album + "/cover.jpg": "TVアニメ「" + rzJP + "」オープニングテーマ「Redo」 - EP"})

	// Nor is an anime that nobody knows: it stays as it is.
	other := []anitsu.RemoteFile{{RemotePath: "OSTs/Animes/Z/Zzyzx/Zzyzx OST/01.mp3", Size: 5}}
	wantCovers(t, coversOf(transfer.BuildPlanWithExtras(t.Context(), other, opts)), map[string]string{})

	// Once cancelled, nothing is waited for.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	wantCovers(t, coversOf(transfer.BuildPlanWithExtras(ctx, found, opts)), map[string]string{})
}

// The folders of the cloud tell which anime an album is of, and which season.
func TestWhichAnimeAnAlbumIsOf(t *testing.T) {
	entries := rzEntries(t)
	albumstest.Serve(t, &albums.APIURL, nil)
	entries = append(entries, another(entries, "K", "k"), another(entries, "Singles", "singles"), another(entries, "White Album", "white"))
	const second = "/39587.png"
	files, want := map[string][]byte{}, map[string]string{}
	for p, cover := range map[string]string{
		"K/K/Some Album":     "/k.jpg",
		"K/K (+ Zzyzx)/G":    "/k.jpg",
		"K/Loose Album":      "", // of the letter K
		"S/Singles/H":        "/singles.jpg",
		"W/White Album/I":    "/white.jpg",
		"R/" + reZero:        "/rezero.jpg",
		"R/" + reZero + "/A": "/rezero.jpg",
		"R/" + reZero + " (+ Isekai Quartet)/" + reZero + "/B/CD1": "/rezero.jpg",
		"R/" + reZero + "/" + reZero + " 2nd Season/C":             second,
		"R/" + reZero + "/D [TV2] Single":                          second,
		"R/" + reZero + "/Season 2/E/MP3":                          second,
		"R/" + reZero + "/Insert Songs 2/J":                        "/rezero.jpg", // no season
		"R/" + reZero + "/Singles/L":                               "/rezero.jpg", // nor that anime
		"X/xxxHOLiC (+ CLANNAD)/CLANNAD/F":                         "/clannad.jpg",
		"X/xxxHOLiC (+ CLANNAD)/xxxHOLiC/G":                        "",
	} {
		files["OSTs/Animes/"+p+"/01.mp3"] = albumstest.MP3("TPE1", "Nobody")
		if cover != "" {
			want[path.Join(strings.SplitN(p, "/", 2)[1], "cover"+path.Ext(cover))] = cover
		}
	}
	client := anitsutest.Serve(t, files).Client
	found, err := client.ResolveTargets(t.Context(), []string{"OSTs/Animes"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for p, cover := range coversOf(transfer.BuildPlanWithExtras(t.Context(), found, transfer.PlanExtrasOptions{Client: client, Catalog: entries, IncludeCovers: true})) {
		got[strings.TrimSuffix(strings.TrimSuffix(p, ".png"), ".jpg")+path.Ext(cover)] = cover
	}
	wantCovers(t, got, want)
}

// An OST that comes along with an anime is in its folder, or in that of its
// season, and gets its covers there.
func TestOSTsBesideEpisodesGetCovers(t *testing.T) {
	entries := rzEntries(t)
	albumstest.Serve(t, &albums.APIURL, sells)
	files := map[string][]byte{
		rzOST + "/" + reZero + "/" + rzName + " ED Single - STYX HELIX [MYTH & ROID]/01.mp3": albumstest.MP3("TALB", "STYX HELIX", "TPE1", "MYTH & ROID", "TYER", "2016"),
		rzOST + "/" + reZero + "/Insert Songs/01.mp3":                                        albumstest.MP3("TALB", "Inserts"),
		"Animes/Letra R/" + reZero + "/Season 1/ep1.mkv":                                     []byte("video"),
	}
	client := anitsutest.Serve(t, files).Client
	found, err := client.ResolveTargets(t.Context(), []string{"Animes/Letra R/" + reZero}, nil)
	if err != nil {
		t.Fatal(err)
	}
	opts := transfer.PlanExtrasOptions{Client: client, Catalog: entries, IncludeCovers: true, IncludeOST: true}
	want := map[string]string{
		reZero + "/cover.jpg": "/rezero.jpg",
		reZero + "/OST/" + reZero + "/" + rzName + " ED Single - STYX HELIX [MYTH & ROID]/cover.jpg": "TVアニメ「" + rzJP + "」エンディングテーマ「STYX HELIX」 - EP",
		reZero + "/OST/" + reZero + "/Insert Songs/cover.jpg":                                        "/rezero.jpg",
	}
	wantCovers(t, coversOf(transfer.BuildPlanWithExtras(t.Context(), found, opts)), want)

	// The same for what comes from elsewhere, whose root is only a name.
	plan := transfer.AttachExtrasForRoots(t.Context(), paths.Plan{}, []string{reZero}, nil, opts)
	wantCovers(t, coversOf(plan), want)
	entry := entries[0]
	once := transfer.AttachCatalogExtrasToPlan(t.Context(), paths.Plan{}, reZero, &entry, opts)
	wantCovers(t, coversOf(once), want)
	if again := transfer.AttachCatalogExtrasToPlan(t.Context(), once, reZero, &entry, opts); len(again.Items) != len(once.Items) {
		t.Errorf("%d items, and %d after another time", len(once.Items), len(again.Items))
	}
}

// What was downloaded before gets its covers with "covers only": next to the
// songs, and nothing that is there is replaced.
func TestCoversOnlyForOSTs(t *testing.T) {
	entries := rzEntries(t)
	store := albumstest.Serve(t, &albums.APIURL, sells)
	helix := albumstest.MP3("TALB", "STYX HELIX", "TPE1", "MYTH & ROID", "TYER", "2016")
	const helixCover = "TVアニメ「" + rzJP + "」エンディングテーマ「STYX HELIX」 - EP"
	const onCloud = rzOST + "/" + reZero + "/" + rzName + " ED Single - STYX HELIX [MYTH & ROID]"
	client := anitsutest.Serve(t, map[string][]byte{onCloud + "/01.mp3": helix}).Client

	there := map[string]string{
		"OST/STYX HELIX/01.mp3": string(helix),
		"OST/Yours/01.mp3":      string(helix),
		"OST/Yours/scan.jpg":    "yours",
		"OST/Nothing/01.mp3":    "no tags",
		"Season 1/ep1.mkv":      "video",
		"Audio PT-BR/01.aac":    "a dub",
		"Clipes/STYX HELIX.mp3": string(helix),
		"Clipes/STYX HELIX.mkv": "video",
	}

	// A folder of this device, wherever it is.
	home, dest := t.TempDir(), t.TempDir()
	mine := filepath.Join(home, "Letra R", reZero)
	writeAll(t, mine, there)
	var said []string
	n, err := transfer.DownloadCoversOnly(t.Context(), nil, []string{"local:" + mine}, entries, dest, func(done, total int, name string) { said = append(said, name) })
	if err != nil || n != 3 {
		t.Errorf("saved %d, %v", n, err)
	}
	want := map[string]string{
		"OST/STYX HELIX/cover.jpg": helixCover, "OST/Nothing/cover.jpg": "/rezero.jpg", "OST/Yours/scan.jpg": "yours",
	}
	wantCovers(t, jpegsIn(mine), want)
	wantCovers(t, jpegsIn(dest), map[string]string{reZero + "/cover.jpg": "/rezero.jpg"})
	if !slices.Contains(said, "Procurando capas para a OST...") {
		t.Errorf("said %q", said)
	}
	store.Asked()
	if n, err = transfer.DownloadCoversOnly(t.Context(), nil, []string{"local:" + mine}, entries, dest, nil); err != nil || n != 1 || len(store.Asked()) > 0 {
		t.Errorf("again: saved %d, %v", n, err)
	}
	// None is missing now, which is no failure.
	if n, err = transfer.DownloadCoversOnly(t.Context(), nil, []string{"local:" + filepath.Join(mine, "OST")}, entries, dest, nil); err != nil || n != 0 {
		t.Errorf("of what has them: saved %d, %v", n, err)
	}

	// One album, a song of one, or only the OST: none of them is an anime's
	// folder, and what tells of theirs is over them.
	const named = "OST/" + rzName + " OP Single - Four"
	for _, target := range []string{"OST", "OST/Nothing", "OST/Nothing/01.mp3", "OST/Yours/01.mp3", named, "OST/Season 9/Deep/CD1", "Season 1/OST/2016.05.25 - Alone (X-1)"} {
		home, dest := t.TempDir(), t.TempDir()
		mine := filepath.Join(home, "Downloads", reZero)
		writeAll(t, mine, map[string]string{
			"OST/Nothing/01.mp3": "no tags", "OST/Season 9/Deep/CD1/01.mp3": "no tags", "OST/Season 9/Deep/CD2/01.mp3": "no tags",
			"Season 1/OST/2016.05.25 - Alone (X-1)/01.mp3": "no tags", named + "/01.mp3": "no tags", "OST/Yours/01.mp3": "no tags", "OST/Yours/scan.jpg": "yours",
		})
		if _, err := transfer.DownloadCoversOnly(t.Context(), nil, []string{"local:" + filepath.Join(mine, filepath.FromSlash(target))}, entries, dest, nil); err != nil {
			t.Errorf("%s: %v", target, err)
		}
		want := map[string]string{"OST/Yours/scan.jpg": "yours"}
		for _, album := range []string{"OST/Nothing", named, "OST/Season 9/Deep/CD1", "OST/Season 9/Deep/CD2", "Season 1/OST/2016.05.25 - Alone (X-1)"} {
			if of := strings.TrimSuffix(strings.TrimSuffix(target, "/01.mp3"), "/CD1"); strings.HasPrefix(album+"/", of+"/") {
				want[album+"/cover.jpg"] = "/rezero.jpg"
			}
		}
		wantCovers(t, jpegsIn(mine), want)
		wantCovers(t, jpegsIn(dest), map[string]string{})
	}
	// A folder of many anime isn't one of them, and what is in it is of its own.
	home = t.TempDir()
	many := append(slices.Clone(entries), another(entries, "Down Load", "wrong"), another(entries, "HOME!", "wrong"), another(entries, "K", "k"), another(entries, "White Album", "white"), another(entries, "Singles", "wrong"))
	writeAll(t, home, map[string]string{
		"Downloads/" + reZero + "/OST/One/01.mp3": "no tags", "Downloads/Zzyzx/OST/Two/01.mp3": "no tags", "Downloads/Three OST/01.mp3": "no tags",
		"Downloads/[Nipponsei] " + rzName + " OP Single - Four/01.mp3": "no tags",
	})
	writeAll(t, home, map[string]string{
		"Downloads/K/Season 1/OST/Five/01.mp3": "no tags", "Downloads/" + rzName + " BD/Season 1/OST/Six/01.mp3": "no tags", "Downloads/Season 1/OST/Seven/01.mp3": "no tags",
		"Downloads/White Album/Some Single/01.mp3": "no tags", "Downloads/" + rzName + "/Singles/Nine/01.mp3": "no tags", "Downloads/" + rzName + "/Singles/Blue Single/CD1/01.mp3": "no tags", "Downloads/" + rzName + " BD/Singles/Red Single/01.mp3": "no tags", "Downloads/Singles/Ten/01.mp3": "no tags", "Downloads/" + rzName + " BD/CD1/01.mp3": "no tags", "Downloads/home/someone/Eight OST/01.mp3": "no tags",
	})
	if _, err := transfer.DownloadCoversOnly(t.Context(), nil, []string{"local:" + filepath.Join(home, "Downloads")}, many, t.TempDir(), nil); err != nil {
		t.Error(err)
	}
	wantCovers(t, jpegsIn(home), map[string]string{
		"Downloads/" + reZero + "/OST/One/cover.jpg":                      "/rezero.jpg",
		"Downloads/K/Season 1/OST/Five/cover.jpg":                         "/k.jpg",
		"Downloads/" + rzName + " BD/Season 1/OST/Six/cover.jpg":          "/rezero.jpg",
		"Downloads/" + rzName + " BD/CD1/cover.jpg":                       "/rezero.jpg",
		"Downloads/White Album/Some Single/cover.jpg":                     "/white.jpg",
		"Downloads/" + rzName + "/Singles/Nine/cover.jpg":                 "/rezero.jpg",
		"Downloads/" + rzName + "/Singles/Blue Single/CD1/cover.jpg":      "/rezero.jpg",
		"Downloads/" + rzName + " BD/Singles/Red Single/cover.jpg":        "/rezero.jpg",
		"Downloads/[Nipponsei] " + rzName + " OP Single - Four/cover.jpg": "/rezero.jpg",
	})

	// What isn't known goes without one, and is told.
	if n, err := transfer.DownloadCoversOnly(t.Context(), nil, []string{"local:" + filepath.Join(home, "Downloads", "Zzyzx", "OST")}, many, t.TempDir(), nil); err == nil || n != 0 {
		t.Errorf("of Zzyzx: saved %d, %v", n, err)
	}
	// Its folder is an anime's, whatever its name.
	dest = t.TempDir()
	if n, err := transfer.DownloadCoversOnly(t.Context(), nil, []string{"local:" + filepath.Join(home, "Downloads", "White Album")}, many, dest, nil); err != nil || n != 1 {
		t.Errorf("of White Album: saved %d, %v", n, err)
	}
	wantCovers(t, jpegsIn(dest), map[string]string{"White Album/cover.jpg": "/white.jpg"})

	// The anime of the cloud, whose OST was downloaded earlier.
	dest = t.TempDir()
	writeAll(t, filepath.Join(dest, reZero), there)
	if n, err = transfer.DownloadCoversOnly(t.Context(), nil, []string{"Animes/Letra R/" + reZero}, entries, dest, nil); err != nil || n != 3 {
		t.Errorf("of an anime: saved %d, %v", n, err)
	}
	want["cover.jpg"] = "/rezero.jpg"
	wantCovers(t, jpegsIn(filepath.Join(dest, reZero)), want)

	// An OST of the cloud goes where a download would put it.
	dest = t.TempDir()
	if n, err = transfer.DownloadCoversOnly(t.Context(), client, []string{rzOST}, entries, dest, nil); err != nil || n != 2 {
		t.Errorf("of an OST: saved %d, %v", n, err)
	}
	wantCovers(t, jpegsIn(dest), map[string]string{
		reZero + "/cover.jpg": "/rezero.jpg",
		reZero + "/" + reZero + "/" + rzName + " ED Single - STYX HELIX [MYTH & ROID]/cover.jpg": helixCover,
	})
	dest = t.TempDir()
	if n, err = transfer.DownloadCoversOnly(t.Context(), client, []string{onCloud}, entries, dest, nil); err != nil || n != 2 {
		t.Errorf("of an album: saved %d, %v", n, err)
	}
	wantCovers(t, jpegsIn(dest), map[string]string{
		reZero + "/cover.jpg": "/rezero.jpg",
		reZero + "/" + reZero + "/" + rzName + " ED Single - STYX HELIX [MYTH & ROID]/cover.jpg": helixCover,
	})
	// What was downloaded of it already isn't counted twice: a single of three
	// songs, sold under another artist's name, is told by their number.
	album := "2020.01.01 - Three Songs (ABC-1)"
	three := albumstest.MP3("TALB", "Three Songs", "TPE1", "Someone")
	of3 := map[string][]byte{}
	for _, name := range []string{"01.mp3", "02.mp3", "03.mp3"} {
		of3["OSTs/Animes/R/"+reZero+"/"+album+"/"+name] = three
	}
	albumstest.Serve(t, &albums.APIURL, map[string][]albumstest.Album{rzJP: {{Artist: "Another", Title: "Three Songs (" + rzJP + ")", Songs: 3, Date: "2020-01"}}})
	dest = t.TempDir()
	writeAll(t, dest, map[string]string{reZero + "/" + album + "/01.mp3": string(three), reZero + "/" + album + "/02.mp3": string(three)})
	for range 2 { // the second time it has one, which stays
		if _, err = transfer.DownloadCoversOnly(t.Context(), anitsutest.Serve(t, of3).Client, []string{"OSTs/Animes/R/" + reZero}, entries, dest, nil); err != nil {
			t.Error(err)
		}
		wantCovers(t, jpegsIn(dest), map[string]string{reZero + "/cover.jpg": "/rezero.jpg", reZero + "/" + album + "/cover.jpg": "Three Songs (" + rzJP + ")"})
	}
	store = albumstest.Serve(t, &albums.APIURL, sells)

	// Who keeps their OSTs in one folder has the anime in it, not over it.
	home = t.TempDir()
	writeAll(t, home, map[string]string{
		"someone/OST/" + reZero + "/One/01.mp3": "no tags", "someone/OST/" + rzName + " BD/Two/01.mp3": "no tags", "someone/OST/" + reZero + "/01.mp3": "no tags",
		"someone/OST/Zzyzx/Three/01.mp3": "no tags",
	})
	if _, err = transfer.DownloadCoversOnly(t.Context(), nil, []string{"local:" + filepath.Join(home, "someone", "OST")}, entries, t.TempDir(), nil); err != nil {
		t.Error(err)
	}
	wantCovers(t, jpegsIn(home), map[string]string{
		"someone/OST/" + reZero + "/One/cover.jpg": "/rezero.jpg", "someone/OST/" + rzName + " BD/Two/cover.jpg": "/rezero.jpg", "someone/OST/" + reZero + "/cover.jpg": "/rezero.jpg",
	})
	// What isn't known for an anime's is nobody else's business.
	if asked := strings.Join(store.Asked(), "|"); !strings.Contains(asked, rzJP) || strings.Contains(asked, "someone") || strings.Contains(asked, "Zzyzx") || strings.Contains(asked, "Three") {
		t.Errorf("asked the store about %q", asked)
	}
	// Without a session only the anime's cover is known.
	if n, err = transfer.DownloadCoversOnly(t.Context(), nil, []string{onCloud}, entries, t.TempDir(), nil); err != nil || n != 1 {
		t.Errorf("without a session: saved %d, %v", n, err)
	}
	// An anime that the catalog doesn't have is looked for by the cloud's name.
	albumstest.Serve(t, &albums.APIURL, map[string][]albumstest.Album{"Zzyzx": {{Artist: "Someone", Title: "Zzyzx OP - Blue Sky", Songs: 1, Date: "2020-01"}}})
	dest = t.TempDir()
	unknown := anitsutest.Serve(t, map[string][]byte{"OSTs/Animes/Z/Zzyzx/Zzyzx OP - Blue Sky/01.mp3": albumstest.MP3("TPE1", "Someone")}).Client
	if n, err = transfer.DownloadCoversOnly(t.Context(), unknown, []string{"OSTs/Animes/Z/Zzyzx"}, entries, dest, nil); err != nil || n != 1 {
		t.Errorf("of an unknown anime: saved %d, %v", n, err)
	}
	wantCovers(t, jpegsIn(dest), map[string]string{"Zzyzx/Zzyzx OP - Blue Sky/cover.jpg": "Zzyzx OP - Blue Sky"})
	// One that can't be fetched is told too.
	lost := another(entries, "Zzyzx", "x")
	lost.ID = 77 // no other has its place in the cache
	lost.Image = "http://127.0.0.1:1/x.jpg"
	if n, err = transfer.DownloadCoversOnly(t.Context(), nil, []string{"Animes/Letra Z/Zzyzx"}, []catalog.Entry{lost}, t.TempDir(), nil); n != 0 || err == nil || !strings.HasPrefix(err.Error(), "nenhuma capa salva: ") {
		t.Errorf("of one that can't be fetched: saved %d, %v", n, err)
	}
	// What nobody knows is told.
	if n, err = transfer.DownloadCoversOnly(t.Context(), client, []string{"Animes/Letra Z/Zzyzx"}, entries, t.TempDir(), nil); err == nil || n != 0 {
		t.Errorf("of nothing: saved %d, %v", n, err)
	}
}

// A picture close by that says it is the front is the cover of an album, and
// what its songs say when they are all of it.
func TestWhatIsInAnAlbumsFolder(t *testing.T) {
	entries := rzEntries(t)
	albumstest.Serve(t, &albums.APIURL, sells)
	var asPNG bytes.Buffer
	if err := png.Encode(&asPNG, image.NewGray(image.Rect(0, 0, 200, 200))); err != nil {
		t.Fatal(err)
	}
	mine, other := picture(t, 300, 300, 10), picture(t, 300, 300, 60)
	helix, memento := albumstest.MP3("TALB", "STYX HELIX", "TPE1", "MYTH & ROID", "TYER", "2016"), albumstest.MP3("TALB", "Memento", "TPE1", "nonoc", "TYER", "2020")
	files := map[string][]byte{}
	for p, data := range map[string][]byte{
		"Discs/CD1/01.mp3": nil, "Discs/CD2/cover.jpg": other, "Discs/Scans/cover.jpg": mine, // CD2 may be another edition
		"Outer/01.mp3": nil, "Outer/Bonus/01.mp3": nil, "Outer/Bonus/cover.jpg": other,
		"As PNG/01.flac": nil, "As PNG/Scans/Front.png": asPNG.Bytes(),
		"Of several/01.mp3": helix, "Of several/02.mp3": memento,
		"Of one/01.mp3": helix, "Of one/02.mp3": helix,
	} {
		files[rzOST+"/"+p] = data
	}
	client := anitsutest.Serve(t, files).Client
	found, err := client.ResolveTargets(t.Context(), []string{rzOST}, nil)
	if err != nil {
		t.Fatal(err)
	}
	wantCovers(t, coversOf(transfer.BuildPlanWithExtras(t.Context(), found, transfer.PlanExtrasOptions{Client: client, Catalog: entries, IncludeCovers: true})), map[string]string{
		reZero + "/Discs/CD1/cover.jpg":  string(mine),
		reZero + "/Outer/cover.jpg":      "/rezero.jpg",
		reZero + "/As PNG/cover.png":     asPNG.String(),
		reZero + "/Of several/cover.jpg": "/rezero.jpg",
		reZero + "/Of one/cover.jpg":     "TVアニメ「" + rzJP + "」エンディングテーマ「STYX HELIX」 - EP",
	})
}

// What was restored, or comes from this device, is in the folders that are
// asked for: each album there that has no picture gets one.
func TestAlbumsThatAreThereGetCovers(t *testing.T) {
	entries := rzEntries(t)
	albumstest.Serve(t, &albums.APIURL, nil)
	dest, src := t.TempDir(), t.TempDir()
	writeAll(t, dest, map[string]string{
		reZero + "/OST/One/01.mp3": "there", reZero + "/OST/Mine/01.mp3": "there", reZero + "/OST/Mine/foto.png": "mine", "CLANNAD/OST/Other/01.mp3": "there",
	})
	writeAll(t, src, map[string]string{"01.mp3": "to come"})
	coming := func(rel string) paths.PlannedItem {
		return paths.PlannedItem{RelPath: rel, LocalPath: filepath.Join(src, "01.mp3"), Size: 7}
	}
	opts := transfer.PlanExtrasOptions{Catalog: entries, Dest: dest, IncludeCovers: true,
		ItemPaths: []string{reZero + "/OST/One/01.mp3", reZero + "/OST/Mine/01.mp3", reZero + "/OST/Gone/01.mp3", "CLANNAD/OST/Other/01.mp3", reZero + "/OST/"},
		Others:    []paths.PlannedItem{coming(reZero + "/OST/Coming/01.mp3"), coming(reZero + "/OST/Pictured/01.mp3"), {RelPath: reZero + "/OST/Pictured/scan.jpg"}},
	}
	attach := func(root string) map[string]string {
		return coversOf(transfer.AttachExtrasForRoots(t.Context(), paths.Plan{}, []string{root}, nil, opts))
	}
	wantCovers(t, attach(reZero), map[string]string{
		reZero + "/cover.jpg": "/rezero.jpg", reZero + "/OST/One/cover.jpg": "/rezero.jpg", reZero + "/OST/Coming/cover.jpg": "/rezero.jpg",
	})
	// A folder that tells nothing leaves it to the album's.
	opts.ItemPaths, opts.Others = nil, []paths.PlannedItem{coming("Season 1/OST/" + rzName + " OST/01.mp3"), coming("Downloads/Zzyzx OST/01.mp3")}
	opts.Catalog = append(slices.Clone(entries), another(entries, "Down Load", "wrong"))
	wantCovers(t, attach("Season 1"), map[string]string{"Season 1/OST/" + rzName + " OST/cover.jpg": "/rezero.jpg"})
	wantCovers(t, attach("Downloads"), map[string]string{})

	opts.Catalog, opts.IncludeCovers, opts.IncludeOST = entries, false, true
	wantCovers(t, attach("Season 1"), map[string]string{})
}

// A download again doesn't touch the pictures that are there.
func TestAlbumCoversDoNotReplacePictures(t *testing.T) {
	entries := rzEntries(t)
	albumstest.Serve(t, &albums.APIURL, sells)
	song := albumstest.MP3("TALB", "STYX HELIX", "TPE1", "MYTH & ROID", "TYER", "2016")
	client := anitsutest.Serve(t, map[string][]byte{rzOST + "/STYX HELIX Single/01.mp3": song}).Client
	found, err := client.ResolveTargets(t.Context(), []string{rzOST}, nil)
	if err != nil {
		t.Fatal(err)
	}
	dest := t.TempDir()
	dir := filepath.Join(dest, reZero, "STYX HELIX Single")
	run := func(force bool) {
		t.Helper()
		plan := transfer.BuildPlanWithExtras(t.Context(), found, transfer.PlanExtrasOptions{Client: client, Catalog: entries, IncludeCovers: true})
		if err := transfer.DownloadLocal(t.Context(), client, plan, transfer.LocalDownloadOptions{DestDir: dest, Force: force}); err != nil {
			t.Fatal(err)
		}
	}
	names := func() (out []string) {
		got, _ := os.ReadDir(dir)
		for _, e := range got {
			out = append(out, e.Name())
		}
		return out
	}
	run(false)
	if got := names(); !slices.Equal(got, []string{"01.mp3", "cover.jpg"}) {
		t.Fatalf("there is %q", got)
	}
	if err := os.Rename(filepath.Join(dir, "cover.jpg"), filepath.Join(dir, "minha foto.png")); err != nil {
		t.Fatal(err)
	}
	run(false)
	if got := names(); !slices.Equal(got, []string{"01.mp3", "minha foto.png"}) {
		t.Errorf("again, there is %q", got)
	}
	run(true)
	if got := names(); !slices.Equal(got, []string{"01.mp3", "cover.jpg", "minha foto.png"}) {
		t.Errorf("forced, there is %q", got)
	}
}

// An album that got its anime's cover, as the store didn't answer in time, gets
// its own once only covers are asked for.
func TestStopgapCoversAreReplaced(t *testing.T) {
	entries := rzEntries(t)
	// What JFIF and Exif put first has to stay there.
	const first = "\xff\xd8" + "\xff\xe0\x00\x10JFIF\x00\x01\x01\x00\x00\x01\x00\x01\x00\x00" + "\xff\xe1\x00\x08Exif\x00\x00"
	rest := string(picture(t, 225, 318, 60)[2:])
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(first + rest)) }))
	t.Cleanup(srv.Close)
	entries[0].Image = srv.URL + "/anime.jpg"
	store := albumstest.Serve(t, &albums.APIURL, sells)
	store.Refuse = func(string) bool { return true }

	dest := t.TempDir()
	ost := filepath.Join(dest, reZero, "OST")
	song := string(albumstest.MP3("TALB", "STYX HELIX", "TPE1", "MYTH & ROID", "TYER", "2016"))
	writeAll(t, ost, map[string]string{"STYX HELIX/01.mp3": song, "Nothing/01.mp3": "no tags"})
	covers := func(want int) map[string]string {
		t.Helper()
		if n, err := transfer.DownloadCoversOnly(t.Context(), nil, []string{"local:" + ost}, entries, dest, nil); err != nil || n != want {
			t.Errorf("saved %d, %v; want %d", n, err, want)
		}
		return jpegsIn(ost)
	}
	got := covers(2)
	stopgap := got["STYX HELIX/cover.jpg"]
	mark, ok := strings.CutPrefix(stopgap, first)
	mark, ok2 := strings.CutSuffix(mark, rest)
	if !ok || !ok2 || !strings.HasPrefix(mark, "\xff\xfe\x00") || int(mark[3]) != len(mark)-2 || got["Nothing/cover.jpg"] != stopgap {
		t.Fatalf("got %q, marked with %q", got, mark)
	}
	if _, _, err := image.Decode(strings.NewReader(stopgap)); err != nil {
		t.Error(err)
	}
	wantCovers(t, covers(0), got) // the store is still away

	// A transfer has no time for that.
	store.Refuse = nil
	store.Asked()
	plan := transfer.AttachExtrasForRoots(t.Context(), paths.Plan{}, []string{reZero}, nil, transfer.PlanExtrasOptions{
		Catalog: entries, Dest: dest, IncludeCovers: true, ItemPaths: []string{reZero + "/OST/STYX HELIX/01.mp3", reZero + "/OST/Nothing/01.mp3"},
	})
	if names := slices.Collect(maps.Keys(coversOf(plan))); !slices.Equal(names, []string{reZero + "/cover.jpg"}) || len(store.Asked()) > 0 {
		t.Errorf("a transfer brings %q", names)
	}

	got["STYX HELIX/cover.jpg"] = "TVアニメ「" + rzJP + "」エンディングテーマ「STYX HELIX」 - EP"
	wantCovers(t, covers(1), got)
	store.Asked()
	wantCovers(t, covers(0), got)
	if asked := store.Asked(); len(asked) > 0 {
		t.Errorf("asked again about %q", asked)
	}

	// What someone chose stays, even if it is the anime's.
	got["STYX HELIX/cover.jpg"] = first + rest
	writeAll(t, ost, map[string]string{"STYX HELIX/cover.jpg": first + rest})
	wantCovers(t, covers(0), got)
	// So does what they put beside a stopgap.
	got["STYX HELIX/cover.jpg"], got["STYX HELIX/scan.jpg"] = stopgap, "yours"
	writeAll(t, ost, map[string]string{"STYX HELIX/cover.jpg": stopgap, "STYX HELIX/scan.jpg": "yours"})
	wantCovers(t, covers(0), got)

	// A front that came later takes the place of one, when it goes by its name.
	var asPNG bytes.Buffer
	if err := png.Encode(&asPNG, image.NewGray(image.Rect(0, 0, 200, 200))); err != nil {
		t.Fatal(err)
	}
	writeAll(t, ost, map[string]string{"Nothing/Scans/Front.png": asPNG.String()})
	covers(0)
	if _, err := os.Stat(filepath.Join(ost, "Nothing", "cover.png")); err == nil {
		t.Error("there are two covers")
	}
	front := string(picture(t, 300, 300, 10))
	writeAll(t, ost, map[string]string{"Nothing/Scans/Front.jpg": front})
	got["Nothing/cover.jpg"], got["Nothing/Scans/Front.jpg"] = front, front
	wantCovers(t, covers(1), got)
}

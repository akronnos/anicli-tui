package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/backup"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/config"
	"anicli-tui/internal/mal"
	"anicli-tui/internal/releases/releasestest"
	"anicli-tui/internal/seadex"
	"anicli-tui/internal/seadex/seadextest"
	"anicli-tui/internal/seasons"
	"anicli-tui/internal/seasons/seasonstest"
	"anicli-tui/internal/transfer"
)

func backupTestCatalog() []catalog.Entry {
	entry := func(id int64, name, title string, eps int64, alt ...string) catalog.Entry {
		return catalog.Entry{ID: id, MALID: id, Name: name, Path: "Animes/Letra X", Title: title, AltTitles: alt, Episodes: &eps}
	}
	return []catalog.Entry{
		entry(31240, "Re-Zero kara Hajimeru Isekai Seikatsu", "Re:ZERO -Starting Life in Another World-", 25, "Re:Zero kara Hajimeru Isekai Seikatsu"),
		entry(41457, "86 Eighty-Six", "86 Eighty-Six", 11, "86"),
		entry(1535, "Death Note", "Death Note", 37),
		entry(21, "One Piece", "One Piece", 0),
	}
}

// uploadTo sends files, each with its own path in it, as a container.
func uploadTo(t *testing.T, remote, password, container string, files []string) {
	t.Helper()
	src := t.TempDir()
	for _, rel := range files {
		p := filepath.Join(src, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(rel), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	top, _, _ := strings.Cut(files[0], "/")
	plan, err := transfer.BuildLocalPlan([]string{filepath.Join(src, top)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := archive.Upload(t.Context(), nil, plan, transfer.StreamOptions{RemoteDir: remote, ContainerName: container, Password: password, DriveChunkSize: "8M"}, archive.IfExistsAdd); err != nil {
		t.Fatal(err)
	}
}

func TestBackupCommand(t *testing.T) {
	t.Cleanup(func() { archive.EnableRemoteListDaemon(false) }) // as Execute does
	if _, err := exec.LookPath("rclone"); err != nil {
		t.Skip("rclone isn't available")
	}
	t.Setenv("ANICLI_CONFIG_DIR", t.TempDir())
	t.Setenv("ANICLI_DATA_DIR", t.TempDir())
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	t.Setenv("ANICLI_PASSWORD", "right")
	srv := seasonstest.Serve(t, &seasons.APIURL)
	remote := ":local:" + t.TempDir()

	run := func(args ...string) (stdout, stderr string, err error) {
		t.Helper()
		var out, warn strings.Builder
		root := NewRootCmd(nil)
		root.SetArgs(args)
		root.SetOut(&out)
		root.SetErr(&warn)
		err = root.Execute()
		return out.String(), warn.String(), err
	}
	if _, _, err := run("backup"); err == nil || !strings.Contains(err.Error(), "default_remote") {
		t.Errorf("without a remote: %v", err)
	}
	if _, _, err := run("config", "set", "default_remote", remote); err != nil {
		t.Fatal(err)
	}
	if _, _, err := run("backup", "--status", "any"); err == nil {
		t.Error("took a status that doesn't exist")
	}

	upload := func(password, container string, files []string) {
		t.Helper()
		uploadTo(t, remote, password, container, files)
	}
	const rz = "Re-Zero kara Hajimeru Isekai Seikatsu/"
	upload("right", "Eighty", numbered("86 Eighty-Six/86 - %02d.mkv", 11))
	upload("right", "RZ", numbered(rz+"[2024] Re Zero kara Hajimeru Isekai Seikatsu 3rd Season/Re Zero S3 - %02d.mkv", 14))
	upload("another", "Old", []string{"Old/01.mkv"})

	// "Death Note" is only in the folders on Anitsu.
	cat := backupTestCatalog()
	if err := catalog.SaveCache(cat[:2]); err != nil {
		t.Fatal(err)
	}
	if err := catalog.SaveCloudFoldersCache(cat[2:]); err != nil {
		t.Fatal(err)
	}
	upload("right", "DN", numbered("Death Note/Death Note - %02d.mkv", 3))

	out, warn, err := run("backup")
	if err != nil {
		t.Fatal(err, warn)
	}
	for _, want := range []string{"3 anime in the backup", "\nIncomplete: 2\n", "Death Note\n    3 ep", "… Death Note: 3 of 37 ep\n",
		"… Re:Zero kara Hajimeru Isekai Seikatsu 3rd Season: 14 of 16 ep, missing 15, 16", "\nIn the backup: 1\n  86 Eighty-Six\n    11 ep", "\nNot read: 1\n", "Old.tar.enc: another password"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in:\n%s", want, out)
		}
	}
	if !strings.Contains(warn, "without the MyAnimeList list") {
		t.Errorf("warned %q", warn)
	}
	if out, _, err = run("backup", "--missing"); err != nil || strings.Contains(out, "No backup: 1") || !strings.Contains(out, "Incomplete: 2") {
		t.Errorf("--missing: %v\n%s", err, out)
	}
	asked := srv.Requests.Load()

	out, _, err = run("backup", "--json")
	var got struct {
		Remotes []string
		Size    int64
		Missing []backupAnimeJSON
		Partial []backupAnimeJSON
		Whole   []backupAnimeJSON
		Unread  []struct{ Container, Error string }
	}
	if jerr := json.Unmarshal([]byte(out), &got); err != nil || jerr != nil {
		t.Fatal(err, jerr, out)
	}
	if !slices.Equal(got.Remotes, []string{remote}) || got.Size == 0 || got.Missing == nil || len(got.Missing) != 0 || len(got.Partial) != 2 || len(got.Whole) != 1 || len(got.Unread) != 1 {
		t.Fatalf("%+v", got)
	}
	if s := got.Partial[1].Seasons; len(s) != 1 || s[0].MALID != 54857 || s[0].Want != 16 || len(s[0].Episodes) != 14 || !strings.HasSuffix(got.Partial[1].Containers[0], "/RZ.tar.enc") {
		t.Errorf("Re:Zero: %+v", got.Partial[1])
	}
	if n := srv.Requests.Load(); n != asked {
		t.Errorf("asked AniList %d more times", n-asked)
	}

	// What is clearly worse than a release on SeaDex.
	koala := seadex.Release{Group: "koala", Best: true, Tracker: "Nyaa", URL: "https://nyaa.si/view/7", Hash: strings.Repeat("ab", 20), Tags: []string{"Broken"}}
	for _, f := range numbered("Re.Zero.S03E%02d.1080p.BluRay.x265-koala.mkv", 16) {
		koala.Files = append(koala.Files, seadex.File{Name: f, Size: 1 << 30})
	}
	dex := seadextest.Serve(t, seadex.Entry{AniList: seasonstest.AniList(54857), Releases: []seadex.Release{koala}})
	const third, theirs = "Re:Zero kara Hajimeru Isekai Seikatsu 3rd Season", "nyaa:https://nyaa.si/view/7"
	mine := "remote:" + got.Partial[1].Containers[0] + "|" + rz + "[2024] Re Zero kara Hajimeru Isekai Seikatsu 3rd Season"
	out, warn, err = run("backup", "upgrades")
	size := int64(len(rz + "[2024] Re Zero kara Hajimeru Isekai Seikatsu 3rd Season/Re Zero S3 - 01.mkv"))
	wantOut := "1 of the 3 seasons in the backup have a clearly better release on SeaDex · 2 aren't on SeaDex\n\n" +
		third + "\n  " + transfer.FormatBytes(size) + " → 1.0 GiB per ep.\n  " + mine + "\n  ★ koala · 1080p HEVC · 16.0 GiB (something in it is broken)\n    " + theirs +
		"\n\nTo see one side by side with yours:\n  anicli compare '" + mine + "' '" + theirs + "'\n"
	if err != nil || out != wantOut {
		t.Errorf("%v, says\n%s\nwant\n%s", err, out, wantOut)
	}
	if strings.Contains(warn, "MyAnimeList") { // the list only gives the order
		t.Errorf("warned %q", warn)
	}
	out, warn, err = run("backup", "upgrades", "--json")
	var ups struct {
		Seasons, Best, Closed, Unknown int
		Upgrades                       []struct {
			Title, Target string
			MALID         int64 `json:"mal_id"`
			Mine          struct {
				Size int64 `json:"episode_size"`
			}
			Releases []struct {
				Group, Target, Codec, Source string
				Height                       int
				Best                         bool
				Tags                         []string
				Size                         int64
				Episode                      int64 `json:"episode_size"`
			}
		}
	}
	if jerr := json.Unmarshal([]byte(out), &ups); err != nil || jerr != nil || ups.Seasons != 3 || ups.Unknown != 2 || len(ups.Upgrades) != 1 {
		t.Fatalf("%v, %v\n%s", err, jerr, out)
	}
	if u := ups.Upgrades[0]; u.Title != third || u.Target != mine || u.MALID != 54857 || u.Mine.Size != size || len(u.Releases) != 1 {
		t.Errorf("%+v", u)
	} else if r := u.Releases[0]; r.Group != "koala" || r.Target != theirs || r.Codec != "HEVC" || r.Source != "bd" || r.Height != 1080 || !r.Best || r.Size != 16<<30 || r.Episode != 1<<30 || !slices.Equal(r.Tags, []string{"Broken"}) {
		t.Errorf("%+v", r)
	}
	if n := len(dex.Asked()); n != 1 {
		t.Errorf("asked SeaDex %d times", n)
	}
	// Its files aren't videos, so it goes by their names, and says so.
	if !strings.Contains(warn, "Warning: 1 file couldn't be read, and goes by its name: ") {
		t.Errorf("warned %q", warn)
	}
	// What came since is marked, until it was shown.
	newer := koala
	newer.Group, newer.URL = "newer", "https://nyaa.si/view/8"
	seadextest.Serve(t, seadex.Entry{AniList: seasonstest.AniList(54857), Releases: []seadex.Release{koala, newer}})
	const label = "★ newer · 1080p HEVC · 16.0 GiB (something in it is broken)"
	if out, _, err = run("backup", "upgrades", "--refresh"); err != nil || strings.Count(out, " · new") != 1 || !strings.Contains(out, "per ep.\n  "+mine+"\n  "+label+" · new\n    nyaa:https://nyaa.si/view/8\n  ★ koala") {
		t.Errorf("%v, says\n%s", err, out)
	}
	if out, _, err = run("backup", "upgrades"); err != nil || strings.Contains(out, " · new") || !strings.Contains(out, label) {
		t.Errorf("%v, says\n%s", err, out)
	}
	newer.URL = "https://nyaa.si/view/9"
	seadextest.Serve(t, seadex.Entry{AniList: seasonstest.AniList(54857), Releases: []seadex.Release{koala, newer}})
	if out, _, err = run("backup", "upgrades", "--refresh", "--json"); err != nil || strings.Count(out, `"new": true`) != 1 {
		t.Errorf("%v, says\n%s", err, out)
	}
	if out, _, err = run("backup", "upgrades", "--json"); err != nil || strings.Contains(out, `"new"`) {
		t.Errorf("%v, says\n%s", err, out)
	}
	dex = seadextest.Serve(t, seadex.Entry{AniList: seasonstest.AniList(54857), Releases: []seadex.Release{koala}})
	if _, _, err = run("backup", "upgrades", "--refresh"); err != nil {
		t.Error(err)
	}
	dex.Fail(true)
	if out, warn, err = run("backup", "upgrades", "--refresh"); err != nil || out != wantOut || !strings.Contains(warn, "this is what was known before: SeaDex: HTTP 502") {
		t.Errorf("SeaDex is away: %v, %q\n%s", err, warn, out)
	}
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	if err := catalog.SaveCache(cat[:2]); err != nil {
		t.Fatal(err)
	}
	if out, _, err = run("backup", "upgrades"); err == nil || !strings.Contains(err.Error(), "couldn't look for better releases: SeaDex: HTTP 502") {
		t.Errorf("nothing is known: %v\n%s", err, out)
	}
}

func numbered(format string, n int) (out []string) {
	for i := 1; i <= n; i++ {
		out = append(out, fmt.Sprintf(format, i))
	}
	return out
}

// The command reads what the names don't say.
func TestBackupUpgradesLooksInside(t *testing.T) {
	t.Cleanup(func() { archive.EnableRemoteListDaemon(false) }) // as Execute does
	if _, err := exec.LookPath("rclone"); err != nil {
		t.Skip("rclone isn't available")
	}
	for _, v := range []string{"ANICLI_CONFIG_DIR", "ANICLI_DATA_DIR", "ANICLI_CACHE_DIR"} {
		t.Setenv(v, t.TempDir())
	}
	t.Setenv("ANICLI_PASSWORD", "right")
	seasonstest.Serve(t, &seasons.APIURL)
	const show = "Re-Zero kara Hajimeru Isekai Seikatsu/[2024] Re Zero kara Hajimeru Isekai Seikatsu 3rd Season/"
	files := map[string][]byte{}
	for _, f := range numbered(show+"Re Zero S3 - %02d [BD].mkv", 14) {
		files[f] = releasestest.MKV("V_AV1", 720, 0)
	}
	c := releasestest.Container(t, "RZ", "right", files)
	settings := config.DefaultSettings()
	settings.DefaultRemote = strings.TrimSuffix(c.Target, "/"+c.Name)
	if err := config.Save(settings); err != nil {
		t.Fatal(err)
	}
	if err := catalog.SaveCache(backupTestCatalog()); err != nil {
		t.Fatal(err)
	}
	koala := seadex.Release{Group: "koala", Best: true, Tracker: "Nyaa", URL: "https://nyaa.si/view/7", Hash: strings.Repeat("ab", 20)}
	for _, f := range numbered("Re.Zero.S03E%02d.1080p.BluRay.x265-koala.mkv", 16) {
		koala.Files = append(koala.Files, seadex.File{Name: f, Size: 1 << 30})
	}
	seadextest.Serve(t, seadex.Entry{AniList: seasonstest.AniList(54857), Releases: []seadex.Release{koala}})
	var out, warn strings.Builder
	root := NewRootCmd(nil)
	root.SetArgs([]string{"backup", "upgrades", "--json"})
	root.SetOut(&out)
	root.SetErr(&warn)
	if err := root.Execute(); err != nil || warn.String() != "" || !strings.Contains(out.String(), `"height": 720`) || !strings.Contains(out.String(), `"codec": "AV1"`) {
		t.Errorf("%v, %q\n%s", err, warn.String(), out.String())
	}
}

func TestQuoted(t *testing.T) {
	for s, want := range map[string]string{"remote:g:a.tar.enc|A B": "'remote:g:a.tar.enc|A B'", "Hell's $HOME": `'Hell'\''s $HOME'`} {
		if got := quoted(s); got != want {
			t.Errorf("%s, want %s", got, want)
		}
	}
}

// With a list: what is on it and not in the backup, and the copies.
func TestPrintBackup(t *testing.T) {
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	seasonstest.Serve(t, &seasons.APIURL)
	box := func(target string, files ...string) backup.Container {
		c := backup.Container{Target: target, Name: target[strings.LastIndex(target, "/")+1:], Read: true}
		for _, f := range files {
			c.Files = append(c.Files, backup.File{Path: f, Size: 1 << 30})
			c.Size += 1 << 30
		}
		return c
	}
	item := func(id int64, title, status string, eps, score int) mal.UserAnimeItem {
		return mal.UserAnimeItem{Node: mal.AnimeNode{ID: id, Title: title, NumEpisodes: eps, MediaType: "tv"}, ListStatus: mal.ListStatus{Status: status, Score: score}}
	}
	cs := []backup.Container{
		box("gdrive:Animes/86.tar.enc", numbered("86 Eighty-Six/86 - %02d.mkv", 11)...),
		box("dropbox:Animes/Eight.tar.enc", numbered("86 Eighty-Six/86 - %02d.mkv", 11)...),
		box("gdrive:Animes/RZ.tar.enc", numbered("Re-Zero kara Hajimeru Isekai Seikatsu/Re Zero kara Hajimeru Isekai Seikatsu 3rd Season/S3 - %02d.mkv", 16)...),
		{Target: "gdrive:Animes/Old.tar.enc", Name: "Old.tar.enc", Err: "another password"},
	}
	matched := mal.MatchAgainstCatalog([]mal.UserAnimeItem{
		item(31240, "Re:Zero kara Hajimeru Isekai Seikatsu", mal.StatusCompleted, 25, 9),
		item(41457, "86", mal.StatusCompleted, 11, 10),
		item(1535, "Death Note", mal.StatusCompleted, 37, 10),
		item(21, "One Piece", mal.StatusCompleted, 0, 0),
		item(777, "One That Anitsu Has Not", mal.StatusCompleted, 12, 0),
		item(888, "Other Just Planned", mal.StatusPlanToWatch, 12, 0),
	}, backupTestCatalog())
	remotes := []string{"gdrive:Animes", "dropbox:Animes"}
	inv := backup.Identify(t.Context(), cs, backupTestCatalog(), false)
	rep := inv.Report(matched, func(s string) bool { return s == mal.StatusCompleted })

	var out bytes.Buffer
	printBackup(&out, rep, remotes, mal.StatusCompleted, false)
	want := `2 anime in the backup, 38.0 GiB on gdrive:Animes and dropbox:Animes

Not in the backup: 3 anime of your MAL list (Completed)
  Note: 1 container wasn't read (Old.tar.enc): what is in it shows as missing.
  Death Note
    ★10 · 37 ep
  One Piece
  One That Anitsu Has Not
    12 ep · not on Anitsu

Incomplete: 1
  Re-Zero kara Hajimeru Isekai Seikatsu
    ★9 · 16 ep · 16.0 GiB
    ✗ Re:Zero kara Hajimeru Isekai Seikatsu (25 ep)

In the backup: 1
  86 Eighty-Six
    ★10 · 11 ep · 22.0 GiB

Stored more than once: 11.0 GiB to spare
  11.0 GiB in 2 identical copies
    gdrive:Animes/86.tar.enc
    dropbox:Animes/Eight.tar.enc

Not read: 1
  gdrive:Animes/Old.tar.enc: another password
`
	if out.String() != want {
		t.Errorf("printed:\n%s\nwant:\n%s", out.String(), want)
	}

	raw, err := json.Marshal(backupJSON(rep, remotes, rep.Second("")))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"lacks":[{"mal_id":31240,"title":"Re:Zero kara Hajimeru Isekai Seikatsu","status":"completed","have":0,"want":25}]`,
		`"copies":[{"containers":["gdrive:Animes/86.tar.enc","dropbox:Animes/Eight.tar.enc"],"size":11811160064,"whole":true}]`} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("no %s in %s", want, raw)
		}
	}
}

// The same season in two releases, which aren't copies of each other.
func TestPrintBackupVersions(t *testing.T) {
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	box := func(target string, size int64, files ...string) backup.Container {
		c := backup.Container{Target: target, Name: target[strings.LastIndex(target, "/")+1:], Read: true}
		for _, f := range files {
			c.Files = append(c.Files, backup.File{Path: f, Size: size})
			c.Size += size
		}
		return c
	}
	cs := []backup.Container{
		box("gdrive:Animes/86.tar.enc", 1<<29, numbered("86 Eighty-Six/86 [Green] [WEB 720p]/86 - %02d.mkv", 11)...),
		box("dropbox:Animes/Eight.tar.enc", 2<<30, append(numbered("86 Eighty-Six/86 [Blue] [BD 1080p]/86 - %02d.mkv", 11), "86 Eighty-Six/86 [Blue] [BD 1080p]/NCOP 1.mkv")...),
	}
	rep := backup.Identify(t.Context(), cs, backupTestCatalog(), true).Report(nil, nil)
	var out bytes.Buffer
	printBackup(&out, rep, []string{"gdrive:Animes"}, "", false)
	want := `
In different versions: 1
  86 Eighty-Six
    11 ep + 1 extra · 24.0 GiB · [Blue] [BD 1080p]
      dropbox:Animes/Eight.tar.enc
    11 ep · 5.5 GiB · [Green] [WEB 720p]
      gdrive:Animes/86.tar.enc
`
	if !strings.HasSuffix(out.String(), want) || strings.Contains(out.String(), "Stored more than once") {
		t.Errorf("printed:\n%s\nwant at the end:\n%s", out.String(), want)
	}
	out.Reset()
	if printBackup(&out, rep, []string{"gdrive:Animes"}, "", true); strings.Contains(out.String(), "versions") {
		t.Errorf("--missing prints them too:\n%s", out.String())
	}
	raw, err := json.Marshal(backupJSON(rep, nil, rep.Second("")))
	if want := `"versions":[{"anime":"86 Eighty-Six","title":"86 Eighty-Six","mal_id":41457,"releases":[{"release":"[Blue] [BD 1080p]","episodes":11,"size":25769803776,"containers":["dropbox:Animes/Eight.tar.enc"]},{"release":"[Green] [WEB 720p]","episodes":11,"size":5905580032,"containers":["gdrive:Animes/86.tar.enc"]}]}]`; err != nil || !strings.Contains(string(raw), want) {
		t.Errorf("%v: no %s in %s", err, want, raw)
	}
}

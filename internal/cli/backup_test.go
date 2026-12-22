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
	"anicli-tui/internal/mal"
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

func TestBackupCommand(t *testing.T) {
	if _, err := exec.LookPath("rclone"); err != nil {
		t.Skip("rclone indisponível")
	}
	t.Setenv("ANICLI_CONFIG_DIR", t.TempDir())
	t.Setenv("ANICLI_DATA_DIR", t.TempDir())
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	t.Setenv("ANICLI_PASSWORD", "certa")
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
	if _, _, err := run("backup", "--status", "qualquer"); err == nil {
		t.Error("took a status that doesn't exist")
	}

	upload := func(password, container string, files []string) {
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
	const rz = "Re-Zero kara Hajimeru Isekai Seikatsu/"
	upload("certa", "Oitenta", numbered("86 Eighty-Six/86 - %02d.mkv", 11))
	upload("certa", "RZ", numbered(rz+"[2024] Re Zero kara Hajimeru Isekai Seikatsu 3rd Season/Re Zero S3 - %02d.mkv", 14))
	upload("outra", "Velho", []string{"Velho/01.mkv"})

	// "Death Note" is only in the folders on Anitsu.
	cat := backupTestCatalog()
	if err := catalog.SaveCache(cat[:2]); err != nil {
		t.Fatal(err)
	}
	if err := catalog.SaveCloudFoldersCache(cat[2:]); err != nil {
		t.Fatal(err)
	}
	upload("certa", "DN", numbered("Death Note/Death Note - %02d.mkv", 3))

	out, warn, err := run("backup")
	if err != nil {
		t.Fatal(err, warn)
	}
	for _, want := range []string{"3 anime(s) no backup", "\nIncompletos: 2\n", "Death Note\n    3 ep", "… Death Note: 3 de 37 ep\n",
		"… Re:Zero kara Hajimeru Isekai Seikatsu 3rd Season: 14 de 16 ep, falta 15, 16", "\nNo backup: 1\n  86 Eighty-Six\n    11 ep", "\nNão lidos: 1\n", "Velho.tar.enc: outra senha"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in:\n%s", want, out)
		}
	}
	if !strings.Contains(warn, "sem a lista do MyAnimeList") {
		t.Errorf("warned %q", warn)
	}
	if out, _, err = run("situacao", "--missing"); err != nil || strings.Contains(out, "No backup: 1") || !strings.Contains(out, "Incompletos: 2") {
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
}

func numbered(format string, n int) (out []string) {
	for i := 1; i <= n; i++ {
		out = append(out, fmt.Sprintf(format, i))
	}
	return out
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
		box("dropbox:Animes/Oito.tar.enc", numbered("86 Eighty-Six/86 - %02d.mkv", 11)...),
		box("gdrive:Animes/RZ.tar.enc", numbered("Re-Zero kara Hajimeru Isekai Seikatsu/Re Zero kara Hajimeru Isekai Seikatsu 3rd Season/S3 - %02d.mkv", 16)...),
		{Target: "gdrive:Animes/Velho.tar.enc", Name: "Velho.tar.enc", Err: "outra senha"},
	}
	matched := mal.MatchAgainstCatalog([]mal.UserAnimeItem{
		item(31240, "Re:Zero kara Hajimeru Isekai Seikatsu", mal.StatusCompleted, 25, 9),
		item(41457, "86", mal.StatusCompleted, 11, 10),
		item(1535, "Death Note", mal.StatusCompleted, 37, 10),
		item(21, "One Piece", mal.StatusCompleted, 0, 0),
		item(777, "Um Que o Anitsu Não Tem", mal.StatusCompleted, 12, 0),
		item(888, "Outro Só Planejado", mal.StatusPlanToWatch, 12, 0),
	}, backupTestCatalog())
	remotes := []string{"gdrive:Animes", "dropbox:Animes"}
	inv := backup.Identify(t.Context(), cs, backupTestCatalog(), false)
	rep := inv.Report(matched, func(s string) bool { return s == mal.StatusCompleted })

	var out bytes.Buffer
	printBackup(&out, rep, remotes, mal.StatusCompleted, false)
	want := `2 anime(s) no backup, 38.0 GiB em gdrive:Animes e dropbox:Animes

Fora do backup: 3 anime(s) da sua lista do MAL (Completo)
  Atenção: 1 contêiner não foi lido (Velho.tar.enc): o que há nele aparece como se faltasse.
  Death Note
    ★10 · 37 ep
  One Piece
  Um Que o Anitsu Não Tem
    12 ep · fora do Anitsu

Incompletos: 1
  Re-Zero kara Hajimeru Isekai Seikatsu
    ★9 · 16 ep · 16.0 GiB
    ✗ Re:Zero kara Hajimeru Isekai Seikatsu (25 ep)

No backup: 1
  86 Eighty-Six
    ★10 · 11 ep · 22.0 GiB

Guardado mais de uma vez: 11.0 GiB a mais
  11.0 GiB em 2 cópias iguais
    gdrive:Animes/86.tar.enc
    dropbox:Animes/Oito.tar.enc

Não lidos: 1
  gdrive:Animes/Velho.tar.enc: outra senha
`
	if out.String() != want {
		t.Errorf("printed:\n%s\nwant:\n%s", out.String(), want)
	}

	raw, err := json.Marshal(backupJSON(rep, remotes))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"lacks":[{"mal_id":31240,"title":"Re:Zero kara Hajimeru Isekai Seikatsu","status":"completed","have":0,"want":25}]`,
		`"copies":[{"containers":["gdrive:Animes/86.tar.enc","dropbox:Animes/Oito.tar.enc"],"size":11811160064,"whole":true}]`} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("no %s in %s", want, raw)
		}
	}
}

package cli

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/config"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/queue"
	"anicli-tui/internal/seasons"
	"anicli-tui/internal/seasons/seasonstest"
)

func TestSecondCopyCommands(t *testing.T) {
	if _, err := exec.LookPath("rclone"); err != nil {
		t.Skip("rclone indisponível")
	}
	t.Setenv("RCLONE_CONFIG", filepath.Join(t.TempDir(), "rclone.conf")) // never the user's remotes
	t.Setenv("ANICLI_CONFIG_DIR", t.TempDir())
	t.Setenv("ANICLI_DATA_DIR", t.TempDir())
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	t.Setenv("ANICLI_PASSWORD", "certa")
	seasonstest.Serve(t, &seasons.APIURL)
	t.Cleanup(func() { archive.SetBackupRemotes(nil) })
	dir := t.TempDir()
	remote, to := ":local:"+dir, filepath.Join(t.TempDir(), "Segunda")

	says := func(fails bool, want []string, args ...string) (stdout string) {
		t.Helper()
		var out, warn strings.Builder
		root := NewRootCmd(nil)
		root.SetArgs(args)
		root.SetOut(&out)
		root.SetErr(&warn)
		err := root.Execute()
		if (err != nil) != fails {
			t.Errorf("anicli %q: %v", args, err)
		}
		all := warn.String() + out.String()
		if err != nil {
			all += err.Error()
		}
		for _, w := range want {
			if !strings.Contains(all, w) {
				t.Errorf("anicli %q doesn't say %q:\n%s", args, w, all)
			}
		}
		return out.String()
	}

	says(true, []string{"nenhum remoto configurado"}, "backup", "copy")
	says(true, []string{"nenhum remoto configurado"}, "backup", "check")
	says(false, nil, "config", "set", "default_remote", remote)
	says(true, []string{"falta dizer onde fica a segunda cópia"}, "backup", "copy")
	says(true, []string{"falta dizer onde fica a segunda cópia"}, "backup", "check", "--second")
	says(true, []string{"já é do backup"}, "config", "set", "second_copy", dir+"/Segunda")
	says(true, []string{"já é do backup"}, "backup", "copy", "--to", dir)
	says(false, []string{"fica no mesmo disco que o sistema"}, "config", "set", "second_copy", to+"/")
	if s, err := config.Load(); err != nil || s.SecondCopy != to {
		t.Fatalf("saved %q, %v", s.SecondCopy, err)
	}

	uploadTo(t, remote, "certa", "Oitenta", numbered("86 Eighty-Six/86 - %02d.mkv", 3))
	uploadTo(t, remote, "certa", "Show", numbered("Show/Show - %02d.mkv", 2))
	uploadTo(t, remote, "outra", "Velho", []string{"Velho/01.mkv"})
	if err := catalog.SaveCache(backupTestCatalog()); err != nil {
		t.Fatal(err)
	}

	says(false, []string{"Segunda cópia em " + to + ": nada ainda\nSem segunda cópia: 3, com ", "\n  " + remote + "/Letra S/Show.tar.enc · ", "`anicli backup copy` copia todos"}, "backup")
	says(false, []string{"✓ 1 contêiner(es) copiado(s) para " + to}, "backup", "copy", "Show.tar.enc")
	kept := func(rel string) (same bool) {
		a, _ := os.ReadFile(filepath.Join(dir, rel))
		b, err := os.ReadFile(filepath.Join(to, rel))
		return err == nil && slices.Equal(a, b)
	}
	if !kept("Letra S/Show.tar.enc") || kept("Letra O/Oitenta.tar.enc") {
		t.Fatal("not only the one that was named was copied")
	}
	// All of it: the one with another password goes too, but nobody looks into it.
	says(false, []string{"✓ 2 contêiner(es) copiado(s) para " + to, "; 1 já estava(m) lá; 1 arquivo(s) sem conferir por dentro"}, "backup", "copy")
	if !kept("Letra O/Oitenta.tar.enc") {
		t.Error("not all were copied")
	}
	var got struct {
		Damaged []damagedJSON
		Second  struct {
			Place      string
			Containers int
			Lacks      []struct{ Container string }
		} `json:"second_copy"`
	}
	if err := json.Unmarshal([]byte(says(false, nil, "backup", "--json")), &got); err != nil || got.Second.Place != to || got.Second.Containers != 3 || len(got.Second.Lacks) != 0 || got.Damaged == nil {
		t.Errorf("%v: %+v", err, got)
	}

	// The disk changed something: only reading it again tells.
	there := filepath.Join(to, "Letra S", "Show.tar.enc")
	raw, err := os.ReadFile(there)
	st, serr := os.Stat(there)
	if err != nil || serr != nil {
		t.Fatal(err, serr)
	}
	if os.WriteFile(there, raw[:len(raw)-1100], 0o644) != nil || os.Chtimes(there, st.ModTime(), st.ModTime()) != nil {
		t.Fatal("can't cut it")
	}
	says(true, []string{"Com defeito:\n  Show.tar.enc (está cortado", "nem tudo deu certo: veja acima"}, "backup", "check", "--second", "Letra S/Show.tar.enc")
	says(true, []string{"Com defeito:\n  Show.tar.enc (está cortado"}, "backup", "check", "--second", "--again")
	says(false, []string{"\nCom defeito: 1\n  " + remote + "/Letra S/Show.tar.enc, na segunda cópia: está cortado", "\nSem segunda cópia: 1, com "}, "backup")
	says(false, []string{"✓ 1 contêiner(es) copiado(s) para " + to}, "backup", "copy", "Show.tar.enc")
	if !kept("Letra S/Show.tar.enc") {
		t.Error("the damaged one stayed")
	}
	says(false, []string{"1 já conferido(s) antes"}, "backup", "check", "Show.tar.enc")
	says(false, []string{"1 arquivo(s) inteiro(s)"}, "backup", "check", "--again", "Show.tar.enc")

	// A disk that isn't there, which isn't taken for an empty one.
	if err := os.Rename(to, to+" fora"); err != nil {
		t.Fatal(err)
	}
	says(true, []string{"o disco está ligado?", "use --anew"}, "backup", "copy", "Show.tar.enc")
	says(true, []string{"o disco está ligado?"}, "backup", "check", "--second")
	says(false, []string{"✓ 1 contêiner(es) copiado(s)"}, "backup", "copy", "--anew", "Show.tar.enc")
	says(false, []string{"✓ 1 contêiner(es) copiado(s) para " + to + " outra"}, "backup", "copy", "--to", to+" outra", "Show.tar.enc")
	if s, err := config.Load(); err != nil || s.SecondCopy != to {
		t.Errorf("--to was kept: %q, %v", s.SecondCopy, err)
	}
	if archive.KnownSecond(to) == nil || archive.KnownSecond(to+" outra") == nil {
		t.Error("what is at one of the places was forgotten")
	}
}

// A copy that is running gives way to what else is in the queue.
func TestTheQueueLetsOthersGoFirst(t *testing.T) {
	if _, err := exec.LookPath("rclone"); err != nil {
		t.Skip("rclone indisponível")
	}
	t.Setenv("RCLONE_CONFIG", filepath.Join(t.TempDir(), "rclone.conf"))
	t.Setenv("ANICLI_CONFIG_DIR", t.TempDir())
	t.Setenv("ANICLI_DATA_DIR", t.TempDir())
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	t.Setenv("ANICLI_PASSWORD", "certa")
	t.Cleanup(func() { archive.SetBackupRemotes(nil) })
	remote, to, dest := ":local:"+t.TempDir(), filepath.Join(t.TempDir(), "Segunda"), t.TempDir()
	if err := config.Save(config.Settings{DefaultRemote: remote, SecondCopy: to}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"Um", "Dois", "Quatro"} {
		uploadTo(t, remote, "certa", name, []string{name + "/ep1.mkv"})
	}
	src := filepath.Join(t.TempDir(), "Show")
	if os.Mkdir(src, 0o755) != nil || os.WriteFile(filepath.Join(src, "ep01.mkv"), []byte("video"), 0o644) != nil {
		t.Fatal("can't write")
	}
	q, err := queue.Open()
	if err != nil {
		t.Fatal(err)
	}
	for _, j := range []queue.Job{
		{Kind: queue.Copy, Label: "Copiar", Targets: []string{remote}, RemoteDir: to},
		{Kind: queue.Download, Label: "↓ Show", Targets: []string{paths.FormatLocalTarget(src)}, DestDir: dest},
	} {
		if _, err := q.Add(j); err != nil {
			t.Fatal(err)
		}
	}
	q.Close()
	var out strings.Builder
	root := NewRootCmd(nil)
	root.SetArgs([]string{"fila", "run"})
	root.SetOut(&out)
	root.SetErr(&out)
	if err := root.Execute(); err != nil {
		t.Fatal(err, out.String())
	}
	at := func(s string) int { return strings.Index(out.String(), s) }
	if a, b, c := at("… Copiar: deu a vez às outras transferências, e continua depois\n"), at("✓ ↓ Show\n"), at("✓ Copiar\n"); a < 0 || b < a || c < b {
		t.Errorf("printed:\n%s", out.String())
	}
	if all, _ := filepath.Glob(filepath.Join(to, "*", "*.tar.enc")); len(all) != 3 {
		t.Errorf("copied %q", all)
	}
}

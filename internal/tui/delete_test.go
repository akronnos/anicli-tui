package tui

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/backup"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/queue"
)

// deleteTest is a backup on two folders of the test, that rclone calls Google
// Drive. Nothing outside of the test's folder can be deleted: see TestMain.
type deleteTest struct {
	*Model
	t    *testing.T
	dirs [2]string // of um: and dois:
	log  string
}

// newDeleteTest has the backup with the given containers ("um:Letra S/X" ->
// its videos). script answers for rclone before the real one does.
func newDeleteTest(t *testing.T, script string, containers map[string][]string) *deleteTest {
	t.Helper()
	bin, err := exec.LookPath("rclone")
	if err != nil {
		t.Skip("rclone indisponível")
	}
	root := t.TempDir()
	d := &deleteTest{Model: muxTestModel(t, 42, 90), t: t, dirs: [2]string{filepath.Join(root, "1"), filepath.Join(root, "2")}, log: filepath.Join(root, "log")}
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	write := func(p, text string, mode os.FileMode) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), mode); err != nil {
			t.Fatal(err)
		}
	}
	conf, fake := filepath.Join(root, "rclone.conf"), filepath.Join(root, "rclone")
	write(conf, "[um]\ntype = alias\nremote = "+d.dirs[0]+"\n[dois]\ntype = alias\nremote = "+d.dirs[1]+"\n", 0o600)
	write(fake, "#!/bin/sh\nall=\"$*\"\ncase \"$1\" in deletefile|purge) echo \"$all\" >> '"+d.log+"';; config) printf '[x]\\ntype = drive\\n'; exit;; esac\n"+script+"\nexec "+bin+" \"$@\"\n", 0o755)
	for _, dir := range d.dirs {
		if err := os.MkdirAll(filepath.Join(dir, "Animes"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for name, videos := range containers {
		write(d.file(name), strings.Repeat("x", 1000+len(videos)), 0o644)
	}
	s := &d.settings
	s.RcloneBin, s.RcloneFlags = fake, []string{"--config", conf}
	s.DefaultRemote, s.ExtraRemotes, s.SyncRemote = "um:Animes", []string{"dois:Animes"}, "um:Animes/sync"
	archive.SetBackupRemotes(s.Remotes())
	t.Cleanup(func() { archive.SetBackupRemotes(nil) })
	d.catAll, d.catLoaded = backupCatalog(), true
	d.readBackup(containers)
	return d
}

// readBackup has the window of the backup know of containers as they are now.
func (d *deleteTest) readBackup(containers map[string][]string) {
	d.t.Helper()
	entries, err := archive.ListRemote(context.Background(), archive.ListOptions{RemoteDir: "um:Animes", Recursive: true, RcloneBin: d.settings.RcloneBin, RcloneFlags: d.settings.RcloneFlags})
	if err != nil {
		d.t.Fatal(err)
	}
	var cs []backup.Container
	for _, e := range entries {
		remote, rel, _ := archive.BackupRemoteOf(e.RemotePath)
		if videos := containers[strings.TrimSuffix(strings.TrimSuffix(remote, "Animes")+rel, ".tar.enc")]; len(videos) > 0 {
			var files []backup.File
			for i, v := range videos {
				files = append(files, backup.File{Path: v, Size: int64(len(e.Name) + i)})
			}
			cs = append(cs, backup.Loose(e, files))
		}
	}
	d.backup.inv = backup.Identify(context.Background(), cs, d.catAll, true)
	d.refreshBackup()
}

func (d *deleteTest) file(name string) string {
	remote, rel, _ := strings.Cut(name, ":")
	return filepath.Join(d.dirs[map[string]int{"um": 0, "dois": 1}[remote]], "Animes", filepath.FromSlash(rel)+".tar.enc")
}

// left are the containers still on the remotes.
func (d *deleteTest) left() (out []string) {
	for i, dir := range d.dirs {
		_ = filepath.WalkDir(dir, func(p string, e os.DirEntry, err error) error {
			if err == nil && strings.HasSuffix(p, ".tar.enc") {
				rel, _ := filepath.Rel(filepath.Join(dir, "Animes"), p)
				out = append(out, []string{"um:", "dois:"}[i]+strings.TrimSuffix(rel, ".tar.enc"))
			}
			return nil
		})
	}
	slices.Sort(out)
	return out
}

func (d *deleteTest) wantLeft(want ...string) {
	d.t.Helper()
	if got := d.left(); !slices.Equal(got, want) {
		d.t.Fatalf("left %q, want %q", got, want)
	}
}

// calls are the times rclone was told to delete.
func (d *deleteTest) calls() []string {
	raw, _ := os.ReadFile(d.log)
	return strings.FieldsFunc(string(raw), func(r rune) bool { return r == '\n' })
}

func (d *deleteTest) press(ks ...string) {
	d.t.Helper()
	for _, k := range ks {
		follow(d.Model, keys(d.Model, k))
	}
}

func (d *deleteTest) shows(want ...string) { d.t.Helper(); wantOnScreen(d.t, d.Model, want...) }

func (d *deleteTest) openDir(dir string) {
	d.tab = TabRemote
	follow(d.Model, d.loadRemoteDir(dir))
}

func (d *deleteTest) remoteNames() (out []string) {
	for _, e := range d.remoteVis {
		out = append(out, e.Name)
	}
	return out
}

func steins(release string) []string {
	return backupEpisodes("Steins;Gate/Steins;Gate "+release+"/Steins;Gate - %02d.mkv", 24)
}

func oito() []string { return backupEpisodes("86/86 - %02d.mkv", 11) }

func TestDeleteInTheRemoteTab(t *testing.T) {
	d := newDeleteTest(t, "", map[string][]string{
		"um:Letra S/SG":     steins("[Azul] [BD 1080p]"),
		"dois:Letra S/SG2":  steins("[Verde] [WEB 720p]"),
		"um:Letra S/Oito":   oito(),
		"um:Letra S/Outros": nil, // not read
	})
	all := []string{"dois:Letra S/SG2", "um:Letra S/Oito", "um:Letra S/Outros", "um:Letra S/SG"}
	d.wantLeft(all...)
	d.openDir("um:Animes/Letra S")
	if got := d.remoteNames(); !slices.Equal(got, []string{"Oito.tar.enc", "Outros.tar.enc", "SG.tar.enc", "SG2.tar.enc"}) {
		t.Fatalf("listed %q", got)
	}

	d.selected["Animes/Letra A/Ano"] = true // marked elsewhere: not for here
	d.press("x")                            // the one in focus
	d.shows("Apagar do remoto?", "Oito.tar.enc · 1011 B", "✗ Você perde: 86 (11 ep)", "Vai para a lixeira do Google Drive: dá para recuperar por 30 dias", "t apaga de vez", "S · Para a lixeira")
	d.press("enter") // the button in focus is the one that does nothing
	if d.modal != ModalNone || len(d.calls()) != 0 {
		t.Fatalf("modal %v, calls %q", d.modal, d.calls())
	}

	// Two at once, and what is only in one of them.
	d.press(" ")
	d.remoteCur = d.remoteVisIndex("SG.tar.enc")
	d.press(" ", "x")
	d.shows("2 itens · 2.0 KiB", "1 deles tem episódios que não estão em outro lugar", "Você perde: 86 (11 ep)", "SG.tar.enc", "✓ Steins;Gate (24 ep): fica outra versão em Letra S/SG2: 24 ep · 540 B · [Verde] [WEB 720p]")
	d.press("t")
	d.shows("Apaga de vez: libera o espaço na hora e não tem volta. t manda para a lixeira.", "S · Apagar de vez")
	d.press("t", "esc")
	d.wantLeft(all...)
	d.press("x", "right", "enter")
	if d.modal != ModalNone || d.statusIsErr || d.statusMsg != "2 itens foram para a lixeira do Google Drive" {
		t.Fatalf("modal %v, toast %q", d.modal, d.statusMsg)
	}
	d.wantLeft("dois:Letra S/SG2", "um:Letra S/Outros")
	if got := d.remoteNames(); !slices.Equal(got, []string{"Outros.tar.enc", "SG2.tar.enc"}) {
		t.Errorf("still lists %q", got)
	}
	if got := d.selectedList(); !slices.Equal(got, []string{"Animes/Letra A/Ano"}) {
		t.Errorf("marked: %q", got)
	}
	if cs := d.backup.inv.Containers; len(cs) != 1 || cs[0].Name != "SG2.tar.enc" || d.malMark(41457) != backup.None {
		t.Errorf("the backup is said to have %+v", cs)
	}
	for _, c := range d.calls() {
		if !strings.Contains(c, "--drive-use-trash=true") {
			t.Errorf("not to the trash: %s", c)
		}
	}

	d.remoteCur = d.remoteVisIndex("SG2.tar.enc")
	d.press("delete") // some keyboards have it
	d.shows("✗ Você perde: Steins;Gate (24 ep)")
	d.press("t", "s")
	if want := "SG2.tar.enc apagado · 1.0 KiB liberados"; d.statusMsg != want {
		t.Errorf("toast %q, want %q", d.statusMsg, want)
	}
	if c := d.calls(); len(c) != 3 || !strings.Contains(c[2], "--drive-use-trash=false") {
		t.Errorf("not for good: %q", c)
	}
	d.press("x")
	d.shows("Outros.tar.enc", "? Ainda não foi lido, então não sei o que há nele. D lê o backup.")
	d.press("n")
	d.wantLeft("um:Letra S/Outros")
}

func TestDeleteFolderInTheRemoteTab(t *testing.T) {
	d := newDeleteTest(t, "", map[string][]string{
		"um:Letra S/SG":    steins("[Azul]"),
		"dois:Letra S/SG2": steins("[Verde]"),
		"um:sync/estado":   nil,
	})
	if err := os.WriteFile(filepath.Join(d.dirs[1], "Animes", "Letra S", "capa.jpg"), []byte("jpg"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := whereOf(archive.Found{Entry: archive.RemoteEntry{RemotePath: "um:Animes/Letra S/SG.tar.enc", IsArchive: true, Parts: []archive.RemoteEntry{{RemotePath: "um:Animes/Letra S/SG.part2.tar.enc"}, {RemotePath: "dois:Animes/Letra S/SG.part3.tar.enc"}}}}); got != "um:Animes/Letra S e dois:Animes/Letra S" {
		t.Errorf("a container in parts is in %q", got)
	}
	d.openDir("um:Animes")
	d.press("x")
	// Each has the same as the other, but they go together.
	d.shows("Letra S · 2.0 KiB", "um:Animes e dois:Animes · 2 contêineres e 1 outro arquivo", "◈ SG.tar.enc", "◈ SG2.tar.enc", "✗ Você perde: Steins;Gate (24 ep)")
	d.press("s")
	d.wantLeft("um:sync/estado")
	if got := d.remoteNames(); !slices.Equal(got, []string{"sync"}) {
		t.Errorf("still lists %q", got)
	}
	d.press("x") // what the program keeps there
	d.shows("Não dá para apagar: é a pasta do backup, ou algo de que o aniCLI precisa está dentro dela", "Enter · Voltar")
	d.press("s", "y")
	if d.press("enter"); d.modal != ModalNone {
		t.Errorf("modal %v", d.modal)
	}
	d.wantLeft("um:sync/estado")
}

func TestDeleteThatFails(t *testing.T) {
	d := newDeleteTest(t, `case "$all" in deletefile*SG.tar*) echo "2026/12/22 10:00:00 NOTICE: Failed to deletefile: sem permissão" >&2; exit 1;; esac`, map[string][]string{
		"um:Letra S/SG":   steins("[Azul]"),
		"um:Letra S/Oito": oito(),
	})
	d.openDir("um:Animes/Letra S")
	d.press(" ", " ", "x", "s")
	if d.modal != ModalDelete || d.uploadsDone.Load() != 1 {
		t.Fatalf("modal %v; the backup is read again: %v", d.modal, d.uploadsDone.Load())
	}
	d.shows("✓ Apagado", "✗ Não foi apagado: rclone deletefile falhou: exit status 1 (sem permissão)", "Enter · Voltar")
	d.press("s")
	if len(d.calls()) != 2 {
		t.Errorf("tried again: %q", d.calls())
	}
	d.press("enter")
	d.wantLeft("um:Letra S/SG")

	// With the window closed, it is told anyway.
	d.press("x")
	_, run := d.Update(keyMsgFromString("s"))
	d.shows("Apagando… 0 de 1")
	d.press("esc")
	if d.modal != ModalNone || d.deleting != 1 {
		t.Fatalf("modal %v, %d going on", d.modal, d.deleting)
	}
	if d.quitCmd(); d.modal != ModalConfirm {
		t.Error("quits without a word while deleting")
	}
	d.press("n")
	follow(d.Model, run)
	if !d.statusIsErr || !strings.Contains(d.statusMsg, "Não foi apagado: SG.tar.enc") || d.deleting != 0 || d.modal != ModalNone {
		t.Errorf("toast %q, %d going on, modal %v", d.statusMsg, d.deleting, d.modal)
	}
}

func TestDeleteWhatIsInUse(t *testing.T) {
	d := newDeleteTest(t, "", map[string][]string{"um:Letra S/SG": steins("[Azul]"), "um:Letra S/Oito": oito()})
	d.openDir("um:Animes/Letra S")
	job, _ := d.addJobAt(-1, "download", "↓ Steins;Gate", &queue.Job{Targets: []string{"remote:um:Animes/Letra S/SG.tar.enc|Steins;Gate/01.mkv"}}, "", "")
	d.press(" ", " ", "x")
	d.shows("Não dá para apagar: está em uso: ↓ Steins;Gate", "1 item · 1011 B")
	d.press("s")
	d.wantLeft("um:Letra S/SG")
	d.press("enter")

	job.Done = true
	play, _ := d.addJob(jobKindPlay, "▶ SG")
	play.uses = []string{"remote:um:Animes/Letra S/SG.tar.enc|x"}
	d.press("x")
	d.shows("está em uso: ▶ SG")
	d.press("esc")
	play.Done = true

	// The library's names are rclone's, and a folder has what is in it.
	for target, want := range map[string]bool{"um:Animes/Letra S/SG.tar.enc": true, "um:Animes/Letra S/SG2.tar.enc": false, "local:/um:Animes/Letra S/SG.tar.enc": false} {
		for _, e := range []archive.RemoteEntry{{RemotePath: "um:Animes/Letra S/SG.tar.enc", IsArchive: true}, {RemotePath: "um:Animes/Letra S", IsDir: true}} {
			want := want || e.IsDir && strings.HasPrefix(target, "um:")
			if busy, notes := d.useOf([]string{target}, inRemote(archive.Found{Entry: e})); busy != nil || (len(notes) == 1) != want {
				t.Errorf("%s open, deleting %s: %v %q", target, e.RemotePath, busy, notes)
			}
		}
	}
	d.press("x", "s")
	d.wantLeft()
}

func TestDeleteWhatIsThereTwice(t *testing.T) {
	d := newDeleteTest(t, "", map[string][]string{
		"um:Letra O/Oito": oito(), "dois:Zoi/Oito": oito(),
		"um:Letra S/SG": steins("[Azul] [BD 1080p]"), "dois:Letra S/SG2": append(steins("[Verde] [WEB 720p]"), backupEpisodes("Re-Zero kara Hajimeru Isekai Seikatsu/Re-Zero kara Hajimeru Isekai Seikatsu - %02d.mkv", 25)...),
	})
	d.backupScan = func(context.Context, backup.Options) ([]backup.Container, string, error) {
		return d.backup.inv.Containers, "", nil
	}
	d.settings.DefaultPassword = "x"
	d.press("D")
	d.backup.section, d.backup.picked, d.backup.cur[backupCopies] = backupCopies, true, 0
	d.shows("› Repetidos 2", "Cópias iguais", "Em versões diferentes:", "○ um:Animes/Letra O/Oito.tar.enc", "✓ Os episódios dele também estão em outro", "Steins;Gate", "[Azul] [BD 1080p]",
		"✗ Sem ele, você perde Re:ZERO", "x apaga (pergunta antes)")
	if view := screen(d.Model); strings.Contains(view, "F compara") || strings.Count(view, "✓ Os episódios") != 1 {
		t.Errorf("on a copy:\n%s", view)
	}

	// On a short screen too, down to the last thing said of each.
	d.height = 26
	for i, end := range []string{"também estão em outro", "também estão em outro", "Re:ZERO (25 ep)", "também estão em outro"} {
		d.backup.cur[backupCopies] = i
		view := screen(d.Model)
		if at := strings.Index(view, "› ○"); at < 0 || !strings.Contains(strings.Join(strings.Fields(strings.ReplaceAll(view[at:], "│", " ")), " "), end) {
			t.Errorf("row %d isn't whole:\n%s", i, view)
		}
	}
	d.height, d.backup.cur[backupCopies] = 90, 0

	// With one of them marked, the other is the only one left.
	d.press(" ")
	d.shows("● um:Animes/Letra O/Oito.tar.enc", "✗ Sem ele, você perde 86 (11 ep)")
	d.press("tab") // a MAL status has nothing to do with it
	d.shows("● um:Animes/Letra O/Oito.tar.enc")
	d.press("x")
	d.shows("Oito.tar.enc", "✓ Igual em Zoi/Oito: 86 (11 ep)")
	d.press("esc")
	if d.modal != ModalBackup {
		t.Fatalf("went back to %v", d.modal)
	}
	d.press("x", "s")
	if d.modal != ModalBackup || d.statusMsg != "Oito.tar.enc foi para a lixeira do Google Drive" {
		t.Fatalf("modal %v, toast %q", d.modal, d.statusMsg)
	}
	d.wantLeft("dois:Letra S/SG2", "dois:Zoi/Oito", "um:Letra S/SG")
	d.shows("› Repetidos 1", "Em versões diferentes:")

	d.press("home", "F")
	var compared []string
	for _, r := range d.compare.rows {
		compared = append(compared, r.target)
	}
	slices.Sort(compared)
	if want := []string{"remote:dois:Animes/Letra S/SG2.tar.enc|Steins;Gate/Steins;Gate [Verde] [WEB 720p]", "remote:um:Animes/Letra S/SG.tar.enc|Steins;Gate/Steins;Gate [Azul] [BD 1080p]"}; d.modal != ModalCompare || !slices.Equal(compared, want) {
		t.Errorf("modal %v, compares %q", d.modal, compared)
	}
}

// A reading of the backup that began before still has what was deleted.
func TestDeletedWhileTheBackupIsRead(t *testing.T) {
	d := newDeleteTest(t, "", map[string][]string{"um:Letra S/SG": steins("[Azul]"), "um:Letra S/Oito": oito()})
	d.settings.DefaultPassword = "x"
	all, answer := d.backup.inv.Containers, make(chan struct{})
	kept := filepath.Join(os.Getenv("ANICLI_CACHE_DIR"), "backup.json")
	d.backupScan = func(context.Context, backup.Options) ([]backup.Container, string, error) {
		<-answer
		err := os.WriteFile(kept, []byte(`{"um:Animes/Letra S/Oito.tar.enc":{"name":"Oito.tar.enc"},"um:Animes/Letra S/SG.tar.enc":{"name":"SG.tar.enc"}}`), 0o600)
		return all, "", err
	}
	d.openDir("um:Animes/Letra S")
	reading := d.startBackupScan()
	d.press("x", "s")
	d.wantLeft("um:Letra S/SG")
	close(answer)
	follow(d.Model, reading)
	if cs := d.backup.inv.Containers; len(cs) != 1 || cs[0].Name != "SG.tar.enc" {
		t.Errorf("it is back: %+v", cs)
	}
	if cs := backup.Known(); len(cs) != 1 || cs[0].Name != "SG.tar.enc" {
		t.Errorf("the next time it is back: %+v", cs)
	}
}

func TestDeleteInTheLocalTab(t *testing.T) {
	d := newDeleteTest(t, "", map[string][]string{"um:Letra S/SG": steins("[Azul]")})
	root := d.settings.DownloadDir
	at := func(rel string) string { return filepath.Join(root, filepath.FromSlash(rel)) }
	put := func(rel string, size int) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(at(rel)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(at(rel), make([]byte, size), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	there := func(rel string) bool { _, err := os.Lstat(at(rel)); return err == nil }
	for _, v := range steins("[Verde]")[:3] {
		put(v, 500)
	}
	put("Steins;Gate/capa.jpg", 10)
	put("86/86 - 01.mkv", 700)
	put("nota.txt", 5)
	outside := filepath.Join(t.TempDir(), "fora")
	for _, dir := range []string{outside, at("Vazia")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(outside, at("Atalho")); err != nil {
		t.Fatal(err)
	}
	d.tab = TabLocal
	d.loadLocalDir(root, "Steins;Gate")

	d.press("x")
	d.shows("Apagar deste aparelho?", "Steins;Gate · 1.5 KiB", "pasta com 4 arquivos", "Comparado com o backup:", "✓ Steins;Gate (3 ep): fica outra versão em Letra S/SG: 24 ep", "Aqui não há lixeira: não tem volta.")
	d.press("enter")
	if !there("Steins;Gate") {
		t.Fatal("deleted without a yes")
	}

	// What came in after the question isn't what was asked about.
	d.press("x")
	put("Steins;Gate/novo.mkv", 1)
	d.press("s")
	d.shows("Não foi apagado: mudou depois que você abriu esta janela")
	d.press("esc")
	if !there("Steins;Gate/novo.mkv") {
		t.Fatal("deleted something else than what was shown")
	}

	d.press("x", "s")
	if there("Steins;Gate") || d.modal != ModalNone || d.statusMsg != "Steins;Gate apagado · 1.5 KiB liberados" || d.localVis[d.localCur].Name != "Vazia" {
		t.Fatalf("modal %v, toast %q, focus %s", d.modal, d.statusMsg, d.localVis[d.localCur].Name)
	}

	// Several, one inside another.
	for _, rel := range []string{"86", "86/86 - 01.mkv", "nota.txt"} {
		d.selected[paths.FormatLocalTarget(at(rel))] = true
	}
	d.press("x")
	d.shows("2 itens · 705 B", "✗ Você perde: 86 (1 ep)", "nota.txt · 5 B")
	d.press("s")
	if there("86") || there("nota.txt") || len(d.selected) != 0 || d.statusMsg != "2 itens apagados · 705 B liberados" {
		t.Fatalf("toast %q, marked %q", d.statusMsg, d.selectedList())
	}

	// A link goes, and not what it points to.
	d.loadLocalDir(root, "Atalho")
	d.press("x")
	d.shows("atalho: o que ele aponta fica")
	d.press("s")
	if _, err := os.Stat(outside); err != nil || there("Atalho") {
		t.Errorf("outside: %v; link there: %v", err, there("Atalho"))
	}
	d.press("x")
	d.shows("pasta vazia")
	if d.press("s"); there("Vazia") {
		t.Error("the empty folder is still there")
	}

	// A part of a folder may go, and that is said.
	put("Preso/a/1.mkv", 500)
	put("Preso/b/2.mkv", 500)
	if err := os.Chmod(at("Preso/b"), 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(at("Preso/b"), 0o755) })
	if os.Getuid() != 0 {
		d.loadLocalDir(root, "Preso")
		d.press("x", "s")
		d.shows("✗ Não foi apagado: sem permissão para apagar 2.mkv; uma parte foi apagada")
		d.press("esc")
	}

	// The folder that the tab shows may go with its parent.
	put("A/B/1.mkv", 5)
	d.loadLocalDir(at("A/B"), "")
	d.selected[paths.FormatLocalTarget(at("A"))] = true
	if d.press("x", "s"); d.localDir != root || d.localErr != "" {
		t.Errorf("shows %s: %s", d.localDir, d.localErr)
	}
}

// Only asks, of real folders: nothing here deletes.
func TestMayDelete(t *testing.T) {
	dir := t.TempDir()
	in := func(rel string) string { return filepath.Join(dir, rel) }
	for _, p := range []string{in("Show/S1"), in("downloads/Show"), in("outra")} {
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(in("outra"), in("atalho")); err != nil {
		t.Fatal(err)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip(err)
	}
	keep := append(localKeep(in("downloads")), in("Show/S1/estado"))
	for p, want := range map[string]bool{
		in("outra"): true, in("atalho"): true, in("downloads/Show"): true,
		in("downloads"): false, dir: false, in("Show/S1"): false, in("Show"): false, // it is needed, or has what is
		in("nada"): false, "/": false, "/proc": false, "": false, ".": false, "outra": false, in("outra") + "/..": false,
		home: false, filepath.Dir(home): false, os.Getenv("ANICLI_CONFIG_DIR"): false, os.Getenv("ANICLI_CACHE_DIR"): false,
	} {
		if _, err := mayDelete(p, keep); (err == nil) != want {
			t.Errorf("mayDelete(%q): %v", p, err)
		}
	}
	// By its other name too.
	if _, err := mayDelete(in("outra"), localKeep(in("atalho"))); err == nil {
		t.Error("the download folder can be deleted where the link points to")
	}
}

func TestDeleteLocalProtects(t *testing.T) {
	d := newDeleteTest(t, "", nil)
	root := d.settings.DownloadDir
	ep := filepath.Join(root, "Show", "ep.mkv.part")
	if err := os.MkdirAll(filepath.Dir(ep), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ep, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	d.tab = TabLocal
	mark := func(p string) { d.selected = map[string]bool{paths.FormatLocalTarget(p): true} }

	mark(root)
	d.press("x")
	d.shows("Não dá para apagar: o aniCLI precisa desta pasta, ou de algo dentro dela", "Enter · Voltar")
	d.press("s", "y", "esc")
	// Even if the window had let it through.
	if err := (deleteItem{path: root}).removeLocal(t.Context(), localKeep(root)); err == nil {
		t.Error("the download folder was deleted")
	}

	mark(filepath.Dir(ep))
	d.press("x")
	d.shows("! ep.mkv.part mudou há menos de um minuto: pode estar sendo baixado agora.", "S · Apagar")
	d.press("esc")
	job, _ := d.addJobAt(-1, "download", "↓ Show", &queue.Job{DestDir: root}, "", "")
	job.Running = true
	job.Tracker.InitFiles([]string{"Show/ep.mkv"}, []int64{9})
	d.press("x")
	d.shows("Não dá para apagar: está em uso: ↓ Show")
	d.press("s", "esc")
	if _, err := os.Stat(ep); err != nil {
		t.Fatal(err)
	}
	mark(filepath.Join(root, "Nada"))
	d.press("x")
	d.shows("Não dá para apagar: não está mais lá")
	d.press("esc")

	// What waits in the queue doesn't keep it, nor does what the phone read.
	job.Running, job.left, job.saved.Targets = false, true, []string{paths.FormatLocalTarget(ep)}
	mark(filepath.Dir(ep))
	d.press("x")
	d.shows("! A fila de transferências ainda precisa disto: ↓ Show", "S · Apagar")
	d.press("esc")
	job.Done = true
	video := filepath.Join(root, "Show", "1.mkv")
	if err := os.WriteFile(video, []byte("abc"), 0o644); err != nil {
		t.Fatal(err)
	}
	testLibrary(t, d.Model)
	if !d.startLibrary() {
		t.Fatal(d.library.err)
	}
	t.Cleanup(d.stopLibrary)
	if code, body := libraryPage(t, d.Model, "/Baixados/Show/1.mkv", d.settings.LibraryPassword); code != 200 || body != "abc" {
		t.Fatalf("the library answers %d %q", code, body)
	}
	d.press("x")
	d.shows("! A biblioteca abriu isto há pouco: alguém pode estar assistindo.")
	d.press("esc")

	outside := filepath.Join(t.TempDir(), "Fotos")
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	mark(outside)
	d.press("x")
	d.shows("! Fica fora da pasta de downloads.")
	d.press("esc")
}

func TestDeletedText(t *testing.T) {
	a, b := deleteItem{name: "A.tar.enc", size: 1 << 30}, deleteItem{name: "B.tar.enc", size: 2 << 30}
	for _, c := range []struct {
		f       deleteFound
		forever bool
		gone    []deleteItem
		want    string
	}{
		{deleteFound{trash: true}, false, []deleteItem{a}, "A.tar.enc foi para a lixeira do Google Drive"},
		{deleteFound{trash: true}, false, []deleteItem{a, b}, "2 itens foram para a lixeira do Google Drive"},
		{deleteFound{trash: true}, true, []deleteItem{a, b}, "2 itens apagados · 3.0 GiB liberados"},
		{deleteFound{trash: true, mixed: true}, false, []deleteItem{a, b}, "2 itens apagados"},
		{deleteFound{trash: true, mixed: true}, true, []deleteItem{a}, "A.tar.enc apagado · 1.0 GiB liberados"},
		{deleteFound{}, false, []deleteItem{b}, "B.tar.enc apagado · 2.0 GiB liberados"},
		{deleteFound{trash: true}, false, nil, ""},
	} {
		if got := deletedText(c.gone, &c.f, c.forever); got != c.want {
			t.Errorf("%+v, for good %v: %q, want %q", c.f, c.forever, got, c.want)
		}
	}
}

// The buttons, and what they do, stay on screen however long the list is.
func TestDeleteWindowKeepsItsButtons(t *testing.T) {
	for _, h := range []int{44, 20, 12} {
		m := muxTestModel(t, 42, h)
		f := &deleteFound{trash: true}
		for range 12 {
			f.items = append(f.items, deleteItem{name: "Kage_no_Jitsuryokusha_ni_Naritakute.tar.enc", where: "gdrive:Animes/Letra K", size: 5 << 30, lines: []string{"✗ Você perde: Kage no Jitsuryokusha ni Naritakute! (20 ep)"}, loses: true})
		}
		m.modal, m.del = ModalDelete, deleteState{found: f, stop: func() {}}
		for _, k := range []string{"", "pgdown", "down", "up", "pgup"} {
			if k != "" {
				keys(m, k)
			}
			view := m.View()
			assertFits(t, view, 42, h, "delete")
			if text := screen(m); !strings.Contains(text, "N · Voltar") || !strings.Contains(text, "S · Para a lixeira") {
				t.Fatalf("%d rows, after %q:\n%s", h, k, text)
			}
		}
		if h > 12 {
			wantOnScreen(t, m, "t apaga de vez")
		}
	}
	// A late answer about something else changes nothing.
	m := muxTestModel(t, 42, 40)
	m.del.seq, m.modal = 5, ModalDelete
	if m.Update(msgDeleteFound{4, &deleteFound{}}); m.del.found != nil {
		t.Error("took the answer of another window")
	}
}

// What is there is told even if the answer comes while a question is open
// over the window.
func TestDeleteFoundUnderAQuestion(t *testing.T) {
	d := newDeleteTest(t, "", map[string][]string{"um:Letra S/Oito": oito()})
	d.openDir("um:Animes/Letra S")
	_, look := d.Update(keyMsgFromString("x"))
	d.openConfirm(confirmState{title: "Sair do aniCLI?", danger: true})
	follow(d.Model, look)
	if d.modal != ModalConfirm {
		t.Fatalf("modal %v", d.modal)
	}
	d.press("n")
	d.shows("Apagar do remoto?", "Oito.tar.enc", "✗ Você perde: 86 (11 ep)")
	d.press("enter")
	d.wantLeft("um:Letra S/Oito")
}

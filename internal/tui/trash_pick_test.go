package tui

import (
	"context"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/archive/drivetest"
	"anicli-tui/internal/backup"
	"anicli-tui/internal/transfer"
)

// driveTrashTest is a backup on a made-up Google Drive, with a trash that the
// real rclone works on.
type driveTrashTest struct {
	*deleteTest
	drive *drivetest.Drive
	scans int // of the backup
}

func newDriveTrashTest(t *testing.T, h int) *driveTrashTest {
	t.Helper()
	if _, err := exec.LookPath("rclone"); err != nil {
		t.Skip("rclone indisponível")
	}
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	x := &driveTrashTest{deleteTest: &deleteTest{Model: muxTestModel(t, 42, h), t: t}}
	s := &x.settings
	x.drive, s.RcloneFlags = drivetest.Serve(t)
	s.DefaultRemote, s.DefaultPassword, s.RcloneBin = drivetest.Remote+"Animes", "senha", "rclone"
	archive.SetBackupRemotes(s.Remotes())
	t.Cleanup(func() { archive.SetBackupRemotes(nil) })
	x.catAll, x.catLoaded, x.tab = backupCatalog(), true, TabRemote
	x.backupScan = func(ctx context.Context, opts backup.Options) ([]backup.Container, string, error) {
		x.scans++
		return backup.Scan(ctx, opts)
	}
	return x
}

// put has a container with these files on the drive, or something else
// without any.
func (x *driveTrashTest) put(name string, day int, files ...string) (id string) {
	x.t.Helper()
	data := []byte("algo")
	if len(files) > 0 {
		data = containerOf(x.t, files...)
	}
	return x.drive.Put(name, data, time.Date(2026, 12, day, 10, 0, 0, 0, time.UTC))
}

// trash is put for what is deleted then.
func (x *driveTrashTest) trash(name string, day int, files ...string) string {
	x.t.Helper()
	x.put(name, day, files...)
	return x.drive.Trash(name)
}

// containerOf is a container with these files, whose text is their name.
func containerOf(t *testing.T, files ...string) (data []byte) {
	t.Helper()
	src, made := filepath.Join(t.TempDir(), "X"), t.TempDir()
	for _, f := range files {
		p := filepath.Join(src, filepath.FromSlash(f))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(f), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	plan, err := transfer.BuildLocalPlan([]string{src})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := archive.Upload(context.Background(), nil, plan, transfer.StreamOptions{RemoteDir: ":local:" + made, RemoteChosen: true, Password: "senha", DriveChunkSize: "8M"}, archive.IfExistsAdd); err != nil {
		t.Fatal(err)
	}
	if err := filepath.WalkDir(made, func(p string, _ fs.DirEntry, err error) error {
		if err == nil && strings.HasSuffix(p, ".tar.enc") {
			data, err = os.ReadFile(p)
		}
		return err
	}); err != nil || len(data) == 0 {
		t.Fatalf("made no container: %v", err)
	}
	return data
}

// press draws between the keys, as Bubble Tea does.
func (x *driveTrashTest) press(ks ...string) {
	x.t.Helper()
	for _, k := range ks {
		_ = x.View()
		x.deleteTest.press(k)
	}
}

func (x *driveTrashTest) wantModal(want ModalKind) {
	x.t.Helper()
	if x.modal != want {
		x.t.Fatalf("modal %v, want %v:\n%s", x.modal, want, screen(x.Model))
	}
}

func (x *driveTrashTest) hides(texts ...string) {
	x.t.Helper()
	view := strings.Join(strings.Fields(strings.NewReplacer("│", " ", "\n", " ").Replace(screen(x.Model))), " ")
	for _, text := range texts {
		if strings.Contains(view, text) {
			x.t.Errorf("says %q:\n%s", text, screen(x.Model))
		}
	}
}

func (x *driveTrashTest) wantToast(want string, isErr bool) {
	x.t.Helper()
	if x.statusMsg != want || x.statusIsErr != isErr {
		x.t.Errorf("toast %q (an error: %v), want %q", x.statusMsg, x.statusIsErr, want)
	}
}

func (x *driveTrashTest) wantPaths(trash bool, want ...string) {
	x.t.Helper()
	if got := x.drive.Paths(trash); !slices.Equal(got, want) {
		x.t.Errorf("in the trash %v: %q\nwant %q", trash, got, want)
	}
}

func (x *driveTrashTest) wantDid(want ...string) {
	x.t.Helper()
	got := x.drive.Did()
	if slices.Sort(got); !slices.Equal(got, want) {
		x.t.Errorf("Google was told %q, want %q", got, want)
	}
}

func TestTrashRestores(t *testing.T) {
	x := newDriveTrashTest(t, 90)
	x.put("Animes/Letra S/SG.tar.enc", 1, steins("[Azul] [BD 1080p]")...)
	x.trash("Animes/Letra S/SG2.tar.enc", 2, steins("[Verde] [WEB 720p]")...)
	x.trash("Animes/0-9/86.tar.enc", 3, oito()[:6]...)
	x.trash("Animes/0-9/86.part2.tar.enc", 4, oito()[6:]...)
	x.trash("Uploads/a", 4)
	x.drive.Did()

	x.press("o", "e")
	x.shows("✗ 2 contêineres têm episódios que não estão no backup", "✓ 1 contêiner é outra versão do que está no backup",
		"○ 86.tar.enc · ", "○ 86.part2.tar.enc · ", "R · Restaurar X · Apagar S · Esvaziar N · Voltar", "␣ Marcar · A Marcar os ✓ · Esc")
	x.hides("› ○", "●")

	// Only one of its two parts.
	x.press("down")
	x.shows("› ○ 86.tar.enc")
	x.press("r")
	x.wantModal(ModalConfirm)
	x.shows("Restaurar?", "Volta para onde estava: 1 contêiner, ", "! Fica na lixeira outra parte: 86.part2.tar.enc. Para voltar inteiro, marque também. 86.tar.enc · ", "Animes/0-9")
	x.press("n")
	x.wantModal(ModalTrash)
	x.wantDid()

	scans := x.scans
	x.press(" ", " ")
	x.shows("● 2 marcados · ", "● 86.tar.enc", "● 86.part2.tar.enc", "› ○ SG2.tar.enc")
	x.press("r")
	x.shows("Voltam para onde estavam: 2 contêineres, ", "KiB. 86.tar.enc · ", "Animes/0-9 86.part2.tar.enc · ")
	x.hides("Fica na lixeira", "SG2")
	x.press("enter")
	x.wantModal(ModalTrash)
	x.wantToast("2 contêineres voltaram para onde estavam", false)
	x.wantPaths(false, "Animes/0-9/86.part2.tar.enc", "Animes/0-9/86.tar.enc", "Animes/Letra S/SG.tar.enc")
	x.wantPaths(true, "Animes/Letra S/SG2.tar.enc", "Uploads/a")
	x.wantDid("untrash Animes/0-9/86.part2.tar.enc", "untrash Animes/0-9/86.tar.enc")
	x.shows("gd · 2 arquivos", "✓ 1 contêiner é outra versão do que está no backup")
	x.hides("86", "marcados", "› ○")
	if x.scans != scans+1 || x.deleting != 0 {
		t.Errorf("read the backup %d times, %d still going", x.scans-scans, x.deleting)
	}

	// What was listed before isn't trusted.
	x.press("esc", "esc")
	names := func(want ...string) {
		t.Helper()
		if got := x.remoteNames(); !slices.Equal(got, want) {
			t.Errorf("listed %q, want %q", got, want)
		}
	}
	x.openDir("gd:Animes/Letra S")
	names("SG.tar.enc")
	x.openDir("gd:Animes/0-9")
	names("86.tar.enc")
	x.press("o", "e", "down", "r", "enter")
	x.wantToast("SG2.tar.enc voltou para Animes/Letra S", false)
	x.openDir("gd:Animes/Letra S")
	names("SG.tar.enc", "SG2.tar.enc")

	// Nor what is on screen.
	x.drive.Trash("Animes/Letra S/SG.tar.enc")
	x.press("esc", "esc", "u")
	names("SG2.tar.enc")
	x.press("o", "e", "down", "r", "enter", "esc", "esc")
	x.wantModal(ModalNone)
	names("SG.tar.enc", "SG2.tar.enc")
}

func TestTrashDeletesSome(t *testing.T) {
	x := newDriveTrashTest(t, 90)
	x.put("Animes/Letra S/SG.tar.enc", 1, steins("[Azul] [BD 1080p]")...)
	x.trash("Animes/Letra S/SG2.tar.enc", 2, steins("[Verde] [WEB 720p]")...)
	x.trash("Animes/Letra S/SG3.tar.enc", 2, steins("[Azul] [BD 1080p]")...)
	x.trash("Animes/0-9/86.tar.enc", 3, oito()...)
	x.trash("Animes/Ruim.tar.enc", 3)
	x.trash("Uploads/a", 4)
	x.drive.Did()

	x.press("o", "e")
	x.shows("✓ 1 contêiner é igual ao que está no backup", "Iguais ○ SG3.tar.enc")
	x.press("a")
	x.shows("● 2 marcados · ", "● SG2.tar.enc", "● SG3.tar.enc", "○ 86.tar.enc", "○ Ruim.tar.enc")
	x.press("a")
	x.hides("●", "marcados")
	x.press("a", "x")
	x.wantModal(ModalConfirm)
	x.shows("Apagar de vez?", "Some de vez, sem volta: 2 contêineres, ", "O resto da lixeira fica como está.",
		"SG2.tar.enc · ", "✓ Steins;Gate (24 ep): fica outra versão em Letra S/SG", "SG3.tar.enc · ", "✓ Igual ao que está no backup", "O Google libera o espaço aos poucos")
	x.press("enter") // no
	x.wantModal(ModalTrash)
	x.wantDid()

	scans := x.scans
	x.press("x", "s")
	x.wantModal(ModalTrash)
	x.wantDid("delete Animes/Letra S/SG2.tar.enc", "delete Animes/Letra S/SG3.tar.enc")
	x.wantPaths(true, "Animes/0-9/86.tar.enc", "Animes/Ruim.tar.enc", "Uploads/a")
	if !strings.HasPrefix(x.statusMsg, "2 contêineres apagados de vez · ") || x.statusIsErr {
		t.Errorf("toast %q", x.statusMsg)
	}
	x.shows("gd · 3 arquivos", "✗ 1 contêiner tem", "? Não sei o que há em 1 contêiner")
	x.hides("SG2", "SG3", "marcados", "Em outra versão", "Iguais", "Vendo")
	if x.scans != scans {
		t.Error("read the backup again, which is the same")
	}

	// The one in focus. The next one takes its place.
	x.press("a")
	x.wantToast("Nenhum dos que vi está todo no backup", false)
	x.press("x")
	x.wantModal(ModalTrash)
	x.wantToast("Escolha um contêiner com ↑↓, ou marque vários com ␣", false)
	x.shows("› ○ 86.tar.enc")
	x.press("x")
	x.shows("Some de vez, sem volta: 1 contêiner, ", "✗ Você perde: 86 (11 ep)")
	x.hides("Ruim")
	x.press("s")
	x.shows("gd · 2 arquivos", "› ○ Ruim.tar.enc")
	x.press(" ") // and a mark on it can be taken back
	x.shows("● 1 marcado · 4 B")
	x.press(" ")
	x.hides("●")
	if !strings.HasPrefix(x.statusMsg, "86.tar.enc apagado de vez · ") {
		t.Errorf("toast %q", x.statusMsg)
	}
	x.press("delete")
	x.shows("Ruim.tar.enc · 4 B ? Não deu para ler o que há nele: outra senha, ou o arquivo está incompleto")
	x.press("s")
	x.shows("gd · 1 arquivo · 4 B", "Uploads/", "S · Esvaziar N · Voltar", "←→ Escolher · Esc")
	x.hides("Restaurar", "○")
	x.wantDid("delete Animes/0-9/86.tar.enc", "delete Animes/Ruim.tar.enc")

	// What is left goes as before.
	x.press("s", "s")
	x.wantModal(ModalRemotes)
	x.wantDid("empty the trash")
	x.wantPaths(true)
	x.wantPaths(false, "Animes/Letra S/SG.tar.enc")
}

// Of those that weren't read yet, that is what is said.
func TestTrashAsksOfUnread(t *testing.T) {
	m := muxTestModel(t, 42, 120)
	trashScreen(m)
	m.trash.marked = map[string]bool{"e": true, "g": true}
	m.askTrashDelete()
	wantOnScreen(t, m, "45.0 GiB ✓ Igual ao que está no backup [Shadow_Garden]", "45.0 GiB ? Não sei o que há nele")
}

// What doesn't work out is told in the window, and stays there to be read.
func TestTrashThatFails(t *testing.T) {
	x := newDriveTrashTest(t, 90)
	no := x.trash("Animes/A.tar.enc", 1, oito()...)
	x.trash("Animes/B.tar.enc", 1, oito()...)
	x.trash("Animes/Letra C/C.tar.enc", 1)
	x.put("Animes/Letra C/C.tar.enc", 2)
	x.drive.Deny(no)
	x.drive.Did()

	x.press("o", "e", " ", "a", " ", " ", " ")
	x.shows("● 3 marcados")
	x.press("r")
	x.shows("Voltam para onde estavam: 2 contêineres", "✗ Não dá para restaurar C.tar.enc: já há outro C.tar.enc no lugar dele: apague ou mova o de lá antes")
	x.press("enter")
	x.shows("✗ Não deu para restaurar. A.tar.enc: o Google respondeu: The user does not have sufficient permissions for this file. C.tar.enc: já há outro")
	x.wantDid("untrash Animes/B.tar.enc")
	if !x.statusIsErr {
		t.Errorf("toast %q", x.statusMsg)
	}
	x.shows("gd · 2 arquivos") // and yet it was read again

	// None can.
	x.press("down", "r")
	x.wantModal(ModalTrash)
	x.shows("✗ Não deu para restaurar. C.tar.enc: já há outro C.tar.enc no lugar dele")
	x.press("down", "x")
	x.shows("Apagar de vez?", "A.tar.enc · ", "✓ Igual ao que está no backup")
	x.hides("C.tar.enc")
	x.press("s")
	x.shows("✗ Não deu para apagar. A.tar.enc: o Google respondeu: The user does not", "gd · 2 arquivos")

	// It was brought back from another device.
	x.drive.Allow(no)
	x.settings.RcloneFlags = append(x.settings.RcloneFlags, "-v") // with a log that says more
	x.press("r")
	x.shows("Volta para onde estava: 1 contêiner, 13.0 KiB. A.tar.enc")
	tr, err := archive.ListTrash(t.Context(), "gd:Animes", "", x.settings.RcloneFlags)
	if err != nil {
		t.Fatal(err)
	}
	u, err := tr.FindUntrash(t.Context(), []archive.RemoteEntry{x.trashed("A.tar.enc")}, x.trashOptions())
	if err != nil || u.Can() != 1 || u.Run(t.Context(), x.trashOptions())[0] != nil {
		t.Fatalf("%+v, %v", u, err)
	}
	x.press("enter")
	x.wantToast("A.tar.enc voltou para Animes", false) // which is what was wanted
	x.wantPaths(true, "Animes/Letra C/C.tar.enc")

	// What was wrong isn't said for ever.
	x.trash("Animes/D.tar.enc", 3)
	x.press("esc", "e")
	x.focus("C.tar.enc")
	x.press("r")
	x.shows("✗ Não deu para restaurar. C.tar.enc: já há outro")
	x.focus("C.tar.enc")
	x.press("x", "s")
	x.shows("gd · 1 arquivo", "○ D.tar.enc")
	x.hides("Não deu para restaurar")
}

// Wherever in the list it was done, what went wrong is on screen.
func TestTrashFailsInSight(t *testing.T) {
	x := newDriveTrashTest(t, 21)
	for _, n := range []string{"A", "B", "C", "D"} {
		x.drive.Deny(x.trash("Animes/"+n+".tar.enc", 1))
	}
	x.press("o", "e")
	x.focus("D.tar.enc")
	x.press("x", "s")
	x.shows("✗ Não deu para apagar. D.tar.enc: o Google respondeu")
}

// focus goes to a container of the window.
func (x *driveTrashTest) focus(name string) {
	x.t.Helper()
	id := x.trashed(name).ID
	for _, k := range []string{"down", "up"} {
		for range 60 {
			if _ = x.View(); x.Model.trash.cur == id && x.trashOnScreen(x.Model.trash.rows[x.Model.trash.row()]) {
				return
			}
			x.press(k)
		}
	}
	x.t.Fatalf("doesn't get to %s:\n%s", name, screen(x.Model))
}

func (x *driveTrashTest) trashed(name string) archive.RemoteEntry {
	x.t.Helper()
	for _, c := range x.Model.trash.found.containers {
		if c.Name == name {
			return c
		}
	}
	x.t.Fatalf("%s isn't in the window", name)
	return archive.RemoteEntry{}
}

// A folder that was deleted whole comes back whole, which is asked first.
func TestTrashRestoresAFolder(t *testing.T) {
	x := newDriveTrashTest(t, 90)
	x.put("Animes/Letra S/SG.tar.enc", 1, steins("[Azul] [BD 1080p]")...)
	x.put("Animes/Letra S/SG2.tar.enc", 1, steins("[Verde] [WEB 720p]")...)
	x.put("Animes/Letra S/capa.jpg", 1)
	x.drive.Trash("Animes/Letra S")
	x.drive.Did()
	x.press("o", "e", "down", "r")
	x.shows("Volta para onde estava: 1 contêiner, ", "! A pasta Animes/Letra S foi apagada inteira, então volta com tudo o que tinha: mais 2 arquivos, ", "KiB. SG.tar.enc · ")
	x.press("enter")
	x.wantToast("SG.tar.enc voltou para Animes/Letra S", false)
	x.wantDid("untrash Animes/Letra S")
	x.shows("Não há nada na lixeira de gd.")
}

// While it is being done the window can be left, and quitting asks.
func TestTrashRestoredMeanwhile(t *testing.T) {
	x := newDriveTrashTest(t, 90)
	x.trash("Animes/A.tar.enc", 1, oito()...)
	x.trash("Animes/B.tar.enc", 1, oito()...)
	step := func(k string) (finish func()) {
		t.Helper()
		_ = x.View()
		cmd := keys(x.Model, k)
		return func() { t.Helper(); follow(x.Model, cmd) }
	}
	x.drive.Did()
	x.press("o", "e", "down")

	// What was looked up isn't asked once it was left.
	finish := step("r")
	x.shows("Vendo como restaurar…", "Esc Voltar")
	x.press("x", "s", " ", "a")
	x.wantModal(ModalTrash)
	x.setToast("", false)
	x.press("esc")
	x.wantModal(ModalRemotes)
	x.wantToast("", false) // there is nothing to wait for
	finish()
	x.wantModal(ModalRemotes)
	x.press("e", "down")
	found, ok := keys(x.Model, "r")().(msgUntrashFound)
	if !ok || found.err != nil {
		t.Fatalf("found %+v", found)
	}
	x.press("esc", "e", "down")
	x.Update(found) // for the window before this one
	x.wantModal(ModalTrash)
	x.hides("Não deu para restaurar")
	finish = step("r")
	x.deleting++ // something else
	if x.quitCmd(); x.modal != ModalConfirm {
		t.Fatalf("modal %v", x.modal)
	}
	x.deleting--
	finish()
	x.shows("Sair do aniCLI?")
	x.press("n")
	x.wantModal(ModalTrash)
	x.wantDid()

	x.press("r")
	x.wantModal(ModalConfirm)
	finish = step("s")
	x.shows("Restaurando…", "Esc Deixar restaurando")
	if x.quitCmd(); x.modal != ModalConfirm {
		t.Fatalf("quits in the middle of it: modal %v", x.modal)
	}
	x.shows("Ainda está apagando, ou restaurando, o que você pediu")
	finish() // under the question
	x.shows("Sair do aniCLI?")
	x.press("n")
	x.wantModal(ModalTrash)
	x.shows("gd · 1 arquivo")

	x.press("down", "x")
	finish = step("s")
	x.shows("Apagando…", "Esc Deixar apagando")
	x.press("esc")
	x.wantToast("Ainda apagando; o aniCLI avisa quando terminar", false)
	x.press("e")
	x.shows("Apagando…")
	x.press("esc", "esc")
	finish()
	x.wantModal(ModalNone)
	if !strings.HasPrefix(x.statusMsg, "B.tar.enc apagado de vez · ") || x.deleting != 0 {
		t.Errorf("toast %q, %d still going", x.statusMsg, x.deleting)
	}
	x.press("o", "e")
	x.shows("Não há nada na lixeira de gd.")
}

// What is being read when something is deleted goes on being read.
func TestTrashDeletedWhileReading(t *testing.T) {
	x := newDriveTrashTest(t, 90)
	x.trash("Animes/A.tar.enc", 1, oito()...)
	x.trash("Animes/B.tar.enc", 1, steins("[Azul] [BD 1080p]")...)
	x.press("o")
	_, cmd := x.Update(keyMsgFromString("e"))
	var judge tea.Cmd // the reading, that is held here
	var run func(tea.Cmd)
	run = func(cmd tea.Cmd) {
		if cmd == nil {
			return
		}
		switch msg := cmd().(type) {
		case nil, msgTick:
		case tea.BatchMsg:
			for _, c := range msg {
				run(c)
			}
		default:
			was := x.Model.trash.found == nil || x.Model.trash.found.stage != trashReads
			_, next := x.Update(msg)
			if f := x.Model.trash.found; was && f != nil && f.stage == trashReads {
				judge = next
				return
			}
			run(next)
		}
	}
	run(cmd)
	if judge == nil {
		t.Fatal("isn't reading")
	}
	x.shows("Vendo o que há nos contêineres… 0 de 2", "Ainda não vi ○ ", "A.tar.enc", "B.tar.enc")
	x.focus("B.tar.enc")
	x.press("x")
	x.shows("B.tar.enc · ", "? Não sei o que há nele")
	x.hides("A.tar.enc")
	x.press("s")
	x.shows("Ainda não vi › ○ A.tar.enc")
	x.hides("○ B.tar.enc")
	follow(x.Model, judge)
	x.shows("✗ 1 contêiner tem episódios que não estão no backup", "› ○ A.tar.enc", "✗ Você perde: 86 (11 ep)")
	x.hides("○ B.tar.enc", "Vendo", "Não sei")
}

// After the last one is deleted, the one before it is in focus.
func TestTrashDeletesTheLast(t *testing.T) {
	x := newDriveTrashTest(t, 90)
	x.trash("Animes/A.tar.enc", 1, oito()...)
	x.trash("Animes/B.tar.enc", 1, steins("[Azul] [BD 1080p]")...)
	x.trash("Animes/C.tar.enc", 1)
	x.press("o", "e", "down", "down", "down", "down") // there is no fourth
	x.shows("› ○ C.tar.enc")
	x.press("up", "x", "s")
	x.shows("› ○ C.tar.enc")
	x.hides("○ A.tar.enc")
	x.press("right", "right", "enter") // X, among the buttons
	x.shows("Apagar de vez?", "C.tar.enc · ")
	x.press("s")
	x.shows("› ○ B.tar.enc")
	x.hides("○ C.tar.enc")
	x.wantPaths(true, "Animes/B.tar.enc")
	x.press("enter") // the one in focus is the way out again
	x.wantModal(ModalRemotes)
}

// There is more to read than fits: the focus goes from one to the next while
// they are on screen, and else the text moves.
func TestTrashMoves(t *testing.T) {
	h := 21
	m := muxTestModel(t, 42, h)
	trashScreen(m)
	tr := &m.trash
	at := func() int { return slices.IndexFunc(tr.rows, func(r trashRow) bool { return r.id == tr.cur }) }
	press := func(ks ...string) {
		t.Helper()
		for _, k := range ks {
			assertFits(t, m.View(), 42, h, k)
			m.Update(keyMsgFromString(k))
		}
		_ = m.View()
		if i := at(); i >= 0 && !m.trashOnScreen(tr.rows[i]) && tr.follow {
			t.Fatalf("after %q %d isn't on screen", ks, i)
		}
	}
	press("up")
	if m.modalScroll != 0 || tr.cur != "" {
		t.Fatalf("at %d, on %q", m.modalScroll, tr.cur)
	}
	n := 0
	for ; tr.cur == ""; n++ { // the summary comes first
		if press("down"); n > 200 {
			t.Fatal("never gets to one")
		}
	}
	if at() != 0 || n < 5 || tr.rows[0].first >= m.modalScroll+tr.room {
		t.Fatalf("on %d after %d keys", at(), n)
	}
	for want := 1; want < 7; want++ { // each takes more than one, for the text between
		for n = 0; at() != want; n++ {
			if at() != want-1 || n > 40 {
				t.Fatalf("on %d after %d keys, want %d", at(), n, want)
			}
			press("down")
		}
	}
	end := func() int { return tr.lines - tr.room }
	for n = 0; m.modalScroll < end(); n++ { // what comes after the last
		if press("down"); at() != 6 || n > 60 {
			t.Fatalf("on %d at %d of %d", at(), m.modalScroll, end())
		}
	}
	press("home")
	if m.modalScroll != 0 || at() != 6 { // none is on screen
		t.Fatalf("on %d at %d", at(), m.modalScroll)
	}
	press("end")
	if m.modalScroll != end() {
		t.Fatalf("at %d of %d", m.modalScroll, end())
	}
	for n = 0; at() > 0; n++ {
		was := at()
		if press("up"); at() != was && at() != was-1 || n > 200 {
			t.Fatalf("from %d to %d", was, at())
		}
	}

	// Going back up while only reading takes none.
	tr.cur = ""
	press("up")
	if !slices.ContainsFunc(tr.rows, m.trashOnScreen) || tr.cur != "" {
		t.Fatalf("on %q", tr.cur)
	}
	press("G")
	m.Update(tea.MouseMsg{Button: tea.MouseButtonWheelUp})
	if m.modalScroll != end()-1 {
		t.Errorf("the wheel goes to %d of %d", m.modalScroll, end())
	}
	tr.cur = tr.rows[6].id

	// What isn't on screen isn't marked: the first time only shows it.
	press("home", " ")
	if len(tr.marked) != 0 || at() != 6 || !m.trashOnScreen(tr.rows[6]) {
		t.Errorf("marked %v, on %d", tr.marked, at())
	}
	press(" ")
	if len(tr.marked) != 1 || !tr.marked[tr.rows[6].id] || at() != 6 {
		t.Errorf("marked %v, on %d", tr.marked, at())
	}
	tr.cur = "" // as it opens
	press("home", " ")
	if len(tr.marked) != 1 || at() != 0 {
		t.Errorf("marked %v, on %d", tr.marked, at())
	}
	press(" ", " ")
	if len(tr.marked) != 3 || at() != 2 {
		t.Errorf("marked %v, on %d", tr.marked, at())
	}

	// With many on screen: a page takes the focus along, on the edge that it
	// went out of.
	h = 40
	m.Update(tea.WindowSizeMsg{Width: 42, Height: h})
	for i := range tr.found.containers {
		tr.found.containers[i].Name = "X.tar.enc"
	}
	on := func() (first, last int) {
		first, last = slices.IndexFunc(tr.rows, m.trashOnScreen), len(tr.rows)-1
		for ; !m.trashOnScreen(tr.rows[last]); last-- {
		}
		return first, last
	}
	press("home")
	tr.cur = tr.rows[0].id
	press("end")
	if first, last := on(); first != 3 || last != 6 || at() != first {
		t.Errorf("at the end: on %d, from %d to %d", at(), first, last)
	}
	tr.cur = tr.rows[6].id
	press("pgup")
	if first, last := on(); first != 2 || last != 5 || at() != last {
		t.Errorf("a page up: on %d, from %d to %d", at(), first, last)
	}
}

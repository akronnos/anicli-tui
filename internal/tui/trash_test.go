package tui

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/backup"
	"anicli-tui/internal/transfer"
)

// trashTest is a backup whose first remote has a trash: a folder of the
// test, which is all that the rclone here can empty.
type trashTest struct {
	*deleteTest
	bin  string // the folder
	hold string // while it is there, emptying takes its time
}

func newTrashTest(t *testing.T, containers map[string][]string) *trashTest {
	t.Helper()
	bin, err := exec.LookPath("rclone")
	if err != nil {
		t.Skip("rclone indisponível")
	}
	dir := t.TempDir()
	x := &trashTest{bin: filepath.Join(dir, "lixeira"), hold: filepath.Join(dir, "espera")}
	conf, log := filepath.Join(dir, "lixeira.conf"), filepath.Join(dir, "log")
	if err := errors.Join(os.Mkdir(x.bin, 0o755), os.WriteFile(conf, []byte("[um]\ntype = alias\nremote = "+x.bin+"\n[dois]\ntype = alias\nremote = "+x.bin+"/nada\n"), 0o600)); err != nil {
		t.Fatal(err)
	}
	x.deleteTest = newDeleteTest(t, `case "$all" in
cleanup*) echo "$all" >> '`+log+`'
  while [ -e '`+x.hold+`' ]; do sleep 0.02; done
  case "$all" in *falha*) echo "2026/12/22 10:00:00 NOTICE: Failed to cleanup: sem permissão" >&2; exit 1;; esac
  rm -r '`+x.bin+`'/*; exit;;
*--drive-trashed-only*) exec `+bin+` "$@" --config '`+conf+`';;
esac`, containers)
	x.log = log
	x.settings.DefaultPassword = "senha"
	cs := x.backup.inv.Containers
	x.backupScan = func(context.Context, backup.Options) ([]backup.Container, string, error) { return cs, "", nil }
	x.remoteSpaceFn = func(_ context.Context, r string) (archive.Space, error) {
		if r != "um:Animes" {
			return archive.Space{Free: 9 << 30, Total: 15 << 30}, nil
		}
		return archive.Space{Total: 15 << 30, Used: 90 << 30, Trashed: 2 << 30}, nil
	}
	x.tab = TabRemote
	return x
}

// put has files in the trash; those of a container are inside it.
func (x *trashTest) put(name string, files ...string) {
	x.t.Helper()
	to := filepath.Join(x.bin, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		x.t.Fatal(err)
	}
	if len(files) == 0 {
		if err := os.WriteFile(to, []byte("algo"), 0o600); err != nil {
			x.t.Fatal(err)
		}
		return
	}
	src, made := filepath.Join(x.t.TempDir(), "X"), x.t.TempDir()
	for _, f := range files {
		p := filepath.Join(src, filepath.FromSlash(f))
		if err := errors.Join(os.MkdirAll(filepath.Dir(p), 0o755), os.WriteFile(p, []byte(f), 0o600)); err != nil {
			x.t.Fatal(err)
		}
	}
	plan, err := transfer.BuildLocalPlan([]string{src})
	if err != nil {
		x.t.Fatal(err)
	}
	if _, err := archive.Upload(context.Background(), nil, plan, transfer.StreamOptions{RemoteDir: ":local:" + made, RemoteChosen: true, Password: "senha", DriveChunkSize: "8M"}, archive.IfExistsAdd); err != nil {
		x.t.Fatal(err)
	}
	var found []string
	_ = filepath.WalkDir(made, func(p string, _ os.DirEntry, _ error) error {
		if strings.HasSuffix(p, ".tar.enc") {
			found = append(found, p)
		}
		return nil
	})
	if len(found) != 1 {
		x.t.Fatalf("made %q", found)
	}
	if err := os.Rename(found[0], to); err != nil {
		x.t.Fatal(err)
	}
}

func (x *trashTest) wantModal(want ModalKind) {
	x.t.Helper()
	if x.modal != want {
		x.t.Fatalf("modal %v, want %v:\n%s", x.modal, want, screen(x.Model))
	}
}

func (x *trashTest) wantEmptied(times int) {
	x.t.Helper()
	calls := x.calls()
	if len(calls) != times {
		x.t.Fatalf("emptied with %q, want %d times", calls, times)
	}
	for _, c := range calls {
		if !strings.HasPrefix(c, "cleanup um: ") {
			x.t.Fatalf("emptied the wrong one: %q", c)
		}
	}
}

func TestTrashWindow(t *testing.T) {
	x := newTrashTest(t, map[string][]string{"um:Letra S/SG": steins("[Azul] [BD 1080p]")})
	x.put("Animes/Letra S/SG.tar.enc", steins("[Verde] [WEB 720p]")...) // at the place of another
	x.put("Animes/0-9/86.tar.enc", oito()...)
	x.put("Uploads/a.7z.001")
	x.put("Uploads/a.7z.002")
	x.put("notas.txt")
	x.put("Animes/.anicli/sync.tar.enc")

	x.press("o")
	x.shows("2.0 GiB na lixeira", "e Ver e esvaziar a lixeira")
	x.press("down")
	if v := screen(x.Model); strings.Contains(v, "esvaziar a lixeira") {
		t.Errorf("offers to empty what has nothing:\n%s", v)
	}
	x.press("up", "e")
	x.wantModal(ModalTrash)
	x.shows("um · 6 arquivos · ", "É a lixeira da conta toda: tem também o que foi apagado fora do aniCLI.",
		"✗ 1 contêiner tem episódios que não estão no backup", "✓ 1 contêiner é outra versão do que está no backup",
		"! 3 arquivos de fora do aniCLI · 12 B", "✓ 1 arquivo do próprio aniCLI", "! A conta diz que há mais 2.0 GiB, que não aparecem aqui",
		"Faltam no backup Para ficar com algum, restaure antes em drive.google.com, na Lixeira. 86.tar.enc · ", "Animes/0-9 · de ", "✗ Você perde: 86 (11 ep)",
		"Em outra versão SG.tar.enc · ", "✓ Steins;Gate (24 ep): fica outra versão em Letra S/SG: 24 ep · 516 B · [Azul] [BD 1080p]",
		"De fora do aniCLI Uploads/ · 2 arquivos · 8 B notas.txt · 4 B", "Esvaziar apaga de vez, sem volta.", "S · Esvaziar N · Voltar")

	// Looking is all that Enter does, and one key alone empties nothing.
	x.press("enter")
	x.wantModal(ModalRemotes)
	x.press("e", "s")
	x.wantModal(ModalConfirm)
	x.shows("Esvaziar mesmo?", "Some de vez tudo o que há na lixeira de um: 6 arquivos, ", "Não tem volta.", "✗ 1 contêiner tem episódios que não estão no backup", "! 3 arquivos de fora do aniCLI")
	if v := screen(x.Model); strings.Contains(v, "outra versão") || strings.Contains(v, "Ainda não vi") {
		t.Errorf("tells of what isn't lost:\n%s", v)
	}
	x.press("enter")
	x.wantModal(ModalTrash)
	x.press("right", "enter", "n")
	x.wantModal(ModalTrash)
	x.press("s", "esc", "q")
	x.wantModal(ModalRemotes)
	x.wantEmptied(0)

	x.press("e", "right", "enter", "s")
	x.wantModal(ModalRemotes)
	x.wantEmptied(1)
	if x.statusIsErr || !strings.HasPrefix(x.statusMsg, "Lixeira de um esvaziada: ") || x.deleting != 0 {
		t.Errorf("toast %q, %d still going", x.statusMsg, x.deleting)
	}
	x.shows("lixeira esvaziada às "+time.Now().Format("15:"), "o Google libera o espaço aos poucos")
	x.wantLeft("um:Letra S/SG")
	x.press("e")
	x.shows("Não há nada na lixeira de um.", "Enter · Voltar")
	x.press("s", "y", "right", "enter")
	x.wantModal(ModalRemotes)
	x.wantEmptied(1)
}

// What got to the trash after the window was opened isn't deleted unseen.
func TestTrashThatChanges(t *testing.T) {
	x := newTrashTest(t, nil)
	x.put("Uploads/a")
	x.press("o", "e")
	x.put("Uploads/b")
	x.press("s", "s")
	x.wantModal(ModalTrash)
	x.shows("✗ Não deu para esvaziar: mudou depois que você abriu esta janela, então nada foi apagado: confira de novo", "Enter · Voltar")
	x.press("s")
	x.wantEmptied(0)
	x.press("enter", "e")
	x.shows("um · 2 arquivos", "Uploads/ · 2 arquivos")

	x.settings.RcloneFlags = append(x.settings.RcloneFlags, "--user-agent=falha")
	x.press("s", "s")
	x.shows("✗ Não deu para esvaziar: rclone cleanup falhou: exit status 1 (sem permissão)")
	if len(x.remotes.emptied) != 0 {
		t.Error("it is said to be empty")
	}
}

// Emptying goes on when the window is left, and quitting asks about it.
func TestTrashEmptiedMeanwhile(t *testing.T) {
	x := newTrashTest(t, nil)
	x.put("Uploads/a")
	start := func() (finish func()) {
		t.Helper()
		if err := os.WriteFile(x.hold, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		x.press("s")
		_, run := x.Update(keyMsgFromString("s"))
		done := make(chan tea.Msg, 1)
		go func() { done <- run() }()
		return func() {
			t.Helper()
			if err := os.Remove(x.hold); err != nil {
				t.Fatal(err)
			}
			_, next := x.Update(<-done)
			follow(x.Model, next)
		}
	}
	x.press("o", "e")
	finish := start()
	x.shows("Esvaziando…", "Esc Deixar esvaziando")
	x.press("s", "y", "enter") // do nothing now
	x.wantModal(ModalTrash)
	x.press("esc")
	x.wantModal(ModalRemotes)
	if x.statusMsg != "Ainda esvaziando; o aniCLI avisa quando terminar" {
		t.Errorf("toast %q", x.statusMsg)
	}
	x.press("e")
	x.shows("Esvaziando…")
	if x.quitCmd(); x.modal != ModalConfirm {
		t.Fatal("quits in the middle of it")
	}
	x.shows("Ainda está apagando o que você pediu")
	finish() // under the question
	x.press("n")
	x.wantModal(ModalRemotes) // there is nothing left to show in the window
	x.wantEmptied(1)

	// With the windows closed, a failure is told anyway.
	x.put("Uploads/b")
	x.settings.RcloneFlags = append(x.settings.RcloneFlags, "--user-agent=falha")
	x.press("e")
	finish = start()
	x.press("esc", "esc")
	x.wantModal(ModalNone)
	finish()
	x.wantModal(ModalNone)
	if want := "Lixeira de um: rclone cleanup falhou: exit status 1 (sem permissão)"; !x.statusIsErr || x.statusMsg != want || x.deleting != 0 {
		t.Errorf("toast %q, want %q; %d still going", x.statusMsg, want, x.deleting)
	}
	x.press("o", "e")
	x.shows("um · 1 arquivo · 4 B") // the failure was told already
}

// The backup is read again before it is compared, as what was sent since
// counts. Until then, and when it can't be, the window says so.
func TestTrashWaitsForTheBackup(t *testing.T) {
	x := newTrashTest(t, map[string][]string{"um:0-9/86": oito()})
	x.put("Animes/86.tar.enc", oito()...)
	known := x.backup.inv.Containers
	x.backup.inv = nil // never read
	read := make(chan []backup.Container)
	x.backupScan = func(_ context.Context, opts backup.Options) ([]backup.Container, string, error) {
		opts.OnRead(3, 34, []backup.Container{{Target: "um:Animes/Velho.tar.enc", Name: "Velho.tar.enc", Found: 120}})
		return <-read, "", nil
	}
	x.press("o")
	var step func(tea.Cmd) // follow, but for what waits for the reading to go on
	step = func(cmd tea.Cmd) {
		if cmd == nil {
			return
		}
		switch msg := cmd().(type) {
		case nil, msgTick:
		case tea.BatchMsg:
			for _, c := range msg {
				step(c)
			}
		case msgBackup:
			x.Update(msg)
		default:
			_, next := x.Update(msg)
			step(next)
		}
	}
	open := func() {
		t.Helper()
		if step(keys(x.Model, "e")); x.backup.feed == nil {
			t.Fatal("the backup isn't being read")
		}
	}
	open()
	x.shows("Lendo antes o que mudou no backup… 3 de 34", "Velho.tar.enc é antigo e não tem índice: 120 arquivos achados até agora", "S · Esvaziar")
	x.press("s")
	x.shows("? Ainda não vi tudo o que há nela")
	x.press("n")
	feed := x.backup.feed
	known = append(known, backup.Container{Target: "um:Animes/Ruim.tar.enc", Name: "Ruim.tar.enc", Err: "outra senha"})
	read <- known
	follow(x.Model, x.waitBackup(feed))
	x.shows("! Não deu para ler Ruim, do backup: o que há nele conta aqui como se faltasse.", "✓ 1 contêiner é outra versão do que está no backup")
	x.press("esc")

	// It can't be read, and there is nothing from before.
	x.backup.inv = nil
	x.backupScan = func(context.Context, backup.Options) ([]backup.Container, string, error) {
		return nil, "", errors.New("sem rede")
	}
	x.press("e")
	x.shows("? Não sei se o backup tem o que há nestes contêineres. Não deu para ler o backup: sem rede", "? Não sei o que há em 1 contêiner", "Não deu para ver 86.tar.enc")

	// Nor without the password.
	x.press("esc")
	x.settings.DefaultPassword = ""
	x.press("e")
	x.shows("? Falta a senha dos contêineres, então não sei o que há neles.", "S · Esvaziar")
}

func TestTrashThatIsLeft(t *testing.T) {
	x := newTrashTest(t, nil)
	x.put("Animes/86.tar.enc", oito()...)
	x.press("o")
	_, cmd := x.Update(keyMsgFromString("e"))
	x.shows("Vendo o que há na lixeira…")
	x.press("s", "enter") // there is nothing to answer yet
	x.wantModal(ModalTrash)
	x.press("esc")
	x.wantModal(ModalRemotes)
	first := x.trash.ctx
	if first.Err() == nil {
		t.Error("goes on looking")
	}
	x.press("down")
	follow(x.Model, func() tea.Msg { _, c := x.Update(keyMsgFromString("e")); return c() }) // of the other remote
	if x.trash.remote != "dois:Animes" || x.trash.found == nil {
		t.Fatalf("%+v", x.trash)
	}
	was := x.trash.found
	follow(x.Model, cmd) // the first answers late
	if x.trash.found != was {
		t.Error("shows the trash of another remote")
	}

	x.trash.found = &trashFound{err: archive.ErrNoTrash}
	x.shows("✗ só dá para esvaziar daqui a lixeira do Google Drive", "Enter · Voltar")
	x.press("s", "enter")
	x.wantModal(ModalRemotes)
	x.wantEmptied(0)
}

func TestTrashSays(t *testing.T) {
	x := newTrashTest(t, nil)
	f := &trashFound{stage: trashTold, trash: archive.Trash{Root: "um:Animes", Files: make([]archive.RemoteEntry, 2)}, rest: []trashPlace{{name: "x", files: 2, size: 9}}}
	x.modal, x.trash = ModalTrash, trashState{remote: "um:Animes", found: f, stop: func() {}}
	x.shows("É o que foi apagado desta pasta de um drive compartilhado: um:Animes", "! 2 arquivos de fora do aniCLI")
	f.trash.Crypt = true
	x.shows("? 2 arquivos com o nome cifrado pelo rclone (crypt): podem ser do backup", "Com o nome cifrado")
	for want, fate := range map[trashKind]backup.Fate{
		trashOnly:    {Container: backup.Container{Read: true}, Seasons: []backup.SeasonFate{{Lost: []string{"1"}}}, Extras: 1},
		trashExtras:  {Container: backup.Container{Read: true}, Seasons: []backup.SeasonFate{{}}, Extras: 1},
		trashVersion: {Container: backup.Container{Read: true}, Seasons: []backup.SeasonFate{{}, {Other: new(backup.Share)}}},
		trashSame:    {Container: backup.Container{Read: true}, Kept: 2},
		trashUnknown: {Container: backup.Container{Read: true}},
	} {
		if got := trashKindOf(fate); got != want {
			t.Errorf("%+v is of kind %d, want %d", fate, got, want)
		}
	}
	if got := trashKindOf(backup.Fate{Container: backup.Container{Read: true}, Other: 60 << 20}); got != trashExtras {
		t.Errorf("music is of kind %d", got)
	}
	if got := trashKindOf(backup.Fate{Container: backup.Container{Err: "x"}}); got != trashUnknown {
		t.Errorf("an unread one is of kind %d", got)
	}
}

package tui

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/config"
	"anicli-tui/internal/crypto"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/queue"
	"anicli-tui/internal/transfer"
)

// newSecondTest is a backup of real containers, and a folder where a second
// copy can go. The user rated Steins;Gate best, and 86 less.
func newSecondTest(t *testing.T) (d *deleteTest, to string) {
	t.Helper()
	t.Setenv(config.EnvPasswordVar, "")
	all := map[string][]string{"um:Letra O/Oito": oito(), "um:Letra S/SG": steins("[Azul]"), "dois:Letra T/Trigun": {"Trigun/Trigun - 01.mkv"}}
	d = newDeleteTest(t, "", all)
	d.settings.DefaultPassword = "segredo"
	for name, videos := range all {
		var files []string
		for _, v := range videos {
			files = append(files, v, "conteúdo de "+v)
		}
		d.box(name, files...)
	}
	for i := range backupList() {
		it := backupList()[i]
		if it.ListStatus.Score = 0; strings.HasPrefix(it.Node.Title, "Steins;Gate") {
			it.ListStatus.Score = 10
		} else if strings.HasPrefix(it.Node.Title, "86") {
			it.ListStatus.Score = 7
		}
		d.malRaw = append(d.malRaw, it)
	}
	d.malConnected = true
	d.rematchMAL()
	d.readBackup(all)
	return d, filepath.Join(t.TempDir(), "Segunda")
}

// box writes a container with the given files.
func (d *deleteTest) box(name string, files ...string) {
	d.t.Helper()
	var plain, enc bytes.Buffer
	tw := tar.NewWriter(&plain)
	for i := 0; i < len(files); i += 2 {
		err := tw.WriteHeader(&tar.Header{Name: files[i], Mode: 0o644, Size: int64(len(files[i+1]))})
		if _, werr := io.WriteString(tw, files[i+1]); errors.Join(err, werr) != nil {
			d.t.Fatal(err, werr)
		}
	}
	ew, err := crypto.NewEncryptWriter(&enc, "segredo")
	if err != nil {
		d.t.Fatal(err)
	}
	err = tw.Close()
	_, werr := ew.Write(plain.Bytes())
	if err := errors.Join(err, werr, ew.Close(), os.WriteFile(d.file(name), enc.Bytes(), 0o644)); err != nil {
		d.t.Fatal(err)
	}
}

// tells is shows for long paths, which break anywhere on a narrow screen.
func (d *deleteTest) tells(want ...string) {
	d.t.Helper()
	flat := func(s string) string { return strings.Join(strings.Fields(s), "") }
	view := ""
	for line := range strings.Lines(screen(d.Model)) {
		if from, to := strings.Index(line, "│"), strings.LastIndex(line, "│"); from >= 0 && to > from {
			line = line[from+len("│") : to] // without what is behind the window
		}
		view += flat(strings.ReplaceAll(line, "▌", ""))
	}
	for _, w := range want {
		if !strings.Contains(view, flat(w)) {
			d.t.Fatalf("no %q in:\n%s", w, screen(d.Model))
		}
	}
}

// job is the transfer that was queued last.
func (d *deleteTest) job() *TransferJob {
	d.t.Helper()
	if len(d.jobs) == 0 {
		d.t.Fatal("no transfer")
	}
	return slices.MaxFunc(d.jobs, func(a, b *TransferJob) int { return a.ID - b.ID })
}

func (d *deleteTest) openSecondSection() {
	d.t.Helper()
	follow(d.Model, d.openBackup())
	d.backup.section, d.backup.picked = backupSecond, true
}

// copied checks which containers the second place has, as they are in the
// backup.
func (d *deleteTest) copied(to string, names ...string) {
	d.t.Helper()
	var got []string
	_ = filepath.WalkDir(to, func(p string, e os.DirEntry, err error) error {
		if err == nil && !e.IsDir() {
			rel, _ := filepath.Rel(to, p)
			got = append(got, strings.TrimSuffix(filepath.ToSlash(rel), ".tar.enc"))
		}
		return nil
	})
	var want []string
	for _, n := range names {
		_, rel, _ := strings.Cut(n, ":")
		want = append(want, rel)
		a, _ := os.ReadFile(d.file(n))
		b, err := os.ReadFile(filepath.Join(to, rel+".tar.enc"))
		if err != nil || !bytes.Equal(a, b) {
			d.t.Errorf("%s isn't as in the backup: %d and %d bytes, %v", n, len(a), len(b), err)
		}
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		d.t.Errorf("the second place has %q, want %q", got, want)
	}
}

// From the Remoto tab: where it goes is asked for first, then it is copied, or
// only checked.
func TestSecondCopyInTheRemoteTab(t *testing.T) {
	d, to := newSecondTest(t)
	d.openDir("um:Animes/Letra S")
	d.remoteCur = d.remoteVisIndex("SG.tar.enc")
	d.press("C")
	d.tells("Segunda cópia", "SG.tar.enc ·", "um:Animes/Letra S", "Ainda não há onde pôr uma segunda cópia", "Enter · Escolher onde v · Só conferir Esc · Voltar")
	d.press("enter")
	if d.modal != ModalEditSetting || d.editSettingKey != "second_copy" || d.tab != TabSettings {
		t.Fatalf("modal %v for %q, tab %v", d.modal, d.editSettingKey, d.tab)
	}
	d.editSettingIn.SetValue("um:Animes/Cópia")
	if d.press("enter"); d.modal != ModalEditSetting || !strings.Contains(d.statusMsg, "um:Animes já é do backup") {
		t.Errorf("modal %v, said %q", d.modal, d.statusMsg)
	}
	d.editSettingIn.SetValue(to + "/")
	d.press("enter")
	if s, err := config.Load(); err != nil || s.SecondCopy != to || d.modal != ModalNone {
		t.Fatalf("saved %q, %v, modal %v", s.SecondCopy, err, d.modal)
	}
	d.tells("Segunda cópia do backup " + to)

	d.openDir("um:Animes/Letra S")
	d.remoteCur = d.remoteVisIndex("SG.tar.enc")
	d.selected["Animes/Letra A/Ano"] = true
	one := paths.FormatRemotePartialTarget("um:Animes/Letra S/SG.tar.enc", "Steins;Gate/01.mkv") // of its files, to restore
	d.selected[one] = true
	d.press(" ", "C")
	d.tells("Para "+to, "✓ Cabe: vão 25.0 KiB e há", "! "+to+" fica no mesmo disco que o sistema", "O que vai para o disco é relido dele", "Se lá um tiver mais coisa do que no backup, fica como está",
		"Enter · Copiar v · Só conferir Esc · Voltar", "t Trocar tudo · Esc")
	d.press("t")
	d.tells("! Se lá um tiver mais coisa do que no backup, é trocado assim mesmo", "t Manter · Esc")
	d.press("t")
	w, h := d.width, d.height
	d.Update(tea.WindowSizeMsg{Width: 42, Height: 21}) // with the keyboard open
	d.tells("! Fica no mesmo disco que o sistema. O disco externo está montado?", "Enter · Copiar")
	d.Update(tea.WindowSizeMsg{Width: w, Height: h})
	d.press("enter")
	if d.modal != ModalNone || d.tab != TabTransfers || len(d.jobs) != 1 {
		t.Fatalf("modal %v, tab %v, %d jobs", d.modal, d.tab, len(d.jobs))
	}
	if got := d.selectedList(); !slices.Equal(got, []string{"Animes/Letra A/Ano", one}) {
		t.Errorf("marked: %q", got)
	}
	if j := d.job().saved; j.Kind != queue.Copy || j.RemoteDir != to || j.Replace || j.Through || j.Anew || !j.Password || j.Typed || !slices.Equal(j.Targets, []string{"um:Animes/Letra S/SG.tar.enc"}) {
		t.Errorf("job %+v", j)
	}
	d.wait()
	d.tells("[OK] Copiar SG → /", "1 contêiner(es) copiado(s) para "+to)
	d.copied(to, "um:Letra S/SG")

	d.openDir("um:Animes/Letra S")
	d.remoteCur = d.remoteVisIndex("SG.tar.enc")
	d.press("C")
	d.tells("✓ Conferido agora: está inteiro", "✓ Já está tudo lá", "v · Conferir de novo Esc · Voltar") // on its way to the disk
	if d.press("enter"); d.modal != ModalNone || len(d.jobs) != 1 {
		t.Errorf("modal %v, %d jobs", d.modal, len(d.jobs))
	}
	d.press("C", "v")
	d.wait()
	if j := d.job().saved; j.Kind != queue.Check || j.Label != "Conferir SG" || !j.Again || !slices.Equal(j.Targets, []string{"um:Animes/Letra S/SG.tar.enc"}) {
		t.Errorf("job %+v", j)
	}
	d.tells("[OK] Conferir SG", "1 arquivo(s) inteiro(s)")

	// Of several, only what wasn't checked is read.
	for dir, name := range map[string]string{"um:Animes/Letra S": "SG.tar.enc", "um:Animes/Letra T": "Trigun.tar.enc"} {
		d.openDir(dir)
		d.remoteCur = d.remoteVisIndex(name)
		d.press(" ")
	}
	d.press("C")
	d.tells("2 contêiner(es) · ", "1 já conferido(s) antes: v lê só o resto.", "v · Só conferir")
	d.press("v")
	d.wait()
	if d.job().saved.Again {
		t.Error("reads again what was checked")
	}
	d.tells("1 arquivo(s) inteiro(s); 1 já conferido(s) antes")

	// A folder, with a password that has to be typed. The place itself can be
	// read too, but not copied to itself.
	d.settings.DefaultPassword = ""
	d.openDir("um:Animes")
	d.remoteCur = d.remoteVisIndex("Letra T")
	d.press("C")
	d.tells("Letra T · 2.0 KiB", "dois:Animes · 1 contêiner", "✓ Cabe")
	d.press("enter")
	d.tells("Senha dos contêineres", "No caminho, os contêineres são abertos para conferir. Digite a senha deles:", "• Copiar Letra T → "+to)
	for _, r := range "segredo" {
		d.press(string(r))
	}
	d.press("enter")
	d.wait()
	d.copied(to, "um:Letra S/SG", "dois:Letra T/Trigun")
	d.openDir(to + "/Letra S")
	d.remoteCur = d.remoteVisIndex("SG.tar.enc")
	d.press("C")
	d.tells("Isto não é do backup, então só dá para conferir", "✓ Conferido agora: está inteiro", "v · Conferir de novo Esc · Voltar")
	if strings.Contains(screen(d.Model), "Copiar") {
		t.Errorf("offers to copy it to itself:\n%s", screen(d.Model))
	}
	n := len(d.jobs)
	if d.press("enter"); d.modal != ModalNone || len(d.jobs) != n {
		t.Errorf("modal %v, %d jobs more", d.modal, len(d.jobs)-n)
	}
}

// The window "Backup" tells what has no second copy, the best rated first, and
// what a check found.
func TestSecondCopyInTheBackupWindow(t *testing.T) {
	d, to := newSecondTest(t)
	d.openSecondSection()
	d.tells("› 2ª cópia –", "Ainda não há uma segunda cópia do backup. Enter escolhe onde", "↵ Escolher")
	if d.press("enter"); d.modal != ModalEditSetting || d.editSettingKey != "second_copy" {
		t.Fatalf("modal %v for %q", d.modal, d.editSettingKey)
	}
	d.editSettingIn.SetValue(to)
	d.press("enter")
	d.openSecondSection()
	d.tells("› 2ª cópia 3", to+": nada ainda · visto agora", "Faltam 3 · 39.1 KiB", "› ○ ★10 SG", "◈ um:Animes/Letra S/SG.tar.enc ○ ★7 Oito", "○ Trigun")
	if d.press("x"); d.modal != ModalBackup {
		t.Fatalf("modal %v", d.modal)
	}
	d.press("down", " ", "down", " ", "c")
	d.tells("2 contêiner(es) ·", "Oito.tar.enc", "Trigun.tar.enc", "✓ Cabe: vão 14.1 KiB")
	d.press("enter")
	d.wait()
	d.copied(to, "um:Letra O/Oito", "dois:Letra T/Trigun")
	if len(d.backup.marked) > 0 {
		t.Errorf("still marked: %v", d.backup.marked)
	}
	d.openSecondSection()
	d.secondTick()
	d.tells("› 2ª cópia 1", to+": 2 contêiner(es) · 14.1 KiB", "Faltam 1 · 25.0 KiB", "› ○ ★10 SG")

	// All of it: what came since the backup was read too.
	d.box("um:Letra O/Novo", "Novo/ep1.mkv", "novo")
	d.press("C")
	d.tells("Tudo o que não tem segunda cópia: 1 contêiner(es)", "Primeiro os dos animes com a sua maior nota", "Enter · Copiar Esc · Voltar")
	d.press("v") // that is for single ones
	d.press("enter")
	if j := d.job().saved; j.Label != "Copiar tudo o que falta → "+to || !slices.Equal(j.Targets, []string{"um:Animes/Letra S/SG.tar.enc", "um:Animes"}) {
		t.Errorf("job %+v", j)
	}
	d.wait()
	d.copied(to, "um:Letra O/Oito", "dois:Letra T/Trigun", "um:Letra S/SG", "um:Letra O/Novo")
	d.openSecondSection()
	d.secondTick()
	d.tells("› 2ª cópia ✓", "✓ Todo o backup tem uma segunda cópia", "r Reler · Esc")

	// The disk changed something. Only reading it all again tells.
	there := filepath.Join(to, "Letra S/SG.tar.enc")
	raw, _ := os.ReadFile(there)
	st, _ := os.Stat(there)
	if err := errors.Join(os.WriteFile(there, raw[:len(raw)-1000], 0o644), os.Chtimes(there, st.ModTime(), st.ModTime())); err != nil {
		t.Fatal(err)
	}
	d.press("v")
	d.tells("Conferir a segunda cópia?", "são lidos do disco até o fim", "S · Conferir N · Voltar")
	d.press("enter")
	if j := d.job().saved; j.Kind != queue.Check || !j.Again || !slices.Equal(j.Targets, []string{to}) {
		t.Errorf("job %+v", j)
	}
	d.wait()
	d.tells("[Erro] Conferir a segunda cópia", "com defeito: SG.tar.enc (está cortado depois de Steins;Gate - 24.mkv)")
	d.openSecondSection()
	d.secondTick()
	d.tells("› 2ª cópia 2", "› ○ ✗ SG", "Na segunda cópia: está cortado depois de Steins;Gate - 24.mkv", "○ ★10 SG", "lá há outra versão, ou só uma parte")
	d.press("esc")
	d.openDir(to + "/Letra S")
	d.remoteCur = d.remoteVisIndex("SG.tar.enc")
	d.press("C")
	d.tells("✗ SG.tar.enc: está cortado depois de Steins;Gate - 24.mkv", "v · Só conferir")
	d.press("esc")
	d.openSecondSection()
	d.press("c")
	d.tells("SG.tar.enc ·", "✓ Conferido agora: está inteiro", "✓ Cabe") // the one in the backup
	d.press("enter")
	d.wait()
	d.copied(to, "um:Letra O/Oito", "dois:Letra T/Trigun", "um:Letra S/SG", "um:Letra O/Novo")

	// Something is gone from there meanwhile: r looks.
	d.openSecondSection()
	d.secondTick()
	d.tells("› 2ª cópia ✓")
	if err := os.Remove(filepath.Join(to, "Letra O/Novo.tar.enc")); err != nil {
		t.Fatal(err)
	}
	d.press("r")
	d.tells("› 2ª cópia 1", "› ○ Novo")

	// A copy ends while the window is open.
	err := archive.CopyToSecond(t.Context(), []string{"um:Animes/Letra O/Novo.tar.enc"}, archive.SecondOptions{
		DeleteOptions: queue.DeleteOptions(d.settings, false), To: to, Password: "segredo", Tracker: transfer.NewTracker("", nil),
	})
	if err != nil {
		t.Fatal(err)
	}
	d.secondTick()
	d.tells("› 2ª cópia 1")
	d.secondsDone.Add(1)
	d.secondTick()
	d.tells("› 2ª cópia ✓")
	d.press("o")
	if d.modal != ModalNone || d.tab != TabRemote || !slices.Equal(d.remoteNames(), []string{"Letra O", "Letra S", "Letra T"}) {
		t.Errorf("modal %v, tab %v, lists %q", d.modal, d.tab, d.remoteNames())
	}
}

func TestWhatIsKnownOfContainers(t *testing.T) {
	then := time.Now().Add(-3*24*time.Hour - time.Minute)
	for _, c := range []struct {
		containers, whole int
		want              string
	}{
		{2, 0, ""},
		{2, 1, "1 já conferido(s) antes: v lê só o resto."},
		{1, 1, "✓ Conferido há 3 dias: está inteiro."},
		{2, 2, "✓ Já conferidos, o primeiro há 3 dias: estão inteiros."},
	} {
		if got := (&secondFound{containers: c.containers, whole: c.whole, oldest: then}).known(); got != c.want {
			t.Errorf("%d of %d: %q, want %q", c.whole, c.containers, got, c.want)
		}
	}
}

// A disk that isn't there isn't taken for one that lost all, unless the user
// says so.
func TestSecondCopyThatIsGone(t *testing.T) {
	d, to := newSecondTest(t)
	d.settings.SecondCopy = to
	d.openDir("um:Animes/Letra S")
	d.remoteCur = d.remoteVisIndex("SG.tar.enc")
	d.press("C", "enter")
	d.wait()
	if err := os.RemoveAll(to); err != nil {
		t.Fatal(err)
	}
	d.openDir("um:Animes/Letra O")
	d.remoteCur = d.remoteVisIndex("Oito.tar.enc")
	d.queueLong(queue.Job{Kind: queue.Copy, Label: "Copiar Oito", Targets: []string{"um:Animes/Letra O/Oito.tar.enc"}, RemoteDir: to}, "")
	d.wait()
	d.tells("[Erro] Copiar Oito", "havia 1 contêiner(es) da segunda cópia, e agora não há nenhum: o disco está ligado?", "Fica guardada: com o disco ligado, r tenta de novo · x descarta")
	if j := d.job(); !j.saved.Gone || !j.retryAt.IsZero() {
		t.Errorf("job %+v, again at %v", j.saved, j.retryAt)
	}

	d.openSecondSection()
	d.tells("! em "+to+" havia 1 contêiner(es)", "› 2ª cópia 2")
	d.press("esc")
	d.openDir("um:Animes/Letra O")
	d.remoteCur = d.remoteVisIndex("Oito.tar.enc")
	d.press("C")
	d.tells("! em "+to+" havia 1 contêiner(es)", "Se a pasta foi mesmo esvaziada, Enter copia tudo outra vez", "Enter · Copiar tudo")
	d.press("enter")
	if j := d.job().saved; !j.Anew {
		t.Errorf("job %+v", j)
	}
	d.wait()
	d.copied(to, "um:Letra O/Oito")
}

// Between two accounts of Google Drive, it can copy by itself.
func TestSecondCopyByGoogle(t *testing.T) {
	d, _ := newSecondTest(t)
	conf, err := os.OpenFile(d.settings.RcloneFlags[1], os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conf.WriteString("[tres]\ntype = alias\nremote = " + t.TempDir() + "\n"); err != nil || conf.Close() != nil {
		t.Fatal(err)
	}
	const to = "tres:Cópia"
	d.settings.SecondCopy = "dois:Cópia" // in the same account
	d.openDir("um:Animes/Letra S")
	for height, want := range map[int]string{37: "dois:Cópia é da mesma conta que dois:Animes, do backup", 21: "! É da mesma conta que o backup: se algo acontecer com ela, vão os dois."} {
		w, h := d.width, d.height
		d.Update(tea.WindowSizeMsg{Width: 42, Height: height})
		roomy(d.Model, map[string]int64{d.settings.SecondCopy: 9})
		d.press("C")
		d.tells(want)
		d.press("esc")
		d.Update(tea.WindowSizeMsg{Width: w, Height: h})
	}
	d.settings.SecondCopy = to
	var ran []queue.Job
	d.runSaved = func(_ context.Context, j queue.Job, _ queue.Env, tr *transfer.Tracker) error {
		ran = append(ran, j)
		tr.SetStage(transfer.StageDone, "")
		return nil
	}
	d.openDir("um:Animes/Letra S")
	d.remoteCur = d.remoteVisIndex("SG.tar.enc")
	for _, c := range []struct {
		free int64
		want string
	}{{9, "✓ Cabe: vão 25.0 KiB e há 9.0 GiB livres"}, {-1, "✗ Não aceita envios: está acima do limite (1.7 TiB em uso de 15.0 GiB)"}, {0, "! Não cabe tudo: vão 25.0 KiB e há 0 B livres. Vai o que couber"}} {
		roomy(d.Model, map[string]int64{to: c.free})
		d.press("C")
		d.tells("Para "+to, c.want)
		if offers := strings.Contains(screen(d.Model), "Enter · Copiar"); offers != (c.free >= 0) {
			t.Errorf("%s: offers to copy: %v", c.want, offers)
		}
		d.press("esc")
	}
	roomy(d.Model, map[string]int64{to: 9})
	d.press("C")
	d.tells("O Google pode copiar direto de uma conta para a outra", "t Trocar tudo · p Por aqui · Esc")
	d.press("p", "t")
	d.tells("Tudo passa por aqui, para ver se está inteiro", "t Manter · p Direto · Esc")
	d.press("enter")
	d.wait()
	if len(ran) != 1 || !ran[0].Through || !ran[0].Replace || ran[0].Label != "Copiar SG → tres" {
		t.Errorf("ran %+v", ran)
	}
}

// Copies and checks may take days: they let other transfers go first, and go on
// after them. Two of them don't take turns.
func TestLongTransfersLetOthersGoFirst(t *testing.T) {
	d, to := newSecondTest(t)
	var ran []string
	started, others := make(chan string, 10), make(chan struct{})
	d.runSaved = func(_ context.Context, j queue.Job, env queue.Env, tr *transfer.Tracker) error {
		ran = append(ran, j.Label)
		started <- j.Label
		if j.Label == "copy" && len(ran) == 1 {
			<-others
			for end := time.Now().Add(5 * time.Second); !env.Aside(); time.Sleep(time.Millisecond) {
				if time.Now().After(end) {
					return errors.New("nobody waits")
				}
			}
			return archive.ErrAside
		}
		if wait := len(ran) == 2; env.Aside() != wait { // the download, while it checks
			t.Errorf("%s: others wait: %v", j.Label, !wait)
		}
		tr.SetStage(transfer.StageDone, "")
		return nil
	}
	seconds := d.secondsDone.Load()
	d.queueLong(queue.Job{Kind: queue.Copy, Label: "copy", RemoteDir: to}, "")
	<-started
	d.queueLong(queue.Job{Kind: queue.Check, Label: "check"}, "")
	d.enqueueSaved(queue.Job{Kind: queue.Download, Label: "download"}, "segredo", "", nil)
	close(others)
	d.wait()
	if want := []string{"copy", "check", "download", "copy"}; !slices.Equal(ran, want) {
		t.Errorf("ran %q, want %q", ran, want)
	}
	for _, j := range d.jobs {
		if !j.Done || j.Running || j.err != nil || j.saved.Attempts != 0 || j.Tracker.Snapshot().Stage != transfer.StageDone {
			t.Errorf("%+v, %v", j.saved, j.err)
		}
	}
	if n := d.secondsDone.Load() - seconds; n != 3 {
		t.Errorf("the second copy changed %d times", n)
	}
	if left, err := d.queue.Jobs(); err != nil || len(left) != 0 {
		t.Errorf("kept %+v, %v", left, err)
	}
}

package tui

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/config"
	"anicli-tui/internal/crypto"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/queue"
	"anicli-tui/internal/transfer"
)

// add puts a file of its own name into the container Show, in a part if it is
// there already.
func (d *deleteTest) add(remote, name string) {
	d.t.Helper()
	src := filepath.Join(d.t.TempDir(), "Show")
	if err := errors.Join(os.Mkdir(src, 0o755), os.WriteFile(filepath.Join(src, name), []byte(name), 0o644)); err != nil {
		d.t.Fatal(err)
	}
	plan, err := transfer.BuildLocalPlan([]string{src})
	if err != nil {
		d.t.Fatal(err)
	}
	if _, err := archive.Upload(d.t.Context(), nil, plan, transfer.StreamOptions{RemoteDir: remote + ":Animes", Password: "segredo", RcloneBin: d.settings.RcloneBin, RcloneFlags: d.settings.RcloneFlags}, archive.IfExistsAdd); err != nil {
		d.t.Fatal(err)
	}
}

func (d *deleteTest) opens(target string, files int) {
	d.t.Helper()
	idx, err := archive.Peek(d.t.Context(), target, archive.PeekOptions{Password: "segredo", RcloneBin: d.settings.RcloneBin, RcloneFlags: d.settings.RcloneFlags})
	if err != nil || idx.TotalFiles != files || len(idx.Parts) != 0 {
		d.t.Errorf("%s has %+v, %v", target, idx, err)
	}
}

func TestJoinInTheRemoteTab(t *testing.T) {
	t.Setenv(config.EnvPasswordVar, "")
	d := newDeleteTest(t, "", map[string][]string{"um:Letra S/SG": steins("[Azul]"), "dois:Letra T/Trigun": nil})
	roomy(d.Model, map[string]int64{"um:Animes": 4, "dois:Animes": 9})
	d.settings.DefaultPassword = "segredo"
	d.add("um", "ep1.mkv")
	d.add("um", "ep2.mkv")
	d.wantLeft("dois:Letra T/Trigun", "um:Letra S/SG", "um:Letra S/Show", "um:Letra S/Show.part2")
	d.openDir("um:Animes/Letra S")
	d.remoteCur = d.remoteVisIndex("Show.tar.enc")
	d.press("J")
	d.shows("Juntar em um arquivo só", "Show.tar.enc", "um:Animes/Letra S · em 2 partes", "Passa por aqui: baixa tudo e envia de novo, sem as cópias que foram trocadas por mais novas",
		"Onde? › um:Animes ✓ Cabe: vão até", "e há 4.0 GiB livres dois · 9.0 GiB livres",
		"Conferido o arquivo novo, os antigos vão para a lixeira do Google Drive, e ainda ocupam espaço até ela ser esvaziada", "Enter · Juntar")
	d.press("J")
	if d.modal != ModalNone || len(d.jobs) != 0 {
		t.Fatalf("modal %v, %d jobs", d.modal, len(d.jobs))
	}

	// What is one file already stays as it is.
	d.press(" ")
	d.remoteCur = d.remoteVisIndex("SG.tar.enc")
	d.press(" ", "J")
	d.shows("2 itens", "SG.tar.enc", "✓ Já é um arquivo só")
	uploads := d.uploadsDone.Load()
	d.press("enter")
	if d.modal != ModalNone || d.tab != TabTransfers || len(d.jobs) != 1 {
		t.Fatalf("modal %v, tab %v, %d jobs", d.modal, d.tab, len(d.jobs))
	}
	if j := d.jobs[0].saved; j.Kind != queue.Join || j.RemoteDir != "" || j.Forever || !j.Password || j.Typed || !slices.Equal(j.Targets, []string{"um:Animes/Letra S/Show.tar.enc"}) {
		t.Errorf("job %+v", j)
	}
	d.wait()
	d.shows("[OK] Juntar Show", "Show.tar.enc agora é um arquivo só", "em um:Animes; os antigos estão na lixeira de um:Animes")
	d.wantLeft("dois:Letra T/Trigun", "um:Letra S/SG", "um:Letra S/Show")
	d.opens("um:Animes/Letra S/Show.tar.enc", 2)
	if d.uploadsDone.Load() != uploads+1 {
		t.Error("the backup isn't read again")
	}

	// To another remote, for good, with a password that has to be typed.
	d.settings.DefaultPassword = ""
	d.add("um", "ep3.mkv")
	d.clearSelection()
	follow(d.Model, d.activateTab(TabRemote))
	follow(d.Model, d.openRemoteDir("um:Animes/Letra S", "Show.tar.enc", true))
	d.press("J", "down", "t")
	d.shows("› dois:Animes ✓ Cabe: vão até", "os antigos são apagados de vez")
	d.press("enter")
	d.shows("Senha dos contêineres", "Digite a senha deles", "• Juntar Show → dois")
	d.press("esc")
	if j := d.jobs[0]; d.modal != ModalNone || !j.left || !j.saved.Typed || j.saved.RemoteDir != "dois:Animes" || !j.saved.Forever {
		t.Fatalf("modal %v, job %+v", d.modal, j.saved)
	}
	d.shows("Falta a senha")
	d.press("r")
	d.shows("Senha para retomar")
	for _, r := range "segredo" {
		d.press(string(r))
	}
	d.press("enter")
	d.wait()
	d.wantLeft("dois:Letra S/Show", "dois:Letra T/Trigun", "um:Letra S/SG")
	d.opens("dois:Animes/Letra S/Show.tar.enc", 3)
	if calls := d.calls(); !strings.Contains(calls[len(calls)-1], "--drive-use-trash=false") {
		t.Errorf("rclone was told %q", calls)
	}
	if left, err := d.queue.Jobs(); err != nil || len(left) != 0 {
		t.Errorf("kept %+v, %v", left, err)
	}
}

func TestJoinChoices(t *testing.T) {
	d := newDeleteTest(t, "", map[string][]string{
		"um:Letra S/SG": steins("[Azul]"), "um:Letra S/SG.part2": nil,
		"dois:Letra S/Oito": oito(), "dois:Letra S/Oito.part2": nil, "dois:Letra S/Oito.part3": nil,
		"um:Letra T/Trigun.part4": nil,
	})
	d.settings.DefaultPassword = "segredo"
	var ran []queue.Job
	d.runSaved = func(_ context.Context, j queue.Job, env queue.Env, tr *transfer.Tracker) error {
		if env.Password != "segredo" {
			t.Errorf("%s runs with the password %q", j.Label, env.Password)
		}
		ran = append(ran, j)
		tr.SetStage(transfer.StageDone, "")
		return nil
	}
	mark := func(targets ...string) {
		d.selected = map[string]bool{}
		for _, p := range targets {
			d.selected[paths.FormatRemotePartialTarget(p, "")] = true
		}
		d.tab = TabRemote
	}
	want := func(jobs ...queue.Job) {
		t.Helper()
		d.press("enter")
		d.wait()
		slices.SortFunc(ran, func(a, b queue.Job) int { return strings.Compare(a.Label, b.Label) })
		if len(ran) != len(jobs) {
			t.Fatalf("ran %+v", ran)
		}
		for i, j := range jobs {
			if got := ran[i]; got.Kind != queue.Join || got.Label != j.Label || !slices.Equal(got.Targets, j.Targets) || got.RemoteDir != j.RemoteDir {
				t.Errorf("ran %+v, want %+v", got, j)
			}
		}
		ran = nil
	}
	d.openDir("um:Animes/Letra S")

	// Where it is comes first, but the one that has room is chosen.
	roomy(d.Model, map[string]int64{"um:Animes": 4, "dois:Animes": -1})
	mark("dois:Animes/Letra S/Oito.tar.enc")
	d.press("J")
	d.shows("Onde? dois · acima do limite › um:Animes ✓ Cabe")
	want(queue.Job{Label: "Juntar Oito → um", Targets: []string{"dois:Animes/Letra S/Oito.tar.enc"}, RemoteDir: "um:Animes"})

	// Each stays, or goes, by itself; one that only lacks its name stays.
	mark("dois:Animes/Letra S/Oito.tar.enc", "um:Animes/Letra S/SG.tar.enc", "um:Animes/Letra T/Trigun.part4.tar.enc", "um:Animes/Letra S/Sumiu.tar.enc")
	d.press("J")
	d.shows("4 itens", "Trigun.part4.tar.enc", "só falta voltar a ter o nome do contêiner", "✗ Não dá para juntar: Sumiu.tar.enc não está mais lá")
	if s := &d.move; s.found.to[s.cur].remote != "um:Animes" {
		d.press("right")
	}
	want(
		queue.Job{Label: "Juntar Oito → um", Targets: []string{"dois:Animes/Letra S/Oito.tar.enc"}, RemoteDir: "um:Animes"},
		queue.Job{Label: "Juntar SG", Targets: []string{"um:Animes/Letra S/SG.tar.enc"}},
		queue.Job{Label: "Juntar Trigun", Targets: []string{"um:Animes/Letra T/Trigun.part4.tar.enc"}},
	)
	if len(d.selected) != 1 {
		t.Errorf("marked: %q", d.selectedList())
	}
	mark("um:Animes/Letra T/Trigun.part4.tar.enc")
	d.press("J")
	d.shows("✓ Só muda de nome, sem baixar nem enviar")
	if text := screen(d.Model); strings.Contains(text, "antigos") || strings.Contains(text, "Passa por aqui") || strings.Contains(text, "t De vez") {
		t.Errorf("says too much:\n%s", text)
	}
	want(queue.Job{Label: "Juntar Trigun", Targets: []string{"um:Animes/Letra T/Trigun.part4.tar.enc"}})
	roomy(d.Model, map[string]int64{"um:Animes": 4, "dois:Animes": 4})
	mark("dois:Animes/Letra S/Oito.tar.enc", "um:Animes/Letra T/Trigun.part4.tar.enc", "um:Animes/Letra S/SG.tar.enc")
	d.press("J")
	if s := &d.move; s.found.to[s.cur].remote != "dois:Animes" {
		d.press("right")
	}
	want(
		queue.Job{Label: "Juntar Oito", Targets: []string{"dois:Animes/Letra S/Oito.tar.enc"}},
		queue.Job{Label: "Juntar SG → dois", Targets: []string{"um:Animes/Letra S/SG.tar.enc"}, RemoteDir: "dois:Animes"},
		queue.Job{Label: "Juntar Trigun", Targets: []string{"um:Animes/Letra T/Trigun.part4.tar.enc"}},
	)

	// Nothing to do, or nothing that can be.
	if err := os.Remove(d.file("um:Letra S/SG.part2")); err != nil {
		t.Fatal(err)
	}
	follow(d.Model, d.openRemoteDir("um:Animes/Letra S", "SG.tar.enc", true))
	mark()
	d.press("J")
	d.shows("✓ Já é um arquivo só", "Enter · Voltar")
	if d.press("enter"); d.modal != ModalNone || len(ran) != 0 {
		t.Fatalf("modal %v, ran %+v", d.modal, ran)
	}
	mark("um:Animes/Letra S/Sumiu.tar.enc")
	d.press("J")
	d.shows("Sumiu.tar.enc não está mais lá", "Enter · Voltar")
	d.press("esc")
	mark()
	follow(d.Model, d.openRemoteDir("um:Animes", "Letra S", true))
	if d.press("J"); d.modal != ModalNone || !strings.Contains(d.statusMsg, "marque contêineres") {
		t.Errorf("modal %v, toast %q", d.modal, d.statusMsg)
	}

	// With one remote it stays there. What isn't of the backup does too.
	d.settings.ExtraRemotes = nil
	archive.SetBackupRemotes(d.settings.Remotes())
	mark("dois:Animes/Letra S/Oito.tar.enc", "um:Animes/Letra T/Trigun.part4.tar.enc")
	d.press("J")
	d.shows("Em dois:Animes/Letra S", "✗ Não dá para juntar: não está no mesmo lugar que os outros: junte à parte")
	want(queue.Job{Label: "Juntar Oito", Targets: []string{"dois:Animes/Letra S/Oito.tar.enc"}})
	mark("um:Animes/Letra T/Trigun.part4.tar.enc")
	d.press("J")
	d.shows("Em um:Animes ✓ Só muda de nome")
	d.press("esc")
	mark("dois:Animes/Letra S/Oito.tar.enc")
	d.press("J")
	d.shows("Em dois:Animes/Letra S ? Espaço livre desconhecido: vão até")
	d.press("esc")
}

// Of a container that can't be joined there is nothing to choose.
func TestJoinOfWhatCantBe(t *testing.T) {
	d := newDeleteTest(t, `case "$all" in lsjson*um:*) rclone "$@" | sed /part2/p; exit;; esac`, map[string][]string{"um:Letra S/SG": steins("[Azul]"), "um:Letra S/SG.part2": nil})
	roomy(d.Model, map[string]int64{"um:Animes": 4, "dois:Animes": 9})
	d.openDir("um:Animes/Letra S")
	d.remoteCur = d.remoteVisIndex("SG.tar.enc")
	d.press("J")
	d.shows("há dois arquivos chamados SG.part2.tar.enc na mesma pasta: renomeie ou apague um deles antes", "Enter · Voltar")
	if d.press("enter"); d.modal != ModalNone || len(d.jobs) != 0 {
		t.Errorf("modal %v, %d jobs", d.modal, len(d.jobs))
	}
}

// A wrong password says so, and isn't tried again by itself.
func TestJoinWithAnotherPassword(t *testing.T) {
	d := newDeleteTest(t, "", nil)
	roomy(d.Model, nil)
	d.add("um", "ep1.mkv")
	d.add("um", "ep2.mkv")
	d.settings.DefaultPassword = "outra"
	d.openDir("um:Animes/Letra S")
	d.press("J", "enter")
	d.wait()
	d.wantLeft("um:Letra S/Show", "um:Letra S/Show.part2")
	if j := d.jobs[0]; !errors.Is(j.err, crypto.ErrInvalidPadding) || !j.retryAt.IsZero() {
		t.Errorf("ended with %v", j.err)
	}
	d.shows("senha incorreta")
}

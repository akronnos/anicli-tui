package tui

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/inspect"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/queue"
)

const showPlace = "bk:Animes/Letra S/Show.tar.enc"

// ahead is what an upload of all does, of which there lacks lacks. Without
// there, it is of a new container.
func ahead(all, lacks int, there bool) *archive.UploadPreview {
	sends := func(n int, target string) archive.UploadSending {
		return archive.UploadSending{Files: n, Bytes: int64(n) << 30, Target: target}
	}
	p := &archive.UploadPreview{Name: "Show.tar.enc", Place: showPlace, All: sends(all, showPlace)}
	if there {
		p.There = &archive.RemoteEntry{Name: p.Name, RemotePath: showPlace}
		p.Lacks, p.Present = sends(lacks, "bk:Animes/Letra S/Show.part2.tar.enc"), all-lacks
	}
	return p
}

func with(p *archive.UploadPreview, change func(*archive.UploadPreview)) *archive.UploadPreview {
	change(p)
	return p
}

// uploadModel has the upload window open, and look tells what it finds.
func uploadModel(t *testing.T, w, h int, look func(ctx context.Context, jobs []queue.Job, env queue.Env) (*queue.Preview, error)) *Model {
	t.Helper()
	m := muxTestModel(t, w, h)
	m.settings.DefaultRemote, m.settings.DefaultPassword = "bk:Animes", "segredo"
	archive.SetBackupRemotes(m.settings.Remotes())
	t.Cleanup(func() { archive.SetBackupRemotes(nil) })
	m.previewWith = look
	m.openStreamModal([]string{"Animes/Letra S/Show"}, false)
	return m
}

// sized tells the window how large what it is about is, and returns what it
// then does.
func sized(m *Model) tea.Cmd {
	_, cmd := m.Update(msgSizeDone{seq: m.streamSizeSeq, window: ModalStream, sum: inspect.SizeSummary{TotalFiles: 12, TotalBytes: 12 << 30}})
	return cmd
}

// found lets the window hear what it looked up.
func found(t *testing.T, m *Model, cmd tea.Cmd) {
	t.Helper()
	msg, ok := next[msgPreview](runCmd(cmd), 10*time.Second)
	if !ok {
		t.Fatalf("nothing was looked up:\n%s", screen(m))
	}
	m.Update(msg)
}

func TestUploadWindowTellsWhatItWouldDo(t *testing.T) {
	add, replace, skip := archive.IfExistsAdd, archive.IfExistsReplace, archive.IfExistsSkip
	type says map[archive.IfExists]string
	all := func(text string) says { return says{add: text, replace: text, skip: text} }
	locked := errors.New("Show.tar.enc já existe no remoto e não abre com esta senha")
	for name, tc := range map[string]struct {
		seen queue.Preview
		big  bool
		want says
	}{
		"a new one": {
			queue.Preview{Uploads: []*archive.UploadPreview{ahead(12, 0, false)}}, false,
			all("Contêiner novo em bk: Letra S/Show.tar.enc Vão todos os 12 arquivos, 12.0 GiB"),
		},
		"a new one, of one file that is re-encoded": {
			queue.Preview{Uploads: []*archive.UploadPreview{ahead(1, 0, false)}}, true,
			all("Contêiner novo em bk: Letra S/Show.tar.enc Vai 1 arquivo, até 1.0 GiB"),
		},
		"some are there": {
			queue.Preview{Uploads: []*archive.UploadPreview{with(ahead(12, 4, true), func(p *archive.UploadPreview) { p.Changed, p.Lost = 1, 3 })}}, false,
			says{
				add:     "Já existe em bk: Letra S/Show.tar.enc Vão 4 de 12 arquivos, 4.0 GiB. 1 deles já está lá com outro tamanho",
				replace: "! Vão todos os 12 arquivos, 12.0 GiB, no lugar do que está lá: 3 arquivos que só existem lá se perdem",
				skip:    "Nada será enviado. Lá faltam 4 de 12 arquivos, 4.0 GiB",
			},
		},
		"one is missing": {
			queue.Preview{Uploads: []*archive.UploadPreview{with(ahead(12, 1, true), func(p *archive.UploadPreview) { p.Lost = 1 })}}, false,
			says{
				add:     "Vai 1 de 12 arquivos, 1.0 GiB",
				replace: "1 arquivo que só existe lá se perde",
				skip:    "Lá falta 1 de 12 arquivos, 1.0 GiB",
			},
		},
		"all are there": {
			queue.Preview{Uploads: []*archive.UploadPreview{ahead(12, 0, true)}}, false,
			says{
				add:     "✓ Nada a enviar: os 12 arquivos já estão lá",
				replace: "Vão todos os 12 arquivos, 12.0 GiB, no lugar do que está lá. Nada se perde",
				skip:    "Letra S/Show.tar.enc Nada será enviado",
			},
		},
		"the only one is there": {
			queue.Preview{Uploads: []*archive.UploadPreview{ahead(1, 0, true)}}, false,
			says{add: "✓ Nada a enviar: o arquivo já está lá"},
		},
		"another release is there": {
			queue.Preview{Uploads: []*archive.UploadPreview{with(ahead(12, 12, true), func(p *archive.UploadPreview) { p.Lost = 24 })}}, false,
			says{
				add:     "Vão todos os 12 arquivos, 12.0 GiB. Nenhum deles está lá, só 24 outros",
				replace: "24 arquivos que só existem lá se perdem",
				skip:    "Nada será enviado. Lá não há nenhum destes 12 arquivos",
			},
		},
		"only a cover is there": {
			queue.Preview{Uploads: []*archive.UploadPreview{ahead(2, 2, true)}}, false,
			says{add: "Vão os 2 arquivos, 2.0 GiB. Nenhum deles está lá ╰"},
		},
		"an episode more": {
			queue.Preview{Uploads: []*archive.UploadPreview{with(ahead(1, 1, true), func(p *archive.UploadPreview) { p.Lost = 12 })}}, false,
			says{
				add:     "Vai 1 arquivo, 1.0 GiB. Lá há 12 outros",
				replace: "! Vai 1 arquivo, 1.0 GiB, no lugar do que está lá: 12 arquivos que só existem lá se perdem",
				skip:    "Nada será enviado. O arquivo não está lá",
			},
		},
		"empty folders": {
			queue.Preview{Uploads: []*archive.UploadPreview{with(ahead(3, 0, true), func(p *archive.UploadPreview) { p.Lacks.Folders = 2 })}}, false,
			says{add: "Vão só 2 pastas vazias"},
		},
		"another password": {
			queue.Preview{Uploads: []*archive.UploadPreview{with(ahead(12, 0, true), func(p *archive.UploadPreview) { p.Unread = locked })}}, false,
			says{
				add:     "Já existe em bk: Letra S/Show.tar.enc ✗ Show.tar.enc já existe no remoto e não abre com esta senha",
				replace: "no lugar do que está lá, e não deu para ver o que se perde",
				skip:    "Letra S/Show.tar.enc Nada será enviado",
			},
		},
		"no room": {
			queue.Preview{Uploads: []*archive.UploadPreview{ahead(12, 0, false)}, NoRoom: map[archive.IfExists]string{add: "em bk: o envio tem 12.0 GiB e há 5 B livres"}}, false,
			says{add: "Vão todos os 12 arquivos, 12.0 GiB ✗ Não cabe em bk: o envio tem 12.0 GiB e há 5 B livres"},
		},
		"what can't be sent": {
			queue.Preview{Failed: []error{errors.New("nenhum arquivo encontrado")}}, false,
			all("✗ Não dá para enviar: nenhum arquivo encontrado"),
		},
		"several": {
			queue.Preview{Uploads: []*archive.UploadPreview{ahead(12, 4, true), ahead(3, 0, false), ahead(5, 0, false)}}, false,
			says{
				add:     "3 contêineres: 2 novos e 1 que já existe Vão 12 de 20 arquivos, 12.0 GiB",
				replace: "Vão todos os 20 arquivos, 20.0 GiB, no lugar do que está lá. Nada se perde",
				skip:    "Vão 8 de 20 arquivos, 8.0 GiB, só dos que ainda não existem",
			},
		},
		"several, all of them there": {
			queue.Preview{Uploads: []*archive.UploadPreview{ahead(12, 0, true), ahead(3, 0, true)}}, false,
			says{add: "2 contêineres: já existem todos ✓ Nada a enviar: os 15 arquivos já estão lá"},
		},
		"several, with one that opens with another password, and one that isn't there": {
			queue.Preview{Uploads: []*archive.UploadPreview{ahead(3, 0, false), with(ahead(12, 0, true), func(p *archive.UploadPreview) { p.Unread = locked })}, Failed: []error{errors.New("sumiu")}}, false,
			says{add: "! Vão 3 de 15 arquivos, 3.0 GiB. 1 não dá para completar: Show.tar.enc já existe no remoto e não abre com esta senha ✗ 1 não dá para enviar: sumiu"},
		},
	} {
		m := uploadModel(t, 42, 60, func(context.Context, []queue.Job, queue.Env) (*queue.Preview, error) { return &tc.seen, nil })
		m.streamReencode = tc.big
		found(t, m, sized(m))
		for answer, want := range tc.want {
			m.streamIfExists = answer
			if v := flat(m); !strings.Contains(v, want) {
				t.Errorf("%s, %s: want %q in\n%s", name, answer, want, screen(m))
			}
		}
		m.modal = ModalNone
	}
}

// Of a container that is on one remote, and gets more on another.
func TestUploadWindowNamesTheRemotes(t *testing.T) {
	seen := ahead(3, 1, true)
	seen.There.Parts = []archive.RemoteEntry{{RemotePath: "hd:Backup/Letra S/Show.part2.tar.enc"}}
	seen.Lacks.Target = "extra:Animes/Letra S/Show.part3.tar.enc"
	m := uploadModel(t, 42, 40, func(context.Context, []queue.Job, queue.Env) (*queue.Preview, error) {
		return &queue.Preview{Uploads: []*archive.UploadPreview{seen}}, nil
	})
	m.settings.ExtraRemotes = []string{"hd:Backup", "extra:Animes"}
	found(t, m, sized(m))
	if v := flat(m); !strings.Contains(v, "Já existe em bk e hd: Letra S/Show.tar.enc Vai 1 de 3 arquivos, 1.0 GiB. Vai para extra") {
		t.Errorf("to another remote:\n%s", screen(m))
	}
	seen.Lacks.Target = "hd:Backup/Letra S/Show.part3.tar.enc"
	if v := flat(m); strings.Contains(v, "Vai para") {
		t.Errorf("to one that it is on:\n%s", screen(m))
	}
}

// It is looked up once the size is known, and again when something else is
// chosen: at once, or once what is typed has rested. Whatever was being looked
// up is given up then.
func TestUploadWindowLooksAgain(t *testing.T) {
	type ask struct {
		ctx  context.Context
		jobs []queue.Job
		env  queue.Env
	}
	asks := make(chan ask, 10)
	m := uploadModel(t, 42, 40, func(ctx context.Context, jobs []queue.Job, env queue.Env) (*queue.Preview, error) {
		asks <- ask{ctx, jobs, env}
		p := ahead(12, 4, jobs[0].Container == "")
		p.Name = jobs[0].Container
		return &queue.Preview{Uploads: []*archive.UploadPreview{p}}, nil
	})
	last := func() ask {
		t.Helper()
		select {
		case a := <-asks:
			if len(asks) > 0 {
				t.Fatalf("asked %d times", 1+len(asks))
			}
			return a
		case <-time.After(5 * time.Second):
			t.Fatal("not asked")
		}
		return ask{}
	}
	none := func(what string, cmd tea.Cmd) {
		t.Helper()
		if _, ok := next[msgPreview](runCmd(cmd), 50*time.Millisecond); ok || len(asks) > 0 {
			t.Errorf("%s: it was looked up", what)
		}
	}
	none("before the size is known", keys(m, "tab"))
	if v := flat(m); !strings.Contains(v, "Vendo o que já está lá") {
		t.Errorf("nothing tells that it is being looked up:\n%s", screen(m))
	}
	keys(m, "shift+tab")

	found(t, m, sized(m))
	a := last()
	if j := a.jobs[0]; len(a.jobs) != 1 || j.Kind != queue.Stream || !slices.Equal(j.Targets, []string{"Animes/Letra S/Show"}) || j.RemoteDir != "bk:Animes" || j.RemoteChosen || a.env.Password != "segredo" {
		t.Errorf("asked for %+v with %q", j, a.env.Password)
	}
	if !strings.Contains(flat(m), "Vão 4 de 12 arquivos") || m.isAnimating() {
		t.Errorf("found, animated %v:\n%s", m.isAnimating(), screen(m))
	}
	none("nothing changed", keys(m, "tab"))
	keys(m, "shift+tab")

	// A name is typed.
	var cmds []tea.Cmd
	for _, k := range "Out" {
		cmds = append(cmds, keys(m, string(k)))
	}
	if v := flat(m); !strings.Contains(v, "Vendo o que já está lá") || !m.isAnimating() {
		t.Errorf("while it is typed:\n%s", screen(m))
	}
	for i, cmd := range cmds {
		rest, ok := next[msgPreviewRest](runCmd(cmd), 5*time.Second)
		if !ok {
			t.Fatalf("key %d doesn't rest", i)
		}
		_, cmd = m.Update(rest)
		if i < len(cmds)-1 {
			none("more was typed", cmd)
			continue
		}
		found(t, m, cmd)
	}
	if j := last().jobs[0]; j.Container != "Out" {
		t.Errorf("asked for %q", j.Container)
	}
	if !strings.Contains(flat(m), "Contêiner novo") {
		t.Errorf("under the name:\n%s", screen(m))
	}

	// Each choice that changes it, at once; what to do with one that is there
	// changes nothing that is looked up.
	m.streamFocus = 4
	found(t, m, keys(m, " "))
	if j := last().jobs[0]; j.OST != true {
		t.Errorf("asked for %+v", j)
	}
	m.streamFocus = 7
	none("another answer", keys(m, "right"))

	// What takes long is given up when something else is asked, and once the
	// window closes.
	m.previewWith = func(ctx context.Context, jobs []queue.Job, env queue.Env) (*queue.Preview, error) {
		asks <- ask{ctx, jobs, env}
		<-ctx.Done()
		return nil, ctx.Err()
	}
	m.streamFocus = 4
	first := runCmd(keys(m, " "))
	one := last()
	second := runCmd(keys(m, " "))
	two := last()
	msg, ok := next[msgPreview](first, 5*time.Second)
	if !ok || one.ctx.Err() == nil || two.ctx.Err() != nil {
		t.Fatalf("the first goes on: %v, %v, %v", ok, one.ctx.Err(), two.ctx.Err())
	}
	m.Update(msg)
	if v := flat(m); !strings.Contains(v, "Vendo o que já está lá") {
		t.Errorf("the one that was given up is told:\n%s", screen(m))
	}
	keys(m, "esc")
	if _, ok := next[msgPreview](second, 5*time.Second); m.modal != ModalNone || !ok || two.ctx.Err() == nil {
		t.Errorf("it goes on without its window: %v", two.ctx.Err())
	}
	if m.preview.key != "" || m.preview.memory != nil || m.isAnimating() {
		t.Errorf("left behind: %+v", m.preview)
	}
}

// What the window tells stays on screen on a phone, with the keyboard open and
// whatever is in focus, and so does the row in focus.
func TestUploadWindowOnNarrowScreens(t *testing.T) {
	long := with(ahead(24, 7, true), func(p *archive.UploadPreview) {
		p.Name = "Re_Zero_kara_Hajimeru_Isekai_Seikatsu_-_Hyouketsu_no_Kizuna.tar.enc"
		p.Place = "bk:Animes/Letra R/" + p.Name
		p.Changed, p.Lost = 2, 3
	})
	for name, seen := range map[string]queue.Preview{
		"new":     {Uploads: []*archive.UploadPreview{ahead(12, 0, false)}},
		"long":    {Uploads: []*archive.UploadPreview{long}},
		"no room": {Uploads: []*archive.UploadPreview{long}, NoRoom: map[archive.IfExists]string{archive.IfExistsAdd: "em bk: o envio tem 7.0 GiB e há 5 B livres; esvaziar a lixeira dele (1.0 TiB) basta, ou abra espaço nele ou envie para outro remoto"}},
	} {
		for _, size := range [][2]int{{36, 14}, {36, 20}, {42, 21}, {42, 37}, {100, 30}} {
			m := uploadModel(t, size[0], size[1], func(context.Context, []queue.Job, queue.Env) (*queue.Preview, error) { return &seen, nil })
			if name != "new" {
				m.settings.ExtraRemotes = []string{"ex:Animes"}
			}
			found(t, m, sized(m))
			_, _, _, last := m.streamExtraFocusIndices()
			for focus := 0; focus <= last; focus++ {
				view := m.View()
				assertFits(t, view, size[0], size[1], name)
				if cut := cutTexts(t, screen(m)); size[0] < 50 && len(cut) > 0 {
					t.Errorf("%s at %v cuts %q", name, size, cut)
				}
				v := flat(m)
				if !strings.Contains(v, "› ") {
					t.Errorf("%s at %v: row %d is out of sight\n%s", name, size, focus, screen(m))
				}
				for _, want := range map[string][]string{
					"new":     {"Contêiner novo em bk:", "Vão todos os 12 arquivos, 12.0 GiB"},
					"long":    {"Já existe em bk:", "Vão 7 de 24 arquivos, 7.0 GiB"},
					"no room": {"Já existe em bk:", "Vão 7 de 24 arquivos, 7.0 GiB", "✗ Não cabe"},
				}[name] {
					if size[1] >= 20 && !strings.Contains(v, want) {
						t.Errorf("%s at %v, row %d: want %q in\n%s", name, size, focus, want, screen(m))
					}
				}
				// What is typed is on the screen with what it is for.
				want := map[int]string{0: "(opcional): > ", 1: "pasta): > bk:Animes", 2: "padrão): > "}[focus]
				if hint := m.destinationHint(m.streamRemoteIn); focus == 1 && hint != "" {
					want = hint
				}
				if size[0] < 50 && !strings.Contains(v, want) {
					t.Errorf("%s at %v, row %d: want %q in\n%s", name, size, focus, want, screen(m))
				}
				if name == "long" && size == [2]int{42, 37} && (!strings.Contains(v, "…/Re_Zero") || strings.Contains(v, "Letra R")) {
					t.Errorf("at %v, row %d: the name isn't short\n%s", size, focus, screen(m))
				}
				if want := "ou envie para outro remoto"; name == "no room" && focus == last && size[0] >= 42 && !strings.Contains(v, want) {
					t.Errorf("at %v, with the last row: want %q in\n%s", size, want, screen(m))
				}
				if want := "Hyouketsu_no_Kizuna.tar.enc"; name == "long" && focus == last && size[0] >= 42 && !strings.Contains(strings.ReplaceAll(v, " ", ""), want) {
					t.Errorf("at %v, with the last row: want %q in\n%s", size, want, screen(m))
				}
				keys(m, "tab")
			}
			m.modal = ModalNone
		}
	}
}

// Before one takes the place of another, what is known of it is said.
func TestReplaceTellsWhatIsLost(t *testing.T) {
	for name, tc := range map[string]struct {
		seen queue.Preview
		want string
	}{
		"something":        {queue.Preview{Uploads: []*archive.UploadPreview{with(ahead(3, 1, true), func(p *archive.UploadPreview) { p.Lost = 2 })}}, "2 arquivos só existem no que já está no remoto, e se perdem."},
		"nothing":          {queue.Preview{Uploads: []*archive.UploadPreview{ahead(3, 1, true)}}, "que tem todos os arquivos dele."},
		"none is there":    {queue.Preview{Uploads: []*archive.UploadPreview{ahead(3, 0, false)}}, "Ainda não há nada no remoto que este envio substitua."},
		"it can't be read": {queue.Preview{Uploads: []*archive.UploadPreview{with(ahead(3, 0, true), func(p *archive.UploadPreview) { p.Unread = errors.New("x") })}}, "O que só existe lá se perde."},
	} {
		m := uploadModel(t, 42, 40, func(context.Context, []queue.Job, queue.Env) (*queue.Preview, error) { return &tc.seen, nil })
		cmd := sized(m)
		m.streamIfExists = archive.IfExistsReplace
		keys(m, "enter") // it doesn't wait for what is being looked up
		if m.modal != ModalConfirm || !strings.Contains(flat(m), "O que só existe lá se perde.") {
			t.Errorf("%s, not known yet:\n%s", name, screen(m))
		}
		keys(m, "esc")
		found(t, m, cmd)
		keys(m, "enter")
		if m.modal != ModalConfirm || !strings.Contains(flat(m), tc.want) || len(m.jobs) != 0 {
			t.Errorf("%s: want %q in\n%s", name, tc.want, screen(m))
		}
		m.modal = ModalNone
	}
}

// From the disk to a remote, with nothing made up.
func TestUploadWindowLooksAtTheRemote(t *testing.T) {
	if _, err := exec.LookPath("rclone"); err != nil {
		t.Skip("rclone indisponível")
	}
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	m := muxTestModel(t, 42, 40)
	remote, show := t.TempDir(), filepath.Join(t.TempDir(), "Show")
	m.settings.DefaultRemote, m.settings.DefaultPassword = ":local:"+remote, "segredo"
	t.Cleanup(func() { archive.SetBackupRemotes(nil) })
	put := func(name string) {
		if err := os.MkdirAll(show, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(show, name), []byte(name), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	look := func() string {
		t.Helper()
		msg, ok := next[msgSizeDone](runCmd(m.openStreamModal([]string{paths.FormatLocalTarget(show)}, false)), 10*time.Second)
		if !ok {
			t.Fatal("no size")
		}
		_, cmd := m.Update(msg)
		found(t, m, cmd)
		return flat(m)
	}
	put("ep1.mkv")
	if v := look(); !strings.Contains(v, "Contêiner novo em ") || !strings.Contains(v, "Vai 1 arquivo, 7 B") {
		t.Errorf("a new one:\n%s", screen(m))
	}
	keys(m, "enter")
	if m.modal != ModalNone || len(m.jobs) != 1 {
		t.Fatalf("not sent:\n%s", screen(m))
	}
	if s := waitJob(t, m, m.jobs[0]); s.Err != nil {
		t.Fatal(s.Err)
	}
	put("ep2.mkv")
	if v := look(); !strings.Contains(v, "Já existe em ") || !strings.Contains(v, "Vai 1 de 2 arquivos, 7 B") {
		t.Errorf("one that is there:\n%s", screen(m))
	}
}

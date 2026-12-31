package tui

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/config"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/queue"
	"anicli-tui/internal/transfer"
)

// sorted is what each of jobs sends: its container, if it was given one, and its targets.
func sorted(jobs []queue.Job) []string {
	var out []string
	for _, j := range jobs {
		out = append(out, j.Container+": "+strings.Join(j.Targets, " + "))
	}
	slices.Sort(out)
	return out
}

// enqueued are the jobs that were started since the last time.
func enqueued(m *Model) (jobs []queue.Job) {
	for _, j := range m.jobs {
		jobs = append(jobs, *j.saved)
	}
	m.jobs = nil
	return jobs
}

func apartModel(t *testing.T) *Model {
	m := uploadModel(t, 42, 40, func(_ context.Context, jobs []queue.Job, _ queue.Env) (*queue.Preview, error) {
		p := &queue.Preview{}
		for _, j := range jobs {
			p.Uploads = append(p.Uploads, with(ahead(2, 0, false), func(p *archive.UploadPreview) { p.Of, p.Place = j.Targets, "bk:Animes/"+j.Targets[0] }))
		}
		return p, nil
	})
	m.runSaved = func(context.Context, queue.Job, queue.Env, *transfer.Tracker) error { return nil }
	m.modal = ModalNone
	m.catAll = []catalog.Entry{{ID: 1, Name: "Aye", Path: "Animes/Letra A", Title: "Aye"}, {ID: 2, Name: "Bee", Path: "Animes/Letra B", Title: "Bee"}}
	keys(m, "f12")
	return m
}

const (
	aye1, aye2 = "Animes/Letra A/Aye/S1", "Animes/Letra A/Aye/S2"
	bee        = "Animes/Letra B/Bee"
)

// What was marked in a tab goes to a container for each anime, unless something else
// is chosen: with Space, or by giving the container a name.
func TestMarkedAnimeGoApart(t *testing.T) {
	m := apartModel(t)
	open := func(marked ...string) {
		t.Helper()
		m.tab, m.selected = TabBrowser, map[string]bool{}
		for _, t := range marked {
			m.selected[t] = true
		}
		keys(m, "s")
		if m.modal != ModalStream {
			t.Fatalf("no upload window:\n%s", screen(m))
		}
	}
	const apart, together = "[✓] One container per anime (2)", "[ ] All in one (1 .tar.enc)"
	each, one := []string{": " + aye1 + " + " + aye2, ": " + bee}, []string{": " + aye1 + " + " + aye2 + " + " + bee}
	shows := func(what, want, not string) {
		t.Helper()
		if v := flat(m); !strings.Contains(v, want) || strings.Contains(v, not) {
			t.Errorf("%s: want %q and not %q in\n%s", what, want, not, screen(m))
		}
	}
	sends := func(what string, want []string) []queue.Job {
		t.Helper()
		looked := m.previewJobs()
		keys(m, "enter")
		jobs := enqueued(m)
		if got := sorted(jobs); !slices.Equal(got, want) {
			t.Errorf("%s: sends %q, want %q", what, got, want)
		}
		if got := sorted(looked); !slices.Equal(got, want) {
			t.Errorf("%s: tells of %q, want %q", what, got, want)
		}
		if len(m.selected) != 0 || m.streamBatches != nil {
			t.Errorf("%s: %d still marked, %d sorted", what, len(m.selected), len(m.streamBatches))
		}
		return jobs
	}

	open(aye1, bee, aye2)
	found(t, m, sized(m))
	shows("at first", apart, together)
	shows("at first", "Container (empty: 1 per anime):", "optional")
	shows("at first", "2 containers: none exists yet", "?")
	jobs := sends("at first", each)
	if a, b := jobs[0], jobs[1]; a.Batch == "" || a.Batch != b.Batch {
		t.Errorf("of batches %q and %q", a.Batch, b.Batch)
	}
	for _, j := range jobs {
		if want := map[bool]string{true: "↑ Stream Aye", false: "↑ Stream Bee"}[len(j.Targets) == 2]; j.Label != want {
			t.Errorf("a card says %q, not %q", j.Label, want)
		}
	}

	open(aye1, bee, aye2)
	m.focusRow(9)
	keys(m, " ")
	shows("all in one", together, apart)
	shows("all in one", "Container (optional):", "1 per anime")
	if jobs := sends("all in one", one); jobs[0].Batch != "" {
		t.Errorf("one by itself is of batch %q", jobs[0].Batch)
	}

	open(aye1, bee, aye2)
	keys(m, "B", "o", "x")
	shows("with a name", together, apart)
	sends("with a name", []string{"Box" + one[0]})

	open(aye1, bee, aye2)
	keys(m, "B", "o", "x")
	m.focusRow(9)
	keys(m, " ")
	shows("apart after all", apart, together)
	if v := m.streamContainerIn.Value(); v != "" {
		t.Errorf("the name is still %q", v)
	}
	sends("apart after all", each)

	open(aye1, bee, aye2) // by touch, the row and then its box
	tapText(t, m, "One container per anime", 1)
	if _, at, _, _ := m.streamExtraFocusIndices(); m.streamFocus != at || !m.severalUploads() {
		t.Errorf("a tap: focus %d, not %d", m.streamFocus, at)
	}
	tapText(t, m, "One container per anime", 2)
	shows("two taps", together, apart)
	sends("two taps", one)

	// There is nothing to choose with one anime.
	open(aye1, aye2)
	if _, at, _, last := m.streamExtraFocusIndices(); at >= 0 || last != 8 {
		t.Errorf("row %d of %d is that choice", at, last)
	}
	shows("one anime", "Container (automatic): → edits it > Aye", "All in one")
	sends("one anime", []string{": " + aye1 + " + " + aye2})

	// The layout is that of one container.
	open(aye1, bee+" => Aye/Extras of it", "mkdir:Notes")
	shows("a layout", together, apart)
	keys(m, "esc")
}

// A list has a key for each.
func TestListGoesTogetherOrApart(t *testing.T) {
	m := apartModel(t)
	for key, want := range map[string][]string{"s": {": " + aye1 + " + " + bee}, "S": {": " + aye1, ": " + bee}} {
		m.tab, m.listPreview = TabLists, []string{aye1, bee}
		keys(m, key)
		if v := flat(m); m.modal != ModalStream || !strings.Contains(v, "One container per anime (2)") && !strings.Contains(v, "All in one") {
			t.Fatalf("%s:\n%s", key, screen(m))
		}
		keys(m, "enter")
		if got := sorted(enqueued(m)); !slices.Equal(got, want) {
			t.Errorf("%s sends %q, want %q", key, got, want)
		}
	}
}

// Changing the layout in the window sorts it again.
func TestLayoutSortsAgain(t *testing.T) {
	m := apartModel(t)
	m.openStreamModal([]string{aye1, bee}, true)
	keys(m, "ctrl+l")
	m.applyLayoutTargets([]string{aye1 + " => Both/A", bee + " => Both/B"})
	m.finishLayoutReturn()
	if m.modal != ModalStream || m.severalUploads() {
		t.Errorf("one folder, and %d containers:\n%s", len(m.streamBatches), screen(m))
	}
	keys(m, "enter")
	if got, want := sorted(enqueued(m)), []string{": " + aye1 + " => Both/A + " + bee + " => Both/B"}; !slices.Equal(got, want) {
		t.Errorf("sends %q, want %q", got, want)
	}
}

// Two torrents may be of one anime when nobody knows yet what they are called: once
// that is looked up, they go together.
func TestUploadsToOneContainerAreJoined(t *testing.T) {
	var looks [][]string
	m := uploadModel(t, 42, 40, func(_ context.Context, jobs []queue.Job, _ queue.Env) (*queue.Preview, error) {
		looks = append(looks, sorted(jobs))
		p := &queue.Preview{}
		for _, j := range jobs {
			place := map[bool]string{true: "bk:Animes/Letra B/Bee.tar.enc", false: "bk:Animes/Letra N/New.tar.enc"}[j.Targets[0] == bee]
			p.Uploads = append(p.Uploads, with(ahead(2*len(j.Targets), 0, false), func(p *archive.UploadPreview) { p.Of, p.Place = j.Targets, place }))
		}
		return p, nil
	})
	m.runSaved = func(context.Context, queue.Job, queue.Env, *transfer.Tracker) error { return nil }
	m.modal = ModalNone
	keys(m, "f12")
	m.openStreamModal([]string{"nyaa:1", bee, "nyaa:2"}, true)
	if !strings.Contains(flat(m), "One container per anime (3)") {
		t.Errorf("before:\n%s", screen(m))
	}
	msg, ok := next[msgPreview](runCmd(sized(m)), 10*time.Second)
	if !ok {
		t.Fatal("nothing was looked up")
	}
	_, again := m.Update(msg)
	if m.preview.cancel == nil {
		t.Error("it waits, as if someone was typing the name")
	}
	found(t, m, again)
	joined := []string{": " + bee, ": nyaa:1 + nyaa:2"}
	if len(looks) != 2 || !slices.Equal(looks[1], joined) {
		t.Errorf("looked at %q, want %q the second time", looks, joined)
	}
	if v := flat(m); !strings.Contains(v, "One container per anime (2)") || !strings.Contains(v, "2 containers: none exists yet") {
		t.Errorf("after:\n%s", screen(m))
	}
	keys(m, "enter")
	jobs := enqueued(m)
	if got := sorted(jobs); !slices.Equal(got, joined) {
		t.Errorf("sends %q, want %q", got, joined)
	}
	// Each may be in a folder of its own, which then gives no name.
	for _, j := range jobs {
		if want := map[bool]string{true: "Show"}[len(j.Targets) == 2]; j.Automatic != want {
			t.Errorf("%q go to %q, want %q", j.Targets, j.Automatic, want)
		}
	}

	// With nothing else, there is no choice left, and no row for it.
	m.openStreamModal([]string{"nyaa:1", "nyaa:2"}, true)
	m.streamFocus = 9
	msg, _ = next[msgPreview](runCmd(sized(m)), 10*time.Second)
	_, again = m.Update(msg)
	found(t, m, again)
	if v := flat(m); m.streamFocus != 8 || strings.Contains(v, "per anime") || !strings.Contains(v, "New container on") {
		t.Errorf("focus %d:\n%s", m.streamFocus, screen(m))
	}
}

// Folders and episodes of the disk, really sent: an anime is never mixed with
// another, nor called after the folder that they are in, nor in place of itself.
func TestMarkedOnTheDiskIsSentApart(t *testing.T) {
	if _, err := exec.LookPath("rclone"); err != nil {
		t.Skip("rclone isn't available")
	}
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	m := muxTestModel(t, 42, 40)
	remote, dir := t.TempDir(), t.TempDir()
	m.settings.DefaultRemote, m.settings.DefaultPassword, m.settings.IncludeCovers = ":local:"+remote, "secret", false
	t.Cleanup(func() { archive.SetBackupRemotes(nil) })
	m.tab, m.selected = TabLocal, map[string]bool{}
	mark := func(target string, files ...string) {
		for _, f := range files {
			at := filepath.Join(dir, f)
			if err := os.MkdirAll(filepath.Dir(at), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(at, []byte(f), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		m.selected[paths.FormatLocalTarget(filepath.Join(dir, target))] = true
	}
	mark("Aye", "Aye/S1/Aye - 01.mkv")
	mark("Bee/Season 1/Bee - 01.mkv", "Bee/Season 1/Bee - 01.mkv")
	mark("Bee/Season 1/Bee - 02.mkv", "Bee/Season 1/Bee - 02.mkv")
	mark("Cee/Season 1", "Cee/Season 1/01.mkv")
	mark("Cee/Season 2", "Cee/Season 2/01.mkv")

	for _, answer := range []archive.IfExists{archive.IfExistsAdd, archive.IfExistsReplace} {
		marked := m.selectedList()
		cmd, _ := m.dispatchTargetAction("s", marked, true, false)
		msg, ok := next[msgSizeDone](runCmd(cmd), 10*time.Second)
		if !ok {
			t.Fatal("no size")
		}
		_, cmd = m.Update(msg)
		found(t, m, cmd)
		want := map[archive.IfExists]string{archive.IfExistsAdd: "3 containers: none exists yet", archive.IfExistsReplace: "3 containers: all exist already"}[answer]
		if v := flat(m); !strings.Contains(v, want) {
			t.Errorf("%s: want %q in\n%s", answer, want, screen(m))
		}
		m.streamIfExists = answer
		keys(m, "enter")
		if m.modal == ModalConfirm {
			keys(m, "y")
		}
		if len(m.jobs) != 3 {
			t.Fatalf("%s: %d jobs", answer, len(m.jobs))
		}
		for _, j := range m.jobs {
			if s := waitJob(t, m, j); s.Err != nil {
				t.Fatal(s.Err)
			}
		}
		m.jobs = nil
		var got []string
		files, _ := filepath.Glob(filepath.Join(remote, "*", "*"))
		for _, f := range files {
			idx, err := archive.Peek(t.Context(), ":local:"+f, archive.PeekOptions{Password: "secret"})
			if err != nil {
				t.Fatal(err)
			}
			got = append(got, fmt.Sprintf("%s %d", filepath.Base(f), idx.TotalFiles))
		}
		if want := []string{"Aye.tar.enc 1", "Bee.tar.enc 2", "Cee.tar.enc 2"}; !slices.Equal(got, want) {
			t.Errorf("%s: the remote has %q, want %q", answer, got, want)
		}
	}
}

// The window says all of it on narrow screens, in either language.
func TestApartOnNarrowScreens(t *testing.T) {
	inEveryLanguage(t, func(t *testing.T) {
		for _, size := range [][2]int{{36, 40}, {42, 37}, {42, 21}} {
			m := muxTestModel(t, size[0], size[1])
			m.settings.DefaultRemote, m.settings.DefaultPassword = "bk:Animes", config.DefaultSettings().DefaultPassword+"x"
			m.openStreamModal([]string{aye1, bee}, true)
			for _, apart := range []bool{true, false} {
				m.streamFocus = 9
				if v := flat(m); !strings.Contains(v, strings.TrimSuffix(m.apartRow(), "…")) || strings.Contains(m.apartRow(), "…") {
					t.Errorf("%v, apart %v: want %q in\n%s", size, apart, m.apartRow(), screen(m))
				}
				m.streamFocus = 0
				if v := flat(m); !strings.Contains(v, m.containerLabel()) {
					t.Errorf("%v, apart %v: want %q in\n%s", size, apart, m.containerLabel(), screen(m))
				}
				m.toggleApart()
			}
		}
	})
}

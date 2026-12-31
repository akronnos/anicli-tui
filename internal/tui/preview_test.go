package tui

import (
	"cmp"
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
	m.settings.DefaultRemote, m.settings.DefaultPassword = "bk:Animes", "secret"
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
	locked := errors.New("Show.tar.enc is already on the remote and can't be opened with this password")
	for name, tc := range map[string]struct {
		seen queue.Preview
		big  bool
		want says
	}{
		"a new one": {
			queue.Preview{Uploads: []*archive.UploadPreview{ahead(12, 0, false)}}, false,
			all("New container on bk: Letra S/Show.tar.enc All 12 files go, 12.0 GiB"),
		},
		"a new one, of one file that is re-encoded": {
			queue.Preview{Uploads: []*archive.UploadPreview{ahead(1, 0, false)}}, true,
			all("New container on bk: Letra S/Show.tar.enc 1 file goes, up to 1.0 GiB"),
		},
		"some are there": {
			queue.Preview{Uploads: []*archive.UploadPreview{with(ahead(12, 4, true), func(p *archive.UploadPreview) { p.Changed, p.Lost = 1, 3 })}}, false,
			says{
				add:     "Exists already on bk: Letra S/Show.tar.enc 4 of 12 files go, 4.0 GiB. 1 is there with another size",
				replace: "! All 12 files go, 12.0 GiB, in place of what is there: 3 files that are only there are lost",
				skip:    "Nothing will be sent. It lacks 4 of 12 files, 4.0 GiB",
			},
		},
		"one is missing": {
			queue.Preview{Uploads: []*archive.UploadPreview{with(ahead(12, 1, true), func(p *archive.UploadPreview) { p.Lost = 1 })}}, false,
			says{
				add:     "1 of 12 files goes, 1.0 GiB",
				replace: "1 file that is only there is lost",
				skip:    "It lacks 1 of 12 files, 1.0 GiB",
			},
		},
		"all are there": {
			queue.Preview{Uploads: []*archive.UploadPreview{ahead(12, 0, true)}}, false,
			says{
				add:     "✓ Nothing to send: the 12 files are there already",
				replace: "All 12 files go, 12.0 GiB, in place of what is there. Nothing is lost",
				skip:    "Letra S/Show.tar.enc Nothing will be sent",
			},
		},
		"the only one is there": {
			queue.Preview{Uploads: []*archive.UploadPreview{ahead(1, 0, true)}}, false,
			says{add: "✓ Nothing to send: the file is there already"},
		},
		"another release is there": {
			queue.Preview{Uploads: []*archive.UploadPreview{with(ahead(12, 12, true), func(p *archive.UploadPreview) { p.Lost = 24 })}}, false,
			says{
				add:     "All 12 files go, 12.0 GiB. None of them is there, only 24 others",
				replace: "24 files that are only there are lost",
				skip:    "Nothing will be sent. None of these 12 files is there",
			},
		},
		"only a cover is there": {
			queue.Preview{Uploads: []*archive.UploadPreview{ahead(2, 2, true)}}, false,
			says{add: "Both files go, 2.0 GiB. None of them is there ╰"},
		},
		"an episode more": {
			queue.Preview{Uploads: []*archive.UploadPreview{with(ahead(1, 1, true), func(p *archive.UploadPreview) { p.Lost = 12 })}}, false,
			says{
				add:     "1 file goes, 1.0 GiB. There it has 12 others",
				replace: "! 1 file goes, 1.0 GiB, in place of what is there: 12 files that are only there are lost",
				skip:    "Nothing will be sent. The file isn't there",
			},
		},
		"empty folders": {
			queue.Preview{Uploads: []*archive.UploadPreview{with(ahead(3, 0, true), func(p *archive.UploadPreview) { p.Lacks.Folders = 2 })}}, false,
			says{add: "Only 2 empty folders go"},
		},
		"another password": {
			queue.Preview{Uploads: []*archive.UploadPreview{with(ahead(12, 0, true), func(p *archive.UploadPreview) { p.Unread = locked })}}, false,
			says{
				add:     "Exists already on bk: Letra S/Show.tar.enc ✗ Show.tar.enc is already on the remote and can't be opened with this password",
				replace: "in place of what is there, and what is lost couldn't be seen",
				skip:    "Letra S/Show.tar.enc Nothing will be sent",
			},
		},
		"no room": {
			queue.Preview{Uploads: []*archive.UploadPreview{ahead(12, 0, false)}, NoRoom: map[archive.IfExists]string{add: "on bk: the upload has 12.0 GiB, and there are 5 B free"}}, false,
			says{add: "All 12 files go, 12.0 GiB ✗ Doesn't fit on bk: the upload has 12.0 GiB, and there are 5 B free"},
		},
		"what can't be sent": {
			queue.Preview{Failed: []error{errors.New("no file found")}}, false,
			all("✗ Can't be sent: no file found"),
		},
		"several": {
			queue.Preview{Uploads: []*archive.UploadPreview{ahead(12, 4, true), ahead(3, 0, false), ahead(5, 0, false)}}, false,
			says{
				add:     "3 containers: 2 new and 1 that exists already 12 of 20 files go, 12.0 GiB",
				replace: "All 20 files go, 20.0 GiB, in place of what is there. Nothing is lost",
				skip:    "8 of 20 files go, 8.0 GiB, only of those that don't exist yet",
			},
		},
		"several, all of them there": {
			queue.Preview{Uploads: []*archive.UploadPreview{ahead(12, 0, true), ahead(3, 0, true)}}, false,
			says{add: "2 containers: all exist already ✓ Nothing to send: the 15 files are there already"},
		},
		"several, with one that opens with another password, and one that isn't there": {
			queue.Preview{Uploads: []*archive.UploadPreview{ahead(3, 0, false), with(ahead(12, 0, true), func(p *archive.UploadPreview) { p.Unread = locked })}, Failed: []error{errors.New("it is gone")}}, false,
			says{add: "! 3 of 15 files go, 3.0 GiB. 1 can't be completed: Show.tar.enc is already on the remote and can't be opened with this password ✗ 1 can't be sent: it is gone"},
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
	if v := flat(m); !strings.Contains(v, "Exists already on bk and hd: Letra S/Show.tar.enc 1 of 3 files goes, 1.0 GiB. Goes to extra") {
		t.Errorf("to another remote:\n%s", screen(m))
	}
	seen.Lacks.Target = "hd:Backup/Letra S/Show.part3.tar.enc"
	if v := flat(m); strings.Contains(v, "p goesara") {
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
	if v := flat(m); !strings.Contains(v, "Looking at what is there already") {
		t.Errorf("nothing tells that it is being looked up:\n%s", screen(m))
	}
	keys(m, "shift+tab")

	found(t, m, sized(m))
	a := last()
	if j := a.jobs[0]; len(a.jobs) != 1 || j.Kind != queue.Stream || !slices.Equal(j.Targets, []string{"Animes/Letra S/Show"}) || j.RemoteDir != "bk:Animes" || j.RemoteChosen || a.env.Password != "secret" {
		t.Errorf("asked for %+v with %q", j, a.env.Password)
	}
	if !strings.Contains(flat(m), "4 of 12 files go") || m.isAnimating() {
		t.Errorf("found, animated %v:\n%s", m.isAnimating(), screen(m))
	}
	none("nothing changed", keys(m, "tab"))
	keys(m, "shift+tab")

	// A name is typed.
	var cmds []tea.Cmd
	for _, k := range "Out" {
		cmds = append(cmds, keys(m, string(k)))
	}
	if v := flat(m); !strings.Contains(v, "Looking at what is there already") || !m.isAnimating() {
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
	if !strings.Contains(flat(m), "New container") {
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
	if v := flat(m); !strings.Contains(v, "Looking at what is there already") {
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
	inEveryLanguage(t, func(t *testing.T) {
		long := with(ahead(24, 7, true), func(p *archive.UploadPreview) {
			p.Name = "Re_Zero_kara_Hajimeru_Isekai_Seikatsu_-_Hyouketsu_no_Kizuna.tar.enc"
			p.Place = "bk:Animes/Letra R/" + p.Name
			p.Changed, p.Lost = 2, 3
		})
		for name, seen := range map[string]queue.Preview{
			"new":  {Uploads: []*archive.UploadPreview{ahead(12, 0, false)}},
			"long": {Uploads: []*archive.UploadPreview{long}},
			"home": {Uploads: []*archive.UploadPreview{with(ahead(12, 0, false), func(p *archive.UploadPreview) { p.Homes = []archive.Home{home("Re_Zero_Directors_Cut[SOURCE]", "")} })}},
			"home, no room": {Uploads: []*archive.UploadPreview{with(ahead(12, 0, false), func(p *archive.UploadPreview) { p.Homes = []archive.Home{home("Abbr", "")} })},
				NoRoom: map[archive.IfExists]string{archive.IfExistsAdd: "on bk: the upload has 12.0 GiB, and there are 5 B free; emptying its trash (1.0 TiB) is enough, or make room on it, or send to another remote"}},
			"no room": {Uploads: []*archive.UploadPreview{long}, NoRoom: map[archive.IfExists]string{archive.IfExistsAdd: "on bk: the upload has 7.0 GiB, and there are 5 B free; emptying its trash (1.0 TiB) is enough, or make room on it, or send to another remote"}},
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
						"new":           {"New container on bk:", "All 12 files go, 12.0 GiB"},
						"long":          {"Exists already on bk:", "7 of 24 files go, 7.0 GiB"},
						"home":          {"All 12 files go, 12.0 GiB", "Re_Zero_Directors_", "Ctrl+T Send there"},
						"home, no room": {"All 12 files go, 12.0 GiB", "Abbr", "Ctrl+T Send there", "✗ Doesn't fit"},
						"no room":       {"Exists already on bk:", "7 of 24 files go, 7.0 GiB", "✗ Doesn't fit"},
					}[name] {
						if size[1] >= 20 && inEnglish() && !strings.Contains(v, want) {
							t.Errorf("%s at %v, row %d: want %q in\n%s", name, size, focus, want, screen(m))
						}
					}
					// What is typed is on the screen with what it is for.
					want := map[int]string{0: "(automatic): > ", 1: "folder): > bk:Animes", 2: "default): > "}[focus]
					if hint := m.destinationHint(m.streamRemoteIn); focus == 1 && hint != "" {
						want = hint
					}
					if size[0] < 50 && inEnglish() && !strings.Contains(strings.Replace(v, " → edits it", "", 1), want) {
						t.Errorf("%s at %v, row %d: want %q in\n%s", name, size, focus, want, screen(m))
					}
					if name == "long" && size == [2]int{42, 37} && (!strings.Contains(v, "…/Re_Zero") || strings.Contains(v, "Letra R")) {
						t.Errorf("at %v, row %d: the name isn't short\n%s", size, focus, screen(m))
					}
					if want := "or send to another remote"; name == "no room" && focus == last && size[0] >= 42 && !strings.Contains(v, want) {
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
	})
}

// The less room there is, the less it says: the name goes first, and the offer of
// another container only when nothing but the numbers fits.
func TestPreviewTextFitsTheRoom(t *testing.T) {
	text := previewText{
		is: []string{"is", "is"}, name: []string{"name"}, does: []string{"does"}, why: []string{"why", "why", "why"}, short: []string{"short"},
		home: []string{"home", "home", "home", "home"}, homeShort: []string{"offer", "offer"},
	}
	for room, want := range map[int]string{
		11: "is is name does home home home home why why why",
		10: "is is name does offer offer why why why",
		8:  "is is does offer offer why why why",
		7:  "is is does offer offer short",
		5:  "does offer offer short",
		3:  "does short",
		1:  "does",
	} {
		if got := strings.Join(text.within(room), " "); got != want {
			t.Errorf("%d lines: %q, want %q", room, got, want)
		}
	}
}

// home is a container with the anime under another name. Where dir isn't "", an
// upload has to be told of it.
func home(name, dir string) archive.Home {
	return archive.Home{RemoteEntry: archive.RemoteEntry{Name: name + ".tar.enc", RemotePath: cmp.Or(dir, "bk:Animes/Letra S") + "/" + name + ".tar.enc"}, Container: name, RemoteDir: dir}
}

// Where the backup has the anime in a container with another name, the window says
// so, and a key sends it there: to one after the other, and back.
func TestUploadWindowOffersWhereTheAnimeIs(t *testing.T) {
	homes := []archive.Home{home("Abbr", ""), home("Other[note]", "ex:Animes/Letra O")}
	var last []queue.Job
	m := uploadModel(t, 42, 40, func(_ context.Context, jobs []queue.Job, env queue.Env) (*queue.Preview, error) {
		last = jobs
		if env.Homes == nil {
			t.Error("nobody is asked where the anime is")
		}
		j := jobs[0]
		if j.Container == "" || j.Container == "Mine" {
			return &queue.Preview{Uploads: []*archive.UploadPreview{with(ahead(12, 0, false), func(p *archive.UploadPreview) { p.Homes = homes })}}, nil
		}
		return &queue.Preview{Uploads: []*archive.UploadPreview{ahead(12, 4, true)}}, nil
	})
	const says, first, next, back = "! The backup has this anime already, in bk:Animes/Letra S/Abbr.tar.enc", "Ctrl+T Send there", "Ctrl+T Send to Other[note], which has it too", "Ctrl+T Back to a new container"
	shows := func(what string, want ...string) {
		t.Helper()
		v := flat(m)
		for _, text := range []string{says, first, next, back} {
			if strings.Contains(v, text) != slices.Contains(want, text) {
				t.Errorf("%s: %q is there or not as it shouldn't:\n%s", what, text, screen(m))
			}
		}
	}
	goes := func(what, container, remote string, chosen bool) {
		t.Helper()
		if c, r := m.streamContainerIn.Value(), m.streamRemoteIn.Value(); c != container || r != remote {
			t.Errorf("%s: the fields say %q and %q, not %q and %q", what, c, r, container, remote)
		}
		if j := last[0]; j.Container != container || j.RemoteDir != cmp.Or(remote, "bk:Animes") || j.RemoteChosen != chosen && m.streamRemoteChosen {
			t.Errorf("%s: looked up %+v", what, j)
		}
	}
	cmd := sized(m)
	shows("not known yet")
	remote := m.streamRemoteIn.Value()
	found(t, m, cmd)
	shows("a new one", says, first)
	goes("a new one", "", remote, false)
	found(t, m, keys(m, homeKey))
	shows("the first", next)
	goes("the first", "Abbr", remote, false)
	found(t, m, keys(m, homeKey))
	shows("the second", back)
	goes("the second", "Other[note]", "ex:Animes/Letra O", true)
	found(t, m, keys(m, homeKey))
	shows("back", says, first)
	goes("back", "", remote, false)

	// With a name typed before, that one comes back. One that exists needs no other.
	m.streamFocus = 3 // else it waits for more of it
	m.streamContainerIn.SetValue("Mine")
	found(t, m, keys(m, "f12"))
	shows("under a name of one's own", says, first)
	found(t, m, keys(m, homeKey))
	found(t, m, keys(m, homeKey))
	found(t, m, keys(m, homeKey))
	goes("back to it", "Mine", remote, false)
	m.streamContainerIn.SetValue("Exists")
	found(t, m, keys(m, "f12"))
	shows("one that exists")
	if cmd := keys(m, homeKey); cmd != nil || m.streamContainerIn.Value() != "Exists" {
		t.Errorf("the key does something with nothing to offer: %q", m.streamContainerIn.Value())
	}

	// By touch, and sent there.
	m.streamContainerIn.SetValue("")
	found(t, m, keys(m, "f12"))
	var cmdTap tea.Cmd
	m.View()
	for i, l := range m.frame.win.lines {
		for _, z := range l.zones {
			if z.key == homeKey {
				rest(m)
				_, cmdTap = m.Update(tea.MouseMsg{X: m.frame.win.x0 + z.x0, Y: m.frame.win.y0 + i, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
			}
		}
	}
	if m.streamContainerIn.Value() != "Abbr" {
		t.Fatalf("a tap doesn't send it there:\n%s", screen(m))
	}
	found(t, m, cmdTap)
	keys(m, "enter")
	if len(m.jobs) != 1 || m.jobs[0].saved.Container != "Abbr" || m.jobs[0].saved.RemoteDir != "bk:Animes" {
		t.Fatalf("sent %+v", m.jobs)
	}
	m.openStreamModal([]string{"Animes/Letra O/Other"}, false)
	if _, does, _ := m.homeOffer(); does != "" || m.preview.among != nil {
		t.Errorf("the next window offers the last one's: %q", does)
	}
}

// Of several uploads, those whose anime is in the backup go there together.
func TestUploadWindowOffersWhereSeveralAre(t *testing.T) {
	var last []queue.Job
	m := uploadModel(t, 42, 40, func(_ context.Context, jobs []queue.Job, _ queue.Env) (*queue.Preview, error) {
		last = jobs
		p := &queue.Preview{}
		for _, j := range jobs {
			u := with(ahead(5, 1, j.Container != "" || j.Targets[0] == "Animes/Letra C/Cee"), func(p *archive.UploadPreview) { p.Of, p.Place = j.Targets, "bk:"+j.Targets[0] })
			switch {
			case u.There != nil:
			case j.Targets[0] == "Animes/Letra A/Aye":
				u.Homes = []archive.Home{home("Abbr", ""), home("Second", "")}
			case j.Targets[0] == "Animes/Letra B/Bee":
				u.Homes = []archive.Home{home("Other", "ex:Animes/Letra O")}
			}
			p.Uploads = append(p.Uploads, u)
		}
		return p, nil
	})
	m.modal = ModalNone
	keys(m, "f12")
	m.openStreamModal([]string{"Animes/Letra A/Aye", "Animes/Letra B/Bee", "Animes/Letra C/Cee", "Animes/Letra D/Dee"}, true)
	goes := func(what string, want ...string) {
		t.Helper()
		var got []string
		for _, j := range last {
			got = append(got, j.Container+" "+j.RemoteDir)
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: %q, want %q", what, got, want)
		}
	}
	const bk = "bk:Animes"
	found(t, m, sized(m))
	goes("new ones", " "+bk, " "+bk, " "+bk, " "+bk)
	if v := flat(m); !strings.Contains(v, "4 containers: 3 new and 1 that exists already") || !strings.Contains(v, "! Of the new ones, the backup has 2 already, under another name Ctrl+T Send there") {
		t.Errorf("new ones:\n%s", screen(m))
	}
	found(t, m, keys(m, homeKey))
	goes("sent there", "Abbr "+bk, "Other ex:Animes/Letra O", " "+bk, " "+bk)
	if v := flat(m); !strings.Contains(v, "4 containers: 1 new and 3 that exist already") || !strings.Contains(v, "Ctrl+T Back to new containers") || m.streamContainerIn.Value() != "" {
		t.Errorf("sent there:\n%s", screen(m))
	}
	found(t, m, keys(m, homeKey))
	goes("back", " "+bk, " "+bk, " "+bk, " "+bk)
	keys(m, homeKey, "enter")
	if len(m.jobs) != 4 {
		t.Fatalf("%d jobs", len(m.jobs))
	}
	last = nil
	for _, j := range m.jobs {
		last = append(last, *j.saved)
	}
	slices.SortFunc(last, func(a, b queue.Job) int { return strings.Compare(a.Targets[0], b.Targets[0]) })
	goes("enqueued", "Abbr "+bk, "Other ex:Animes/Letra O", " "+bk, " "+bk)
}

// Before one takes the place of another, what is known of it is said.
func TestReplaceTellsWhatIsLost(t *testing.T) {
	for name, tc := range map[string]struct {
		seen queue.Preview
		want string
	}{
		"something":        {queue.Preview{Uploads: []*archive.UploadPreview{with(ahead(3, 1, true), func(p *archive.UploadPreview) { p.Lost = 2 })}}, "2 files are only in what is on the remote, and are lost."},
		"nothing":          {queue.Preview{Uploads: []*archive.UploadPreview{ahead(3, 1, true)}}, "which has all of its files."},
		"none is there":    {queue.Preview{Uploads: []*archive.UploadPreview{ahead(3, 0, false)}}, "There is nothing on the remote yet for this upload to replace."},
		"it can't be read": {queue.Preview{Uploads: []*archive.UploadPreview{with(ahead(3, 0, true), func(p *archive.UploadPreview) { p.Unread = errors.New("x") })}}, "What is only there is lost."},
	} {
		m := uploadModel(t, 42, 40, func(context.Context, []queue.Job, queue.Env) (*queue.Preview, error) { return &tc.seen, nil })
		cmd := sized(m)
		m.streamIfExists = archive.IfExistsReplace
		keys(m, "enter") // it doesn't wait for what is being looked up
		if m.modal != ModalConfirm || !strings.Contains(flat(m), "What is only there is lost.") {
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
		t.Skip("rclone isn't available")
	}
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	m := muxTestModel(t, 42, 40)
	remote, show := t.TempDir(), filepath.Join(t.TempDir(), "Show")
	m.settings.DefaultRemote, m.settings.DefaultPassword = ":local:"+remote, "secret"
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
	if v := look(); !strings.Contains(v, "New container on ") || !strings.Contains(v, "1 file goes, 7 B") {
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
	if v := look(); !strings.Contains(v, "Exists already on ") || !strings.Contains(v, "1 of 2 files goes, 7 B") {
		t.Errorf("one that is there:\n%s", screen(m))
	}
}

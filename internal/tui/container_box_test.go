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

	"anicli-tui/internal/archive"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/queue"
)

// The box of the container says what it will be called: what the targets tell at
// first, and then what the look at the remote found.
func TestContainerBoxShowsTheAutomaticName(t *testing.T) {
	name, fails := "Aye.tar.enc", false
	m := uploadModel(t, 42, 40, func(_ context.Context, jobs []queue.Job, _ queue.Env) (*queue.Preview, error) {
		if fails {
			return nil, errors.New("offline")
		}
		p := &queue.Preview{}
		for range jobs {
			p.Uploads = append(p.Uploads, with(ahead(2, 0, false), func(p *archive.UploadPreview) { p.Name = name }))
		}
		return p, nil
	})
	box := func(what, want string) {
		t.Helper()
		if v := flat(m); !strings.Contains(v, want) {
			t.Errorf("%s: want %q in\n%s", what, want, screen(m))
		}
	}
	const none = "Container (optional): > automatic (name_of_the_anime)"
	open := func(targets ...string) {
		m.modal = ModalNone
		keys(m, "f12")
		m.openStreamModal(targets, true)
	}
	open(aye1)
	box("at once", "Container (automatic): > Aye")
	name = "Aye_Old_Name.tar.enc" // one that is there under it
	found(t, m, sized(m))
	box("once it was looked up", "Container (automatic): > Aye_Old_Name")
	m.streamFocus = 3
	again := keys(m, " ") // covers
	if m.preview.seen != nil {
		t.Error("it isn't looked up again")
	}
	box("while it is looked up again", "Container (automatic): > Aye_Old_Name")
	found(t, m, again)

	// What is typed is what counts.
	m.streamFocus = 0
	m.syncStreamFocus()
	name = "Mine.tar.enc"
	keys(m, "M")
	box("typed", "Container (optional): > M")
	if v := flat(m); strings.Contains(v, "Aye_Old") {
		t.Errorf("both names:\n%s", screen(m))
	}
	m.streamFocus = 3
	found(t, m, keys(m, " "))
	m.streamFocus = 0
	keys(m, "backspace")
	box("typed and taken back", "Container (automatic): > Aye_Old_Name")

	// Another window knows nothing of this one.
	name = "New_Show.tar.enc"
	open("nyaa:1")
	box("a torrent of which nothing is known", none)
	found(t, m, sized(m))
	box("the same, looked up", "Container (automatic): > New_Show")
	m.nyaaTitleCache["nyaa:2"] = "[G] Bee S2 (BD 1080p) › [G] Bee - 01.mkv"
	open("nyaa:2")
	box("a torrent with a name", "Container (automatic): > Bee")
	open(aye1, bee)
	box("a container for each", "Container (empty: 1 per anime): > automatic (name_of_the_anime)")
	found(t, m, sized(m))
	box("a container for each, looked up", "Container (empty: 1 per anime): > automatic (name_of_the_anime)")
	name = "Selecao-Combinada.tar.enc"
	m.focusRow(9)
	again = keys(m, " ")
	box("all in one", none)
	found(t, m, again)
	box("all in one, looked up", "Container (automatic): > Selecao-Combinada")
	fails = true
	open(aye1)
	found(t, m, sized(m))
	box("without a connection", "Container (automatic): > Aye")

	// The window of the folders says the same.
	m.nyaaTitleCache["nyaa:3"] = "[G] Bee S2 (BD 1080p)"
	open("nyaa:3 => [G] Something S2 [BD]/01.mkv")
	keys(m, "ctrl+l")
	box("the layout", "Container: Something.tar.enc · Letra S")
	m.modal = ModalNone
	open("local:/x/New Show/Season 1")
	keys(m, "ctrl+l")
	box("the layout of a season", "Container: New_Show.tar.enc · Letra N")
}

// A name that is too long for a line of a phone is there whole, and goes when
// something is typed.
func TestContainerBoxShowsLongNamesWhole(t *testing.T) {
	inEveryLanguage(t, func(t *testing.T) {
		const long = "Re_Zero_kara_Hajimeru_Isekai_Seikatsu_-_Hyouketsu_no_Kizuna"
		for _, size := range [][2]int{{36, 40}, {42, 37}, {42, 21}} {
			m := muxTestModel(t, size[0], size[1])
			m.settings.DefaultRemote, m.settings.DefaultPassword = "bk:Animes", "secret"
			m.openStreamModal([]string{"Animes/Letra R/" + strings.ReplaceAll(long, "_", " ")}, false)
			// The box alone: the name isn't anywhere else before it is looked up.
			whole := func() bool { return strings.Contains(strings.ReplaceAll(flat(m), " ", ""), long) }
			if !whole() {
				t.Errorf("%v: it isn't whole in\n%s", size, screen(m))
			}
			assertFits(t, m.View(), size[0], size[1], "a long name")
			keys(m, "M")
			for _, part := range []string{"Re_Zero", "Isekai_", "_-_", "no_Kizuna"} {
				if strings.Contains(flat(m), part) {
					t.Errorf("%v: there are two names in\n%s", size, screen(m))
				}
			}
			keys(m, "backspace", "tab")
			if v := flat(m); !strings.Contains(v, "bk:Animes") {
				t.Errorf("%v: the next field is out of sight\n%s", size, screen(m))
			}
		}
	})
}

// The window of a merge says it as soon as the video is chosen.
func TestContainerBoxOfAMerge(t *testing.T) {
	m := muxTestModel(t, 42, 60)
	m.catAll = []catalog.Entry{{ID: 1, Name: "Higurashi no Naku Koro Ni", Path: "Animes/Letra H", Title: "Higurashi: When They Cry"}}
	m.mux = newMuxState(true)
	m.settings.DefaultRemote = "bk:Animes"
	m.writeExamples()
	m.openMux(ModalNone, nil, false)
	box := func(what, want string) {
		t.Helper()
		if v := flat(m); !strings.Contains(v, want) {
			t.Errorf("%s: want %q in\n%s", what, want, screen(m))
		}
	}
	box("without a video", "Container (optional): (automatic: the anime's name)")
	m.nyaaTitleCache["nyaa:1"] = "[G] When They Cry Higurashi S03 (BD 1080p AVC Opus 2.0)"
	for video, want := range map[string]string{
		"nyaa:1": "Container (automatic): Higurashi_no_Naku_Koro_Ni",
		"nyaa:2": "Container (optional): (automatic: the anime's name)",
		"local:/x/[G] When They Cry Higurashi S03 [BD]": "Container (automatic): Higurashi_no_Naku_Koro_Ni",
		"local:/x/New Show/Season 1":                    "Container (automatic): New_Show",
		"local:/x/[G] New Show S1 [BD]":                 "Container (automatic): New_Show",
	} {
		m.mux.src[muxVideo] = []string{video}
		box(video, want)
		var req muxRequest
		m.muxTo(&req)
		if got := req.upload.Called(); strings.Contains(video, "They Cry Higurashi S03 [BD]") && got != "Higurashi_no_Naku_Koro_Ni" || got != "" && !strings.HasSuffix(want, " "+got) {
			t.Errorf("%s: sent to %q", video, got)
		}
	}
	m.mux.in[mfContainer].SetValue("Mine")
	box("typed", "Container (optional): Mine")
}

// What the box says is what is made: a season on the disk is called after its anime,
// not "Season_1", and what is sent later goes there too.
func TestContainerBoxSaysWhatIsMade(t *testing.T) {
	if _, err := exec.LookPath("rclone"); err != nil {
		t.Skip("rclone isn't available")
	}
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	m := muxTestModel(t, 42, 40)
	remote, dir := t.TempDir(), t.TempDir()
	m.settings.DefaultRemote, m.settings.DefaultPassword = ":local:"+remote, "secret"
	t.Cleanup(func() { archive.SetBackupRemotes(nil) })
	m.catAll = []catalog.Entry{{ID: 1, Name: "Aye", Path: "Animes/Letra A", Title: "Aye", AltTitles: []string{"Eh Longer Title"}}}
	send := func(want string, files ...string) {
		t.Helper()
		var targets []string
		for _, f := range files {
			at := filepath.Join(dir, f)
			target := at
			if folder, ok := strings.CutSuffix(f, "/*"); ok {
				target = filepath.Join(dir, folder)
				at = filepath.Join(target, "01.mkv")
			}
			if err := os.MkdirAll(filepath.Dir(at), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(at, []byte(f), 0o644); err != nil {
				t.Fatal(err)
			}
			targets = append(targets, paths.FormatLocalTarget(target))
		}
		msg, ok := next[msgSizeDone](runCmd(m.openStreamModal(targets, true)), 10*time.Second)
		if !ok {
			t.Fatal("no size")
		}
		first := m.autoContainer()
		_, cmd := m.Update(msg)
		found(t, m, cmd)
		if first != want && want != "Videos" || m.autoContainer() != want { // that one is no anime
			t.Errorf("%q: the box says %q and then %q, want %q", files, first, m.autoContainer(), want)
		}
		keys(m, "enter")
		if len(m.jobs) != 1 {
			t.Fatalf("%d jobs", len(m.jobs))
		}
		if s := waitJob(t, m, m.jobs[0]); s.Err != nil {
			t.Fatal(s.Err)
		}
		m.jobs = nil
		if got, _ := filepath.Glob(filepath.Join(remote, "*", want+".tar.enc")); len(got) != 1 {
			all, _ := filepath.Glob(filepath.Join(remote, "*", "*"))
			t.Errorf("%q: %q isn't among %q", files, want, all)
		}
	}
	send("Cee", "Cee/Season 1/*")
	send("Cee", "[G] Cee S2 [BD 1080p]/*")
	send("Aye", "[G] Eh Longer Title S1 [BD]/*", "x/[G] Aye S2 [BD]/*")
	send("Dee", "Videos/[G] Dee - 01 (1080p).mkv")
	send("Fee", "Videos/[G] Fee - 01 (1080p).mkv", "Videos/[G] Fee - 02 (1080p).mkv")
	send("Gee", "Gee/Season 1/Gee - 01.mkv", "Gee/Season 1/Gee - 02.mkv")
	send("Videos", "Videos/*")
	if all, _ := filepath.Glob(filepath.Join(remote, "*", "*")); len(all) != 7 { // the second of Cee is a part
		t.Errorf("made %q", all)
	}
}

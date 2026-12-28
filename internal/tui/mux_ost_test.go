package tui

import (
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/anitsu/anitsutest"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/transfer"
)

// The merge window takes the OST along, and says beforehand what goes of it.
func TestMuxWindowTakesTheOST(t *testing.T) {
	videos, subs := muxFixture(t)
	inEveryLanguage(t, func(t *testing.T) {
		t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
		m := muxTestModel(t, 42, 37)
		room := transfer.RoomAt
		t.Cleanup(func() { transfer.RoomAt = room })
		transfer.RoomAt = func(string) transfer.Room { return transfer.Room{Bytes: 1 << 40} }
		m.settings.IncludeOST = true
		cloud := anitsutest.Serve(t, map[string][]byte{"OSTs/Animes/F/Frieren/Disc 1/01.mp3": make([]byte, 2000), "OSTs/Animes/F/Frieren/Disc 1/02.mp3": make([]byte, 3000)})
		m.client = cloud.Client
		m.catAll = []catalog.Entry{{ID: 1, Name: "Frieren", Path: "Animes/Letra F", Title: "Frieren"}}
		m.openMux(ModalNone, nil, false)
		m.addMuxSource(muxVideo, []string{"local:" + videos})
		m.addMuxSource(muxSubs, []string{"local:" + subs})
		says := func(want string) {
			t.Helper()
			if inEnglish() && !strings.Contains(flat(m), want) {
				t.Fatalf("the window lacks %q:\n%s", want, screen(m))
			}
			for _, size := range [][2]int{{42, 21}, {36, 14}, {120, 35}, {42, 37}} {
				m.Update(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
				assertFits(t, m.View(), size[0], size[1], "merge with its OST")
			}
		}
		// It is as in the settings, and Space changes it.
		m.mux.focus = mfOST
		says("[✓] Include the OST")
		if keys(m, " "); m.mux.ost {
			t.Error("Space changed nothing")
		}
		keys(m, " ")
		checked(t, m, m.checkMux())
		says("♪ OST: 2 files, 4.9 KiB")
		listed := len(cloud.Listed())

		// Without it the plan stays, and with it again nobody is asked twice.
		keys(m, "esc")
		m.mux.focus = mfOST
		keys(m, " ")
		checked(t, m, m.checkMux())
		if strings.Contains(screen(m), "♪") {
			t.Errorf("it wasn't asked for:\n%s", screen(m))
		}
		takes := func() int64 {
			m.room = roomState{}
			seeRoom(t, m)
			need, warn, err := m.muxSpace()
			if warn != "" || err != nil {
				t.Errorf("%q, %v", warn, err)
			}
			return need
		}
		without := takes()
		keys(m, "esc")
		m.mux.focus = mfOST
		keys(m, " ")
		checked(t, m, m.checkMux())
		if with := takes(); with != without+5000 {
			t.Errorf("takes %d, and %d without the OST of 5000", with, without)
		}
		if n := len(cloud.Listed()); n != listed {
			t.Errorf("looked again: %d folders listed, and %d before", n, listed)
		}

		// Only with an episode.
		keys(m, "a")
		if strings.Contains(screen(m), "♪ OST: 2") {
			t.Errorf("no episode is marked:\n%s", screen(m))
		}
		keys(m, "a", "enter")
		if snap := waitJob(t, m, m.jobs[0]); snap.Stage != transfer.StageDone || snap.DoneFiles != 4 {
			t.Fatalf("job = %+v", snap)
		}
		files, _ := filepath.Glob(filepath.Join(m.settings.DownloadDir, "Frieren", "OST", "Disc 1", "*"))
		for i, f := range files {
			files[i] = filepath.Base(f)
		}
		if !slices.Equal(files, []string{"01.mp3", "02.mp3"}) {
			t.Errorf("saved %q", files)
		}

		// An upload compares it with what the container has.
		if _, err := exec.LookPath("rclone"); err != nil {
			t.Skip("rclone isn't available")
		}
		m.settings.DefaultRemote, m.settings.DefaultPassword = t.TempDir(), "pw"
		for _, want := range []string{"♪ OST: 2 files, 4.9 KiB", "♪ OST: 2 files there already"} {
			keys(m, "M", "r")
			m.mux.stream, m.mux.ost = true, true
			checked(t, m, m.checkMux())
			says(want)
			keys(m, "enter")
			if snap := waitJob(t, m, m.jobs[0]); snap.Stage != transfer.StageDone {
				t.Fatalf("job = %+v", snap)
			}
		}
	})
}

// World Cloud has none, and the window says what it takes.
func TestMuxWindowOfWorldCloud(t *testing.T) {
	inEveryLanguage(t, func(t *testing.T) {
		m := muxTestModel(t, 42, 21)
		m.client = anitsu.NewPublicClient("")
		m.openMux(ModalNone, nil, false)
		m.mux.focus = mfOST
		assertFits(t, m.View(), 42, 21, "merge with World Cloud")
		if inEnglish() && !strings.Contains(flat(m), "needs a login there") {
			t.Errorf("it doesn't say so:\n%s", screen(m))
		}
	})
}

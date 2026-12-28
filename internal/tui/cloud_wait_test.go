package tui

import (
	"strings"
	"sync/atomic"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/anitsu/anitsutest"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/i18n"
)

// While the cloud makes who asks it wait, that is what a folder shows.
func TestFoldersThatWaitForTheCloud(t *testing.T) {
	inEveryLanguage(t, func(t *testing.T) {
		m := muxTestModel(t, 42, 37)
		cloud := anitsutest.Serve(t, map[string][]byte{"Animes/a.mkv": nil})
		m.client = cloud.Client
		m.tab, m.visFiles, m.dirLoading = TabBrowser, nil, true
		if !strings.Contains(screen(m), i18n.T("Loading folder…")) {
			t.Errorf("it isn't loading:\n%s", screen(m))
		}
		cloud.Refuse(func(string) (string, bool) { return "50", true })
		ctx := t.Context()
		go func() { _, _ = cloud.Client.List(ctx, "Animes") }()
		for end := time.Now().Add(5 * time.Second); cloud.Client.Paused() == 0; time.Sleep(time.Millisecond) {
			if time.Now().After(end) {
				t.Fatal("it isn't paused")
			}
		}
		waits := func(want bool) {
			t.Helper()
			for _, size := range [][2]int{{42, 21}, {36, 14}, {120, 35}, {42, 37}} {
				m.Update(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
				s := screen(m)
				if got := strings.Contains(s, anitsu.AboutWait(50*time.Second)) || strings.Contains(s, anitsu.AboutWait(49*time.Second)); got != want {
					t.Errorf("%v says that it waits: %v, want %v:\n%s", size, got, want, s)
				}
				assertFits(t, m.View(), size[0], size[1], "a folder that waits")
			}
		}
		waits(true)
		m.visFiles = []anitsu.FileInfo{{Name: "the folder before", IsDirectory: true}}
		waits(true)
		m.dirLoading = false
		waits(false)
	})
}

// The merge window waits too, and doesn't take a refusal for an answer.
func TestMuxWindowWhenTheCloudRefuses(t *testing.T) {
	videos, subs := muxFixture(t)
	inEveryLanguage(t, func(t *testing.T) {
		t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
		m := muxTestModel(t, 42, 37)
		m.settings.IncludeOST = true
		cloud := anitsutest.Serve(t, map[string][]byte{"OSTs/Animes/F/Frieren/01.mp3": make([]byte, 2000)})
		m.client = cloud.Client
		m.catAll = []catalog.Entry{{ID: 1, Name: "Frieren", Path: "Animes/Letra F", Title: "Frieren"}}
		m.openMux(ModalNone, nil, false)
		m.addMuxSource(muxVideo, []string{"local:" + videos})
		m.addMuxSource(muxSubs, []string{"local:" + subs})
		says := func(want string) {
			t.Helper()
			for _, size := range [][2]int{{42, 21}, {36, 14}, {120, 35}, {42, 37}} {
				m.Update(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
				assertFits(t, m.View(), size[0], size[1], "merge without an answer")
			}
			if !strings.Contains(flat(m), want) {
				t.Errorf("the window lacks %q:\n%s", want, screen(m))
			}
		}
		cloud.Refuse(func(p string) (string, bool) { return "3600", p == "OSTs/Animes" })
		checked(t, m, m.checkMux())
		says("♪ " + i18n.F("The cloud didn't say whether it has the OST (%s). It is asked again when the merge starts", "HTTP 429: Too many requests. Please slow down."))

		// Checking again asks again, and shows how long it waits.
		var left atomic.Int32
		left.Store(1)
		cloud.Refuse(func(string) (string, bool) { return "2", left.Add(-1) >= 0 })
		keys(m, "esc")
		cmd := m.checkMux()
		done := make(chan tea.Msg, 1)
		go func() { done <- cmd() }()
		wait, seen := strings.TrimSuffix(anitsu.AboutWait(2*time.Second), "2 s…"), false
		for {
			select {
			case msg := <-done:
				m.Update(msg)
				if !seen {
					t.Error("it didn't say that it waits")
				}
				says("♪ " + i18n.F("OST: %s, %s", i18n.N(1, "file", "files"), "2.0 KiB"))
				return
			case <-time.After(20 * time.Millisecond):
				seen = seen || strings.Contains(flat(m), wait)
			}
		}
	})
}

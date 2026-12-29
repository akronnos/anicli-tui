package tui

import (
	"context"
	"maps"
	"strings"
	"sync"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/backup"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/config"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/queue"
	"anicli-tui/internal/transfer"
)

// Enter in the settings goes through the formats of the OST, the windows that
// have it come along say which it is, and what they queue has it.
func TestTheFormatOfTheOST(t *testing.T) {
	inEveryLanguage(t, func(t *testing.T) {
		for _, v := range []string{"ANICLI_CACHE_DIR", "ANICLI_CONFIG_DIR", "ANICLI_DATA_DIR"} {
			t.Setenv(v, t.TempDir())
		}
		m := muxTestModel(t, 42, 37)
		fits := func(where string) {
			t.Helper()
			for _, size := range [][2]int{{42, 21}, {36, 20}, {120, 35}, {42, 37}} {
				m.Update(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
				assertFits(t, m.View(), size[0], size[1], where)
			}
		}
		m.catAll = []catalog.Entry{{ID: 1, Name: "Show", Path: "Animes/Letra S", Title: "Show"}}
		m.tab = TabSettings
		row := func() cfgRow {
			for i, r := range m.configRows() {
				if r.key == "ost_format" {
					m.cfgCur = i
					return r
				}
			}
			t.Fatal("there is no such setting")
			return cfgRow{}
		}
		for _, want := range []struct{ saved, value, window string }{
			{config.OSTFLAC, i18n.F("%s, if in both", "FLAC"), "FLAC"},
			{config.OSTMP3, i18n.F("%s, if in both", "MP3"), "MP3"},
			{"", i18n.T("All there are"), ""},
		} {
			m.tab, m.modal = TabSettings, ModalNone
			row()
			fits("settings")
			keys(m, "enter")
			saved, err := config.Load()
			if err != nil || saved.OSTFormat != want.saved || row().value != want.value || !strings.Contains(m.statusMsg, want.value) {
				t.Errorf("saved %q, %v, shows %q and says %q, want %+v", saved.OSTFormat, err, row().value, m.statusMsg, want)
			}

			says := func(window string, rows ...string) {
				t.Helper()
				fits(window)
				if view := flat(m); !strings.Contains(view, rows[0]) && (len(rows) < 2 || !strings.Contains(view, rows[1])) {
					t.Errorf("%s lacks %q:\n%s", window, rows[0], screen(m))
				}
			}
			along := i18n.F("%s Download the OST too (Space)", "[✓]")
			restored, merged := i18n.F("%s Get OST (Anitsu)", "[✓]"), i18n.T("Include the OST")
			if want.window != "" {
				along = i18n.F("%s Download OST in %s (Space)", "[✓]", want.window)
				restored = i18n.F("%s Get OST in %s (Anitsu)", "[✓]", want.window)
				merged = i18n.F("Include the OST in %s", want.window)
			}
			m.settings.IncludeOST = true
			m.modal, m.dlOST, m.dlFocus = ModalDownload, true, 2
			says("download", along)
			m.modal, m.streamOST, m.streamFocus = ModalStream, true, 4
			says("upload", along)
			m.modal = ModalNone
			m.openMux(ModalNone, nil, false)
			m.addMuxSource(muxVideo, []string{"local:" + t.TempDir()})
			m.addMuxSource(muxSubs, []string{"local:" + t.TempDir()})
			m.mux.focus, m.mux.ost = mfOST, true
			says("merge", "[✓] "+merged)
			if req, ok := m.readMuxForm(); !ok || req.opts.OSTFormat != want.saved {
				t.Errorf("merges with %q, want %q", req.opts.OSTFormat, want.saved)
			}

			m.modal, m.tab = ModalNone, TabRemote
			m.remoteDir = "gdrive:Animes"
			m.remoteEntries = []archive.RemoteEntry{{Name: "Show.tar.enc", RemotePath: "gdrive:Animes/Show.tar.enc", IsArchive: true, Size: 1024}}
			m.filterRemoteEntries()
			m.remoteCur = 0
			keys(m, "r")
			if m.modal != ModalRemoteRestore {
				t.Fatalf("the window to restore isn't there:\n%s", screen(m))
			}
			_, _, m.restoreFocus, _, _ = m.restoreExtraFocusIndices()
			says("restore", restored)

			show, none := []string{"Animes/Letra S/Show"}, transfer.ReencodeOptions{}
			var mu sync.Mutex
			queued := map[string]string{}
			m.runSaved = func(_ context.Context, j queue.Job, _ queue.Env, _ *transfer.Tracker) error {
				mu.Lock()
				defer mu.Unlock()
				if j.OST {
					queued[j.Kind] = "as " + j.OSTFormat
				}
				return nil
			}
			m.startDownloadJobWithOpts(show, t.TempDir(), "x", false, true, none, false)
			m.startExtrasJob(show, false, true)
			m.startRestoreJob("gdrive:Animes/Show.tar.enc", "Show", 0, t.TempDir(), "x", nil, nil, false, false, true, none, false)
			for _, j := range m.streamJobs([]backup.Batch{{Targets: show}}, "gdrive:Animes", false, true, none) {
				m.enqueueSaved(j, "x", "x", nil)
			}
			for _, tj := range m.jobs[:4] {
				waitJob(t, m, tj)
			}
			mu.Lock()
			if as := "as " + want.saved; !maps.Equal(queued, map[string]string{queue.Download: as, queue.Extras: as, queue.Restore: as, queue.Stream: as}) {
				t.Errorf("queued %q, want them all %q", queued, as)
			}
			mu.Unlock()
		}
	})
}

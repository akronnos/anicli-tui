package tui

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/mattn/go-runewidth"

	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/archive"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/cli"
	"anicli-tui/internal/config"
	"anicli-tui/internal/crypto"
	"anicli-tui/internal/inspect"
	"anicli-tui/internal/lists"
	"anicli-tui/internal/mal"
	"anicli-tui/internal/nyaa"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/transfer"
)

func TestNarrow920AndWideTUIRendering(t *testing.T) {
	t.Setenv("ANICLI_CONFIG_DIR", t.TempDir())
	t.Setenv("ANICLI_DATA_DIR", t.TempDir())

	m := NewModel(context.Background())
	m.authLoading = false
	m.loggedIn = true
	m.userName = "akron_discord"
	m.applyListing(&anitsu.DirectoryListing{
		Path: "Animes/Letra R/Re-Zero kara Hajimeru Isekai Seikatsu",
		Files: []anitsu.FileInfo{
			{Name: "Season 1", IsDirectory: true},
			{Name: "Re-Zero kara Hajimeru Isekai Seikatsu - Episódio 01 [1080p].mkv", IsDirectory: false, Size: 512 * 1024 * 1024},
		},
	})
	m.catLoaded = true
	yr := int64(2016)
	sc := 8.5
	eps := int64(25)
	m.catAll = []catalog.Entry{
		{ID: 1, MALID: 31240, Name: "Re-Zero", Path: "Animes/Letra R", Title: "Re:Zero kara Hajimeru Isekai Seikatsu", Year: &yr, Score: &sc, Episodes: &eps},
	}
	m.filterCatalog()

	// Populate connected MAL list & inline badges
	m.malConnected = true
	m.malUser = "akron_mal"
	m.malRaw = []mal.UserAnimeItem{
		{
			Node:       mal.AnimeNode{ID: 31240, Title: "Re:Zero kara Hajimeru Isekai Seikatsu", NumEpisodes: 25},
			ListStatus: mal.ListStatus{Status: mal.StatusWatching, Score: 9, NumEpisodesWatched: 12},
		},
		{
			Node:       mal.AnimeNode{ID: 99999, Title: "Anime Sem Pasta no Anitsu", NumEpisodes: 12},
			ListStatus: mal.ListStatus{Status: mal.StatusPlanToWatch},
		},
	}
	m.rematchMAL()

	dimensions := [][2]int{
		{36, 14},  // 9:20 phone with Android software keyboard OPEN!
		{48, 16},  // Narrow terminal with software keyboard OPEN!
		{36, 60},  // Ultra-narrow 9:20 phone portrait (keyboard closed)
		{48, 28},  // Narrow split pane / portrait terminal
		{60, 24},  // Boundary width between compact and padded tab pills
		{120, 35}, // Compact wide desktop terminal
		{132, 35}, // Full-label desktop terminal
	}
	tabs := []Tab{TabBrowser, TabSearch, TabCatalog, TabMAL, TabLists, TabRemote, TabLocal, TabTransfers, TabSettings}

	// Populate sample remote archives to exercise TabRemote across all sizes.
	m.remoteDir = "gdrive:Animes/Backups"
	m.remoteLoaded = true
	m.remoteEntries = []archive.RemoteEntry{
		{Name: "OVAs", RelPath: "OVAs", RemotePath: "gdrive:Animes/Backups/OVAs", IsDir: true},
		{Name: "SAO.tar.enc", RelPath: "SAO.tar.enc", RemotePath: "gdrive:Animes/Backups/SAO.tar.enc", Size: 53 * 1024 * 1024 * 1024, IsArchive: true},
	}
	m.filterRemoteEntries()

	// Populate global search results to exercise Buscar rendering at all widths.
	m.gSearchQuery = "re:zero"
	m.gSearchInput.SetValue("re:zero")
	m.gSearchServer = []anitsu.SearchResult{
		{Name: "Re:Zero Mangá", Path: "Mangas/Re-Zero", Kind: "manga"},
		{Name: "Radiant", Path: "Animes/Letra R/Radiant", Kind: "anime"},
	}
	m.rebuildGlobalSearch()
	if len(m.gSearchHits) != 3 {
		t.Fatalf("expected 3 merged search hits, got %d", len(m.gSearchHits))
	}

	// Also add an active transfer to verify progress bar ANSI rendering is never truncated!
	job, _ := m.addJob("stream", "Re-Zero.tar.enc")
	job.Tracker.SetTotalBytes(1000)
	job.Tracker.AddBytes(500)

	for _, dim := range dimensions {
		m.Update(tea.WindowSizeMsg{Width: dim[0], Height: dim[1]})
		for _, tab := range tabs {
			m.tab = tab
			out := m.View()
			if strings.TrimSpace(out) == "" {
				t.Fatalf("empty render for %dx%d tab=%d", dim[0], dim[1], tab)
			}
			stripped := ansi.Strip(out)

			// Verify header username AND ALL 9 tabs survive ANSI styling without truncation!
			if !strings.Contains(stripped, "akron") {
				t.Errorf("%dx%d tab=%d missing username in header:\n%s", dim[0], dim[1], tab, stripped)
			}
			// Every tab must be reachable on one row; the label tier adapts to
			// the width (full names from ~99 cols, active tab always full when
			// it fits).
			slots := m.computeTabSlots(dim[0])
			if len(slots) != tabCount {
				t.Fatalf("%dx%d expected %d tab slots, got %d", dim[0], dim[1], tabCount, len(slots))
			}
			tabRow := strings.Split(stripped, "\n")[1]
			for _, sl := range slots {
				if !strings.Contains(tabRow, sl.label) {
					t.Errorf("%dx%d tab=%d missing tab label %q in tab row %q", dim[0], dim[1], tab, sl.label, tabRow)
				}
				if sl.end > dim[0] {
					t.Errorf("%dx%d tab %q overflows width (end=%d)", dim[0], dim[1], sl.label, sl.end)
				}
			}
			if dim[0] >= 99 && !strings.Contains(tabRow, "3 Catálogo") {
				t.Errorf("%dx%d expected full tab names on wide terminals, got %q", dim[0], dim[1], tabRow)
			}
			if active := slots[tab].label; dim[0] >= 52 && !strings.Contains(active, " ") {
				t.Errorf("%dx%d expected active tab %d to show its full name, got %q", dim[0], dim[1], tab, active)
			}
			if tab == TabCatalog && !strings.Contains(stripped, "[ASS") {
				t.Errorf("%dx%d TabCatalog missing inline MAL badge:\n%s", dim[0], dim[1], stripped)
			}
			if tab == TabTransfers && !strings.Contains(stripped, "50%") {
				t.Errorf("%dx%d TabTransfers missing 50%% progress bar:\n%s", dim[0], dim[1], stripped)
			}

			for lineNo, line := range strings.Split(out, "\n") {
				plain := ansi.Strip(line)
				w := runewidth.StringWidth(plain)
				if w > dim[0] {
					t.Errorf("width overflow at %dx%d tab=%d line=%d: width=%d > %d (%q)", dim[0], dim[1], tab, lineNo, w, dim[0], plain)
				}
			}
		}

		// Also render stream, inspect, and help modals at every size (including software-keyboard 36x14!)
		m.openStreamModal([]string{"Animes/Letra R/Re-Zero"}, false)
		for focus := 0; focus <= 8; focus++ {
			m.streamFocus = focus
			v := m.View()
			if strings.TrimSpace(v) == "" {
				t.Fatalf("empty stream modal at %dx%d focus=%d", dim[0], dim[1], focus)
			}
			if gotLines := len(strings.Split(v, "\n")); gotLines > dim[1] {
				t.Errorf("stream modal height overflow at %dx%d focus=%d: %d > %d lines", dim[0], dim[1], focus, gotLines, dim[1])
			}
		}

		sampleInfo := inspect.VideoInfo{
			Target:            "Animes/Letra R/Re-Zero/ep01.mkv",
			Container:         "Matroska / MKV",
			FileSize:          950 * 1024 * 1024,
			DurationSec:       1440,
			OverallBitrateBPS: 5_200_000,
			Video:             []inspect.VideoStream{{Codec: "HEVC", Width: 1920, Height: 1080, BitDepth: 10, FPS: 23.976}},
			Audio:             []inspect.AudioStream{{Codec: "FLAC", Channels: 2, SampleRate: 48000, Language: "jpn"}},
			Subtitles:         []inspect.SubtitleStream{{Codec: "ASS/SSA", Language: "por", Title: "PT-BR"}},
			FontCount:         8,
			ChapterCount:      4,
			Engine:            "ffprobe",
		}
		sampleInfo.Score = inspect.Evaluate(sampleInfo)
		m.inspectLoading = false
		m.inspectInfo = &sampleInfo
		m.inspectErr = ""
		m.modalScroll = 0
		m.modal = ModalInspect
		iv := m.View()
		if !strings.Contains(ansi.Strip(iv), "Nota ") {
			t.Errorf("inspect modal missing quality grade at %dx%d:\n%s", dim[0], dim[1], ansi.Strip(iv))
		}
		if gotLines := len(strings.Split(iv, "\n")); gotLines > dim[1] {
			t.Errorf("inspect modal height overflow at %dx%d: %d > %d lines", dim[0], dim[1], gotLines, dim[1])
		}

		sizeSum := inspect.SummarizeFiles([]string{"Animes/Letra R/Re-Zero"}, []anitsu.RemoteFile{
			{RemotePath: "Animes/Letra R/Re-Zero/S1/ep01.mkv", Size: 800 * 1024 * 1024},
			{RemotePath: "Animes/Letra R/Re-Zero/S1/ep02.mkv", Size: 900 * 1024 * 1024},
		})
		m.sizeLoading = false
		m.sizeSummary = &sizeSum
		m.sizeErr = ""
		m.cacheSizesFromSummary(sizeSum)
		m.modalScroll = 0
		m.modal = ModalSize
		sv := m.View()
		if !strings.Contains(ansi.Strip(sv), "Total:") {
			t.Errorf("size modal missing Total at %dx%d:\n%s", dim[0], dim[1], ansi.Strip(sv))
		}
		if gotLines := len(strings.Split(sv, "\n")); gotLines > dim[1] {
			t.Errorf("size modal height overflow at %dx%d: %d > %d lines", dim[0], dim[1], gotLines, dim[1])
		}

		// Verify MAL Login and MAL Edit modals fit every size (including 36x14 keyboard open!)
		m.openMALLoginModal()
		mlv := m.View()
		if gotLines := len(strings.Split(mlv, "\n")); gotLines > dim[1] {
			t.Errorf("MAL login modal height overflow at %dx%d: %d > %d lines", dim[0], dim[1], gotLines, dim[1])
		}
		m.openMALEditFor(31240, "Re:Zero", 25, &m.malRaw[0])
		mev := m.View()
		if !strings.Contains(ansi.Strip(mev), "MAL #31240") {
			t.Errorf("MAL edit modal missing title at %dx%d:\n%s", dim[0], dim[1], ansi.Strip(mev))
		}
		if gotLines := len(strings.Split(mev, "\n")); gotLines > dim[1] {
			t.Errorf("MAL edit modal height overflow at %dx%d: %d > %d lines", dim[0], dim[1], gotLines, dim[1])
		}

		// Verify Selection Manager modal renders cleanly across all sizes (incl. 36x14)
		m.selected["Animes/Letra R/Re-Zero/Season 1"] = true
		m.selected["Animes/Letra R/Re-Zero/Season 2"] = true
		m.openSelectionModal()
		selv := m.View()
		if !strings.Contains(ansi.Strip(selv), "Seleção (2)") || !strings.Contains(ansi.Strip(selv), "Re-Zero") {
			t.Errorf("Selection modal missing expected content at %dx%d:\n%s", dim[0], dim[1], ansi.Strip(selv))
		}
		if gotLines := len(strings.Split(selv, "\n")); gotLines > dim[1] {
			t.Errorf("Selection modal height overflow at %dx%d: %d > %d lines", dim[0], dim[1], gotLines, dim[1])
		}

		m.modalScroll = 0
		m.modal = ModalHelp
		hv := m.View()
		if gotLines := len(strings.Split(hv, "\n")); gotLines > dim[1] {
			t.Errorf("help modal height overflow at %dx%d: %d > %d lines", dim[0], dim[1], gotLines, dim[1])
		}

		// Verify Remote Peek and Remote Restore modals fit every size (incl. 36x14)
		m.peekName = "SAO.tar.enc"
		m.peekTarget = "gdrive:Animes/Backups/SAO.tar.enc"
		m.peekSize = 53 * 1024 * 1024 * 1024
		m.peekLoading = false
		m.peekNeedPass = false
		m.peekErr = ""
		m.peekIndex = &archive.ArchiveIndex{
			Target:     m.peekTarget,
			Name:       m.peekName,
			CipherSize: m.peekSize,
			TotalFiles: 2,
			TotalBytes: 2 * 1024 * 1024 * 1024,
			Entries: []crypto.TarEntryMeta{
				{Path: "SAO/Season 1/ep01.mkv", Size: 1024 * 1024 * 1024},
				{Path: "SAO/Season 1/ep02.mkv", Size: 1024 * 1024 * 1024},
			},
		}
		m.peekSelected = map[string]bool{"SAO/Season 1/ep01.mkv": true}
		m.rebuildPeekRows()
		m.modal = ModalRemotePeek
		pkv := m.View()
		// Root peek view must show directory summary ("SAO/") instead of files directly!
		if !strings.Contains(ansi.Strip(pkv), "SAO/") {
			t.Errorf("remote peek modal missing top directory SAO/ at %dx%d:\n%s", dim[0], dim[1], ansi.Strip(pkv))
		}
		if gotLines := len(strings.Split(pkv, "\n")); gotLines > dim[1] {
			t.Errorf("remote peek modal height overflow at %dx%d: %d > %d lines", dim[0], dim[1], gotLines, dim[1])
		}

		// Verify Download Options modal (D) and Upload Local modal (U) fit every size cleanly!
		m.openDownloadModal([]string{"Animes/Letra R/Re-Zero"})
		for focus := 0; focus <= 3; focus++ {
			m.dlFocus = focus
			dlv := m.View()
			if focus == 2 && !strings.Contains(ansi.Strip(dlv), "Baixar OST") {
				t.Errorf("download modal missing OST option at %dx%d focus=%d:\n%s", dim[0], dim[1], focus, ansi.Strip(dlv))
			}
			if focus == 3 && !strings.Contains(ansi.Strip(dlv), "FFmpeg") {
				t.Errorf("download modal missing FFmpeg option at %dx%d focus=%d:\n%s", dim[0], dim[1], focus, ansi.Strip(dlv))
			}
			if gotLines := len(strings.Split(dlv, "\n")); gotLines > dim[1] {
				t.Errorf("download modal height overflow at %dx%d focus=%d: %d > %d lines", dim[0], dim[1], focus, gotLines, dim[1])
			}
		}

		// Verify Import/Export list modals + SkipCodecs fit every size cleanly!
		m.openImportListModal()
		imv := m.View()
		if !strings.Contains(ansi.Strip(imv), "Importar") {
			t.Errorf("import list modal missing title at %dx%d:\n%s", dim[0], dim[1], ansi.Strip(imv))
		}
		if gotLines := len(strings.Split(imv, "\n")); gotLines > dim[1] {
			t.Errorf("import list modal height overflow at %dx%d: %d > %d lines", dim[0], dim[1], gotLines, dim[1])
		}
		m.openExportListModal("minha-lista", "")
		exv := m.View()
		if !strings.Contains(ansi.Strip(exv), "Exportar") {
			t.Errorf("export list modal missing title at %dx%d:\n%s", dim[0], dim[1], ansi.Strip(exv))
		}
		if gotLines := len(strings.Split(exv, "\n")); gotLines > dim[1] {
			t.Errorf("export list modal height overflow at %dx%d: %d > %d lines", dim[0], dim[1], gotLines, dim[1])
		}
		m.openSkipCodecsModal(ModalNone)
		skv := m.View()
		if !strings.Contains(ansi.Strip(skv), "AV1") {
			t.Errorf("skip codecs modal missing AV1 at %dx%d:\n%s", dim[0], dim[1], ansi.Strip(skv))
		}
		if gotLines := len(strings.Split(skv, "\n")); gotLines > dim[1] {
			t.Errorf("skip codecs modal height overflow at %dx%d: %d > %d lines", dim[0], dim[1], gotLines, dim[1])
		}
		// Focus further down (H.266 at idx 4) -> scrollable modal must scroll it into view cleanly!
		m.skipModalCur = 4
		skv2 := m.View()
		if !strings.Contains(ansi.Strip(skv2), "H.266") {
			t.Errorf("skip codecs modal failed to scroll H.266 into view at %dx%d:\n%s", dim[0], dim[1], ansi.Strip(skv2))
		}
		if gotLines := len(strings.Split(skv2, "\n")); gotLines > dim[1] {
			t.Errorf("skip codecs modal scrolled height overflow at %dx%d: %d > %d lines", dim[0], dim[1], gotLines, dim[1])
		}
		m.modal = ModalNone

		m.openRemoteRestoreModal(m.peekTarget, m.peekName, m.peekSize, m.peekIndex, []string{"SAO/Season 1/ep01.mkv"}, true)
		rrv := m.View()
		if !strings.Contains(ansi.Strip(rrv), "PARCIAL") {
			t.Errorf("remote restore modal missing PARCIAL at %dx%d:\n%s", dim[0], dim[1], ansi.Strip(rrv))
		}
		if gotLines := len(strings.Split(rrv, "\n")); gotLines > dim[1] {
			t.Errorf("remote restore modal height overflow at %dx%d: %d > %d lines", dim[0], dim[1], gotLines, dim[1])
		}
		// Pressing Esc from Restore (opened from Peek) must return to ModalRemotePeek instead of closing the file!
		m.Update(tea.KeyMsg{Type: tea.KeyEsc})
		if m.modal != ModalRemotePeek {
			t.Errorf("expected Esc from ModalRemoteRestore to return to ModalRemotePeek, got modal=%d", m.modal)
		}
		m.modal = ModalNone
	}

	// Verify Configurações scrolls all the way to the last item ("Sair da conta") even at 36x14 (keyboard open)!
	m.Update(tea.WindowSizeMsg{Width: 36, Height: 14})
	m.tab = TabSettings
	m.cfgCur = len(m.configRows()) - 1
	cfgOut := ansi.Strip(m.View())
	if !strings.Contains(cfgOut, "Sair da conta") {
		t.Fatalf("Configurações failed to scroll to bottom item at 36x14:\n%s", cfgOut)
	}
	if gotLines := len(strings.Split(cfgOut, "\n")); gotLines > 14 {
		t.Fatalf("Configurações height overflow at 36x14: %d > 14 lines", gotLines)
	}

	// Verify '/' from Acervo opens global Search tab with input focused,
	// and 'f' in Acervo keeps in-folder filter after Enter and clears on Esc.
	m.tab = TabBrowser
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'/'}})
	if m.tab != TabSearch || !m.gSearchFocused {
		t.Fatalf("expected '/' from Acervo to open TabSearch focused, got tab=%d focused=%v", m.tab, m.gSearchFocused)
	}
	m.tab = TabBrowser
	m.gSearchFocused = false
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'f'}})
	for _, r := range "season" {
		m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if len(m.visFiles) != 1 || m.visFiles[0].Name != "Season 1" {
		t.Fatalf("expected folder filter to persist after Enter, got %+v", m.visFiles)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if len(m.visFiles) != 2 {
		t.Fatalf("expected Esc to clear folder filter, got %d items", len(m.visFiles))
	}

	// Verify Selection Manager interactive edit flow: 'e' opens, '+' adds path, 'x' removes focused, 'c' clears.
	m.selected = map[string]bool{
		"Animes/Letra R/Re-Zero/S1": true,
		"Animes/Letra R/Re-Zero/S2": true,
	}
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'e'}})
	if m.modal != ModalSelection {
		t.Fatalf("expected 'e' to open ModalSelection, got %d", m.modal)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'+'}})
	for _, r := range "Animes/Letra B/Bleach" {
		m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if len(m.selected) != 3 || !m.selected["Animes/Letra B/Bleach"] {
		t.Fatalf("expected '+' add path in selection modal, got %+v", m.selected)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'x'}})
	if len(m.selected) != 2 {
		t.Fatalf("expected 'x' to remove 1 item, got %d", len(m.selected))
	}
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'c'}})
	if len(m.selected) != 0 {
		t.Fatalf("expected 'c' to clear selection, got %d", len(m.selected))
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if m.modal != ModalNone {
		t.Fatalf("expected Esc to close ModalSelection, got %d", m.modal)
	}

	// Visual smoke check at exact 48x24 narrow terminal
	m.Update(tea.WindowSizeMsg{Width: 48, Height: 24})
	m.tab = TabBrowser
	t.Logf("48x24 Acervo snapshot:\n%s", ansi.Strip(m.View()))
	m.tab = TabSearch
	m.gSearchFocused = false
	t.Logf("48x24 Buscar snapshot:\n%s", ansi.Strip(m.View()))
}

func TestTransfersViewShowsStageBadgeFirstActivityAndErrors(t *testing.T) {
	t.Setenv("ANICLI_CONFIG_DIR", t.TempDir())
	t.Setenv("ANICLI_DATA_DIR", t.TempDir())

	m := NewModel(context.Background())
	m.authLoading = false
	m.loggedIn = true
	m.tab = TabTransfers

	j1, _ := m.addJob("stream", "↑ Stream Sword Art Online Alicization [BD 1080p Dual Audio]")
	j1.Tracker.SetTotalBytes(53 * 1024 * 1024 * 1024)
	j1.Tracker.SetStage(transfer.StageStreaming, "Transmitindo")
	j1.Tracker.SetActivity("↑ Enviando chunk p/ Google Drive…")
	j1.Tracker.SetCurrentFile("Sword Art Online/ep01.mkv", 1024, 2048)

	j2, _ := m.addJob("stream", "↑ Stream Re-Zero kara Hajimeru Isekai Seikatsu Complete")
	j2.Tracker.SetError(errors.New("rclone rcat falhou: Error 403 rateLimitExceeded"))

	for _, dim := range [][2]int{{36, 14}, {48, 28}, {100, 30}} {
		m.Update(tea.WindowSizeMsg{Width: dim[0], Height: dim[1]})
		// Note: addJob prepends newest job at index 0 (j2=Erro, j1=Transm).
		m.transfCur = 1
		out := ansi.Strip(m.View())
		if !strings.Contains(out, "[Transm]") {
			t.Errorf("expected [Transm] stage badge visible before long label at %dx%d:\n%s", dim[0], dim[1], out)
		}
		if dim[1] >= 20 && (!strings.Contains(out, "Google Drive") || !strings.Contains(out, "Tempo ") || !strings.Contains(out, "Méd")) {
			t.Errorf("expected live Activity, Tempo, and average speed Méd visible at %dx%d:\n%s", dim[0], dim[1], out)
		}
		lines := strings.Split(out, "\n")
		if len(lines) > dim[1] {
			t.Errorf("transfers height overflow at %dx%d: %d > %d", dim[0], dim[1], len(lines), dim[1])
		}
		for _, l := range lines {
			if w := ansi.StringWidth(l); w > dim[0] {
				t.Errorf("transfers width overflow at %dx%d: %d > %d (%q)", dim[0], dim[1], w, dim[0], l)
			}
		}

		// Focus errored job (index 0) and verify [Erro] badge and error text appear.
		m.transfCur = 0
		outErr := ansi.Strip(m.View())
		if !strings.Contains(outErr, "[Erro]") || !strings.Contains(outErr, "Error 403") {
			t.Errorf("expected [Erro] badge and error message at %dx%d:\n%s", dim[0], dim[1], outErr)
		}
		if dim[1] >= 20 && !strings.Contains(outErr, "rateLimit") {
			t.Errorf("expected wrapped error details on tall screen at %dx%d:\n%s", dim[0], dim[1], outErr)
		}
	}
}

func TestNarrowCLIProgressLines(t *testing.T) {
	snap := transfer.Snapshot{
		Label:         "Re-Zero.tar.enc",
		Stage:         transfer.StageStreaming,
		TotalBytes:    2 * 1024 * 1024 * 1024,
		DoneBytes:     1 * 1024 * 1024 * 1024,
		TotalFiles:    24,
		DoneFiles:     12,
		CurrentFile:   "Re-Zero/Season 1/Re-Zero - Episódio 12 [1080p].mkv",
		SpeedBPS:      45 * 1024 * 1024,
		ActiveWorkers: 6,
	}
	for _, width := range []int{36, 45, 80, 120} {
		lines := cli.FormatProgressLines(snap, width)
		if len(lines) < 2 {
			t.Fatalf("width=%d expected >=2 progress lines", width)
		}
		for _, l := range lines {
			if runewidth.StringWidth(l) > width {
				t.Errorf("width=%d overflowed (%d): %q", width, runewidth.StringWidth(l), l)
			}
		}
	}
}

func TestBackNavigationRestoresExitedDirAndOpenLocation(t *testing.T) {
	t.Setenv("ANICLI_CONFIG_DIR", t.TempDir())
	t.Setenv("ANICLI_DATA_DIR", t.TempDir())

	m := NewModel(context.Background())
	m.authLoading = false
	m.loggedIn = true
	m.tab = TabBrowser

	parentListing := &anitsu.DirectoryListing{
		Path: "Animes/Letra R",
		Files: []anitsu.FileInfo{
			{Name: "Radiant", IsDirectory: true},
			{Name: "Ranking of Kings", IsDirectory: true},
			{Name: "Re-Kan", IsDirectory: true},
			{Name: "Re-Zero", IsDirectory: true},
			{Name: "Rurouni Kenshin", IsDirectory: true},
		},
	}
	childListing := &anitsu.DirectoryListing{
		Path: "Animes/Letra R/Re-Zero",
		Files: []anitsu.FileInfo{
			{Name: "Season 1", IsDirectory: true},
			{Name: "ep01.mkv", IsDirectory: false, Size: 500 * 1024 * 1024},
			{Name: "ep02.mkv", IsDirectory: false, Size: 510 * 1024 * 1024},
		},
	}

	// 1. Start in parent, move cursor to "Re-Zero" (index 3), enter it, then go back via Backspace.
	m.applyListing(parentListing)
	m.browserCur = 3
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m.Update(msgDirLoaded{seq: m.browserSeq, path: childListing.Path, listing: childListing})
	if m.curPath != "Animes/Letra R/Re-Zero" || m.browserCur != 0 {
		t.Fatalf("expected to enter Re-Zero at cursor 0, got path=%q cur=%d", m.curPath, m.browserCur)
	}

	m.Update(tea.KeyMsg{Type: tea.KeyBackspace})
	if m.browserPendingFocus != "Re-Zero" {
		t.Fatalf("expected pendingFocus=Re-Zero on back, got %q", m.browserPendingFocus)
	}
	m.Update(msgDirLoaded{seq: m.browserSeq, path: parentListing.Path, listing: parentListing})
	if m.curPath != "Animes/Letra R" || m.browserCur != 3 || m.visFiles[m.browserCur].Name != "Re-Zero" {
		t.Fatalf("expected back navigation to restore cursor on Re-Zero (idx 3), got path=%q cur=%d", m.curPath, m.browserCur)
	}

	// 2. Going up again from "Animes/Letra R" to "Animes" must restore cursor on "Letra R"!
	m.Update(tea.KeyMsg{Type: tea.KeyBackspace})
	m.Update(msgDirLoaded{
		seq:  m.browserSeq,
		path: "Animes",
		listing: &anitsu.DirectoryListing{
			Path: "Animes",
			Files: []anitsu.FileInfo{
				{Name: "0-9", IsDirectory: true},
				{Name: "Letra A", IsDirectory: true},
				{Name: "Letra R", IsDirectory: true},
				{Name: "Letra S", IsDirectory: true},
			},
		},
	})
	if m.browserCur != 2 || m.visFiles[m.browserCur].Name != "Letra R" {
		t.Fatalf("expected back navigation to restore cursor on Letra R (idx 2), got cur=%d name=%q", m.browserCur, m.visFiles[m.browserCur].Name)
	}

	// 3. TabRemote back navigation restores exited folder cursor!
	m.tab = TabRemote
	m.remoteDir = "gdrive:Animes/Backups/Re-Zero"
	m.remoteLoaded = true
	m.Update(tea.KeyMsg{Type: tea.KeyBackspace})
	if m.remotePendingFocus != "Re-Zero" {
		t.Fatalf("expected remotePendingFocus=Re-Zero, got %q", m.remotePendingFocus)
	}
	m.Update(msgRemoteListDone{
		seq: m.remoteSeq,
		dir: "gdrive:Animes/Backups",
		entries: []archive.RemoteEntry{
			{Name: "86 Eighty-Six", RemotePath: "gdrive:Animes/Backups/86 Eighty-Six", IsDir: true},
			{Name: "Re-Zero", RemotePath: "gdrive:Animes/Backups/Re-Zero", IsDir: true},
			{Name: "SAO.tar.enc", RemotePath: "gdrive:Animes/Backups/SAO.tar.enc", IsArchive: true},
		},
	})
	if m.remoteCur != 1 || m.remoteVis[m.remoteCur].Name != "Re-Zero" {
		t.Fatalf("expected TabRemote back to focus Re-Zero (idx 1), got cur=%d", m.remoteCur)
	}

	// 4. Open selected file location from ModalSelection ('o') focuses exact file in Acervo!
	m.tab = TabBrowser
	m.selected = map[string]bool{
		"Animes/Letra R/Re-Zero/ep02.mkv": true,
	}
	m.openSelectionModal()
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'o'}})
	if m.modal != ModalNone || m.tab != TabBrowser || m.browserPendingFocus != "ep02.mkv" {
		t.Fatalf("expected 'o' in ModalSelection to jump to parent focused on ep02.mkv, got modal=%d tab=%d focus=%q",
			m.modal, m.tab, m.browserPendingFocus)
	}
	m.Update(msgDirLoaded{seq: m.browserSeq, path: childListing.Path, listing: childListing})
	if m.curPath != "Animes/Letra R/Re-Zero" || m.visFiles[m.browserCur].Name != "ep02.mkv" {
		t.Fatalf("expected Acervo focused on ep02.mkv, got path=%q cur=%d", m.curPath, m.browserCur)
	}

	// 5. Folder with dot in name ("Dr. Stone") is NOT misclassified as a file on Enter in ModalSelection,
	//    and an unknown-extension file falls back automatically to parent+focus if listing fails!
	if looksLikeFilePath("Animes/Letra D/Dr. Stone") {
		t.Fatalf("folder 'Dr. Stone' must not be classified as a file")
	}
	if !looksLikeFilePath("Animes/Letra R/Re-Zero/ep02.mkv") {
		t.Fatalf("expected .mkv to be classified as a file")
	}
	m.selected = map[string]bool{"Animes/Letra R/Re-Zero/README.custom": true}
	m.openSelectionModal()
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.browserFallback != "Animes/Letra R/Re-Zero/README.custom" {
		t.Fatalf("expected browserFallback set for unknown extension, got %q", m.browserFallback)
	}
	// Simulate server rejecting List on file -> should auto-fallback to parent focused on README.custom!
	m.Update(msgDirLoaded{seq: m.browserSeq, path: "Animes/Letra R/Re-Zero/README.custom", err: errors.New("not a directory")})
	if m.browserPendingFocus != "README.custom" {
		t.Fatalf("expected automatic parent fallback focused on README.custom, got %q", m.browserPendingFocus)
	}

	// 6. TabMAL 'O' opens matched anime location in Acervo, or jumps to Buscar for unmatched anime!
	m.catAll = []catalog.Entry{
		{ID: 1, MALID: 31240, Name: "Re-Zero", Path: "Animes/Letra R", Title: "Re:Zero"},
	}
	m.malConnected = true
	m.malRaw = []mal.UserAnimeItem{
		{Node: mal.AnimeNode{ID: 31240, Title: "Re:Zero kara Hajimeru Isekai Seikatsu"}},
		{Node: mal.AnimeNode{ID: 99999, Title: "Anime Inexistente Teste"}},
	}
	m.rematchMAL()
	m.tab = TabMAL
	m.malCur = 0
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'O'}})
	if m.tab != TabBrowser || m.browserPendingFocus != "Re-Zero" {
		t.Fatalf("expected 'O' on matched MAL entry to open parent focused on Re-Zero, got tab=%d focus=%q", m.tab, m.browserPendingFocus)
	}
	m.tab = TabMAL
	m.malCur = 1
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'O'}})
	if m.tab != TabSearch || m.gSearchQuery != "Anime Inexistente Teste" {
		t.Fatalf("expected 'O' on unmatched MAL entry to open TabSearch with title, got tab=%d query=%q", m.tab, m.gSearchQuery)
	}

	// 7. Remote Peek browses directories instead of dumping files directly & restores cursor on Bksp.
	m.modal = ModalNone
	m.tab = TabRemote
	m.peekIndex = &archive.ArchiveIndex{
		Target:     "gdrive:Animes/Backups/SAO.tar.enc",
		Name:       "SAO.tar.enc",
		CipherSize: 2048,
		TotalFiles: 2,
		TotalBytes: 2048,
		Entries: []crypto.TarEntryMeta{
			{Path: "SAO/Season 1/ep01.mkv", Size: 1024},
			{Path: "SAO/Season 1/ep02.mkv", Size: 1024},
		},
	}
	m.peekSelected = make(map[string]bool)
	m.peekCurDir = ""
	m.rebuildPeekRows()
	m.modal = ModalRemotePeek
	if len(m.peekRows) != 1 || !m.peekRows[0].IsDir || m.peekRows[0].Path != "SAO" {
		t.Fatalf("expected root peek to show only SAO dir, got %+v", m.peekRows)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEnter}) // enter SAO
	if m.peekCurDir != "SAO" || len(m.peekRows) != 1 || !m.peekRows[0].IsDir || m.peekRows[0].Path != "SAO/Season 1" {
		t.Fatalf("expected drilling into SAO to show Season 1 dir, got dir=%q rows=%+v", m.peekCurDir, m.peekRows)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEnter}) // enter Season 1
	if m.peekCurDir != "SAO/Season 1" || len(m.peekRows) != 2 || m.peekRows[0].IsDir || m.peekRows[0].Label != "ep01.mkv" {
		t.Fatalf("expected Season 1 to show ep01.mkv and ep02.mkv, got dir=%q rows=%+v", m.peekCurDir, m.peekRows)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyBackspace}) // go back to SAO
	if m.peekCurDir != "SAO" || m.peekCur != 0 {
		t.Fatalf("expected Bksp to return to SAO with cursor on Season 1, got dir=%q cur=%d", m.peekCurDir, m.peekCur)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{' '}}) // mark entire Season 1 folder
	if len(m.peekSelected) != 2 {
		t.Fatalf("expected Space on Season 1 dir to mark 2 nested files, got %+v", m.peekSelected)
	}

	// 8. Tapping the mini progress bar jumps directly to TabTransfers (even with toast shown or modal open)!
	m.Update(tea.WindowSizeMsg{Width: 48, Height: 24})
	jActive, _ := m.addJob("stream", "↑ Stream Re-Zero")
	jActive.Tracker.SetTotalBytes(1000)
	jActive.Tracker.AddBytes(400)
	m.tab = TabBrowser
	m.statusMsg = "Aviso temporário"
	m.modal = ModalHelp
	rendered := ansi.Strip(m.View())
	miniRow := -1
	for idx, line := range strings.Split(rendered, "\n") {
		if strings.Contains(line, "⇅") && strings.Contains(line, "%") {
			miniRow = idx
			break
		}
	}
	if miniRow < 0 {
		t.Fatalf("expected mini progress bar rendered with toast & modal open:\n%s", rendered)
	}
	m.Update(tea.MouseMsg{X: 10, Y: miniRow, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	if m.tab != TabTransfers || m.modal != ModalNone {
		t.Fatalf("expected tapping progress bar at row %d to open TabTransfers and close modal, got tab=%d modal=%d", miniRow, m.tab, m.modal)
	}
}

func TestTransferQueueFIFOAndPriorityAndCancel(t *testing.T) {
	t.Setenv("ANICLI_CONFIG_DIR", t.TempDir())
	t.Setenv("ANICLI_DATA_DIR", t.TempDir())

	m := NewModel(context.Background())
	m.authLoading = false
	m.loggedIn = true
	m.tab = TabTransfers
	m.Update(tea.WindowSizeMsg{Width: 64, Height: 24})

	j1Started := make(chan struct{})
	j1Release := make(chan struct{})
	var mu sync.Mutex
	var execOrder []string
	var activeCount int
	var maxConcurrent int

	recordStart := func(name string) {
		mu.Lock()
		defer mu.Unlock()
		execOrder = append(execOrder, name)
		activeCount++
		if activeCount > maxConcurrent {
			maxConcurrent = activeCount
		}
	}
	recordDone := func() {
		mu.Lock()
		activeCount--
		mu.Unlock()
	}

	m.enqueueJob("stream", "↑ Stream Ep01", func(ctx context.Context, j *TransferJob) {
		recordStart("J1")
		defer recordDone()
		j.Tracker.SetTotalBytes(1000)
		j.Tracker.AddBytes(250)
		j.Tracker.SetStage(transfer.StageStreaming, "Transmitindo")
		close(j1Started)
		<-j1Release
		j.Tracker.SetStage(transfer.StageDone, "Concluído")
	})

	<-j1Started

	m.enqueueJob("download", "↓ Download Ep02", func(ctx context.Context, j *TransferJob) {
		recordStart("J2")
		defer recordDone()
		j.Tracker.SetStage(transfer.StageDone, "Concluído")
	})
	m.enqueueJob("upload", "↑ Upload Ep03", func(ctx context.Context, j *TransferJob) {
		recordStart("J3")
		defer recordDone()
		j.Tracker.SetStage(transfer.StageDone, "Concluído")
	})
	m.enqueueJob("restore", "↓ Restaurar Ep04", func(ctx context.Context, j *TransferJob) {
		recordStart("J4")
		defer recordDone()
		j.Tracker.SetStage(transfer.StageDone, "Concluído")
	})

	// While J1 runs, TabTransfers must show queued jobs as [Fila] and mini-bar must follow J1 +3!
	trView := ansi.Strip(m.View())
	if !strings.Contains(trView, "3 na fila") || !strings.Contains(trView, "[Fila]") {
		t.Fatalf("expected queue indicators in TabTransfers:\n%s", trView)
	}
	m.tab = TabBrowser
	miniOut := ansi.Strip(m.View())
	if !strings.Contains(miniOut, "Stream Ep01") || !strings.Contains(miniOut, "+3") {
		t.Fatalf("expected mini progress bar to show active J1 and +3 queued count:\n%s", miniOut)
	}
	m.tab = TabTransfers

	// m.jobs order is newest first: [0]=J4, [1]=J3, [2]=J2, [3]=J1.
	// Cancel queued J2 without interrupting running J1.
	m.transfCur = 2
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'x'}})
	if !m.jobs[2].Done || m.jobs[2].Tracker.Snapshot().Stage != transfer.StageCancelled {
		t.Fatalf("expected canceled queued J2 to mark Done + Cancelled immediately")
	}

	// Promote J4 ([0]) ahead of J3 using 'u'.
	m.transfCur = 0
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'u'}})

	// Release J1 so J4 -> J3 execute one after another.
	close(j1Release)

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		m.jobsMu.Lock()
		doneAll := !m.queueRunning && len(m.jobQueue) == 0 && m.jobs[0].Done && m.jobs[1].Done && m.jobs[3].Done
		m.jobsMu.Unlock()
		if doneAll {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	mu.Lock()
	gotOrder := strings.Join(execOrder, ",")
	gotMax := maxConcurrent
	mu.Unlock()
	if gotMax != 1 {
		t.Fatalf("expected strict sequential queue (maxConcurrent=1), got %d", gotMax)
	}
	if gotOrder != "J1,J4,J3" {
		t.Fatalf("expected execution order J1,J4,J3 after canceling J2 and promoting J4, got %q", gotOrder)
	}
}

func TestSelectionClearedAfterListStreamAndDownload(t *testing.T) {
	t.Setenv("ANICLI_CONFIG_DIR", t.TempDir())
	t.Setenv("ANICLI_DATA_DIR", t.TempDir())

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	m := NewModel(ctx)
	m.authLoading = false
	m.loggedIn = true
	m.tab = TabBrowser

	waitQueueIdle := func() {
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			m.jobsMu.Lock()
			idle := !m.queueRunning && len(m.jobQueue) == 0
			m.jobsMu.Unlock()
			if idle {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	defer waitQueueIdle()

	// 1. Saving selection to a list ('w') keeps selection on Esc/empty name,
	//    and clears m.selected once lists.Save succeeds.
	m.selected = map[string]bool{
		"Animes/Letra R/Re-Zero": true,
		"Animes/Letra L/Lain":    true,
	}
	m.selOriginList = "antiga"
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'w'}})
	if m.modal != ModalSaveList {
		t.Fatalf("expected 'w' to open ModalSaveList, got %d", m.modal)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if len(m.selected) != 2 {
		t.Fatalf("expected canceling ModalSaveList with Esc to preserve selection, got %d", len(m.selected))
	}
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'w'}})
	for _, r := range "minha-lista" {
		m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.modal != ModalNone || len(m.selected) != 0 || m.selOriginList != "" {
		t.Fatalf("expected successful save list to clear selection, got modal=%d len=%d origin=%q err=%v",
			m.modal, len(m.selected), m.selOriginList, m.statusMsg)
	}
	items, err := lists.Load(lists.ResolvePath("minha-lista"))
	if err != nil || len(items) != 2 {
		t.Fatalf("expected 2 saved items in minha-lista, got len=%d err=%v", len(items), err)
	}

	// 2. Both 'd' and 'D' open ModalDownload (prompting covers, OST, FFmpeg),
	//    preserving selection on Esc and clearing on Enter submit.
	m.tab = TabBrowser
	m.selected = map[string]bool{"Animes/Letra R/Re-Zero": true}
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'d'}})
	if m.modal != ModalDownload {
		t.Fatalf("expected 'd' to open ModalDownload prompting covers/OST/FFmpeg, got %d", m.modal)
	}
	dlOut := ansi.Strip(m.viewModal(60, 22))
	if !strings.Contains(dlOut, "Incluir capas") || !strings.Contains(dlOut, "Baixar OST junto") {
		t.Fatalf("expected 'd' ModalDownload to prompt for cover and OST:\n%s", dlOut)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if len(m.selected) != 1 || m.modal != ModalNone {
		t.Fatalf("expected Esc in 'd' ModalDownload to preserve selection, got len=%d modal=%d", len(m.selected), m.modal)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'d'}})
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.modal != ModalNone || len(m.selected) != 0 || m.tab != TabTransfers {
		t.Fatalf("expected submitting 'd' ModalDownload to clear selection and jump to TabTransfers, got modal=%d len=%d tab=%d",
			m.modal, len(m.selected), m.tab)
	}
	waitQueueIdle()

	m.tab = TabBrowser
	m.selected = map[string]bool{"Animes/Letra R/Re-Zero": true}
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'D'}})
	if m.modal != ModalDownload {
		t.Fatalf("expected 'D' to open ModalDownload, got %d", m.modal)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if len(m.selected) != 1 {
		t.Fatalf("expected Esc in ModalDownload to preserve selection, got %d", len(m.selected))
	}
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'D'}})
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.modal != ModalNone || len(m.selected) != 0 || m.tab != TabTransfers {
		t.Fatalf("expected submitting ModalDownload to clear selection and switch tab, got modal=%d len=%d tab=%d",
			m.modal, len(m.selected), m.tab)
	}
	waitQueueIdle()

	// 3. Stream modal ('s') preserves selection on Esc and validation error,
	//    and clears m.selected on successful submit.
	m.tab = TabBrowser
	m.selected = map[string]bool{"Animes/Letra L/Lain": true}
	m.settings.DefaultRemote = ""
	m.settings.DefaultPassword = "secret"
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'s'}})
	if m.modal != ModalStream {
		t.Fatalf("expected 's' to open ModalStream, got %d", m.modal)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if len(m.selected) != 1 {
		t.Fatalf("expected Esc in ModalStream to preserve selection, got %d", len(m.selected))
	}
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'s'}})
	// Validation failure (empty remote) must keep selection intact.
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.modal != ModalStream || len(m.selected) != 1 {
		t.Fatalf("expected failed ModalStream validation to preserve selection, got modal=%d len=%d", m.modal, len(m.selected))
	}
	m.streamRemoteIn.SetValue("gdrive:Animes")
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.modal != ModalNone || len(m.selected) != 0 || m.tab != TabTransfers {
		t.Fatalf("expected submitting ModalStream to clear selection, got modal=%d len=%d tab=%d (%s)",
			m.modal, len(m.selected), m.tab, m.statusMsg)
	}
	waitQueueIdle()

	// 4. Acting on Selection Manager ('e') clears selection, while downloading a saved list
	//    preview directly in TabLists leaves unrelated m.selected intact.
	m.tab = TabLists
	m.listPreview = []string{"Animes/Letra B/Bleach"}
	m.selected = map[string]bool{"Animes/Letra R/Re-Zero": true}
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'d'}})
	if m.modal != ModalDownload {
		t.Fatalf("expected 'd' in TabLists to open ModalDownload, got %d", m.modal)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if len(m.selected) != 1 || m.tab != TabTransfers {
		t.Fatalf("expected direct TabLists download not to wipe unrelated selection, got len=%d tab=%d", len(m.selected), m.tab)
	}
	waitQueueIdle()

	m.tab = TabLists
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'n'}})
	for _, r := range "outra-lista" {
		m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if len(m.selected) != 0 {
		t.Fatalf("expected TabLists 'n' save from selection to clear selection, got %d", len(m.selected))
	}

	m.tab = TabBrowser
	m.selected = map[string]bool{"Animes/Letra R/Re-Zero": true}
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'e'}})
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'d'}})
	if m.modal != ModalDownload {
		t.Fatalf("expected 'd' in ModalSelection to open ModalDownload, got %d", m.modal)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.modal != ModalNone || len(m.selected) != 0 || m.tab != TabTransfers {
		t.Fatalf("expected download from ModalSelection to clear selection, got modal=%d len=%d tab=%d",
			m.modal, len(m.selected), m.tab)
	}
	waitQueueIdle()
}

func TestSkipCodecsModalSelectionAndPersistence(t *testing.T) {
	t.Setenv("ANICLI_CONFIG_DIR", t.TempDir())
	t.Setenv("ANICLI_DATA_DIR", t.TempDir())

	m := NewModel(context.Background())
	m.authLoading = false
	m.loggedIn = true
	m.tab = TabSettings

	// 1. Open Skip Codecs modal from Settings ('8Cfg') on ffmpeg_skip_codecs row.
	rows := m.configRows()
	skipIdx := -1
	for i, r := range rows {
		if r.key == "ffmpeg_skip_codecs" {
			skipIdx = i
			break
		}
	}
	if skipIdx < 0 {
		t.Fatalf("expected ffmpeg_skip_codecs row in configRows")
	}
	m.cfgCur = skipIdx
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.modal != ModalSkipCodecs || m.skipReturnModal != ModalNone {
		t.Fatalf("expected ModalSkipCodecs from settings, got modal=%d return=%d", m.modal, m.skipReturnModal)
	}

	// Row 0 = Same target, toggle it OFF, then mark AV1 (2), AV2 (3), H.266 (4).
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{' '}})
	for _, target := range []string{"AV1", "AV2", "H.266"} {
		for i, c := range m.skipModalOrder {
			if c == target {
				m.skipModalCur = 1 + i
				m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{' '}})
				break
			}
		}
	}
	// Add a custom codec via '+'.
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'+'}})
	for _, r := range "prores" {
		m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEnter}) // confirms custom add
	m.Update(tea.KeyMsg{Type: tea.KeyEnter}) // saves modal -> settings
	if m.modal != ModalNone || m.settings.FFmpegSkipSameCodec {
		t.Fatalf("expected saved skip settings (skipSame=false), got modal=%d skipSame=%v", m.modal, m.settings.FFmpegSkipSameCodec)
	}
	loaded, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	gotJoined := strings.Join(loaded.FFmpegSkipCodecs, ",")
	if gotJoined != "AV1,AV2,H.266,ProRes" || loaded.FFmpegSkipSameCodec {
		t.Fatalf("expected persisted skip codecs AV1,AV2,H.266,ProRes and skipSame=false, got (%v, %v)", loaded.FFmpegSkipCodecs, loaded.FFmpegSkipSameCodec)
	}

	// 2. Per-modal customization inside ModalDownload preserves parent modal on Esc/Enter.
	m.openDownloadModal([]string{"Animes/Letra R/Re-Zero"})
	m.dlFocus = 4
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{' '}})
	if m.modal != ModalSkipCodecs || m.skipReturnModal != ModalDownload {
		t.Fatalf("expected ModalSkipCodecs nested from ModalDownload, got modal=%d return=%d", m.modal, m.skipReturnModal)
	}
	// Clear extra and toggle Same back ON, then press Esc -> should discard changes!
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'c'}})
	m.skipModalCur = 0
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{' '}})
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if m.modal != ModalDownload || len(m.dlSkipCodecs) != 4 || m.dlSkipSame {
		t.Fatalf("expected Esc to return to ModalDownload discarding edits, got modal=%d same=%v extra=%v", m.modal, m.dlSkipSame, m.dlSkipCodecs)
	}
	// Re-open, clear extra + enable Same, press Enter -> applies to ModalDownload only!
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{' '}})
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'c'}})
	m.skipModalCur = 0
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{' '}})
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.modal != ModalDownload || !m.dlSkipSame || len(m.dlSkipCodecs) != 0 {
		t.Fatalf("expected Enter to apply to ModalDownload, got modal=%d same=%v extra=%v", m.modal, m.dlSkipSame, m.dlSkipCodecs)
	}
	// Global settings remain untouched!
	if m.settings.FFmpegSkipSameCodec || len(m.settings.FFmpegSkipCodecs) != 4 {
		t.Fatalf("expected per-modal download skip change not to mutate global settings")
	}

	// 3. Nested Skip Codecs picker from ModalStream preserves parent modal cleanly.
	m.openStreamModal([]string{"Animes/Letra R/Re-Zero"}, false)
	m.streamFocus = 6
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{' '}})
	if m.modal != ModalSkipCodecs || m.skipReturnModal != ModalStream {
		t.Fatalf("expected ModalSkipCodecs from ModalStream, got modal=%d return=%d", m.modal, m.skipReturnModal)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'c'}})
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.modal != ModalStream || len(m.streamSkipCodecs) != 0 {
		t.Fatalf("expected ModalStream updated cleanly, got modal=%d extra=%v", m.modal, m.streamSkipCodecs)
	}
}

func TestMixedSelectionLocalPeekAnitsuAndListImportExport(t *testing.T) {
	cfgDir := t.TempDir()
	dataDir := t.TempDir()
	localDir := t.TempDir()
	t.Setenv("ANICLI_CONFIG_DIR", cfgDir)
	t.Setenv("ANICLI_DATA_DIR", dataDir)

	localSub := filepath.Join(localDir, "Re-Zero Bonus")
	if err := os.MkdirAll(localSub, 0o755); err != nil {
		t.Fatal(err)
	}
	localFile := filepath.Join(localDir, "OVA.mkv")
	if err := os.WriteFile(localFile, []byte("ova-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}

	m := NewModel(context.Background())
	m.authLoading = false
	m.loggedIn = true
	m.settings.DownloadDir = localDir

	// 1. Browse & select Anitsu item in TabBrowser.
	m.selected["Animes/Letra R/Re-Zero"] = true

	// 2. Peek remote archive and push marked partial into shared m.selected via '+' / 's'.
	m.tab = TabRemote
	m.peekTarget = "gdrive:Animes/Letra R/Re-Zero.tar.enc"
	m.peekName = "Re-Zero.tar.enc"
	m.peekIndex = &archive.ArchiveIndex{
		Target: m.peekTarget,
		Name:   m.peekName,
		Entries: []crypto.TarEntryMeta{
			{Path: "Re-Zero/ep12.mkv", Size: 100},
		},
	}
	m.peekSelected = map[string]bool{"Re-Zero/ep12.mkv": true}
	m.peekCurDir = ""
	m.rebuildPeekRows()
	m.modal = ModalRemotePeek
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'+'}})
	if !m.selected["remote:gdrive:Animes/Letra R/Re-Zero.tar.enc|Re-Zero/ep12.mkv"] {
		t.Fatalf("expected '+' in Peek to add remote partial to shared selection, got %+v", m.selected)
	}
	m.modal = ModalNone

	// 3. Switch to TabLocal via 'U' shortcut, select local file with Space, navigate & combine!
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'U'}})
	if m.tab != TabLocal || m.localDir != localDir {
		t.Fatalf("expected 'U' to activate TabLocal in DownloadDir %q, got tab=%d dir=%q", localDir, m.tab, m.localDir)
	}
	// Entries are sorted Dirs first ([0]=Re-Zero Bonus, [1]=OVA.mkv).
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'j'}})
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{' '}})
	wantLocalSel := "local:" + localFile
	if !m.selected[wantLocalSel] || len(m.selected) != 3 {
		t.Fatalf("expected 3 mixed items selected (Anitsu + Remote partial + Local), got %+v", m.selected)
	}

	// 4. Open Selection Manager ('e') -> renders all 3 source badges cleanly & opens ModalSaveList -> Export & Import!
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'e'}})
	selView := ansi.Strip(m.View())
	for _, tok := range []string{"Misto:", "[Anitsu]", "[Rem]", "[Local]"} {
		if !strings.Contains(selView, tok) {
			t.Fatalf("expected Selection modal to show %q:\n%s", tok, selView)
		}
	}
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'w'}})
	for _, r := range "combinada" {
		m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if len(m.selected) != 0 {
		t.Fatalf("expected saving mixed list to clear selection, got %+v", m.selected)
	}

	// Export via TabLists ('E') and re-import via TabLists ('i').
	saved, err := lists.ListSaved()
	if err != nil || len(saved) != 1 {
		t.Fatalf("expected 1 saved list, got %+v (%v)", saved, err)
	}
	m.savedLists = saved
	m.listCur = 0
	m.tab = TabLists
	expPath := filepath.Join(localDir, "exported_mix.txt")
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'E'}})
	if m.modal != ModalExportList {
		t.Fatalf("expected 'E' on TabLists to open ModalExportList, got %d", m.modal)
	}
	m.exportDestIn.SetValue(expPath)
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.modal != ModalNone {
		t.Fatalf("expected ModalExportList submit to close modal: %s", m.statusMsg)
	}

	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'i'}})
	if m.modal != ModalImportList {
		t.Fatalf("expected 'i' on TabLists to open ModalImportList, got %d", m.modal)
	}
	m.importSrcIn.SetValue(expPath)
	m.importNameIn.SetValue("reimportada")
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.modal != ModalNone {
		t.Fatalf("expected ModalImportList submit to close modal: %s", m.statusMsg)
	}
	reloaded, err := lists.Load("reimportada")
	if err != nil || len(reloaded) != 3 {
		t.Fatalf("expected 3 items in reimportada, got (%v, %v)", reloaded, err)
	}
}

func TestAppSyncModalShortcutsAndNarrowView(t *testing.T) {
	t.Setenv("ANICLI_CONFIG_DIR", t.TempDir())
	t.Setenv("ANICLI_DATA_DIR", t.TempDir())
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())

	m := NewModel(context.Background())
	m.authLoading = false
	m.loggedIn = false
	m.Update(tea.WindowSizeMsg{Width: 36, Height: 20}) // 9:20 narrow terminal

	// 1. From login screen on fresh device, 'Y' opens ModalAppSync defaulted to Pull ↓.
	loginView := ansi.Strip(m.View())
	if !strings.Contains(loginView, "Sync") {
		t.Fatalf("expected login view to hint encrypted Sync shortcut:\n%s", loginView)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'Y'}})
	if m.modal != ModalAppSync || m.syncModeIdx != 2 {
		t.Fatalf("expected 'Y' on login screen to open ModalAppSync in Pull mode (2), got modal=%d mode=%d", m.modal, m.syncModeIdx)
	}
	viewNarrow := ansi.Strip(m.View())
	if !strings.Contains(viewNarrow, "Sync Criptografado") || !strings.Contains(viewNarrow, "Pull") {
		t.Fatalf("expected narrow ModalAppSync render cleanly:\n%s", viewNarrow)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if m.modal != ModalNone {
		t.Fatalf("expected Esc to close ModalAppSync")
	}

	// 2. When logged in, TabLists 'y' and global 'Y' open ModalAppSync defaulted to Merge 3-vias.
	m.loggedIn = true
	m.tab = TabLists
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'y'}})
	if m.modal != ModalAppSync || m.syncModeIdx != 0 {
		t.Fatalf("expected 'y' in TabLists to open ModalAppSync in Merge mode (0), got modal=%d mode=%d", m.modal, m.syncModeIdx)
	}
	m.syncFocus = 2
	m.syncAppSyncFocus()
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{' '}}) // cycle Merge -> Push
	if m.syncModeIdx != 1 {
		t.Fatalf("expected Space on Mode row to cycle to Push (1), got %d", m.syncModeIdx)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyDown}) // move to Listas checkbox
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{' '}})
	if m.syncLists {
		t.Fatalf("expected Space to toggle syncLists=false")
	}
	viewWide := ansi.Strip(m.View())
	if !strings.Contains(viewWide, "Push") {
		t.Fatalf("expected wide render to show Push mode:\n%s", viewWide)
	}
}

func TestNyaaSearchPeekSelectionAndNarrowView(t *testing.T) {
	t.Setenv("ANICLI_CONFIG_DIR", t.TempDir())
	t.Setenv("ANICLI_DATA_DIR", t.TempDir())
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())

	m := NewModel(context.Background())
	m.authLoading = false
	m.loggedIn = true
	m.Update(tea.WindowSizeMsg{Width: 36, Height: 20}) // 9:20 narrow terminal

	// 1. Global 'N' opens TabSearch directly in Nyaa source mode cleanly without adding a 10th top tab.
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'N'}})
	if m.tab != TabSearch || m.searchSource != 1 || !m.gSearchFocused {
		t.Fatalf("expected 'N' to open TabSearch in Nyaa mode focused, got tab=%d src=%d foc=%v", m.tab, m.searchSource, m.gSearchFocused)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEsc}) // unfocus search input

	// Inject search results and verify narrow 9:20 rendering, selection toggle, and Nyaa file-tree Peek.
	m.nyaaSeq = 1
	m.nyaaLoading = true
	m.Update(msgNyaaSearchDone{
		seq: 1,
		result: nyaa.SearchResult{
			Page:        1,
			HasNextPage: true,
			Items: []nyaa.TorrentItem{
				{
					ID:        "1890001",
					Title:     "[SubsPlease] Sousou no Frieren (01-28) [1080p]",
					ViewURL:   "https://nyaa.si/view/1890001",
					SizeText:  "14.2 GiB",
					SizeBytes: 14 << 30,
					Seeders:   180,
					Leechers:  9,
					Trusted:   true,
				},
			},
		},
	})
	narrowView := ansi.Strip(m.View())
	if !strings.Contains(narrowView, "Nyaa:") || !strings.Contains(narrowView, "Frieren") || !strings.Contains(narrowView, "14.2 GiB") {
		t.Fatalf("expected narrow Nyaa view to render search row:\n%s", narrowView)
	}

	// Press Space to mark whole torrent in shared selection.
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{' '}})
	wantWhole := "nyaa:https://nyaa.si/view/1890001"
	if !m.selected[wantWhole] {
		t.Fatalf("expected Space on Nyaa row to select %q, got %+v", wantWhole, m.selected)
	}
	m.clearSelection()

	// Open Nyaa Peek via msgNyaaPeekDone, drill down, mark single episode, '+' adds partial to selection.
	m.peekSeq = 1
	m.peekIsTorrent = true
	m.nyaaPeekSource = "https://nyaa.si/view/1890001"
	m.peekTarget = wantWhole
	m.peekName = "[SubsPlease] Sousou no Frieren"
	m.peekLoading = true
	m.peekSelected = make(map[string]bool)
	m.modal = ModalRemotePeek
	m.Update(msgNyaaPeekDone{
		seq:    1,
		source: "https://nyaa.si/view/1890001",
		meta: nyaa.TorrentMeta{
			Title:       "[SubsPlease] Sousou no Frieren",
			TotalSize:   2048,
			IsMultiFile: true,
			Files: []nyaa.FileEntry{
				{Index: 0, Path: "[SubsPlease] Sousou no Frieren/Season 1/ep01.mkv", Size: 1024},
				{Index: 1, Path: "[SubsPlease] Sousou no Frieren/Season 1/ep02.mkv", Size: 1024},
			},
		},
	})
	if m.peekIndex == nil || len(m.peekRows) != 1 || !m.peekRows[0].IsDir {
		t.Fatalf("expected Nyaa Peek root dir row, got %+v", m.peekRows)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEnter}) // enter [SubsPlease] ...
	m.Update(tea.KeyMsg{Type: tea.KeyEnter}) // enter Season 1
	if len(m.peekRows) != 2 || m.peekRows[0].Label != "ep01.mkv" {
		t.Fatalf("expected ep01.mkv & ep02.mkv inside Season 1, got %+v", m.peekRows)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{' '}}) // mark ep01.mkv
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'+'}}) // add partial to shared selection
	wantPart := "nyaa:https://nyaa.si/view/1890001|[SubsPlease] Sousou no Frieren/Season 1/ep01.mkv"
	if !m.selected[wantPart] {
		t.Fatalf("expected '+' in Nyaa Peek to add %q, got %+v", wantPart, m.selected)
	}
	m.modal = ModalNone

	// Selection modal displays [Nyaa] badge and 's' shows stage-first toggle in ModalStream!
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'e'}})
	selView := ansi.Strip(m.View())
	if !strings.Contains(selView, "1 Nyaa") || !strings.Contains(selView, "[Nyaa]") {
		t.Fatalf("expected Selection modal to show [Nyaa] count/badge:\n%s", selView)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'s'}})
	if m.modal != ModalStream || !m.streamHasNyaa {
		t.Fatalf("expected 's' on Nyaa selection to open ModalStream with streamHasNyaa=true, got modal=%d flag=%v", m.modal, m.streamHasNyaa)
	}
	// On compact 36x20 height, Shift+Tab focuses the bottom Nyaa stage-first toggle and scrolls it cleanly into view.
	m.Update(tea.KeyMsg{Type: tea.KeyShiftTab})
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{' '}})
	if !m.streamStageFirst {
		t.Fatalf("expected Shift+Tab + Space in ModalStream to toggle streamStageFirst=true")
	}
	streamView := ansi.Strip(m.View())
	if !strings.Contains(streamView, "Baixar Nyaa") {
		t.Fatalf("expected ModalStream with Nyaa item to render stage-first option after scrolling to focus:\n%s", streamView)
	}
}

func TestMALSpecificListsNavigationAndRestoreReencodeModal(t *testing.T) {
	t.Setenv("ANICLI_CONFIG_DIR", t.TempDir())
	t.Setenv("ANICLI_DATA_DIR", t.TempDir())
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())

	m := NewModel(context.Background())
	m.loggedIn = true
	m.malConnected = true
	m.malUser = "akron"
	m.catAll = []catalog.Entry{
		{ID: 1, MALID: 31240, Name: "Re-Zero", Path: "Animes/Letra R", Title: "Re:Zero"},
	}
	m.malRaw = []mal.UserAnimeItem{
		{Node: mal.AnimeNode{ID: 31240, Title: "Re:Zero", NumEpisodes: 25}, ListStatus: mal.ListStatus{Status: mal.StatusWatching, NumEpisodesWatched: 12, Score: 9}},
		{Node: mal.AnimeNode{ID: 52991, Title: "Sousou no Frieren", NumEpisodes: 28}, ListStatus: mal.ListStatus{Status: mal.StatusPlanToWatch}},
		{Node: mal.AnimeNode{ID: 5114, Title: "FMAB", NumEpisodes: 64}, ListStatus: mal.ListStatus{Status: mal.StatusCompleted, Score: 10}},
		{Node: mal.AnimeNode{ID: 100, Title: "Paused Show"}, ListStatus: mal.ListStatus{Status: mal.StatusOnHold}},
		{Node: mal.AnimeNode{ID: 200, Title: "Dropped Show"}, ListStatus: mal.ListStatus{Status: mal.StatusDropped}},
	}
	m.rematchMAL()
	m.tab = TabMAL

	for _, dim := range [][2]int{{36, 20}, {120, 38}} {
		m.Update(tea.WindowSizeMsg{Width: dim[0], Height: dim[1]})
		out := ansi.Strip(m.View())
		if dim[0] >= 72 && !strings.Contains(out, "a:Assist(1)") {
			t.Errorf("expected desktop TabMAL pill bar with counts, got:\n%s", out)
		}
		if dim[0] < 46 && !strings.Contains(out, "A:1") {
			t.Errorf("expected narrow 9:20 TabMAL pill bar with compact counts, got:\n%s", out)
		}
		if gotLines := len(strings.Split(out, "\n")); gotLines > dim[1] {
			t.Errorf("TabMAL %dx%d height overflow: %d > %d", dim[0], dim[1], gotLines, dim[1])
		}
	}

	// Direct list jump keys: a (watching), p (plan_to_watch), C (completed), h (on_hold), x (dropped), t (all)
	checks := []struct {
		key      rune
		wantStat string
		wantTit  string
	}{
		{'a', mal.StatusWatching, "Re:Zero"},
		{'p', mal.StatusPlanToWatch, "Sousou no Frieren"},
		{'C', mal.StatusCompleted, "FMAB"},
		{'h', mal.StatusOnHold, "Paused Show"},
		{'x', mal.StatusDropped, "Dropped Show"},
	}
	for _, tc := range checks {
		m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{tc.key}})
		if m.malStatusFilter != tc.wantStat || len(m.malVis) != 1 || m.malVis[0].Item.Node.Title != tc.wantTit {
			t.Fatalf("key %q: got status=%q vis=%+v, want status=%q title=%q",
				tc.key, m.malStatusFilter, m.malVis, tc.wantStat, tc.wantTit)
		}
	}
	// Back to Todos ('t') and cycle sort ('S')
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'t'}})
	if m.malStatusFilter != mal.StatusAll || len(m.malVis) != 5 {
		t.Fatalf("expected 't' to restore Todos with 5 items, got status=%q len=%d", m.malStatusFilter, len(m.malVis))
	}
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'S'}}) // Available first
	if !m.malVis[0].AvailableInAnitsu() || m.malVis[0].Item.Node.Title != "Re:Zero" {
		t.Fatalf("expected 'S' sort AvailableFirst to put Re:Zero first, got %+v", m.malVis[0].Item.Node.Title)
	}

	// Mouse click on pill row 4 clicks "Assistindo" pill in narrow 36x20 too!
	m.Update(tea.WindowSizeMsg{Width: 36, Height: 20})
	pills := m.computeMALStatusPills(36)
	var watchPill *malStatusPillSlot
	for i := range pills {
		if pills[i].status == mal.StatusWatching {
			watchPill = &pills[i]
			break
		}
	}
	if watchPill == nil {
		t.Fatalf("expected Assistindo pill to fit on 36-col screen, got %+v", pills)
	}
	// Locate the pill row from the rendered frame instead of hard-coding it.
	_ = m.View()
	pillY := m.frame.bodyY + m.frame.pillsRow
	if m.frame.pillsRow < 0 || !strings.Contains(strings.Split(ansi.Strip(m.View()), "\n")[pillY], "A:1") {
		t.Fatalf("expected MAL pill row recorded in frame zones, got row %d", m.frame.pillsRow)
	}
	m.Update(tea.MouseMsg{X: watchPill.start, Y: pillY, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
	if m.malStatusFilter != mal.StatusWatching {
		t.Fatalf("expected clicking pill at x=%d to select watching, got %q", watchPill.start, m.malStatusFilter)
	}

	// Verify ModalRemoteRestore shows FFmpeg + SkipCodecs + HTTP input options cleanly at 36x20!
	m.openRemoteRestoreModal(":local:/tmp/Show.tar.enc", "Show.tar.enc", 4096, nil, []string{"Show/ep01.mkv"}, false)
	// Navigate to Re-enc toggle (idx 3) and toggle it on
	m.Update(tea.KeyMsg{Type: tea.KeyTab})
	m.Update(tea.KeyMsg{Type: tea.KeyTab})
	m.Update(tea.KeyMsg{Type: tea.KeyTab})
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{' '}})
	if !m.restoreReencode {
		t.Fatalf("expected Tab x3 + Space in ModalRemoteRestore to toggle restoreReencode=true")
	}
	rrv := ansi.Strip(m.View())
	if !strings.Contains(rrv, "Entrada HTTP") || !strings.Contains(rrv, "Re-enc FFmpeg") {
		t.Fatalf("expected ModalRemoteRestore to show FFmpeg & HTTP input toggles:\n%s", rrv)
	}
}

func TestFullTitlesAndFilenamesVisibleAcrossNyaaPeekSelectionAndDetails(t *testing.T) {
	t.Setenv("ANICLI_CONFIG_DIR", t.TempDir())
	t.Setenv("ANICLI_DATA_DIR", t.TempDir())
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())

	longTitle := "[Judas] Sousou no Frieren (Frieren Beyond Journey's End) (Season 1) [1080p][HEVC x265 10bit][Multi-Subs][BatchCompleteTag]"
	longFile := "[Judas] Sousou no Frieren - Special Episode 28 Finale END [1080p][HEVC x265 10bit][ABCD9988].mkv"

	m := NewModel(context.Background())
	m.loggedIn = true
	m.tab = TabSearch
	m.searchSource = 1
	m.gSearchFocused = false
	m.nyaaItems = []nyaa.TorrentItem{
		{
			Title:    longTitle,
			ViewURL:  "https://nyaa.si/view/1999999",
			Magnet:   "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567",
			SizeText: "9.8 GiB",
			Seeders:  88,
			Leechers: 4,
			Trusted:  true,
		},
	}

	// Narrow 9:20 terminal (36x20 height < 22!) must show the full end of longTitle in bottom preview!
	m.Update(tea.WindowSizeMsg{Width: 36, Height: 20})
	narrowOut := ansi.Strip(m.View())
	if !strings.Contains(narrowOut, "BatchCompleteTag]") {
		t.Fatalf("expected 36x20 Nyaa preview to show untruncated end of release title:\n%s", narrowOut)
	}
	if gotLines := len(strings.Split(narrowOut, "\n")); gotLines > 20 {
		t.Fatalf("36x20 Nyaa view height overflow: %d > 20", gotLines)
	}

	// Desktop Nyaa list must also show full release title cleanly.
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	wideOut := ansi.Strip(m.View())
	if !strings.Contains(wideOut, "BatchCompleteTag]") {
		t.Fatalf("expected 100x30 Nyaa view to show full release title:\n%s", wideOut)
	}

	// Press 'I' in Nyaa Search -> opens ModalDetails with full untruncated info, Esc closes cleanly.
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'I'}})
	if m.modal != ModalDetails {
		t.Fatalf("expected 'I' to open ModalDetails, got modal=%d", m.modal)
	}
	detOut := ansi.Strip(m.View())
	if !strings.Contains(detOut, "BatchCompleteTag]") || !strings.Contains(detOut, "1999999") {
		t.Fatalf("expected ModalDetails to contain full title and URL:\n%s", detOut)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if m.modal != ModalNone {
		t.Fatalf("expected Esc from ModalDetails to return to ModalNone, got modal=%d", m.modal)
	}

	// Inside ModalRemotePeek (Nyaa), focused file must wrap completely on narrow screen, and 'I' opens details returning to Peek!
	m.Update(tea.WindowSizeMsg{Width: 36, Height: 20})
	m.peekSeq = 2
	m.peekIsTorrent = true
	m.nyaaPeekSource = "https://nyaa.si/view/1999999"
	m.peekName = longTitle
	m.peekSelected = make(map[string]bool)
	m.modal = ModalRemotePeek
	m.Update(msgNyaaPeekDone{
		seq:    2,
		source: m.nyaaPeekSource,
		meta: nyaa.TorrentMeta{
			Title: longTitle,
			Files: []nyaa.FileEntry{
				{Index: 0, Path: longFile, Size: 512 << 20},
			},
		},
	})
	peekOut := ansi.Strip(m.View())
	if !strings.Contains(peekOut, "[ABCD9988].mkv") {
		t.Fatalf("expected ModalRemotePeek to wrap focused long filename cleanly without truncation:\n%s", peekOut)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'I'}})
	if m.modal != ModalDetails || m.detailsReturnModal != ModalRemotePeek {
		t.Fatalf("expected 'I' inside ModalRemotePeek to open ModalDetails with returnModal=Peek")
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if m.modal != ModalRemotePeek {
		t.Fatalf("expected Esc from Peek ModalDetails to restore ModalRemotePeek, got %d", m.modal)
	}
	m.modal = ModalNone

	// Inside ModalSelection, focused item wraps completely!
	tgt := "nyaa:https://nyaa.si/view/1999999"
	m.cacheNyaaTitle(tgt, longTitle)
	m.toggleSelected(tgt)
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'e'}})
	selOut := ansi.Strip(m.View())
	if !strings.Contains(selOut, "BatchCompleteTag]") {
		t.Fatalf("expected ModalSelection focused item to display untruncated title:\n%s", selOut)
	}
}

func TestQuitAndShutdownCancelJobsAndWaitForQueueCleanup(t *testing.T) {
	m := NewModel(context.Background())
	m.loggedIn = true

	started := make(chan struct{})
	var cleaned atomic.Bool
	m.enqueueJob("download", "Torrent Cleanup Test", func(jctx context.Context, _ *TransferJob) {
		close(started)
		<-jctx.Done()
		time.Sleep(35 * time.Millisecond)
		cleaned.Store(true)
	})

	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for queued job to start")
	}

	// With a transfer running, 'q' must ask first instead of killing it.
	_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'q'}})
	if cmdQuits(cmd) {
		t.Fatalf("expected 'q' with an active transfer to ask for confirmation, not quit")
	}
	if m.modal != ModalConfirm {
		t.Fatalf("expected quit confirmation modal, got modal=%d", m.modal)
	}
	// 'n' keeps the app (and the transfer) alive.
	_, cmd = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'n'}})
	if cmdQuits(cmd) || m.modal != ModalNone {
		t.Fatalf("expected 'n' to dismiss the quit prompt, got modal=%d", m.modal)
	}
	// 'q' then 'S' (Sim) quits.
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'q'}})
	_, cmd = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'S'}})
	if !cmdQuits(cmd) {
		t.Fatalf("expected confirming the quit prompt to return tea.Quit")
	}

	m.shutdown(2 * time.Second)
	if !cleaned.Load() {
		t.Fatalf("expected shutdown to wait for active transfer/torrent cleanup after 'q'")
	}
}

func TestSelectionModalSetDestinationWithTabSuggestions(t *testing.T) {
	m := NewModel(context.Background())
	m.loggedIn = true
	anitsuSeries := "Animes/Letra N/No Game No Life/[2014] No Game No Life/[Anitsu] No Game No Life [BD 1080p x265 FLAC] [DUAL]"
	anitsuMovie := "Animes/Letra N/No Game No Life/[2017] No Game No Life - Zero/[Anitsu] No Game No Life Zero [BD 1080p x265 Opus] [DUAL][D92C8EC5].mkv"
	remoteExtras := "remote:gdrive:Animes/Letra N/NGNL_Extras.tar.enc|Extras"

	m.selected = map[string]bool{
		anitsuSeries: true,
		anitsuMovie:  true,
		remoteExtras: true,
	}

	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'e'}})
	if m.modal != ModalSelection {
		t.Fatalf("expected ModalSelection, got %d", m.modal)
	}

	// Highlight remoteExtras inside sorted selectedList().
	items := m.selectedList()
	remIdx := -1
	for i, it := range items {
		if it == remoteExtras {
			remIdx = i
			break
		}
	}
	if remIdx < 0 {
		t.Fatalf("remoteExtras missing from selectedList()")
	}
	m.selCur = remIdx

	// Verify narrow 48x24 selection list has no redundant "[Anitsu] [Anitsu]" and stays within box width.
	m.Update(tea.WindowSizeMsg{Width: 48, Height: 24})
	listOut := ansi.Strip(m.View())
	if strings.Contains(listOut, "[Anitsu] [Anitsu]") {
		t.Fatalf("expected redundant [Anitsu] prefix suppressed in ModalSelection:\n%s", listOut)
	}
	for li, ln := range strings.Split(listOut, "\n") {
		if runewidth.StringWidth(ln) > 48 {
			t.Fatalf("ModalSelection narrow line %d exceeded width 48 (%d cols): %q", li, runewidth.StringWidth(ln), ln)
		}
	}

	// Press 'm' -> enters dedicated Destination Editor showing wrapped full destination and suggestions cleanly on 48x24.
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'m'}})
	if !m.selDestMode {
		t.Fatalf("expected 'm' to enter selDestMode")
	}
	wantFirst := "No Game No Life/[2014] No Game No Life/[Anitsu] No Game No Life [BD 1080p x265 FLAC] [DUAL]/Extras"
	if m.selDestIn.Value() != wantFirst {
		t.Fatalf("expected prefilled destination %q, got %q (suggs=%v)", wantFirst, m.selDestIn.Value(), m.selDestSugg)
	}

	destOut := ansi.Strip(m.View())
	t.Logf("48x24 Selection Destination Editor snapshot:\n%s", destOut)
	for li, ln := range strings.Split(destOut, "\n") {
		if runewidth.StringWidth(ln) > 48 {
			t.Fatalf("selDestMode narrow line %d exceeded width 48 (%d cols): %q", li, runewidth.StringWidth(ln), ln)
		}
	}
	flat := strings.ReplaceAll(strings.Join(strings.Fields(destOut), ""), "│", "")
	if !strings.Contains(flat, strings.ReplaceAll(wantFirst, " ", "")) {
		t.Fatalf("expected full wrapped destination path in selDestMode:\n%s", destOut)
	}

	// Cycling Tab moves to next suggestion, Shift+Tab moves back to first.
	if len(m.selDestSugg) > 1 {
		m.Update(tea.KeyMsg{Type: tea.KeyTab})
		if m.selDestIn.Value() == wantFirst {
			t.Fatalf("expected Tab to cycle to another destination suggestion")
		}
		m.Update(tea.KeyMsg{Type: tea.KeyShiftTab})
		if m.selDestIn.Value() != wantFirst {
			t.Fatalf("expected Shift+Tab back to %q, got %q", wantFirst, m.selDestIn.Value())
		}
	}

	// Enter applies the override directly in m.selected and displays green destination indicator.
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.selDestMode {
		t.Fatalf("expected Enter to exit selDestMode")
	}
	wantUpdated := remoteExtras + " => " + wantFirst
	if !m.selected[wantUpdated] || m.selected[remoteExtras] {
		t.Fatalf("expected m.selected updated to %q, got %+v", wantUpdated, m.selected)
	}

	// Inspecting remote item in ModalSelection opens ModalInspect and Esc returns cleanly to ModalSelection.
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'i'}})
	if m.modal != ModalInspect || m.inspectReturnModal != ModalSelection || m.inspectTarget != wantUpdated {
		t.Fatalf("expected 'i' in ModalSelection to inspect %q returning to ModalSelection, got modal=%d ret=%d target=%q",
			wantUpdated, m.modal, m.inspectReturnModal, m.inspectTarget)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if m.modal != ModalSelection {
		t.Fatalf("expected Esc from ModalInspect to return to ModalSelection, got %d", m.modal)
	}

	// Clearing destination input restores default unmapped target.
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'m'}})
	m.selDestIn.SetValue("")
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if !m.selected[remoteExtras] || m.selected[wantUpdated] {
		t.Fatalf("expected empty Enter to restore default target %q, got %+v", remoteExtras, m.selected)
	}

	// Inside ModalRemotePeek, pressing 'i' inspects focused entry and returns to ModalRemotePeek on 'i'/Esc.
	m.modal = ModalRemotePeek
	m.peekIsTorrent = false
	m.peekTarget = "gdrive:Animes/Letra N/NGNL_Extras.tar.enc"
	m.peekIndex = &archive.ArchiveIndex{
		Target:  m.peekTarget,
		Entries: []crypto.TarEntryMeta{{Path: "Extras/NCOP.mkv", Size: 1024}},
	}
	m.peekRows = []peekRow{{Path: "Extras/NCOP.mkv", Label: "NCOP.mkv", Size: 1024}}
	m.peekCur = 0
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'i'}})
	wantPeekTarget := paths.FormatRemotePartialTarget(m.peekTarget, "Extras/NCOP.mkv")
	if m.modal != ModalInspect || m.inspectReturnModal != ModalRemotePeek || m.inspectTarget != wantPeekTarget {
		t.Fatalf("expected 'i' in ModalRemotePeek to open ModalInspect for %q returning to Peek, got modal=%d ret=%d target=%q",
			wantPeekTarget, m.modal, m.inspectReturnModal, m.inspectTarget)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'i'}})
	if m.modal != ModalRemotePeek {
		t.Fatalf("expected 'i' from ModalInspect to restore ModalRemotePeek, got %d", m.modal)
	}
}

func TestInspectModalNarrowNoRightTruncation(t *testing.T) {
	t.Setenv("ANICLI_CONFIG_DIR", t.TempDir())
	t.Setenv("ANICLI_DATA_DIR", t.TempDir())

	m := NewModel(context.Background())
	m.authLoading = false
	m.loggedIn = true

	sampleInfo := inspect.VideoInfo{
		Target:            "[Anitsu] Overlord - 01 [BD 1080p x265 AAC] [DUAL].mkv",
		Container:         "Matroska / MKV",
		FileSize:          (626*1024 + 205) * 1024,
		DurationSec:       24*60 + 19,
		OverallBitrateBPS: 3_600_000,
		Video:             []inspect.VideoStream{{Codec: "HEVC", Width: 1920, Height: 1080, FPS: 23.976, BitDepth: 10}},
		Audio: []inspect.AudioStream{
			{Codec: "AAC", Channels: 2, SampleRate: 48000, Language: "ja", Title: "JPN AAC 2.0", Default: true},
			{Codec: "AAC", Channels: 2, SampleRate: 48000, Language: "pt", Title: "PT-BR AAC 2.0"},
		},
		Subtitles: []inspect.SubtitleStream{
			{Codec: "ASS/SSA", Language: "pt", Title: "Yami FULL", Default: true},
			{Codec: "ASS/SSA", Language: "pt", Title: "Sinais/Placas"},
			{Codec: "ASS/SSA", Language: "en", Title: "English"},
		},
		FontCount:    2,
		ChapterCount: 0,
		Engine:       "ffprobe",
	}
	sampleInfo.Score = inspect.Evaluate(sampleInfo)

	m.inspectLoading = false
	m.inspectInfo = &sampleInfo
	m.inspectErr = ""
	m.inspectTarget = sampleInfo.Target

	for _, dim := range [][2]int{{46, 52}, {36, 60}} {
		m.Update(tea.WindowSizeMsg{Width: dim[0], Height: dim[1]})
		m.modalScroll = 0
		m.modal = ModalInspect

		stripped := ansi.Strip(m.View())
		lines := strings.Split(stripped, "\n")
		if len(lines) > dim[1] {
			t.Fatalf("ModalInspect height overflow at %dx%d: %d > %d", dim[0], dim[1], len(lines), dim[1])
		}
		for li, ln := range lines {
			if w := runewidth.StringWidth(ln); w > dim[0] {
				t.Fatalf("ModalInspect line %d exceeded width %d (%d cols): %q", li, dim[0], w, ln)
			}
		}

		// Score breakdown, container/motor, and stream tokens must wrap cleanly at word boundaries without right truncation.
		if strings.Contains(stripped, "…") {
			t.Fatalf("ModalInspect at %dx%d still truncated text with ellipsis:\n%s", dim[0], dim[1], stripped)
		}
		for _, want := range []string{
			"Res ", "Cod ", "Bit ", "Áud ", "Leg ",
			"ffprobe", "Motor:",
			"626.2 MiB", "24:19", "3.60 Mbps",
			"1920x1080", "23.98fps",
			"PT-BR", "48.0kHz", "2.0",
			"Yami FULL", "Sinais/Placas", "English",
		} {
			if !strings.Contains(stripped, want) {
				t.Fatalf("ModalInspect at %dx%d missing unbroken token %q:\n%s", dim[0], dim[1], want, stripped)
			}
		}
		if strings.Count(stripped, "/15") < 2 {
			t.Fatalf("ModalInspect at %dx%d clipped Áud/Leg '/15' breakdown scores:\n%s", dim[0], dim[1], stripped)
		}
		for _, tag := range sampleInfo.Score.Tags {
			chip := "[" + tag + "]"
			if !strings.Contains(stripped, chip) {
				t.Fatalf("ModalInspect at %dx%d split/missing tag chip %q:\n%s", dim[0], dim[1], chip, stripped)
			}
		}
	}
}

func TestWorldsubPublicModeBrowseSearchAndModals(t *testing.T) {
	t.Setenv("ANICLI_CONFIG_DIR", t.TempDir())
	t.Setenv("ANICLI_DATA_DIR", t.TempDir())
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())

	m := NewModel(context.Background())
	m.authLoading = false
	m.loggedIn = false
	m.Update(tea.WindowSizeMsg{Width: 36, Height: 20})

	loginOut := ansi.Strip(m.View())
	if !strings.Contains(loginOut, "World Cloud") || !strings.Contains(loginOut, "W") {
		t.Fatalf("expected World Cloud (W) option on login screen:\n%s", loginOut)
	}

	// Press 'W' to enter World Cloud without Anitsu authentication.
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'W'}})
	if !m.loggedIn || !m.isPublicOnlyMode() || m.curPath != "worldsub:/0:" {
		t.Fatalf("expected public World Cloud mode at worldsub:/0:, got loggedIn=%v pub=%v cur=%q",
			m.loggedIn, m.isPublicOnlyMode(), m.curPath)
	}

	wsEntries := []catalog.Entry{
		{
			ID:    -101,
			Title: "Seitokai ni mo Ana wa Aru!",
			Path:  "worldsub:/0:",
			Name:  "Seitokai ni mo Ana wa Aru! [TV]",
			Image: "https://s4.anilist.co/file/anilistcdn/media/anime/cover/large/bx171234.jpg",
		},
		{
			ID:    -202,
			Title: "Oshi no Ko S03",
			Path:  "worldsub:/0:/Oshi no Ko",
			Name:  "Oshi no Ko S03",
		},
	}
	m.Update(msgWorldsubCatalogLoaded{entries: wsEntries})

	if len(m.visFiles) != 2 || !m.visFiles[0].IsDirectory {
		t.Fatalf("expected 2 World Cloud folders in Acervo, got %+v", m.visFiles)
	}
	browserOut := ansi.Strip(m.View())
	if !strings.Contains(browserOut, "World Cloud") {
		t.Fatalf("expected World Cloud breadcrumb in Acervo:\n%s", browserOut)
	}

	// Select Seitokai (or second sorted item) and open ModalStream -> verify full underscore container name.
	for i, f := range m.visFiles {
		if strings.Contains(f.Name, "Seitokai") {
			m.browserCur = i
			break
		}
	}
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'s'}})
	if m.modal != ModalStream {
		t.Fatalf("expected 's' on World Cloud folder to open ModalStream, got %d", m.modal)
	}
	if len(m.streamTargets) != 1 || m.streamTargets[0] != "worldsub:/0:/Seitokai ni mo Ana wa Aru! [TV]" {
		t.Fatalf("unexpected World Cloud stream targets: %+v", m.streamTargets)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})

	// Global search in public World Cloud mode merges wsAll and shows WORLD badge.
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'2'}})
	m.gSearchInput.SetValue("Seitokai")
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if len(m.gSearchHits) != 1 || m.gSearchHits[0].Path != "worldsub:/0:/Seitokai ni mo Ana wa Aru! [TV]" {
		t.Fatalf("expected Seitokai World Cloud hit in TabSearch, got %+v", m.gSearchHits)
	}
	searchOut := ansi.Strip(m.View())
	if !strings.Contains(searchOut, "WORLD") {
		t.Fatalf("expected WORLD badge in TabSearch output:\n%s", searchOut)
	}

	// Press 'd' on Search hit -> opens ModalDownload directly without requiring Anitsu login.
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'d'}})
	if m.modal != ModalDownload {
		t.Fatalf("expected 'd' on World Cloud Search hit to open ModalDownload, got %d", m.modal)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})

	// Logged-in Anitsu mode at root "" pins World Cloud virtual bridge at index 0.
	c, err := anitsu.NewClientWithCookie("https://nuvem.twicestans.moe", "sb-access-token=test")
	if err != nil {
		t.Fatalf("NewClientWithCookie: %v", err)
	}
	m.client = c
	m.applyListing(&anitsu.DirectoryListing{
		Path:  "",
		Files: []anitsu.FileInfo{{Name: "Animes", IsDirectory: true}},
	})
	if len(m.visFiles) != 2 || m.visFiles[0].Name != "worldsub:/0:" {
		t.Fatalf("expected World Cloud bridge pinned first at Anitsu root, got %+v", m.visFiles)
	}
	// Attempting 'd' directly on the root virtual bridge must warn rather than download the whole cloud.
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'1'}})
	m.browserCur = 0
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'d'}})
	if m.modal != ModalNone || !strings.Contains(m.statusMsg, "Enter") {
		t.Fatalf("expected warning toast instead of ModalDownload on root World Cloud bridge, got modal=%d msg=%q", m.modal, m.statusMsg)
	}
}

func TestSelectionLayoutTreeCreateRenameMoveWrapUnwrapAndModalReturn(t *testing.T) {
	t.Setenv("ANICLI_CONFIG_DIR", t.TempDir())
	t.Setenv("ANICLI_DATA_DIR", t.TempDir())
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())

	m := NewModel(context.Background())
	m.authLoading = false
	m.loggedIn = true
	m.Update(tea.WindowSizeMsg{Width: 36, Height: 20})

	m.selected = map[string]bool{
		"Animes/Letra N/No Game No Life/[2014] No Game No Life/[Anitsu] NGNL [BD]": true,
		"remote:gdrive:Animes/Letra N/NGNL_Extras.tar.enc|Extras":                  true,
	}

	// Open Selection ('e') and switch into Layout Tree Mode ('L').
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'e'}})
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'L'}})
	if !m.selLayoutMode {
		t.Fatalf("expected 'L' in ModalSelection to enable selLayoutMode")
	}

	// Create a new folder via 'n'.
	m.selLayoutCur = 0
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'n'}})
	if m.selLayoutOp != "mkdir" {
		t.Fatalf("expected selLayoutOp=mkdir, got %q", m.selLayoutOp)
	}
	m.selLayoutIn.SetValue("No Game No Life/Notes")
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if !m.selected["mkdir:No Game No Life/Notes"] {
		t.Fatalf("expected created mkdir:No Game No Life/Notes in m.selected, got %+v", m.selected)
	}

	// Focus folder "No Game No Life" and rename it ('r') to "NGNL Collection".
	tree := paths.BuildLayoutTree(m.selectedList())
	ngnlIdx := -1
	for i, n := range tree.Nodes {
		if n.IsFolder && n.FolderPath == "No Game No Life" {
			ngnlIdx = i
			break
		}
	}
	if ngnlIdx < 0 {
		t.Fatalf("missing No Game No Life folder node in %+v", tree.Nodes)
	}
	m.selLayoutCur = ngnlIdx
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'r'}})
	if m.selLayoutOp != "rename" {
		t.Fatalf("expected selLayoutOp=rename, got %q", m.selLayoutOp)
	}
	m.selLayoutIn.SetValue("NGNL Collection")
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if !m.selected["mkdir:NGNL Collection/Notes"] {
		t.Fatalf("expected renamed folder NGNL Collection/Notes in m.selected, got %+v", m.selected)
	}

	// Unwrap "NGNL Collection/[2014] No Game No Life" ('u').
	tree = paths.BuildLayoutTree(m.selectedList())
	seasonIdx := -1
	for i, n := range tree.Nodes {
		if n.IsFolder && n.FolderPath == "NGNL Collection/[2014] No Game No Life" {
			seasonIdx = i
			break
		}
	}
	if seasonIdx < 0 {
		t.Fatalf("missing renamed season subfolder in %+v", tree.Nodes)
	}
	m.selLayoutCur = seasonIdx
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'u'}})
	wantUnwrap := "Animes/Letra N/No Game No Life/[2014] No Game No Life/[Anitsu] NGNL [BD] => NGNL Collection/[Anitsu] NGNL [BD]"
	if !m.selected[wantUnwrap] {
		t.Fatalf("expected unwrapped target %q in %+v", wantUnwrap, m.selected)
	}

	// Render Layout Tree at 36x20 and ensure zero horizontal line overflows.
	layoutView := ansi.Strip(m.View())
	for li, ln := range strings.Split(layoutView, "\n") {
		if w := runewidth.StringWidth(ln); w > 36 {
			t.Fatalf("Layout mode narrow line %d exceeded 36 cols (%d): %q", li, w, ln)
		}
	}

	// Close Selection, open ModalStream ('s'), press Ctrl+L -> Layout, wrap all ('W'), return ('Esc') -> updates streamTargets!
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'s'}})
	if m.modal != ModalStream {
		t.Fatalf("expected ModalStream, got %d", m.modal)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyCtrlL})
	if m.modal != ModalSelection || !m.selLayoutMode || m.selLayoutReturnModal != ModalStream {
		t.Fatalf("expected Ctrl+L to open Layout Editor returning to ModalStream, got modal=%d lay=%v ret=%d",
			m.modal, m.selLayoutMode, m.selLayoutReturnModal)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'W'}})
	m.selLayoutIn.SetValue("Master_Bundle")
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if m.modal != ModalStream {
		t.Fatalf("expected Esc from ModalStream Layout Editor to return to ModalStream, got %d", m.modal)
	}
	stTree := paths.BuildLayoutTree(m.streamTargets)
	if stTree.CommonRoot != "Master_Bundle" || stTree.ContainerName != "Master_Bundle.tar.enc" {
		t.Fatalf("expected synced streamTargets wrapped in Master_Bundle, got root=%q cont=%q targets=%+v",
			stTree.CommonRoot, stTree.ContainerName, m.streamTargets)
	}
}

func TestLocalTabMkdirAndRename(t *testing.T) {
	t.Setenv("ANICLI_CONFIG_DIR", t.TempDir())
	t.Setenv("ANICLI_DATA_DIR", t.TempDir())
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())

	rootDir := t.TempDir()
	m := NewModel(context.Background())
	m.authLoading = false
	m.loggedIn = true
	m.tab = TabLocal
	m.loadLocalDir(rootDir, "")

	// Press 'n' in TabLocal -> creates subfolder "Season_01".
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'n'}})
	if m.localActionMode != "mkdir" {
		t.Fatalf("expected localActionMode=mkdir, got %q", m.localActionMode)
	}
	m.localAddIn.SetValue("Season_01")
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if st, err := os.Stat(filepath.Join(rootDir, "Season_01")); err != nil || !st.IsDir() {
		t.Fatalf("expected Season_01 dir on disk: err=%v", err)
	}

	// Press 'R' in TabLocal -> renames focused folder "Season_01" -> "Temporada 1".
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'R'}})
	if m.localActionMode != "rename" {
		t.Fatalf("expected localActionMode=rename, got %q", m.localActionMode)
	}
	m.localAddIn.SetValue("Temporada 1")
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if _, err := os.Stat(filepath.Join(rootDir, "Season_01")); !os.IsNotExist(err) {
		t.Fatalf("expected Season_01 to be renamed away, stat err=%v", err)
	}
	if st, err := os.Stat(filepath.Join(rootDir, "Temporada 1")); err != nil || !st.IsDir() {
		t.Fatalf("expected renamed dir Temporada 1 on disk: err=%v", err)
	}
}

func TestRemoteTabCoverOSTKeybindingsAndRestoreModal(t *testing.T) {
	t.Setenv("ANICLI_CONFIG_DIR", t.TempDir())
	t.Setenv("ANICLI_DATA_DIR", t.TempDir())
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())

	tenkiCover := []byte("tenki-cover-data")
	ngnlTrack := []byte("ngnl-ost-track")
	ngnlCover := []byte("ngnl-cover-data")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/tenki.jpg":
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write(tenkiCover)
		case "/ngnl.jpg":
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write(ngnlCover)
		case "/api/files":
			p := strings.Trim(r.URL.Query().Get("path"), "/")
			var files []anitsu.FileInfo
			switch p {
			case "":
				files = []anitsu.FileInfo{{Name: "OSTs", IsDirectory: true}}
			case "OSTs":
				files = []anitsu.FileInfo{{Name: "No Game No Life OST", IsDirectory: true}}
			case "OSTs/No Game No Life OST":
				files = []anitsu.FileInfo{{Name: "01.flac", Size: int64(len(ngnlTrack))}}
			}
			_ = json.NewEncoder(w).Encode(anitsu.DirectoryListing{Path: p, Files: files})
		case "/api/search":
			_ = json.NewEncoder(w).Encode(anitsu.SearchResponse{})
		case "/api/download":
			w.Header().Set("Content-Length", strconv.Itoa(len(ngnlTrack)))
			_, _ = w.Write(ngnlTrack)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client, err := anitsu.NewClientWithCookie(srv.URL, "sb-auth-auth-token.0=test")
	if err != nil {
		t.Fatal(err)
	}

	dlDir := t.TempDir()
	m := NewModel(context.Background())
	defer m.cancelAllJobs()
	m.width = 36
	m.height = 20
	m.authLoading = false
	m.loggedIn = true
	m.client = client
	m.settings.DownloadDir = dlDir
	m.settings.IncludeCovers = true
	m.settings.IncludeOST = true
	m.catAll = []catalog.Entry{
		{ID: 101, Name: "Tenki no Ko", Path: "Animes/Letra T", Title: "Tenki no Ko", Image: srv.URL + "/tenki.jpg"},
		{ID: 102, Name: "No Game No Life", Path: "Animes/Letra N", Title: "No Game No Life", Image: srv.URL + "/ngnl.jpg"},
	}

	m.tab = TabRemote
	m.remoteDir = "gdrive:Animes"
	m.remoteEntries = []archive.RemoteEntry{
		{Name: "No Game No Life", RemotePath: "gdrive:Animes/Letra N/No Game No Life", IsDir: true},
		{Name: "Tenki_no_Ko.tar.enc", RemotePath: "gdrive:Animes/Tenki_no_Ko.tar.enc", IsArchive: true, Size: 1024},
	}
	m.filterRemoteEntries()
	m.remoteCur = 1

	// 1. ModalRemoteRestore shows Covers & OST checkboxes and supports Tab+Space toggling in 36x20!
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'r'}})
	if m.modal != ModalRemoteRestore || !m.restoreCovers || !m.restoreOST {
		t.Fatalf("expected ModalRemoteRestore with covers=true, ost=true; got modal=%d cov=%v ost=%v",
			m.modal, m.restoreCovers, m.restoreOST)
	}
	_, coversIdx, ostIdx, _, _ := m.restoreExtraFocusIndices()
	for m.restoreFocus != coversIdx {
		m.Update(tea.KeyMsg{Type: tea.KeyTab})
	}
	m.Update(tea.KeyMsg{Type: tea.KeySpace})
	if m.restoreCovers {
		t.Fatalf("expected Space on coversIdx to toggle restoreCovers=false")
	}
	modalView := ansi.Strip(m.View())
	if !strings.Contains(modalView, "Baixar capa (cover.jpg)") || !strings.Contains(modalView, "Baixar OST (Anitsu)") {
		t.Fatalf("expected Covers and OST options in ModalRemoteRestore:\n%s", modalView)
	}
	for li, ln := range strings.Split(modalView, "\n") {
		if w := runewidth.StringWidth(ln); w > 36 {
			t.Fatalf("ModalRemoteRestore narrow line %d exceeded 36 cols (%d): %q", li, w, ln)
		}
	}
	m.Update(tea.KeyMsg{Type: tea.KeyTab})
	if m.restoreFocus != ostIdx {
		t.Fatalf("expected Tab from coversIdx to reach ostIdx=%d, got %d", ostIdx, m.restoreFocus)
	}
	m.Update(tea.KeyMsg{Type: tea.KeySpace})
	if m.restoreOST {
		t.Fatalf("expected Space on ostIdx to toggle restoreOST=false")
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})

	// 2. Pressing 'v' on Tenki_no_Ko.tar.enc in [6] Remoto downloads Tenki no Ko/cover.jpg cleanly!
	m.tab = TabRemote
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'v'}})
	if m.tab != TabTransfers {
		t.Fatalf("expected TabTransfers after pressing v, got %d", m.tab)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if data, rerr := os.ReadFile(filepath.Join(dlDir, "Tenki no Ko", "cover.jpg")); rerr == nil && bytes.Equal(data, tenkiCover) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if data, rerr := os.ReadFile(filepath.Join(dlDir, "Tenki no Ko", "cover.jpg")); rerr != nil || !bytes.Equal(data, tenkiCover) {
		t.Fatalf("expected Tenki no Ko cover.jpg downloaded via 'v' on [6] Remoto, err=%v", rerr)
	}

	// 3. Pressing 'O' on plain folder No Game No Life in [6] Remoto downloads cover.jpg + OST/01.flac!
	m.tab = TabRemote
	m.remoteCur = 0
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'O'}})
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		gotC, errC := os.ReadFile(filepath.Join(dlDir, "No Game No Life", "cover.jpg"))
		gotT, errT := os.ReadFile(filepath.Join(dlDir, "No Game No Life", "OST", "01.flac"))
		if errC == nil && errT == nil && bytes.Equal(gotC, ngnlCover) && bytes.Equal(gotT, ngnlTrack) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("expected No Game No Life cover.jpg and OST/01.flac downloaded via 'O' in [6] Remoto")
}

// cmdQuits runs cmd (expanding batches, skipping slow ticks) and reports
// whether it yields tea.QuitMsg.
func cmdQuits(cmd tea.Cmd) bool {
	if cmd == nil {
		return false
	}
	done := make(chan tea.Msg, 1)
	go func() { done <- cmd() }()
	var msg tea.Msg
	select {
	case msg = <-done:
	case <-time.After(300 * time.Millisecond):
		return false // a tick; not a quit
	}
	switch v := msg.(type) {
	case tea.QuitMsg:
		return true
	case tea.BatchMsg:
		for _, c := range v {
			if cmdQuits(c) {
				return true
			}
		}
	}
	return false
}

func TestCommandPaletteFiltersAndExecutes(t *testing.T) {
	t.Setenv("ANICLI_CONFIG_DIR", t.TempDir())
	t.Setenv("ANICLI_DATA_DIR", t.TempDir())

	m := NewModel(context.Background())
	m.authLoading = false
	m.loggedIn = true
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	m.tab = TabBrowser

	m.Update(tea.KeyMsg{Type: tea.KeyCtrlP})
	if m.modal != ModalPalette {
		t.Fatalf("expected Ctrl+P to open the command palette, got modal=%d", m.modal)
	}
	// Accent-insensitive fuzzy match: "configuracoes" -> "Ir para Configurações".
	for _, r := range "configuracoes" {
		m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
	}
	if len(m.paletteVis) == 0 || m.paletteVis[0].bind.key != "9" {
		t.Fatalf("expected first palette hit to jump to Configurações, got %+v", m.paletteVis)
	}
	out := ansi.Strip(m.View())
	if !strings.Contains(out, "Comandos") || !strings.Contains(out, "Configurações") {
		t.Fatalf("expected palette modal rendered:\n%s", out)
	}
	for _, line := range strings.Split(m.View(), "\n") {
		if w := ansi.StringWidth(line); w > 100 {
			t.Fatalf("palette overflowed width: %d", w)
		}
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.modal != ModalNone || m.tab != TabSettings {
		t.Fatalf("expected Enter to execute the jump, got modal=%d tab=%d", m.modal, m.tab)
	}

	// ':' also opens it; Esc closes without side effects.
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{':'}})
	if m.modal != ModalPalette {
		t.Fatalf("expected ':' to open the palette")
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if m.modal != ModalNone || m.tab != TabSettings {
		t.Fatalf("expected Esc to close the palette only")
	}
}

func TestDestructiveActionsAskForConfirmation(t *testing.T) {
	t.Setenv("ANICLI_CONFIG_DIR", t.TempDir())
	t.Setenv("ANICLI_DATA_DIR", t.TempDir())

	m := NewModel(context.Background())
	m.authLoading = false
	m.loggedIn = true
	m.userName = "akron"
	m.Update(tea.WindowSizeMsg{Width: 48, Height: 20})

	// Deleting a saved list asks first; 'n' keeps it.
	path, err := lists.Save("fila", []string{"Animes/Letra R/Re-Zero"})
	if err != nil {
		t.Fatal(err)
	}
	m.savedLists = []lists.SavedList{{Name: "fila", Path: path, Count: 1}}
	m.tab = TabLists
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'x'}})
	if m.modal != ModalConfirm {
		t.Fatalf("expected list delete confirmation, got modal=%d", m.modal)
	}
	if !m.confirm.danger || m.confirm.focusYes {
		t.Fatalf("expected the safe button focused by default on danger prompts")
	}
	if v := ansi.Strip(m.View()); !strings.Contains(v, "Excluir lista?") {
		t.Fatalf("expected confirmation dialog rendered:\n%s", v)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEnter}) // Enter on focused "Voltar"
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("expected list to survive declined delete: %v", err)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'x'}})
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'s'}})
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("expected list deleted after confirming, stat err=%v", err)
	}

	// Logout from Settings asks first.
	m.tab = TabSettings
	for i, r := range m.configRows() {
		if r.key == "logout" {
			m.cfgCur = i
		}
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.modal != ModalConfirm || !m.loggedIn {
		t.Fatalf("expected logout confirmation while still logged in, modal=%d loggedIn=%v", m.modal, m.loggedIn)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if !m.loggedIn || m.modal != ModalNone {
		t.Fatalf("expected Esc to cancel logout")
	}
}

func TestStatusMessagesExpireAndLayoutStaysWithinTerminal(t *testing.T) {
	t.Setenv("ANICLI_CONFIG_DIR", t.TempDir())
	t.Setenv("ANICLI_DATA_DIR", t.TempDir())

	m := NewModel(context.Background())
	m.authLoading = false
	m.loggedIn = true
	m.userName = "akron"
	m.tab = TabBrowser
	long := strings.Repeat("Nome Muito Longo De Episodio ", 8) + "[1080p].mkv"
	m.applyListing(&anitsu.DirectoryListing{
		Path:  "Animes/Letra R/" + strings.Repeat("Pasta Profunda/", 6),
		Files: []anitsu.FileInfo{{Name: long, Size: 1 << 30}},
	})
	m.selected[strings.Repeat("x/", 40)+"alvo"] = true

	// Regression: the wide sidebar used to grow past the body height with
	// long names, pushing the header off-screen.
	for _, dim := range [][2]int{{120, 34}, {80, 20}, {36, 14}, {100, 12}} {
		m.Update(tea.WindowSizeMsg{Width: dim[0], Height: dim[1]})
		for _, tab := range []Tab{TabBrowser, TabTransfers, TabSettings, TabLists} {
			m.tab = tab
			out := m.View()
			lines := strings.Split(out, "\n")
			if len(lines) != dim[1] {
				t.Errorf("%dx%d tab=%d rendered %d lines, want exactly %d", dim[0], dim[1], tab, len(lines), dim[1])
			}
			if !strings.Contains(ansi.Strip(lines[0]), "aniCLI") {
				t.Errorf("%dx%d tab=%d header scrolled off: first line %q", dim[0], dim[1], tab, ansi.Strip(lines[0]))
			}
			for i, l := range lines {
				if w := ansi.StringWidth(l); w > dim[0] {
					t.Errorf("%dx%d tab=%d line %d width %d > %d", dim[0], dim[1], tab, i, w, dim[0])
				}
			}
		}
	}

	// Success toasts used to stick forever when set directly; all now expire.
	m.tab = TabBrowser
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'c'}}) // "Seleção limpa"
	if m.statusMsg == "" || m.statusUntil.IsZero() {
		t.Fatalf("expected a toast with an expiry, got %q until=%v", m.statusMsg, m.statusUntil)
	}
	m.statusUntil = time.Now().Add(-time.Second)
	m.Update(msgTick{gen: m.tickGen})
	if m.statusMsg != "" {
		t.Fatalf("expected toast to expire on tick, still %q", m.statusMsg)
	}
	m.setToast("falhou", true)
	if m.statusUntil.IsZero() {
		t.Fatalf("expected error toasts to expire too")
	}
}

func TestMouseClicksUseRenderedZones(t *testing.T) {
	t.Setenv("ANICLI_CONFIG_DIR", t.TempDir())
	t.Setenv("ANICLI_DATA_DIR", t.TempDir())

	m := NewModel(context.Background())
	m.authLoading = false
	m.loggedIn = true
	m.tab = TabBrowser
	m.applyListing(&anitsu.DirectoryListing{
		Path: "Animes",
		Files: []anitsu.FileInfo{
			{Name: "A", IsDirectory: true}, {Name: "B", IsDirectory: true}, {Name: "C", IsDirectory: true},
		},
	})
	for _, dim := range [][2]int{{120, 30}, {40, 24}} {
		m.Update(tea.WindowSizeMsg{Width: dim[0], Height: dim[1]})
		for _, filter := range []string{"", "B"} {
			m.browserFilter = filter
			m.filterBrowser()
			m.browserCur = 0
			lines := strings.Split(ansi.Strip(m.View()), "\n")
			want := "B"
			y := -1
			for i, l := range lines {
				if strings.Contains(l, "▸ "+want) && !strings.Contains(l, "Filtro") {
					y = i
					break
				}
			}
			if y < 0 {
				t.Fatalf("%dx%d filter=%q: row %q not rendered", dim[0], dim[1], filter, want)
			}
			m.lastClickRow = -1
			m.Update(tea.MouseMsg{X: 6, Y: y, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
			if got := m.visFiles[m.browserCur].Name; got != want {
				t.Errorf("%dx%d filter=%q: clicking row y=%d focused %q, want %q", dim[0], dim[1], filter, y, got, want)
			}
		}
	}
	m.browserFilter = ""
	m.filterBrowser()

	// Clicks inside the details panel must not hit list rows.
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 30})
	m.browserCur = 0
	_ = m.View()
	y := m.frame.bodyY + m.frame.listTop + 2
	m.Update(tea.MouseMsg{X: 110, Y: y, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	if m.browserCur != 0 {
		t.Fatalf("expected click on details panel to be ignored, cursor moved to %d", m.browserCur)
	}

	// Tapping a footer hint runs its key (here '?' opens help).
	_ = m.View()
	for _, z := range m.frame.footerHits {
		if z.key == "?" {
			m.Update(tea.MouseMsg{X: z.x0, Y: m.frame.footerY, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
		}
	}
	if m.modal != ModalHelp {
		t.Fatalf("expected tapping the '? Ajuda' footer hint to open help, modal=%d", m.modal)
	}
}

// Replacing a container is asked about first, and is not the choice the next
// time the window opens.
func TestStreamWindowAsksBeforeReplacing(t *testing.T) {
	m := muxTestModel(t, 36, 50)
	m.settings.DefaultRemote, m.settings.DefaultPassword = "gdrive:Animes", "pw"
	open := func() {
		m.openStreamModal([]string{"Animes/Letra R/Re-Zero"}, false)
		m.streamFocus = 7
	}
	open()
	if view := screen(m); !strings.Contains(view, "Se existir: ‹ adicionar ›") || !strings.Contains(view, "Envia só o que falta") {
		t.Fatalf("stream window:\n%s", view)
	}
	keys(m, " ")
	if view := screen(m); !strings.Contains(view, "‹ substituir ›") || !strings.Contains(view, "O que só há lá se perde") {
		t.Fatalf("after Space:\n%s", view)
	}
	keys(m, "enter")
	if m.modal != ModalConfirm || len(m.jobs) != 0 {
		t.Fatalf("modal %d, %d job(s)", m.modal, len(m.jobs))
	}
	assertFits(t, m.View(), 36, 50, "confirmation")
	keys(m, "enter") // the safe button
	if m.modal != ModalStream || len(m.jobs) != 0 || m.streamIfExists != archive.IfExistsReplace {
		t.Fatalf("declined: modal %d, %d job(s), %q", m.modal, len(m.jobs), m.streamIfExists)
	}
	open()
	if m.streamIfExists != archive.IfExistsAdd {
		t.Errorf("opened again on %q", m.streamIfExists)
	}
}

func TestRemoteTabShowsAContainerWithItsParts(t *testing.T) {
	show := remoteArchEntry("gdrive:Animes", "Show.tar.enc")
	show.Size = 1 << 30
	part := remoteArchEntry("gdrive:Animes", "Show.part2.tar.enc")
	part.Size = 1 << 30
	show.Parts = []archive.RemoteEntry{part}
	f := &fakeRemote{dirs: map[string][]archive.RemoteEntry{"gdrive:Animes": {show}}}
	m := newRemoteBrowserModel(t, f)
	m.loggedIn = true // the login window covers the list otherwise
	deliver(t, m, m.loadRemoteDir("gdrive:Animes"))
	size := transfer.FormatBytes(2 << 30)
	if view := screen(m); !strings.Contains(view, "1 .tar.enc · "+size) || !strings.Contains(view, size+" (2 partes)") {
		t.Errorf("remote tab:\n%s", view)
	}
}

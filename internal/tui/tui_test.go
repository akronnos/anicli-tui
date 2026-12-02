package tui

import (
	"context"
	"errors"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/mattn/go-runewidth"

	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/cli"
	"anicli-tui/internal/inspect"
	"anicli-tui/internal/mal"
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
		{120, 35}, // Wide desktop terminal
	}
	tabs := []Tab{TabBrowser, TabSearch, TabCatalog, TabMAL, TabLists, TabTransfers, TabSettings}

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
	job, _ := m.addJob("stream", "Naruto.tar.enc")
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

			// Verify header username AND ALL 6 tabs survive ANSI styling without truncation!
			if !strings.Contains(stripped, "akron") {
				t.Errorf("%dx%d tab=%d missing username in header:\n%s", dim[0], dim[1], tab, stripped)
			}
			expectedTabs := []string{"1Arq", "2Bus", "3Cat", "4MAL", "5Lst", "6Trf", "7Cfg"}
			if dim[0] >= 104 {
				expectedTabs = []string{"[1] Acervo", "[2] Buscar", "[3] Catálogo", "[4] MAL", "[5] Listas", "[6] Transferências", "[7] Configurações"}
			}
			for _, lbl := range expectedTabs {
				if !strings.Contains(stripped, lbl) {
					t.Errorf("%dx%d tab=%d missing tab label %q:\n%s", dim[0], dim[1], tab, lbl, stripped)
				}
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
		for focus := 0; focus <= 3; focus++ {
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
		m.selected["Animes/Letra N/Naruto/Season 1"] = true
		m.selected["Animes/Letra N/Naruto/Season 2"] = true
		m.openSelectionModal()
		selv := m.View()
		if !strings.Contains(ansi.Strip(selv), "Seleção (2)") || !strings.Contains(ansi.Strip(selv), "Naruto") {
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
		"Animes/Letra N/Naruto/S1": true,
		"Animes/Letra N/Naruto/S2": true,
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
		if dim[1] >= 20 && !strings.Contains(out, "Google Drive") {
			t.Errorf("expected live Activity visible at %dx%d:\n%s", dim[0], dim[1], out)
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
		Label:         "Naruto.tar.enc",
		Stage:         transfer.StageStreaming,
		TotalBytes:    2 * 1024 * 1024 * 1024,
		DoneBytes:     1 * 1024 * 1024 * 1024,
		TotalFiles:    24,
		DoneFiles:     12,
		CurrentFile:   "Naruto/Season 1/Naruto - Episódio 12 [1080p].mkv",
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

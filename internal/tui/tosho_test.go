package tui

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"anicli-tui/internal/tosho"
)

func toshoTestModel(t *testing.T, w, h int) *Model {
	t.Helper()
	t.Setenv("ANICLI_CONFIG_DIR", t.TempDir())
	t.Setenv("ANICLI_DATA_DIR", t.TempDir())
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	m := NewModel(context.Background())
	m.authLoading = false
	m.loggedIn = true
	m.Update(tea.WindowSizeMsg{Width: w, Height: h})
	return m
}

func runeKey(r rune) tea.KeyMsg { return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}} }

var toshoTestItems = []tosho.Item{
	{
		ID: 686871, Title: "[BlackRabbit] Sousou no Frieren - S02 [Bluray-1080p]",
		ViewURL: "https://animetosho.net/view/686871", SizeBytes: 3206420611, NumFiles: 10,
		Seeders: 33, Leechers: 2, SeaDex: true, Origin: "nekoBT", AniDBID: 18886,
		Date: time.Date(2026, 9, 10, 12, 0, 0, 0, time.UTC),
	},
	{
		ID: 683481, Title: "[TearSmith] Frieren S02E10 (1080p)",
		ViewURL: "https://animetosho.net/view/683481", SizeBytes: 610416654,
		Seeders: 4, Leechers: 0, Origin: "Nyaa",
	},
}

// deliverToshoPage hands the model a search result as if the feed answered.
func deliverToshoPage(m *Model, items []tosho.Item) {
	m.tosho.seq++
	m.tosho.loading = true
	m.Update(msgToshoSearchDone{seq: m.tosho.seq, result: tosho.SearchResult{Page: 1, HasNextPage: true, Items: items}})
}

func TestToshoSearchNarrowSelectionAndSourceCycle(t *testing.T) {
	m := toshoTestModel(t, 36, 20) // 9:20 narrow terminal

	m.Update(runeKey('A'))
	if m.tab != TabSearch || m.searchSource != searchTosho || !m.gSearchFocused {
		t.Fatalf("'A' should open the AnimeTosho search focused, got tab=%d src=%d focused=%v", m.tab, m.searchSource, m.gSearchFocused)
	}
	// Ctrl+S cycles Anitsu → Nyaa → AnimeTosho from the search input.
	for _, want := range []int{searchAnitsu, searchNyaa, searchTosho} {
		m.Update(tea.KeyMsg{Type: tea.KeyCtrlS})
		if m.searchSource != want {
			t.Fatalf("Ctrl+S: source %d, want %d", m.searchSource, want)
		}
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEsc}) // leave the input

	deliverToshoPage(m, toshoTestItems)
	if m.tosho.loading || len(m.tosho.items) != 2 || !m.tosho.hasNext {
		t.Fatalf("result not applied: loading=%v items=%d next=%v", m.tosho.loading, len(m.tosho.items), m.tosho.hasNext)
	}
	view := ansi.Strip(m.View())
	for _, want := range []string{"Tosho:", "Frieren", "★[S:33]", "3.0 GiB", "582.1 MiB"} {
		if !strings.Contains(view, want) {
			t.Fatalf("narrow AnimeTosho view lacks %q:\n%s", want, view)
		}
	}
	for i, line := range strings.Split(view, "\n") {
		if ansi.StringWidth(line) > 36 {
			t.Fatalf("line %d overflows 36 columns (%d): %q", i, ansi.StringWidth(line), line)
		}
	}

	// Space marks the whole release in the shared selection.
	m.Update(runeKey(' '))
	if !m.selected["tosho:686871"] || m.tosho.cur != 1 {
		t.Fatalf("Space should select tosho:686871 and advance, got %v cur=%d", m.selected, m.tosho.cur)
	}
	m.Update(runeKey('e'))
	selView := ansi.Strip(m.View())
	if !strings.Contains(selView, "1 Tosho") || !strings.Contains(selView, "[Tosho]") || !strings.Contains(selView, "BlackRabbit") {
		t.Fatalf("selection should show the AnimeTosho count, badge and title:\n%s", selView)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})

	// 't' returns to the Anitsu search, and 't' there reopens AnimeTosho
	// (the torrent site used last).
	m.Update(runeKey('t'))
	if m.searchSource != searchAnitsu {
		t.Fatalf("'t' on the AnimeTosho list should go back to Anitsu, got %d", m.searchSource)
	}
	m.Update(runeKey('t'))
	if m.searchSource != searchTosho || len(m.tosho.items) != 2 {
		t.Fatalf("'t' on Anitsu should reopen AnimeTosho with its results, got src=%d items=%d", m.searchSource, len(m.tosho.items))
	}
}

func TestToshoSearchKeysAnimeSortPagingAndErrors(t *testing.T) {
	m := toshoTestModel(t, 36, 20)
	m.Update(runeKey('A'))
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	deliverToshoPage(m, toshoTestItems)

	// 'a' lists every release of the focused anime by its AniDB ID.
	m.Update(runeKey('a'))
	if got := m.gSearchInput.Value(); got != "aid:18886" || !m.tosho.loading {
		t.Fatalf("'a' should search aid:18886, got input=%q loading=%v", got, m.tosho.loading)
	}
	busySeq := m.tosho.seq
	// A late answer for an older search is dropped.
	m.Update(msgToshoSearchDone{seq: busySeq - 1, result: tosho.SearchResult{Items: toshoTestItems[:1]}})
	if len(m.tosho.items) != 2 || !m.tosho.loading {
		t.Fatalf("stale result applied: items=%d loading=%v", len(m.tosho.items), m.tosho.loading)
	}
	loadingView := ansi.Strip(m.View())
	if !strings.Contains(loadingView, "Buscando") {
		t.Fatalf("a running search should show progress:\n%s", loadingView)
	}
	deliverToshoPage(m, toshoTestItems)

	// A release without an AniDB anime only warns.
	m.Update(runeKey('j'))
	seq := m.tosho.seq
	m.Update(runeKey('a'))
	if m.tosho.seq != seq || m.tosho.loading {
		t.Fatalf("'a' without AniDB ID should not search")
	}

	// K cycles the order and searches page 1 again; ] and [ page.
	m.Update(runeKey('K'))
	if m.tosho.sortIdx != 1 || !m.tosho.loading || m.tosho.page != 1 {
		t.Fatalf("K: sortIdx=%d loading=%v page=%d", m.tosho.sortIdx, m.tosho.loading, m.tosho.page)
	}
	deliverToshoPage(m, toshoTestItems)
	m.Update(runeKey(']'))
	if m.tosho.page != 2 || !m.tosho.loading {
		t.Fatalf("] should request page 2, got page=%d loading=%v", m.tosho.page, m.tosho.loading)
	}
	m.tosho.seq++
	m.Update(msgToshoSearchDone{seq: m.tosho.seq, err: errors.New("animetosho: HTTP 503")})
	errView := ansi.Strip(m.View())
	if m.tosho.loading || !strings.Contains(errView, "HTTP 503") {
		t.Fatalf("feed errors should be shown:\n%s", errView)
	}

	// Esc clears the search, then leaves the tab.
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if m.gSearchInput.Value() != "" || len(m.tosho.items) != 0 || m.tosho.page != 1 {
		t.Fatalf("Esc should clear the search: input=%q items=%d page=%d", m.gSearchInput.Value(), len(m.tosho.items), m.tosho.page)
	}
}

func TestToshoSearchWideInspectorPastedLinkAndStream(t *testing.T) {
	m := toshoTestModel(t, 150, 40)
	m.Update(runeKey('A'))

	// A pasted release link opens its file list instead of searching.
	m.gSearchInput.SetValue("https://animetosho.net/view/686871")
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.modal != ModalRemotePeek || m.peekTarget != "tosho:686871" || m.nyaaPeekSource != "tosho:686871" {
		t.Fatalf("pasted link: modal=%d target=%q source=%q", m.modal, m.peekTarget, m.nyaaPeekSource)
	}
	if peek := ansi.Strip(m.View()); !strings.Contains(peek, "AnimeTosho — Arquivos") {
		t.Fatalf("torrent file list should name AnimeTosho:\n%s", peek)
	}
	m.peekCancel()
	m.modal = ModalNone
	m.gSearchInput.SetValue("frieren")
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})

	deliverToshoPage(m, toshoTestItems)
	view := ansi.Strip(m.View())
	for _, want := range []string{"SEADEX", "nekoBT", "18886", "Sousou no Frieren - S02/", "animetosho.net/view/686871"} {
		if !strings.Contains(view, want) {
			t.Fatalf("wide view inspector lacks %q:\n%s", want, view)
		}
	}
	m.Update(runeKey(' '))
	m.Update(runeKey('k'))
	if view = ansi.Strip(m.View()); !strings.Contains(view, "[Tosho] [BlackRabbit]") {
		t.Fatalf("the inspector's selection preview should show the release title:\n%s", view)
	}
	m.Update(runeKey(' ')) // unmark again

	// Streaming an AnimeTosho-only selection names AnimeTosho in the
	// stage-first option.
	m.Update(runeKey(' '))
	m.Update(runeKey('s'))
	if m.modal != ModalStream || !m.streamHasNyaa {
		t.Fatalf("'s' should open the stream modal for torrents, got modal=%d hasTorrent=%v", m.modal, m.streamHasNyaa)
	}
	if sv := ansi.Strip(m.View()); !strings.Contains(sv, "Baixar AnimeTosho em temp_dir") {
		t.Fatalf("stream modal should name AnimeTosho:\n%s", sv)
	}
}

func TestToshoKeysInHelpAndDirectInput(t *testing.T) {
	m := toshoTestModel(t, 120, 40)
	m.Update(runeKey('A'))
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	var have []string
	for _, b := range m.contextBinds() {
		have = append(have, b.key)
	}
	joined := strings.Join(have, " ")
	for _, k := range []string{"K", "a", "t", "ctrl+s", "]", "["} {
		if !strings.Contains(" "+joined+" ", " "+k+" ") {
			t.Fatalf("AnimeTosho list binds lack %q: %v", k, have)
		}
	}
	found := false
	for _, b := range globalBinds() {
		if b.key == "A" {
			found = true
		}
	}
	if !found {
		t.Fatalf("global binds lack 'A'")
	}

	for in, want := range map[string]bool{
		"tosho:686871": true,
		"https://animetosho.org/view/slug.n2090652": true,
		"magnet:?xt=urn:btih:abc":                   true,
		"686871":                                    false, // words or numbers are searched
		"frieren 1080p":                             false,
	} {
		if got := looksLikeDirectToshoInput(in); got != want {
			t.Errorf("looksLikeDirectToshoInput(%q) = %v, want %v", in, got, want)
		}
	}
	if !looksLikeDirectNyaaInput("https://animetosho.net/view/1") {
		t.Errorf("an AnimeTosho link pasted in the Nyaa search should open too")
	}
}

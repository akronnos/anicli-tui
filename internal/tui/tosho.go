package tui

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"anicli-tui/internal/i18n"
	"anicli-tui/internal/nyaa"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/tosho"
	"anicli-tui/internal/transfer"
)

// Search sources of the Search tab.
const (
	searchAnitsu = iota // Anitsu + catalog + World Cloud
	searchNyaa
	searchTosho // AnimeTosho (animetosho.net)
	searchSourceCount
)

// toshoState is the AnimeTosho list of the Search tab. Its releases are
// torrents: they share the selection, Peek, transfers and player with Nyaa
// through "tosho:<id>" targets.
type toshoState struct {
	seq     int
	loading bool
	err     string
	items   []tosho.Item
	cur     int
	off     int
	page    int
	hasNext bool
	sortIdx int
	cached  bool               // the shown page came from the in-memory cache
	started time.Time          // the feed takes 6–26 s per new search: show it
	cancel  context.CancelFunc // stops the running search when a new one starts
}

type msgToshoSearchDone struct {
	seq    int
	result tosho.SearchResult
	err    error
}

func isTorrentSearchSource(src int) bool { return src == searchNyaa || src == searchTosho }

func (m *Model) openToshoSearch() tea.Cmd {
	if m.tab != TabSearch {
		m.prevTab = m.tab
	}
	m.tab = TabSearch
	m.filterActive = false
	m.filterInput.Blur()
	m.searchSource = searchTosho
	m.lastTorrentSource = searchTosho
	m.gSearchInput.Placeholder = i18n.T(m.searchExample())
	m.gSearchFocused = true
	m.gSearchInput.Focus()
	if m.tosho.page < 1 {
		m.tosho.page = 1
	}
	return nil
}

// looksLikeDirectToshoInput reports whether text typed in the AnimeTosho
// search is a release to open (link, "tosho:<id>", magnet, .torrent URL)
// rather than words to search for.
func looksLikeDirectToshoInput(raw string) bool {
	s := strings.TrimSpace(raw)
	return paths.HasToshoPrefix(s) || paths.IsToshoTorrent(s) || looksLikeDirectNyaaInput(s)
}

func toshoItemTarget(it tosho.Item) string {
	return paths.FormatToshoTarget(it.Source(), "")
}

func (m *Model) focusedToshoItem() (tosho.Item, bool) {
	if m.tosho.cur >= 0 && m.tosho.cur < len(m.tosho.items) {
		return m.tosho.items[m.tosho.cur], true
	}
	return tosho.Item{}, false
}

func (m *Model) activeToshoTargets() []string {
	if len(m.selected) > 0 {
		return m.selectedList()
	}
	if it, ok := m.focusedToshoItem(); ok {
		t := toshoItemTarget(it)
		m.cacheNyaaTitle(t, it.Title)
		return []string{t}
	}
	return nil
}

func (m *Model) cmdToshoSearch(query string, refresh bool) tea.Cmd {
	if m.tosho.cancel != nil {
		m.tosho.cancel()
	}
	m.tosho.seq++
	seq := m.tosho.seq
	m.tosho.loading = true
	m.tosho.err = ""
	m.tosho.started = time.Now()
	page := max(1, m.tosho.page)
	sortID := tosho.SortOptions[m.tosho.sortIdx%len(tosho.SortOptions)].ID
	ctx, cancel := context.WithCancel(m.ctx)
	m.tosho.cancel = cancel
	q := strings.TrimSpace(query)

	return func() tea.Msg {
		res, err := tosho.Search(ctx, tosho.SearchOptions{
			Query:   q,
			Sort:    sortID,
			Page:    page,
			Refresh: refresh,
		})
		return msgToshoSearchDone{seq: seq, result: res, err: err}
	}
}

// stopToshoSearch abandons the running search (its result is ignored).
func (m *Model) stopToshoSearch() {
	if m.tosho.cancel != nil {
		m.tosho.cancel()
		m.tosho.cancel = nil
	}
	m.tosho.seq++
	m.tosho.loading = false
}

func (m *Model) handleToshoSearchDone(msg msgToshoSearchDone) {
	if msg.seq != m.tosho.seq {
		return
	}
	m.tosho.loading = false
	if m.tosho.cancel != nil {
		m.tosho.cancel()
		m.tosho.cancel = nil
	}
	if msg.err != nil {
		if errors.Is(msg.err, context.Canceled) {
			return
		}
		m.tosho.err = msg.err.Error()
		m.tosho.items = nil
		m.tosho.hasNext = false
		return
	}
	m.tosho.err = ""
	m.tosho.items = msg.result.Items
	m.tosho.page = max(1, msg.result.Page)
	m.tosho.hasNext = msg.result.HasNextPage
	m.tosho.cached = msg.result.Cached
	m.tosho.cur = 0
	m.tosho.off = 0
	for _, it := range m.tosho.items {
		m.cacheNyaaTitle(toshoItemTarget(it), it.Title)
	}
}

func (m *Model) handleToshoListKey(key string) (tea.Model, tea.Cmd) {
	switch key {
	case "t":
		return m, m.setSearchSource(searchAnitsu)
	case "f", "/":
		m.gSearchFocused = true
		m.gSearchInput.Focus()
	case "K":
		m.tosho.sortIdx = (m.tosho.sortIdx + 1) % len(tosho.SortOptions)
		m.tosho.page = 1
		return m, m.cmdToshoSearch(m.gSearchInput.Value(), false)
	case "a":
		it, ok := m.focusedToshoItem()
		if !ok {
			return m, nil
		}
		if it.AniDBID <= 0 {
			m.setToast(i18n.T("This release has no AniDB anime"), true)
			return m, nil
		}
		m.gSearchInput.SetValue(fmt.Sprintf("aid:%d", it.AniDBID))
		m.tosho.page = 1
		return m, m.cmdToshoSearch(m.gSearchInput.Value(), false)
	case "]":
		if m.tosho.hasNext && !m.tosho.loading {
			m.tosho.page++
			return m, m.cmdToshoSearch(m.gSearchInput.Value(), false)
		}
	case "[":
		if m.tosho.page > 1 && !m.tosho.loading {
			m.tosho.page--
			return m, m.cmdToshoSearch(m.gSearchInput.Value(), false)
		}
	case "r":
		if !m.tosho.loading {
			return m, m.cmdToshoSearch(m.gSearchInput.Value(), true)
		}
	case "esc":
		if strings.TrimSpace(m.gSearchInput.Value()) != "" || len(m.tosho.items) > 0 || m.tosho.loading {
			m.stopToshoSearch()
			m.gSearchInput.SetValue("")
			m.tosho.items = nil
			m.tosho.err = ""
			m.tosho.cur = 0
			m.tosho.off = 0
			m.tosho.page = 1
			m.tosho.hasNext = false
		} else {
			m.tab = m.prevTab
		}
	case "up", "k":
		if m.tosho.cur > 0 {
			m.tosho.cur--
		} else {
			m.gSearchFocused = true
			m.gSearchInput.Focus()
		}
	case "down", "j":
		if m.tosho.cur+1 < len(m.tosho.items) {
			m.tosho.cur++
		}
	case "pgup":
		m.tosho.cur = max(0, m.tosho.cur-10)
	case "pgdown":
		m.tosho.cur = min(max(0, len(m.tosho.items)-1), m.tosho.cur+10)
	case "g":
		m.tosho.cur = 0
	case "G":
		m.tosho.cur = max(0, len(m.tosho.items)-1)
	case " ":
		if it, ok := m.focusedToshoItem(); ok {
			target := toshoItemTarget(it)
			m.cacheNyaaTitle(target, it.Title)
			m.toggleSelected(target)
			if m.tosho.cur+1 < len(m.tosho.items) {
				m.tosho.cur++
			}
		}
	case "c":
		m.clearSelection()
		m.setToast(i18n.T("Selection cleared"), false)
	case "i":
		if it, ok := m.focusedToshoItem(); ok {
			return m, m.openInspectModal(toshoItemTarget(it))
		}
	case "enter", "p", "l", "right":
		if it, ok := m.focusedToshoItem(); ok {
			target := toshoItemTarget(it)
			m.cacheNyaaTitle(target, it.Title)
			return m, m.startNyaaPeek(target, it.Title, it.SizeBytes)
		}
	case "z":
		if targets := m.activeToshoTargets(); len(targets) > 0 {
			return m, m.openSizeModal(targets)
		}
	case "d", "s", "w", "P":
		if targets := m.activeToshoTargets(); len(targets) > 0 {
			cmd, _ := m.dispatchTargetAction(key, targets, false, len(m.selected) > 0)
			return m, cmd
		}
	}
	return m, nil
}

// toshoItemTag is the size/swarm summary of a release.
func toshoItemTag(it tosho.Item) string {
	tag := fmt.Sprintf("%s · S:%d L:%d", transfer.FormatBytes(it.SizeBytes), it.Seeders, it.Leechers)
	if it.NumFiles > 1 {
		tag += i18n.F(" · %d files", it.NumFiles)
	}
	if it.SeaDex {
		tag = "★ SeaDex · " + tag
	}
	return tag
}

func (m *Model) viewToshoSearchList(w, h int) string {
	var topLines []string
	m.gSearchInput.Width = max(8, w-14)
	promptSt := styleMuted
	if m.gSearchFocused {
		promptSt = styleAccent
	}
	topLines = append(topLines, " "+promptSt.Render("› Tosho: ")+inputView(m.gSearchInput))
	m.frame.inputRow = 0

	srtLbl := tosho.SortOptions[m.tosho.sortIdx%len(tosho.SortOptions)].Label
	metaLine := fmt.Sprintf("AnimeTosho · %s · p%d", srtLbl, max(1, m.tosho.page))
	switch {
	case m.tosho.loading:
		secs := int(time.Since(m.tosho.started).Seconds())
		topLines = append(topLines, " "+styleCyan.Render(m.spin())+styleMuted.Render(truncW(i18n.F(" Searching… %ds · %s", secs, metaLine), w-4)))
	case m.tosho.err != "":
		topLines = append(topLines, noteLines(styleRed, glyphErr+" "+m.tosho.err, w)...)
	default:
		if len(m.tosho.items) > 0 {
			metaLine = fmt.Sprintf("%d res · p%d · %s", len(m.tosho.items), max(1, m.tosho.page), srtLbl)
			if m.tosho.cached {
				metaLine += " · cache"
			}
		}
		topLines = append(topLines, noteLines(styleMuted, metaLine, w)...)
	}

	previewBlock, previewH := m.focusedPreviewBlock(w, h, len(topLines), func() (string, string, string) {
		it, ok := m.focusedToshoItem()
		if !ok {
			return "", "", ""
		}
		dest := "→ " + nyaa.ExtractCleanAnimeTitle(it.Title) + "/"
		if it.Origin != "" {
			dest += " · " + it.Origin
		}
		dest += " · " + it.ViewURL
		return it.Title, toshoItemTag(it), dest
	})

	availH := max(2, h-len(topLines)-previewH)
	rowH := 1
	if m.isNarrow() {
		rowH = 2
	}
	visibleRows := max(1, availH/rowH)
	if m.tosho.cur < m.tosho.off {
		m.tosho.off = m.tosho.cur
	}
	if m.tosho.cur >= m.tosho.off+visibleRows {
		m.tosho.off = m.tosho.cur - visibleRows + 1
	}
	if arrows := scrollBadge(m.tosho.off, visibleRows, len(m.tosho.items)); arrows != "" {
		topLines[len(topLines)-1] = truncW(topLines[len(topLines)-1]+" "+styleDim.Render(arrows), w)
	}

	var lb listBuf
	switch {
	case len(m.tosho.items) == 0 && !m.tosho.loading && m.tosho.err == "":
		lb.text("")
		lb.note(styleMuted, i18n.T("Type an anime/release and Enter (or paste a link/tosho:<id>)."), w)
		lb.note(styleDim, i18n.T("Mirror of Nyaa, TokyoTosho, AniDex and nekoBT · aid:<n> = AniDB anime"), w)
		lb.note(styleDim, i18n.T("t: back to the Anitsu search · Ctrl+S: change source"), w)
	case m.tosho.loading && len(m.tosho.items) == 0:
		lb.text(" " + styleCyan.Render(m.spin()) + styleMuted.Render(truncW(i18n.T(" Asking AnimeTosho…"), w-4)))
		lb.note(styleDim, i18n.T("New searches take ~10–30 s; repeated ones come from the cache."), w)
	default:
		end := min(len(m.tosho.items), m.tosho.off+visibleRows)
		for i := m.tosho.off; i < end; i++ {
			it := m.tosho.items[i]
			focused := !m.gSearchFocused && i == m.tosho.cur
			checked := m.selected[toshoItemTarget(it)]
			icon := fmt.Sprintf("[S:%d]", it.Seeders)
			if it.SeaDex {
				icon = fmt.Sprintf("★[S:%d]", it.Seeders)
			}
			meta := fmt.Sprintf("%s · L:%d", transfer.FormatBytes(it.SizeBytes), it.Leechers)
			lb.add(i, renderListItem(w, m.isNarrow(), focused, checked, icon, it.Title, meta)...)
		}
	}
	m.recordList(len(topLines), w, availH, &lb)
	return composePane(w, h, topLines, lb.lines, previewBlock)
}

// torrentSiteName names where a torrent source comes from, for labels.
func torrentSiteName(source string) string {
	if paths.IsToshoTorrent(source) {
		return "AnimeTosho"
	}
	return "Nyaa"
}

// torrentSitesLabel names the torrent sites behind targets: "Nyaa",
// "AnimeTosho", or "torrents" when both appear.
func torrentSitesLabel(targets []string) string {
	nyaaN, toshoN := 0, 0
	for _, t := range targets {
		pt := paths.ParseTarget(t)
		if pt.Kind != paths.TargetNyaa || pt.NyaaSource == "" {
			continue
		}
		if paths.IsToshoTorrent(pt.NyaaSource) {
			toshoN++
		} else {
			nyaaN++
		}
	}
	switch {
	case toshoN > 0 && nyaaN > 0:
		return "torrents"
	case toshoN > 0:
		return "AnimeTosho"
	}
	return "Nyaa"
}

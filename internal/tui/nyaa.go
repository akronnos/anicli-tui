package tui

import (
	"context"
	"fmt"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/crypto"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/nyaa"
	"anicli-tui/internal/paths"
)

type msgNyaaSearchDone struct {
	seq    int
	result nyaa.SearchResult
	err    error
}

type msgNyaaPeekDone struct {
	seq    int
	source string
	meta   nyaa.TorrentMeta
	err    error
}

func (m *Model) initNyaaDefaultsFromSettings() {
	m.nyaaCatIdx = 0
	for i, c := range nyaa.CategoryOptions {
		if c.ID == m.settings.NyaaCategory {
			m.nyaaCatIdx = i
			break
		}
	}
	m.nyaaFilterIdx = 0
	for i, f := range nyaa.FilterOptions {
		if f.ID == m.settings.NyaaFilter {
			m.nyaaFilterIdx = i
			break
		}
	}
	if m.nyaaPage < 1 {
		m.nyaaPage = 1
	}
}

func (m *Model) openNyaaSearch() tea.Cmd {
	if m.tab != TabSearch {
		m.prevTab = m.tab
	}
	m.tab = TabSearch
	m.searchSource = searchNyaa
	m.lastTorrentSource = searchNyaa
	m.filterActive = false
	m.filterInput.Blur()
	m.initNyaaDefaultsFromSettings()
	m.gSearchInput.Placeholder = i18n.T(m.searchExample())
	m.gSearchFocused = true
	m.gSearchInput.Focus()
	if m.nyaaTitleCache == nil {
		m.nyaaTitleCache = make(map[string]string)
	}
	return nil
}

func (m *Model) setSearchSource(src int) tea.Cmd {
	if src < 0 || src >= searchSourceCount {
		return nil
	}
	m.searchSource = src
	m.gSearchInput.Placeholder = i18n.T(m.searchExample())
	if isTorrentSearchSource(src) {
		m.lastTorrentSource = src
	}
	if src == searchTosho {
		if m.tosho.page < 1 {
			m.tosho.page = 1
		}
		if q := strings.TrimSpace(m.gSearchInput.Value()); q != "" && !looksLikeDirectToshoInput(q) && len(m.tosho.items) == 0 && !m.tosho.loading {
			m.tosho.page = 1
			return m.cmdToshoSearch(q, false)
		}
		return nil
	}
	if src == searchNyaa {
		m.initNyaaDefaultsFromSettings()
		if m.nyaaTitleCache == nil {
			m.nyaaTitleCache = make(map[string]string)
		}
		if q := strings.TrimSpace(m.gSearchInput.Value()); q != "" && !looksLikeDirectNyaaInput(q) && len(m.nyaaItems) == 0 && !m.nyaaLoading {
			m.nyaaPage = 1
			return m.cmdNyaaSearch(q)
		}
	} else {
		if q := strings.TrimSpace(m.gSearchInput.Value()); q != "" {
			m.gSearchQuery = q
			m.rebuildGlobalSearch()
		}
	}
	return nil
}

func looksLikeDirectNyaaInput(raw string) bool {
	s := strings.TrimSpace(raw)
	low := strings.ToLower(s)
	return strings.HasPrefix(low, "magnet:?") ||
		strings.HasPrefix(low, "https://nyaa.") ||
		strings.HasPrefix(low, "http://nyaa.") ||
		strings.HasPrefix(low, "https://sukebei.") ||
		strings.HasPrefix(low, "nyaa:") ||
		paths.HasToshoPrefix(s) || paths.IsToshoTorrent(s) // AnimeTosho links open anywhere
}

// torrentSourceForT is where 't' leads from the Anitsu search: the torrent
// site used last (Nyaa until AnimeTosho is opened).
func (m *Model) torrentSourceForT() int {
	if m.lastTorrentSource == searchTosho {
		return searchTosho
	}
	return searchNyaa
}

func torrentItemTarget(it nyaa.TorrentItem) string {
	src := strings.TrimSpace(it.ViewURL)
	if src == "" {
		src = strings.TrimSpace(it.Magnet)
	}
	if src == "" {
		src = strings.TrimSpace(it.TorrentURL)
	}
	if src == "" {
		src = strings.TrimSpace(it.InfoHash)
	}
	return paths.FormatNyaaTarget(src, "")
}

func (m *Model) cacheNyaaTitle(target, title string) {
	if target == "" || title == "" {
		return
	}
	if m.nyaaTitleCache == nil {
		m.nyaaTitleCache = make(map[string]string)
	}
	m.nyaaTitleCache[target] = title
}

func (m *Model) activeNyaaTargets() []string {
	if len(m.selected) > 0 {
		return m.selectedList()
	}
	if len(m.nyaaItems) > 0 && m.nyaaCur < len(m.nyaaItems) {
		it := m.nyaaItems[m.nyaaCur]
		t := torrentItemTarget(it)
		m.cacheNyaaTitle(t, it.Title)
		if t != "" {
			return []string{t}
		}
	}
	return nil
}

func (m *Model) cmdNyaaSearch(query string) tea.Cmd {
	m.nyaaSeq++
	seq := m.nyaaSeq
	m.nyaaLoading = true
	m.nyaaErr = ""

	cat := nyaa.CategoryOptions[m.nyaaCatIdx%len(nyaa.CategoryOptions)].ID
	flt := nyaa.FilterOptions[m.nyaaFilterIdx%len(nyaa.FilterOptions)].ID
	srt := nyaa.SortOptions[m.nyaaSortIdx%len(nyaa.SortOptions)].ID
	page := m.nyaaPage
	if page < 1 {
		page = 1
	}
	baseURL := m.settings.NyaaBaseURL
	ctx := m.ctx
	q := strings.TrimSpace(query)

	return func() tea.Msg {
		res, err := nyaa.Search(ctx, nyaa.SearchOptions{
			Query:    q,
			BaseURL:  baseURL,
			Category: cat,
			Filter:   flt,
			Sort:     srt,
			Order:    "desc",
			Page:     page,
		})
		return msgNyaaSearchDone{seq: seq, result: res, err: err}
	}
}

func (m *Model) startNyaaPeek(rawSource, titleHint string, knownSize int64) tea.Cmd {
	return m.startTorrentPeek(m.ctx, rawSource, titleHint, knownSize)
}

func (m *Model) startTorrentPeek(ctx context.Context, rawSource, titleHint string, knownSize int64) tea.Cmd {
	src := strings.TrimSpace(rawSource)
	if pt := paths.ParseTarget(src); pt.Kind == paths.TargetNyaa && pt.NyaaSource != "" {
		src = pt.NyaaSource
	}
	if src == "" {
		return nil
	}
	if m.peekCancel != nil {
		m.peekCancel()
		m.peekCancel = nil
	}
	m.peekSeq++
	seq := m.peekSeq
	m.peekOf, m.peekFor, m.peekLoose = peekTorrent, nil, false
	m.nyaaPeekSource = src
	m.peekTarget = paths.FormatNyaaTarget(src, "")
	m.peekName = nonEmptyStr(titleHint, src)
	m.peekSize = knownSize
	m.peekNeedPass = false
	m.peekLoading = true
	m.peekErr = ""
	m.peekIndex = nil
	m.peekRows = nil
	m.peekSelected = make(map[string]bool)
	m.peekCurDir = ""
	m.peekPendingFocus = ""
	m.peekFilter = ""
	m.stopEditTyping()
	m.peekFilterMode = false
	m.peekFilterIn.SetValue("")
	m.peekFilterIn.Blur()
	m.peekCur = 0
	m.peekStartedAt = time.Now()
	m.peekDiscovered = nil
	m.modalScroll = 0
	m.modal = ModalRemotePeek

	pCtx, cancel := context.WithCancel(ctx)
	m.peekCancel = cancel
	baseURL := m.settings.NyaaBaseURL

	return func() tea.Msg {
		meta, err := nyaa.FetchTorrentMeta(pCtx, src, nyaa.MetaOptions{BaseURL: baseURL})
		return msgNyaaPeekDone{seq: seq, source: src, meta: meta, err: err}
	}
}

func (m *Model) handleNyaaSearchDone(msg msgNyaaSearchDone) {
	if msg.seq != m.nyaaSeq {
		return
	}
	m.nyaaLoading = false
	if msg.err != nil {
		m.nyaaErr = msg.err.Error()
		m.nyaaItems = nil
		m.nyaaHasNext = false
		return
	}
	m.nyaaErr = ""
	m.nyaaItems = msg.result.Items
	m.nyaaPage = max(1, msg.result.Page)
	m.nyaaHasNext = msg.result.HasNextPage
	m.nyaaCur = 0
	m.nyaaOff = 0
	for _, it := range m.nyaaItems {
		m.cacheNyaaTitle(torrentItemTarget(it), it.Title)
	}
}

func (m *Model) handleNyaaPeekDone(msg msgNyaaPeekDone) {
	if msg.seq != m.peekSeq || m.peekOf != peekTorrent {
		return
	}
	m.peekLoading = false
	if m.peekCancel != nil {
		m.peekCancel()
		m.peekCancel = nil
	}
	if msg.err != nil {
		m.peekErr = msg.err.Error()
		return
	}
	entries := make([]crypto.TarEntryMeta, 0, len(msg.meta.Files))
	for _, f := range msg.meta.Files {
		entries = append(entries, crypto.TarEntryMeta{
			Path: strings.Trim(strings.ReplaceAll(f.Path, "\\", "/"), "/"),
			Size: f.Size,
		})
	}
	idx := &archive.ArchiveIndex{
		Target:     paths.FormatNyaaTarget(msg.source, ""),
		Name:       msg.meta.Title,
		TotalFiles: len(entries),
		TotalBytes: msg.meta.TotalSize,
		Entries:    entries,
	}
	m.peekIndex = idx
	if msg.meta.Title != "" {
		m.peekName = msg.meta.Title
	}
	m.peekSize = msg.meta.TotalSize
	m.cacheNyaaTitle(idx.Target, m.peekName)
	m.rebuildPeekRows()
	m.goInPeek()
}

func (m *Model) handleNyaaListKey(key string) (tea.Model, tea.Cmd) {
	switch key {
	case "t":
		return m, m.setSearchSource(searchAnitsu)
	case "f", "/":
		m.gSearchFocused = true
		m.gSearchInput.Focus()
	case "C":
		m.nyaaCatIdx = (m.nyaaCatIdx + 1) % len(nyaa.CategoryOptions)
		m.nyaaPage = 1
		return m, m.cmdNyaaSearch(m.gSearchInput.Value())
	case "T":
		m.nyaaFilterIdx = (m.nyaaFilterIdx + 1) % len(nyaa.FilterOptions)
		m.nyaaPage = 1
		return m, m.cmdNyaaSearch(m.gSearchInput.Value())
	case "K":
		m.nyaaSortIdx = (m.nyaaSortIdx + 1) % len(nyaa.SortOptions)
		m.nyaaPage = 1
		return m, m.cmdNyaaSearch(m.gSearchInput.Value())
	case "]":
		if m.nyaaHasNext && !m.nyaaLoading {
			m.nyaaPage++
			return m, m.cmdNyaaSearch(m.gSearchInput.Value())
		}
	case "[":
		if m.nyaaPage > 1 && !m.nyaaLoading {
			m.nyaaPage--
			return m, m.cmdNyaaSearch(m.gSearchInput.Value())
		}
	case "r":
		if !m.nyaaLoading {
			return m, m.cmdNyaaSearch(m.gSearchInput.Value())
		}
	case "esc":
		if strings.TrimSpace(m.gSearchInput.Value()) != "" || len(m.nyaaItems) > 0 {
			m.gSearchInput.SetValue("")
			m.nyaaItems = nil
			m.nyaaErr = ""
			m.nyaaLoading = false
			m.nyaaCur = 0
			m.nyaaOff = 0
			m.nyaaPage = 1
			m.nyaaHasNext = false
		} else {
			m.tab = m.prevTab
		}
	case "up", "k":
		if m.nyaaCur > 0 {
			m.nyaaCur--
		} else {
			m.gSearchFocused = true
			m.gSearchInput.Focus()
		}
	case "down", "j":
		if m.nyaaCur+1 < len(m.nyaaItems) {
			m.nyaaCur++
		}
	case "pgup":
		m.nyaaCur = max(0, m.nyaaCur-10)
	case "pgdown":
		m.nyaaCur = min(max(0, len(m.nyaaItems)-1), m.nyaaCur+10)
	case "g":
		m.nyaaCur = 0
	case "G":
		m.nyaaCur = max(0, len(m.nyaaItems)-1)
	case " ":
		if len(m.nyaaItems) > 0 && m.nyaaCur < len(m.nyaaItems) {
			it := m.nyaaItems[m.nyaaCur]
			target := torrentItemTarget(it)
			m.cacheNyaaTitle(target, it.Title)
			m.toggleSelected(target)
			if m.nyaaCur+1 < len(m.nyaaItems) {
				m.nyaaCur++
			}
		}
	case "c":
		m.clearSelection()
		m.setToast(i18n.T("Selection cleared"), false)
	case "i":
		if len(m.nyaaItems) > 0 && m.nyaaCur < len(m.nyaaItems) {
			it := m.nyaaItems[m.nyaaCur]
			return m, m.openInspectModal(torrentItemTarget(it))
		}
	case "enter", "p", "l", "right":
		if len(m.nyaaItems) > 0 && m.nyaaCur < len(m.nyaaItems) {
			it := m.nyaaItems[m.nyaaCur]
			target := torrentItemTarget(it)
			m.cacheNyaaTitle(target, it.Title)
			return m, m.startNyaaPeek(target, it.Title, it.SizeBytes)
		}
	case "z":
		targets := m.activeNyaaTargets()
		if len(targets) > 0 {
			return m, m.openSizeModal(targets)
		}
	case "d", "s", "w", "P":
		targets := m.activeNyaaTargets()
		if len(targets) > 0 {
			cmd, _ := m.dispatchTargetAction(key, targets, true, len(m.selected) > 0)
			return m, cmd
		}
	}
	return m, nil
}

func (m *Model) viewNyaaSearchList(w, h int) string {
	var topLines []string
	m.gSearchInput.Width = max(8, w-14)
	promptSt := styleMuted
	if m.gSearchFocused {
		promptSt = styleAccent
	}
	topLines = append(topLines, " "+promptSt.Render("› Nyaa: ")+inputView(m.gSearchInput))
	m.frame.inputRow = 0

	catLbl := nyaa.CategoryOptions[m.nyaaCatIdx%len(nyaa.CategoryOptions)].Label
	fltLbl := nyaa.FilterOptions[m.nyaaFilterIdx%len(nyaa.FilterOptions)].Label
	srtLbl := nyaa.SortOptions[m.nyaaSortIdx%len(nyaa.SortOptions)].Label

	metaLine := fmt.Sprintf("%s · %s · %s · p%d", catLbl, fltLbl, srtLbl, max(1, m.nyaaPage))
	switch {
	case m.nyaaLoading:
		topLines = append(topLines, " "+styleCyan.Render(m.spin())+styleMuted.Render(truncW(i18n.F(" Searching Nyaa… %s", metaLine), w-4)))
	case m.nyaaErr != "":
		topLines = append(topLines, noteLines(styleRed, glyphErr+" "+m.nyaaErr, w)...)
	default:
		if len(m.nyaaItems) > 0 {
			metaLine = fmt.Sprintf("%d res · p%d · %s · %s", len(m.nyaaItems), max(1, m.nyaaPage), catLbl, srtLbl)
		}
		topLines = append(topLines, noteLines(styleMuted, metaLine, w)...)
	}

	previewBlock, previewH := m.focusedPreviewBlock(w, h, len(topLines), func() (string, string, string) {
		if len(m.nyaaItems) == 0 || m.nyaaCur >= len(m.nyaaItems) {
			return "", "", ""
		}
		it := m.nyaaItems[m.nyaaCur]
		tag := fmt.Sprintf("%s · S:%d L:%d", it.SizeText, it.Seeders, it.Leechers)
		if it.Trusted {
			tag = i18n.F("★ Trusted · %s", tag)
		}
		cleanDir := "→ " + nyaa.ExtractCleanAnimeTitle(it.Title) + "/"
		if it.ViewURL != "" {
			cleanDir += " · " + it.ViewURL
		}
		return it.Title, tag, cleanDir
	})

	availH := max(2, h-len(topLines)-previewH)
	rowH := 1
	if m.isNarrow() {
		rowH = 2
	}
	visibleRows := max(1, availH/rowH)
	if m.nyaaCur < m.nyaaOff {
		m.nyaaOff = m.nyaaCur
	}
	if m.nyaaCur >= m.nyaaOff+visibleRows {
		m.nyaaOff = m.nyaaCur - visibleRows + 1
	}
	if arrows := scrollBadge(m.nyaaOff, visibleRows, len(m.nyaaItems)); arrows != "" {
		topLines[len(topLines)-1] = truncW(topLines[len(topLines)-1]+" "+styleDim.Render(arrows), w)
	}

	var lb listBuf
	switch {
	case len(m.nyaaItems) == 0 && !m.nyaaLoading && m.nyaaErr == "":
		lb.text("")
		lb.note(styleMuted, i18n.T("Type an anime/release and Enter (or paste a magnet:/URL)."), w)
		lb.note(styleDim, i18n.T("t: back to the Anitsu search · Ctrl+S: AnimeTosho"), w)
	case m.nyaaLoading && len(m.nyaaItems) == 0:
		lb.text(" " + styleCyan.Render(m.spin()) + styleMuted.Render(i18n.T(" Asking Nyaa for torrents…")))
	default:
		end := min(len(m.nyaaItems), m.nyaaOff+visibleRows)
		for i := m.nyaaOff; i < end; i++ {
			it := m.nyaaItems[i]
			focused := !m.gSearchFocused && i == m.nyaaCur
			checked := m.selected[torrentItemTarget(it)]
			icon := fmt.Sprintf("[S:%d]", it.Seeders)
			if it.Trusted {
				icon = fmt.Sprintf("★[S:%d]", it.Seeders)
			} else if it.Remake {
				icon = fmt.Sprintf("![S:%d]", it.Seeders)
			}
			meta := fmt.Sprintf("%s · L:%d", it.SizeText, it.Leechers)
			lb.add(i, renderListItem(w, m.isNarrow(), focused, checked, icon, it.Title, meta)...)
		}
	}
	m.recordList(len(topLines), w, availH, &lb)
	return composePane(w, h, topLines, lb.lines, previewBlock)
}

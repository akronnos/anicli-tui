package tui

import (
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"anicli-tui/internal/catalog"
	"anicli-tui/internal/config"
	"anicli-tui/internal/inspect"
	"anicli-tui/internal/mal"
	"anicli-tui/internal/nyaa"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/player"
	"anicli-tui/internal/transfer"
)

// paneHeader renders the first line of a list pane: an accent title, muted
// detail text and (optionally) a spinner + scroll arrows on the right.
func (m *Model) paneHeader(w int, title, detail string, loading bool, arrows string) string {
	left := " " + styleSection.Render(title)
	if detail != "" {
		left += styleMuted.Render(" " + detail)
	}
	right := ""
	if loading {
		right = styleCyan.Render(m.spin())
	}
	if arrows != "" {
		if right != "" {
			right += " "
		}
		right += styleDim.Render(arrows)
	}
	if right == "" {
		return truncW(left, w)
	}
	rw := ansi.StringWidth(right)
	left = truncW(left, max(4, w-rw-2))
	gap := max(1, w-ansi.StringWidth(left)-rw-1)
	return left + strings.Repeat(" ", gap) + right
}

// filterLine renders the active/persisted filter row (shared by all tabs).
func (m *Model) filterLine(w int, active bool, persisted string) (string, bool) {
	if active {
		m.filterInput.Width = max(8, w-12)
		return " " + styleAccent.Render("Filtro ") + inputView(m.filterInput), true
	}
	if q := strings.TrimSpace(persisted); q != "" {
		return " " + styleAmber.Render(truncW("Filtro: "+q, w-14)) + styleDim.Render("  Esc limpa"), true
	}
	return "", false
}

func (m *Model) browserCrumb() (title, detail string) {
	var dirFileBytes int64
	dirFileCount := 0
	for _, f := range m.visFiles {
		if !f.IsDirectory && f.Size > 0 {
			dirFileCount++
			dirFileBytes += f.Size
		}
	}
	detail = nItens(len(m.visFiles))
	if dirFileCount > 0 {
		detail = fmt.Sprintf("%s · %s", nItens(len(m.visFiles)), transfer.FormatBytes(dirFileBytes))
	}
	title = "/"
	if strings.HasPrefix(m.curPath, paths.WorldsubTargetPrefix) {
		rel := strings.TrimPrefix(m.curPath, paths.WorldsubTargetPrefix+"/0:")
		rel = strings.TrimLeft(strings.TrimPrefix(rel, paths.WorldsubTargetPrefix), "/")
		title = "World Cloud"
		if rel != "" {
			title = "World/" + rel
		}
	} else if m.curPath != "" {
		title = "/" + m.curPath
	}
	return title, detail
}

func (m *Model) viewBrowserList(w, h int) string {
	var topLines []string
	title, detail := m.browserCrumb()
	// Breadcrumb truncated from the LEFT so the current folder stays visible.
	crumbMax := max(8, w-ansi.StringWidth(detail)-6)
	title = truncLeft(title, crumbMax)
	topLines = append(topLines, "")
	if fl, ok := m.filterLine(w, m.filterActive && m.tab == TabBrowser, m.browserFilter); ok {
		topLines = append(topLines, fl)
	}

	previewBlock, previewH := m.focusedPreviewBlock(w, h, len(topLines), func() (string, string, string) {
		if len(m.visFiles) == 0 || m.browserCur >= len(m.visFiles) {
			return "", "", ""
		}
		f := m.visFiles[m.browserCur]
		rp := paths.JoinRemote(m.curPath, f.Name)
		dispName := f.Name
		tag := "PASTA"
		if f.Name == paths.WorldsubTargetPrefix+"/0:" {
			dispName = "World Cloud (worldsub)"
			tag = "NUVEM PÚBLICA"
		} else if !f.IsDirectory {
			tag = m.seenTag(player.CloudFile(rp, f.Size), transfer.FormatBytes(f.Size))
		} else if cs, ok := m.folderSizes[strings.Trim(rp, "/")]; ok && cs.Bytes > 0 {
			tag = fmt.Sprintf("PASTA · %s (%d)", transfer.FormatBytes(cs.Bytes), cs.Files)
		}
		if f.IsDirectory {
			tag = withMark(m.folderMark(f.Name), tag)
		}
		return dispName, tag, rp
	})

	availH := max(2, h-len(topLines)-previewH)
	rowH := 1
	if m.isNarrow() {
		rowH = 2
	}
	visibleRows := max(1, availH/rowH)
	if m.browserCur < m.browserOff {
		m.browserOff = m.browserCur
	}
	if m.browserCur >= m.browserOff+visibleRows {
		m.browserOff = m.browserCur - visibleRows + 1
	}
	if maxOff := max(0, len(m.visFiles)-visibleRows); m.browserOff > maxOff {
		m.browserOff = maxOff
	}
	topLines[0] = m.paneHeader(w, title, detail, m.dirLoading, scrollBadge(m.browserOff, visibleRows, len(m.visFiles)))

	var lb listBuf
	if len(m.visFiles) == 0 {
		if m.dirLoading {
			lb.text("", " "+styleCyan.Render(m.spin())+styleMuted.Render(" Carregando pasta…"))
		} else {
			lb.text("", " "+styleMuted.Render("Pasta vazia."))
		}
	} else {
		end := min(len(m.visFiles), m.browserOff+visibleRows)
		for i := m.browserOff; i < end; i++ {
			f := m.visFiles[i]
			rp := paths.JoinRemote(m.curPath, f.Name)
			checked := m.selected[rp]
			focused := i == m.browserCur
			icon := glyphDir
			if !f.IsDirectory {
				icon = m.fileIcon(player.CloudFile(rp, f.Size))
			}
			dispName := f.Name
			meta := transfer.FormatBytes(f.Size)
			if f.Name == paths.WorldsubTargetPrefix+"/0:" {
				icon = glyphCloud
				dispName = "World Cloud (worldsub)"
				meta = "público"
			} else if f.IsDirectory {
				meta = ""
				if cs, ok := m.folderSizes[strings.Trim(rp, "/")]; ok && cs.Bytes > 0 {
					meta = fmt.Sprintf("%s · %d arq", transfer.FormatBytes(cs.Bytes), cs.Files)
				}
				meta = withMark(m.folderMark(f.Name), meta)
			}
			lb.add(i, renderListItem(w, m.isNarrow(), focused, checked, icon, dispName, meta)...)
		}
	}
	m.recordList(len(topLines), w, availH, &lb)
	return composePane(w, h, topLines, lb.lines, previewBlock)
}

func (m *Model) viewSearchList(w, h int) string {
	switch m.searchSource {
	case searchNyaa:
		return m.viewNyaaSearchList(w, h)
	case searchTosho:
		return m.viewToshoSearchList(w, h)
	}
	var topLines []string
	m.gSearchInput.Width = max(8, w-14)
	promptSt := styleMuted
	if m.gSearchFocused {
		promptSt = styleAccent
	}
	topLines = append(topLines, " "+promptSt.Render("› Buscar: ")+inputView(m.gSearchInput))
	m.frame.inputRow = 0

	q := strings.TrimSpace(m.gSearchQuery)
	status := ""
	switch {
	case q == "":
		status = styleDim.Render("Anitsu + Catálogo + World Cloud · t/Ctrl+S: Nyaa, AnimeTosho")
	case m.gSearchLoading:
		status = styleCyan.Render(m.spin()) + styleMuted.Render(fmt.Sprintf(" %d locais · consultando nuvem…", len(m.gSearchHits)))
	case m.gSearchErr != "":
		status = styleAmber.Render(fmt.Sprintf("%d locais (nuvem: %s)", len(m.gSearchHits), m.gSearchErr))
	default:
		exactCount := 0
		for _, hit := range m.gSearchHits {
			if !hit.Approx {
				exactCount++
			}
		}
		approxCount := len(m.gSearchHits) - exactCount
		txt := fmt.Sprintf("%d resultado(s)", len(m.gSearchHits))
		if approxCount > 0 {
			txt = fmt.Sprintf("%d resultado(s) · %d exatos · %d aprox.", len(m.gSearchHits), exactCount, approxCount)
		}
		status = styleMuted.Render(txt)
	}
	topLines = append(topLines, wrapStyled(" "+status, w-1)...)

	previewBlock, previewH := m.focusedPreviewBlock(w, h, len(topLines), func() (string, string, string) {
		if len(m.gSearchHits) == 0 || m.gSearchCur >= len(m.gSearchHits) {
			return "", "", ""
		}
		hit := m.gSearchHits[m.gSearchCur]
		tag := strings.ToUpper(nonEmptyStr(hit.Kind, "PASTA"))
		if hit.Approx {
			tag += " • APROX"
		}
		return hit.Name, tag, hit.Path
	})

	availH := max(2, h-len(topLines)-previewH)
	rowH := 1
	if m.isNarrow() {
		rowH = 2
	}
	visibleRows := max(1, availH/rowH)
	if m.gSearchCur < m.gSearchOff {
		m.gSearchOff = m.gSearchCur
	}
	if m.gSearchCur >= m.gSearchOff+visibleRows {
		m.gSearchOff = m.gSearchCur - visibleRows + 1
	}
	if arrows := scrollBadge(m.gSearchOff, visibleRows, len(m.gSearchHits)); arrows != "" {
		topLines[len(topLines)-1] = truncW(topLines[len(topLines)-1]+" "+styleDim.Render(arrows), w)
	}

	var lb listBuf
	if q == "" {
		lb.text("")
		lb.note(styleMuted, "Digite o nome (ex.: re:zero, 86) e Enter.", w)
		lb.note(styleDim, "↓ vai aos resultados · Espaço marca · d baixa", w)
	} else if len(m.gSearchHits) == 0 {
		if m.gSearchLoading {
			lb.text(" " + styleCyan.Render(m.spin()) + styleMuted.Render(" Buscando na nuvem Anitsu…"))
		} else {
			lb.text(" " + styleMuted.Render("Nenhum resultado encontrado."))
		}
	} else {
		end := min(len(m.gSearchHits), m.gSearchOff+visibleRows)
		for i := m.gSearchOff; i < end; i++ {
			hit := m.gSearchHits[i]
			checked := m.selected[hit.Path]
			focused := !m.gSearchFocused && i == m.gSearchCur
			tag := hit.Kind
			if hit.Approx {
				tag = "~" + tag
			}
			var metaParts []string
			if paths.IsWorldsubTarget(hit.Path) {
				metaParts = append(metaParts, "WORLD")
			}
			if m.malConnected {
				if mit, ok := m.malIndex.Lookup(hit.MALID, hit.Path); ok {
					metaParts = append(metaParts, mal.FormatInlineBadge(mit))
				}
			}
			if tag != "" && !(paths.IsWorldsubTarget(hit.Path) && strings.EqualFold(tag, "Catálogo")) {
				metaParts = append(metaParts, strings.ToUpper(tag))
			}
			if hit.Year != nil {
				metaParts = append(metaParts, fmt.Sprintf("%d", *hit.Year))
			}
			if hit.Score != nil {
				metaParts = append(metaParts, fmt.Sprintf("★%.1f", *hit.Score))
			}
			if cs, ok := m.folderSizes[strings.Trim(hit.Path, "/")]; ok && cs.Bytes > 0 {
				metaParts = append(metaParts, transfer.FormatBytes(cs.Bytes))
			}
			meta := withMark(m.hitMark(hit), strings.Join(metaParts, " · "))
			icon := glyphDir
			if looksLikeFilePath(hit.Path) {
				icon = m.fileIcon(player.CloudFile(hit.Path, 0))
			}
			lb.add(i, renderListItem(w, m.isNarrow(), focused, checked, icon, hit.Name, meta)...)
		}
	}
	m.recordList(len(topLines), w, availH, &lb)
	return composePane(w, h, topLines, lb.lines, previewBlock)
}

func (m *Model) viewCatalogList(w, h int) string {
	var topLines []string
	letterTag := "Todos"
	if m.catLetter != 0 {
		letterTag = string(m.catLetter)
	}
	topLines = append(topLines, "")
	if fl, ok := m.filterLine(w, m.filterActive && m.tab == TabCatalog, m.catFilter); ok {
		topLines = append(topLines, fl)
	}
	topLines = append(topLines, m.catPickedLine(w)...)

	previewBlock, previewH := m.focusedPreviewBlock(w, h, len(topLines), func() (string, string, string) {
		if len(m.catVis) == 0 || m.catCur >= len(m.catVis) {
			return "", "", ""
		}
		e := m.catVis[m.catCur]
		meta := formatCatalogEntryMeta(e)
		if m.malConnected {
			if mit, ok := m.malIndex.Lookup(e.MALID, e.Folder()); ok {
				badge := mal.FormatInlineBadge(mit)
				if meta != "" {
					meta = badge + " · " + meta
				} else {
					meta = badge
				}
			}
		}
		if g := e.GenreLabels(); len(g) > 0 {
			g = g[:min(3, len(g))]
			meta = joinDots(meta, strings.Join(g, ", "))
		}
		return e.Title, withMark(m.animeMark(e.Folder(), e.MALID, e.Title, e.Year), meta), e.Folder()
	})

	availH := max(2, h-len(topLines)-previewH)
	rowH := 1
	if m.isNarrow() {
		rowH = 2
	}
	visibleRows := max(1, availH/rowH)
	if m.catCur < m.catOff {
		m.catOff = m.catCur
	}
	if m.catCur >= m.catOff+visibleRows {
		m.catOff = m.catCur - visibleRows + 1
	}
	detail := fmt.Sprintf("[%s] %d", letterTag, len(m.catVis))
	if m.catPicked.Empty() {
		detail += " · f gêneros"
	}
	if w >= 52 {
		detail += " · [ ] letra"
	}
	topLines[0] = m.paneHeader(w, "Catálogo", detail, m.catLoading || m.wsLoading, scrollBadge(m.catOff, visibleRows, len(m.catVis)))

	var lb listBuf
	if len(m.catVis) == 0 {
		if m.catLoading || m.wsLoading {
			lb.text("", " "+styleCyan.Render(m.spin())+styleMuted.Render(" Carregando catálogo…"))
		} else {
			lb.text("", " "+styleMuted.Render("Sem resultados."))
		}
	} else {
		end := min(len(m.catVis), m.catOff+visibleRows)
		for i := m.catOff; i < end; i++ {
			e := m.catVis[i]
			checked := m.selected[e.Folder()]
			focused := i == m.catCur
			meta := formatCatalogEntryMeta(e)
			if paths.IsWorldsubTarget(e.Folder()) {
				if meta != "" {
					meta = "WORLD · " + meta
				} else {
					meta = "WORLD"
				}
			}
			if m.malConnected {
				if mit, ok := m.malIndex.Lookup(e.MALID, e.Folder()); ok {
					badge := mal.FormatInlineBadge(mit)
					if meta != "" {
						meta = badge + " · " + meta
					} else {
						meta = badge
					}
				}
			}
			if cs, ok := m.folderSizes[strings.Trim(e.Folder(), "/")]; ok && cs.Bytes > 0 {
				if meta != "" {
					meta += " · " + transfer.FormatBytes(cs.Bytes)
				} else {
					meta = transfer.FormatBytes(cs.Bytes)
				}
			}
			meta = withMark(m.animeMark(e.Folder(), e.MALID, e.Title, e.Year), meta)
			lb.add(i, renderListItem(w, m.isNarrow(), focused, checked, glyphDir, e.Title, meta)...)
		}
	}
	m.recordList(len(topLines), w, availH, &lb)
	return composePane(w, h, topLines, lb.lines, previewBlock)
}

// renderSimpleRow is a focusable row without a selection mark (lists,
// settings): gutter + icon + name + right-aligned meta.
func renderSimpleRow(w int, focused bool, icon, name, meta string) string {
	icSt := iconStyle(icon)
	metaW := min(ansi.StringWidth(meta), max(0, w/2))
	nameW := max(6, w-4-ansi.StringWidth(icon)-metaW)
	metaCell := truncW(meta, metaW)
	if focused {
		hl := func(st lipgloss.Style) lipgloss.Style { return st.Background(colorHighlight) }
		row := hl(styleAccent).Render(glyphFocusBar) + hl(styleRowFocused).Render(" ") + hl(icSt).Render(icon) +
			styleRowFocused.Render(" "+padRightW(name, nameW)+" ") + styleRowFocusedMuted.Render(metaCell)
		return padRightW(truncW(row, w), w)
	}
	return truncW("  "+icSt.Render(icon)+" "+styleRowNormal.Render(padRightW(name, nameW))+" "+styleMuted.Render(metaCell), w)
}

func (m *Model) viewListsPane(w, h int) string {
	topLines := []string{""}
	var lb listBuf
	if len(m.savedLists) == 0 {
		topLines[0] = m.paneHeader(w, "Listas salvas", "0", false, "")
		lb.text("")
		lb.note(styleMuted, "Nenhuma lista salva.", w)
		lb.note(styleDim, "Marque itens com Espaço e aperte w (ou n aqui).", w)
		m.recordList(len(topLines), w, h-len(topLines), &lb)
		return composePane(w, h, topLines, lb.lines, "")
	}

	previewBlock, previewH := m.focusedPreviewBlock(w, h, len(topLines), func() (string, string, string) {
		if len(m.savedLists) == 0 || m.listCur >= len(m.savedLists) {
			return "", "", ""
		}
		l := m.savedLists[m.listCur]
		meta := fmt.Sprintf("%d item(ns)", l.Count)
		firstItem := ""
		if len(m.listPreview) > 0 {
			_, lbl, _ := paths.FormatTargetDisplay(m.listPreview[0])
			firstItem = lbl
		}
		return l.Name, meta, firstItem
	})

	availH := max(2, h-len(topLines)-previewH)
	// Narrow screens show the list contents below the names; wide screens
	// show them in the details panel instead.
	maxLists := availH
	if m.isNarrow() {
		maxLists = max(2, availH/2)
		if availH <= 6 {
			maxLists = max(1, availH-2)
		}
	}
	if m.listCur < m.listOff {
		m.listOff = m.listCur
	}
	if m.listCur >= m.listOff+maxLists {
		m.listOff = m.listCur - maxLists + 1
	}
	topLines[0] = m.paneHeader(w, "Listas salvas", fmt.Sprintf("%d", len(m.savedLists)), false, scrollBadge(m.listOff, maxLists, len(m.savedLists)))

	end := min(len(m.savedLists), m.listOff+maxLists)
	for i := m.listOff; i < end; i++ {
		l := m.savedLists[i]
		lb.add(i, renderSimpleRow(w, i == m.listCur, glyphText, l.Name, nItens(l.Count)))
	}

	if remain := availH - len(lb.lines); m.isNarrow() && remain >= 3 {
		lb.text(dividerLine(w), " "+styleSection.Render("Conteúdo da lista"))
		itemSlots := availH - len(lb.lines)
		for i, it := range m.listPreview {
			if i >= itemSlots {
				break
			}
			badge, lbl, _ := paths.FormatTargetDisplay(it)
			lineTxt := fmt.Sprintf("%d. %s %s", i+1, badge, lbl)
			if badge == "[Anitsu]" {
				lineTxt = fmt.Sprintf("%d. %s", i+1, it)
			}
			lb.text(" " + styleMuted.Render(truncW(lineTxt, w-2)))
		}
	}
	m.recordList(len(topLines), w, availH, &lb)
	return composePane(w, h, topLines, lb.lines, previewBlock)
}

func snapshotDisplayProgress(snap transfer.Snapshot) (pct float64, speedLabel string) {
	if snap.Stage == transfer.StageTranscoding && snap.EncodePercent > 0 {
		pct = snap.EncodePercent
	} else if snap.TotalBytes > 0 {
		pct = float64(snap.DoneBytes) / float64(snap.TotalBytes) * 100
	} else if snap.Stage == transfer.StageDone {
		pct = 100
	}
	if pct > 100 {
		pct = 100
	} else if pct < 0 {
		pct = 0
	}
	speedLabel = transfer.FormatSpeed(snap.SpeedBPS)
	if snap.Stage == transfer.StageIdle {
		speedLabel = "fila"
	} else if snap.Stage == transfer.StageTranscoding {
		if snap.EncodeSpeed != "" {
			speedLabel = snap.EncodeSpeed
		} else if snap.SpeedBPS <= 0 {
			speedLabel = "re-enc"
		}
	}
	return pct, speedLabel
}

func (m *Model) viewTransfersPane(w, h int) string {
	m.jobsMu.Lock()
	jobs := append([]*TransferJob(nil), m.jobs...)
	queuedCount := len(m.jobQueue)
	notes := make([]string, len(jobs))
	now := time.Now()
	for i, j := range jobs {
		notes[i] = m.jobNote(j, now)
	}
	m.jobsMu.Unlock()

	topLines := []string{""}
	detail := ""
	if queuedCount > 0 {
		detail = fmt.Sprintf("%d na fila", queuedCount)
	}

	var lb listBuf
	if len(jobs) == 0 {
		topLines[0] = m.paneHeader(w, "Transferências", detail, false, "")
		lb.text("")
		lb.note(styleMuted, "Nenhuma transferência ativa ou recente.", w)
		lb.note(styleDim, "Marque itens e use d (baixar) ou s (stream).", w)
		m.recordList(len(topLines), w, h-1, &lb)
		return composePane(w, h, topLines, lb.lines, "")
	}
	cur := min(m.transfCur, len(jobs)-1)

	// The cards say everything but the names, which are whole down here.
	previewBlock, previewH := m.focusedPreviewBlock(w, h, len(topLines), func() (string, string, string) {
		j := jobs[cur]
		snap := j.Tracker.Snapshot()
		if snap.Stage == transfer.StageDone || snap.Stage == transfer.StageIdle {
			return j.Label, "", ""
		}
		return j.Label, snap.CurrentFile, ""
	})

	availH := max(3, h-len(topLines)-previewH)
	compact := availH < 10 // short screens: the software keyboard is open
	cards := make([][]string, len(jobs))
	heights := make([]int, len(jobs))
	for i, j := range jobs {
		if j.Kind == jobKindPlay {
			cards[i] = m.playJobCard(j, i == cur, w, compact)
		} else {
			cards[i] = m.transferCard(j, i == cur, w, compact, notes[i])
		}
		heights[i] = len(cards[i])
	}
	off, end := scrollWindow(m.transfOff, cur, availH, heights)
	m.transfOff = off
	arrows := scrollBadge(off, end-off, len(jobs))
	if arrows != "" {
		arrows = fmt.Sprintf("%d/%d %s", cur+1, len(jobs), arrows)
	}
	topLines[0] = m.paneHeader(w, "Transferências", detail, false, arrows)
	for i := off; i < end; i++ {
		lb.add(i, cards[i]...)
	}
	m.recordList(len(topLines), w, availH, &lb)
	return composePane(w, h, topLines, lb.lines, previewBlock)
}

// transferCard draws one transfer: its name, progress, numbers and, on as
// many lines as it takes, what it has to say, and note: what a kept one waits
// for. Compact cards keep to three lines unless they are focused.
func (m *Model) transferCard(j *TransferJob, focused bool, w int, compact bool, note string) []string {
	snap := j.Tracker.Snapshot()
	pct, speedLabel := snapshotDisplayProgress(snap)
	isDone := snap.Stage == transfer.StageDone
	isErr := snap.Stage == transfer.StageError
	isPaused := snap.Stage == transfer.StagePaused || snap.Stage == transfer.StageCancelled
	isIdle := snap.Stage == transfer.StageIdle
	sc := stageColor(isDone, isErr, isPaused, isIdle)
	stageSt := lipgloss.NewStyle().Bold(true).Foreground(sc)
	if isIdle {
		stageSt = styleMuted
	}

	badge := "[" + compactStageBadge(snap.Stage) + "]"
	labelW := max(4, w-3-ansi.StringWidth(badge))
	var title string
	if focused {
		hl := styleRowFocused
		title = styleAccent.Background(colorHighlight).Render(glyphFocusBar) + hl.Render(" ") +
			stageSt.Background(colorHighlight).Render(badge) +
			hl.Render(" "+padRightW(j.Label, labelW))
	} else {
		title = "  " + stageSt.Render(badge) + " " + styleRowNormal.Render(truncW(j.Label, labelW))
	}
	barW := max(10, min(60, w-20))
	card := []string{
		truncW(title, w),
		truncW("   "+renderProgressBarColor(pct, barW, sc)+styleRowNormal.Render(fmt.Sprintf(" %3.0f%% ", pct))+styleCyan.Render(speedLabel), w),
	}
	most := 6 // lines one message may take
	if focused {
		most = 10
	}
	elapsed := transfer.FormatElapsed(snap.Elapsed)

	if compact {
		most = 1
		if focused {
			most = 3
		}
		switch {
		case note != "" && isErr && snap.Err != nil:
			card = append(card, cardLines(styleRed, glyphErr+" "+snap.Err.Error(), w, 1)...)
			return append(card, cardLines(styleAmber, note, w, most)...)
		case note != "":
			return append(card, cardLines(styleAmber, note, w, most)...)
		case isIdle:
			return append(card, cardLines(styleMuted, nonEmptyStr(snap.Message, "Na fila aguardando…"), w, most)...)
		case isErr && snap.Err != nil:
			return append(card, cardLines(styleRed, glyphErr+" "+snap.Err.Error(), w, most)...)
		case isDone:
			return append(card, cardLines(styleGreen, fmt.Sprintf("%d/%d · %s · %s",
				snap.DoneFiles, snap.TotalFiles, transfer.FormatBytes(snap.DoneBytes), elapsed), w, most)...)
		}
		numbers, st := fmt.Sprintf("%d/%d · %s/%s · %s%s",
			snap.DoneFiles, snap.TotalFiles,
			transfer.FormatBytes(snap.DoneBytes), transfer.FormatBytes(snap.TotalBytes),
			elapsed, etaText(snap.ETA)), styleMuted
		if snap.Caution != "" && !focused { // which says it once focused
			numbers, st = "⚠ "+numbers, styleAmber
		}
		card = append(card, cardLines(st, numbers, w, most)...)
		if snap.Caution != "" && focused {
			card = append(card, cardLines(styleAmber, "⚠ "+snap.Caution, w, most)...)
		}
		return card
	}

	if isIdle {
		card = append(card, cardLines(styleMuted, nonEmptyStr(snap.Message, "Aguardando na fila…"), w, most)...)
		if note != "" {
			card = append(card, cardLines(styleAmber, note, w, most)...)
		} else {
			card = append(card, cardLines(styleDim, "Inicia automaticamente após o item anterior", w, most)...)
		}
		return append(card, "")
	}

	stats := filesText(snap) + " · " + transfer.FormatBytes(snap.DoneBytes)
	if !isDone {
		stats += "/" + transfer.FormatBytes(snap.TotalBytes) + etaText(snap.ETA)
	}
	timing := fmt.Sprintf("Tempo %s · Méd %s", elapsed, transfer.FormatSpeed(snap.AvgSpeedBPS))
	if ansi.StringWidth(stats)+ansi.StringWidth(timing)+6 <= w {
		card = append(card, styleMuted.Render("   "+stats)+styleDim.Render(" · "+timing))
	} else {
		card = append(card, cardLines(styleMuted, stats, w, most)...)
		card = append(card, cardLines(styleDim, timing, w, most)...)
	}

	switch {
	case isErr && snap.Err != nil:
		card = append(card, cardLines(styleRed, glyphErr+" "+snap.Err.Error(), w, most)...)
	case snap.Message != "" && (isDone || snap.Activity == "" && snap.CurrentFile == ""):
		st := styleDim
		if isDone {
			st = styleGreen
		}
		card = append(card, cardLines(st, snap.Message, w, most)...)
	case !isDone:
		if snap.Activity != "" {
			card = append(card, cardLines(styleAmber, snap.Activity, w, most)...)
		}
		if snap.CurrentFile != "" {
			card = append(card, styleDim.Render(truncW("   » "+snap.CurrentFile, w)))
		}
	}
	if note != "" {
		card = append(card, cardLines(styleAmber, note, w, most)...)
	}
	if snap.Caution != "" {
		card = append(card, cardLines(styleAmber, "⚠ "+snap.Caution, w, most)...)
	}
	for _, warn := range snap.Warnings {
		card = append(card, cardLines(styleAmber, "⚠ "+warn, w, most)...)
	}
	return append(card, "")
}

// filesText is how many files are done, of how many if that is known: those of
// a container without an index are found on the way.
func filesText(snap transfer.Snapshot) string {
	if snap.TotalFiles == 0 && snap.DoneFiles > 0 {
		return fmt.Sprintf("%d arq", snap.DoneFiles)
	}
	return fmt.Sprintf("%d/%d arq", snap.DoneFiles, snap.TotalFiles)
}

// etaText is the time left, which no line break splits, or nothing while it
// can't be told.
func etaText(d time.Duration) string {
	if d <= 0 {
		return ""
	}
	return " · ETA\u00a0" + transfer.FormatDuration(d)
}

func compactStageBadge(st transfer.Stage) string {
	switch st {
	case transfer.StageIdle:
		return "Fila"
	case transfer.StageScanning:
		return "Map"
	case transfer.StageCovers:
		return "Capas"
	case transfer.StageTranscoding:
		return "FFmpg"
	case transfer.StageRunning:
		return "Baix"
	case transfer.StageStreaming:
		return "Transm"
	case transfer.StageMoving:
		return "Move"
	case transfer.StagePaused:
		return "Pausa"
	case transfer.StageDone:
		return "OK"
	case transfer.StageCancelled:
		return "Canc"
	case transfer.StageError:
		return "Erro"
	default:
		return string(st)
	}
}

func (m *Model) viewSettingsPane(w, h int) string {
	rows := m.configRows()
	if m.cfgCur >= len(rows) {
		m.cfgCur = max(0, len(rows)-1)
	}
	topLines := []string{""}
	narrow := m.isNarrow()

	// Render every row (with section headers) into a line buffer, then window
	// it around the focused row; cfgOff is a line offset.
	var all listBuf
	focusFirst, focusLast := 0, 0
	labelW := 28
	for i, r := range rows {
		if r.section != "" {
			if i > 0 {
				all.text("")
			}
			hdr := " " + styleSection.Render(r.section) + " "
			all.text(truncW(hdr+styleDim.Render(strings.Repeat("─", max(0, w-ansi.StringWidth(hdr)-1))), w))
		}
		focused := i == m.cfgCur
		if focused {
			focusFirst = len(all.lines)
		}
		if narrow {
			label := wrapStyled(r.label, w-2)
			value := capLines(wrapStyled(r.value, w-4), 4, w-4)
			if focused {
				bar := styleAccent.Background(colorHighlight).Render(glyphFocusBar)
				for _, l := range label {
					all.add(i, bar+styleRowFocused.Render(" "+padRightW(l, w-2)))
				}
				for _, l := range value {
					all.add(i, bar+styleRowFocusedMuted.Render("   "+padRightW(l, w-4)))
				}
			} else {
				for _, l := range label {
					all.add(i, "  "+styleRowNormal.Render(l))
				}
				for _, l := range value {
					all.add(i, "    "+styleMuted.Render(l))
				}
			}
		} else {
			lw := min(labelW, max(12, w/2))
			if focused {
				row := styleAccent.Background(colorHighlight).Render(glyphFocusBar) +
					styleRowFocused.Render(" "+padRightW(r.label, lw)+" ") +
					styleKey.Background(colorHighlight).Render(padRightW(r.value, max(4, w-lw-3)))
				all.add(i, truncW(row, w))
			} else {
				all.add(i, "  "+styleRowNormal.Render(padRightW(r.label, lw))+" "+styleMuted.Render(truncW(r.value, max(4, w-lw-3))))
			}
		}
		if focused {
			focusLast = len(all.lines) - 1
		}
	}

	previewBlock, previewH := m.focusedPreviewBlock(w, h, len(topLines), func() (string, string, string) {
		if m.cfgCur >= len(rows) {
			return "", "", ""
		}
		r := rows[m.cfgCur]
		return r.label, "", r.desc // the row has the value
	})
	availH := max(2, h-len(topLines)-previewH)
	if focusFirst < m.cfgOff {
		m.cfgOff = focusFirst
		// show the section header too when jumping upward
		if m.cfgOff > 0 && all.idx[m.cfgOff-1] < 0 {
			m.cfgOff--
		}
	}
	if focusLast >= m.cfgOff+availH {
		m.cfgOff = focusLast - availH + 1
	}
	m.cfgOff = max(0, min(m.cfgOff, max(0, len(all.lines)-availH)))
	topLines[0] = m.paneHeader(w, "Configurações", fmt.Sprintf("%d/%d", m.cfgCur+1, len(rows)), false, scrollBadge(m.cfgOff, availH, len(all.lines)))

	var lb listBuf
	endLine := min(len(all.lines), m.cfgOff+availH)
	lb.lines = all.lines[m.cfgOff:endLine]
	lb.idx = all.idx[m.cfgOff:endLine]
	m.recordList(len(topLines), w, availH, &lb)
	return composePane(w, h, topLines, lb.lines, previewBlock)
}

func (m *Model) focusedItemDetails() (title, meta, fullPath string) {
	if m.inPeek() {
		if r, ok := m.focusedPeekRow(); ok {
			return strings.Trim(r.Label, "/"), transfer.FormatBytes(r.Size), r.Path
		}
		return m.peekName, "", ""
	}
	switch m.tab {
	case TabBrowser:
		if len(m.visFiles) > 0 && m.browserCur < len(m.visFiles) {
			f := m.visFiles[m.browserCur]
			rp := paths.JoinRemote(m.curPath, f.Name)
			t := "PASTA"
			if !f.IsDirectory {
				t = transfer.FormatBytes(f.Size)
			} else if cs, ok := m.folderSizes[strings.Trim(rp, "/")]; ok && cs.Bytes > 0 {
				t = fmt.Sprintf("PASTA · %s (%d arq)", transfer.FormatBytes(cs.Bytes), cs.Files)
			}
			return f.Name, t, rp
		}
	case TabSearch:
		if m.searchSource == searchTosho {
			if it, ok := m.focusedToshoItem(); ok {
				meta := "ANIMETOSHO · " + toshoItemTag(it)
				if it.Origin != "" {
					meta += " · " + it.Origin
				}
				return it.Title, meta, nyaa.ExtractCleanAnimeTitle(it.Title) + "/ · " + it.ViewURL
			}
		} else if m.searchSource == searchNyaa {
			if len(m.nyaaItems) > 0 && m.nyaaCur < len(m.nyaaItems) {
				it := m.nyaaItems[m.nyaaCur]
				meta := fmt.Sprintf("NYAA · %s · S:%d L:%d", it.SizeText, it.Seeders, it.Leechers)
				if it.Trusted {
					meta = "★ " + meta
				}
				return it.Title, meta, nyaa.ExtractCleanAnimeTitle(it.Title) + "/ · " + it.ViewURL
			}
		} else if len(m.gSearchHits) > 0 && m.gSearchCur < len(m.gSearchHits) {
			h := m.gSearchHits[m.gSearchCur]
			return h.Name, strings.ToUpper(nonEmptyStr(h.Kind, "PASTA")), h.Path
		}
	case TabCatalog:
		if len(m.catVis) > 0 && m.catCur < len(m.catVis) {
			e := m.catVis[m.catCur]
			meta := joinDots(catalog.TypeLabel(e.Type), formatCatalogEntryMeta(e))
			if paths.IsWorldsubTarget(e.Folder()) {
				meta = joinDots("WORLD", meta)
			}
			if m.malConnected {
				if mit, ok := m.malIndex.Lookup(e.MALID, e.Folder()); ok {
					meta = strings.TrimSpace(meta + " " + mal.FormatInlineBadge(mit))
				}
			}
			return e.Title, meta, e.Folder()
		}
	case TabMAL:
		if len(m.malVis) > 0 && m.malCur < len(m.malVis) {
			it := m.malVis[m.malCur]
			fp := it.AnitsuFolder()
			if fp == "" {
				fp = fmt.Sprintf("MAL #%d (não achado — O: buscar)", it.Item.Node.ID)
			} else if it.IsFranchiseMatch() {
				fp = fp + " (pasta da franquia)"
			}
			return it.Item.Node.Title, formatMALItemMeta(it), fp
		}
	case TabRemote:
		if len(m.remoteVis) > 0 && m.remoteCur < len(m.remoteVis) {
			e := m.remoteVis[m.remoteCur]
			meta := "PASTA REMOTA"
			if e.IsArchive {
				meta = "CONTÊINER .TAR.ENC · " + containerSize(e)
			} else if !e.IsDir {
				meta = transfer.FormatBytes(e.Size)
			}
			return e.Name, meta, e.RemotePath
		}
	case TabLocal:
		if len(m.localVis) > 0 && m.localCur < len(m.localVis) {
			e := m.localVis[m.localCur]
			meta := "PASTA LOCAL"
			if !e.IsDir {
				meta = transfer.FormatBytes(e.Size)
			}
			return e.Name, meta, e.Path
		}
	case TabLists:
		if len(m.savedLists) > 0 && m.listCur < len(m.savedLists) {
			l := m.savedLists[m.listCur]
			first := ""
			if len(m.listPreview) > 0 {
				first = strings.Join(m.listPreview[:min(3, len(m.listPreview))], " | ")
			}
			return l.Name, fmt.Sprintf("%d item(ns) · %s", l.Count, l.Path), first
		}
	case TabTransfers:
		m.jobsMu.Lock()
		var jobCopy *TransferJob
		if m.transfCur >= 0 && m.transfCur < len(m.jobs) {
			jobCopy = m.jobs[m.transfCur]
		}
		m.jobsMu.Unlock()
		if jobCopy != nil {
			snap := jobCopy.Tracker.Snapshot()
			meta := fmt.Sprintf("%s · %s/%s · Tempo %s · Méd %s",
				filesText(snap),
				transfer.FormatBytes(snap.DoneBytes), transfer.FormatBytes(snap.TotalBytes),
				transfer.FormatElapsed(snap.Elapsed), transfer.FormatSpeed(snap.AvgSpeedBPS),
			)
			var detailParts []string
			if snap.Message != "" {
				detailParts = append(detailParts, snap.Message)
			}
			if snap.CurrentFile != "" {
				detailParts = append(detailParts, snap.CurrentFile)
			}
			if snap.Activity != "" && snap.Activity != snap.Message {
				detailParts = append(detailParts, snap.Activity)
			}
			if snap.Caution != "" {
				detailParts = append(detailParts, "⚠ "+snap.Caution)
			}
			if snap.Err != nil {
				detailParts = append(detailParts, snap.Err.Error())
			}
			return jobCopy.Label, meta, strings.Join(detailParts, " · ")
		}
	}
	return "", "", ""
}

func (m *Model) openFullDetailsModal(title string, rawLines []string) {
	m.detailsReturnModal = m.modal
	m.detailsTitle = nonEmptyStr(title, "Detalhes completos")
	m.detailsLines = append([]string(nil), rawLines...)
	m.modalScroll = 0
	m.modal = ModalDetails
}

func (m *Model) openTabFullDetails() {
	title, meta, fullPath := m.focusedItemDetails()
	if title == "" {
		m.setToast("Nenhum item em foco para exibir detalhes", true)
		return
	}
	lines := []string{"Título / Nome:", title}
	if meta != "" {
		lines = append(lines, "", "Info:", meta)
	}
	if e, ok := m.focusedAnime(); ok {
		lines = append(lines, m.animeLines(e, title)...)
	}
	if fullPath != "" && fullPath != title {
		lines = append(lines, "", "Caminho / Alvo:")
		for _, seg := range strings.Split(fullPath, " · ") {
			if s := strings.TrimSpace(seg); s != "" {
				lines = append(lines, s)
			}
		}
	}
	m.openFullDetailsModal("Item completo", lines)
}

// helpLines renders the help screen from the keymap registry: the current
// tab first, then global keys, tab jumps, navigation and mouse/touch.
func (m *Model) helpLines(innerW int) []string {
	var lines []string
	keyW := 10
	if innerW < 40 {
		keyW = 9 // "Shift+Tab"
	}
	for si, sec := range m.helpSections() {
		if si > 0 {
			lines = append(lines, "")
		}
		lines = append(lines, styleSection.Render(sec.title))
		for _, b := range sec.binds {
			descW := max(8, innerW-keyW-1)
			dl := strings.Split(wrapWords(b.desc, descW), "\n")
			for i, d := range dl {
				k := strings.Repeat(" ", keyW)
				if i == 0 {
					k = padRightW(b.disp, keyW)
				}
				lines = append(lines, styleKey.Render(k)+" "+styleRowNormal.Render(d))
			}
		}
	}
	return lines
}

func (m *Model) viewModal(w, h int) string {
	maxBox := 66
	if w >= 88 {
		maxBox = 80
	}
	boxW := min(w-2, maxBox)
	if boxW < 26 {
		boxW = max(20, w)
	}
	innerW := max(18, boxW-4)

	switch m.modal {
	case ModalSelection:
		return m.viewSelectionModal(w, h, boxW, innerW)

	case ModalDownload:
		return m.viewDownloadModal(w, h, boxW, innerW)

	case ModalImportList:
		return m.viewImportListModal(w, h, boxW, innerW)

	case ModalExportList:
		return m.viewExportListModal(w, h, boxW, innerW)

	case ModalRemotePeek:
		return m.viewRemotePeekModal(w, h, boxW, innerW)

	case ModalRemoteRestore:
		return m.viewRemoteRestoreModal(w, h, boxW, innerW)

	case ModalSkipCodecs:
		return m.viewSkipCodecsModal(w, h, boxW, innerW)

	case ModalAppSync:
		return m.viewAppSyncModal(w, h, boxW, innerW)

	case ModalDetails:
		var lines []string
		for _, raw := range m.detailsLines {
			if raw == "" {
				lines = append(lines, "")
				continue
			}
			isHdr := strings.HasSuffix(raw, ":") && len(raw) < 32
			for _, wl := range strings.Split(wrapWords(raw, innerW), "\n") {
				if isHdr {
					lines = append(lines, styleAccent.Render(wl))
				} else {
					lines = append(lines, styleRowNormal.Render(wl))
				}
			}
		}
		return m.renderScrollableModal(w, h, boxW, m.detailsTitle, lines, "↑↓ Rolar · [I/Esc] Voltar", -1)

	case ModalMALLogin:
		return m.viewMALLoginModal(w, h, boxW, innerW)

	case ModalMALEdit:
		return m.viewMALEditModal(w, h, boxW, innerW)

	case ModalHelp:
		return m.renderScrollableModal(w, h, boxW, "Ajuda — atalhos", m.helpLines(innerW), "↑↓ Rolar · Ctrl+P Comandos · Esc", -1)

	case ModalPalette:
		return m.viewPaletteModal(w, h, boxW, innerW)

	case ModalPlay:
		return m.viewPlayModal(w, h, boxW, innerW)

	case ModalMux:
		return m.viewMuxModal(w, h, boxW, innerW)

	case ModalLibrary:
		return m.viewLibraryModal(w, h, boxW, innerW)

	case ModalRemotes:
		return m.viewRemotesModal(w, h, boxW, innerW)

	case ModalWatch:
		return m.viewWatchModal(w, h, boxW, innerW)

	case ModalCompare:
		return m.viewCompareModal(w, h, boxW, innerW)

	case ModalBackup:
		return m.viewBackupModal(w, h, boxW, innerW)

	case ModalQueuePass:
		return m.viewQueuePassModal(w, h, boxW, innerW)

	case ModalDelete:
		return m.viewDeleteModal(w, h, boxW, innerW)

	case ModalTrash:
		return m.viewTrashModal(w, h, boxW, innerW)

	case ModalMove:
		return m.viewMoveModal(w, h, boxW, innerW)

	case ModalSecond:
		return m.viewSecondModal(w, h, boxW, innerW)

	case ModalReleases:
		return m.viewReleasesModal(w, h, boxW, innerW)

	case ModalStats:
		return m.viewStatsModal(w, h, boxW, innerW)

	case ModalCover:
		return m.viewCoverModal(w, h)

	case ModalCatFilter:
		return m.viewCatFilterModal(w, h, boxW, innerW)
	case ModalLeaving:
		return m.viewLeavingModal(w, h, boxW, innerW)
	case ModalConfirm:
		return m.viewConfirmModal(w, h, boxW, innerW)

	case ModalInspect:
		var lines []string
		if m.inspectLoading {
			lines = []string{
				styleCyan.Render("Inspecionando via HTTP Range..."),
				styleMuted.Render(truncLeft(m.inspectTarget, innerW)),
				"",
				styleDim.Render("Lendo apenas cabeçalho (sem baixar vídeo)."),
			}
			if paths.ParseTarget(m.inspectTarget).Kind == paths.TargetNyaa {
				lines[0] = styleCyan.Render("Lendo um episódio do torrent…")
				lines[3] = styleDim.Render("Só os pedaços de que o cabeçalho precisa; achar quem os tem pode demorar.")
			}
		} else if m.inspectErr != "" {
			lines = append(lines, styleRed.Render("Falha na inspeção:"))
			for _, ln := range strings.Split(wrapWords(m.inspectErr, innerW), "\n") {
				lines = append(lines, styleMuted.Render(ln))
			}
		} else if m.inspectInfo != nil {
			lines = formatInspectModalLines(*m.inspectInfo, innerW)
		}
		return m.renderScrollableModal(w, h, boxW, "Inspeção de Vídeo", lines, "↑↓ Rolar · [Esc/i] Fechar", -1)

	case ModalSize:
		var lines []string
		if m.sizeLoading {
			lines = []string{
				styleCyan.Render("Calculando tamanho na nuvem..."),
				styleDim.Render("Mapeando pastas (sem baixar arquivos)."),
			}
		} else if m.sizeErr != "" {
			lines = append(lines, styleRed.Render("Erro ao calcular tamanho:"))
			for _, ln := range strings.Split(wrapWords(m.sizeErr, innerW), "\n") {
				lines = append(lines, styleMuted.Render(ln))
			}
		} else if m.sizeSummary != nil {
			lines = formatSizeModalLines(*m.sizeSummary, innerW)
		}
		return m.renderScrollableModal(w, h, boxW, "Tamanho dos Vídeos", lines, "↑↓ Rolar · [Esc/z] Fechar", -1)

	case ModalSaveList:
		m.saveListIn.Width = max(12, innerW-3)
		lines := []string{
			styleMuted.Render(fmt.Sprintf("%d caminho(s) selecionados", len(m.saveListTargets))),
			"Nome da lista:",
			inputView(m.saveListIn),
		}
		return m.renderScrollableModal(w, h, boxW, "Salvar Lista", lines, "[Enter] Salvar · [Esc] Cancelar", 2)

	case ModalEditSetting:
		m.editSettingIn.Width = max(12, innerW-3)
		lines := []string{
			inputView(m.editSettingIn),
		}
		return m.renderScrollableModal(w, h, boxW, "Editar: "+m.editSettingKey, lines, "[Enter] Salvar · [Esc] Cancelar", 0)

	case ModalStream:
		m.streamContainerIn.Width = max(12, innerW-3)
		m.streamRemoteIn.Width = max(12, innerW-3)
		m.streamPassIn.Width = max(12, innerW-3)

		lbl := func(idx int, text string) string {
			if m.streamFocus == idx {
				return styleAccent.Render("› " + text)
			}
			return styleMuted.Render("  " + text)
		}
		chk := func(b bool) string {
			if b {
				return "[✓]"
			}
			return "[ ]"
		}
		sizeNote := fmt.Sprintf("%d alvo(s) · zero disco · rclone rcat", len(m.streamTargets))
		if m.streamReencode {
			sizeNote = fmt.Sprintf("%d alvo(s) · re-encode · rclone rcat", len(m.streamTargets))
		}
		if m.streamSizeLoading {
			sizeNote = fmt.Sprintf("%d alvo(s) · calculando tamanho...", len(m.streamTargets))
		} else if m.streamSizeSum != nil && m.streamSizeSum.TotalFiles > 0 {
			sizeNote = fmt.Sprintf("%d arq · %s (~%s .tar.enc)",
				m.streamSizeSum.TotalFiles,
				transfer.FormatBytes(m.streamSizeSum.TotalBytes),
				transfer.FormatBytes(m.streamSizeSum.EstimatedTar),
			)
		}
		ffHint := fmt.Sprintf("%s CRF %d", nonEmptyStr(m.settings.FFmpegCodec, "libx265"), m.settings.FFmpegCRF)
		if m.settings.TempRemote != "" {
			ffHint += " · tmpRem"
		} else if m.settings.FFmpegHTTPInput {
			ffHint += " · HTTP"
		}
		skipHint := config.FormatSkipSummary(m.streamSkipSame, m.settings.FFmpegCodec, m.streamSkipCodecs)
		lines := []string{
			styleCyan.Render(sizeNote),
		}
		if len(m.streamTargets) == 1 {
			_, singleName, _ := paths.FormatTargetDisplay(m.streamTargets[0])
			if cached := m.nyaaTitleCache[m.streamTargets[0]]; cached != "" {
				singleName = cached
			}
			lines = append(lines, wrapped(styleRowNormal, singleName, innerW, 6)...)
		}
		if m.streamReencode {
			lines = append(lines, m.roomLines(innerW)...)
		}
		lblStart := len(lines)
		lines = append(lines,
			lbl(0, "Contêiner (opcional):"),
			inputView(m.streamContainerIn),
			lbl(1, m.destinationLabel()),
			inputView(m.streamRemoteIn),
		)
		remoteHint := m.destinationHint(m.streamRemoteIn)
		if m.streamFocus == 1 && remoteHint != "" {
			lines = append(lines, styleDim.Render("    "+remoteHint))
		}
		passStart := len(lines)
		lines = append(lines,
			lbl(2, "Senha (vazio = ENV/padrão):"),
			inputView(m.streamPassIn),
			lbl(3, fmt.Sprintf("%s Incluir capas (Espaço)", chk(m.streamCovers))),
			lbl(4, fmt.Sprintf("%s Baixar OST junto (Espaço)", chk(m.streamOST))),
			lbl(5, fmt.Sprintf("%s Re-enc FFmpeg (%s)", chk(m.streamReencode), ffHint)),
			lbl(6, "Pular: "+skipHint+" (Espaço)"),
		)
		focusLine := lblStart + m.streamFocus*2
		if m.streamFocus >= 2 {
			focusLine = passStart + []int{0, 2, 3, 4, 5}[min(m.streamFocus-2, 4)]
		}
		existsRow, existsHint := ifExistsRow(m.streamIfExists)
		lines = append(lines, lbl(7, existsRow))
		if m.streamFocus == 7 {
			focusLine = len(lines)
			lines = append(lines, styleDim.Render("    "+existsHint))
		}
		layoutIdx, perEntryIdx, stageFirstIdx, lastFocus := m.streamExtraFocusIndices()
		tgStr := paths.PartitionAllTargets(m.streamTargets)
		layoutTag := "Personalizar pastas/nomes (Enter/Ctrl+L)"
		if tgStr.HasCustomLayout() {
			tree := paths.BuildLayoutTree(m.streamTargets)
			layoutTag = fmt.Sprintf("Personalizado (%d ajuste(s) · Enter/Ctrl+L)", tree.CustomCount)
		}
		lines = append(lines, lbl(layoutIdx, "Layout: "+layoutTag))
		if m.streamFocus == layoutIdx {
			focusLine = len(lines) - 1
		}
		if perEntryIdx >= 0 {
			pe := "[ ] Lote combinado (1 .tar.enc)"
			if m.streamPerEntry {
				pe = "[✓] Separado (1 por item)"
			}
			lines = append(lines, lbl(perEntryIdx, pe))
			if m.streamFocus == perEntryIdx {
				focusLine = len(lines) - 1
			}
		}
		if stageFirstIdx >= 0 {
			sf := chk(m.streamStageFirst) + " Baixar " + torrentSitesLabel(m.streamTargets) + " em temp_dir antes"
			lines = append(lines, lbl(stageFirstIdx, sf))
			if m.streamFocus == stageFirstIdx {
				focusLine = len(lines) - 1
			}
		}
		const title, hint = "Stream .tar.enc", "[Enter] Iniciar · [Ctrl+L] Layout · [Esc]"
		// What it would do stays on screen, whatever is in focus: the choices
		// change it. If there is no room for all of it, that is told with the
		// last of them.
		text := m.previewText(innerW)
		does, all := text.within(modalRoom(h)-previewLeaves), text.all()
		row := inView{first: focusLine, last: focusLine}
		if len(does) < len(all) && m.streamFocus == lastFocus {
			lines, does = append(lines, all...), nil
			row.last = len(lines) - 1
		}
		if len(does) > 0 {
			switch m.streamFocus {
			case 0, 2: // the field is under its name
				row.last++
			case 1:
				row.last += 1 + min(1, len(remoteHint))
			case 7: // what the answer does is under it
				row.first--
			}
			out, _ := m.renderPinnedList(w, h, boxW, title, lines, does, hint, row)
			return out
		}
		return m.renderListModal(w, h, boxW, title, lines, hint, row)
	}
	return ""
}

func formatInspectModalLines(info inspect.VideoInfo, w int) []string {
	var lines []string
	sc := info.Score

	// Colored grade badge
	gradeStyle := styleRed
	switch sc.Grade {
	case "S":
		gradeStyle = styleGreen
	case "A":
		gradeStyle = styleCyan
	case "B":
		gradeStyle = styleAccent
	case "C":
		gradeStyle = styleAmber
	}
	barW := max(8, min(18, w-20))
	lines = append(lines,
		gradeStyle.Render(fmt.Sprintf("Nota %s (%d/100)", sc.Grade, sc.Total))+" "+renderProgressBar(float64(sc.Total), barW),
	)
	for _, ln := range strings.Split(wrapWords(sc.Summary, w), "\n") {
		lines = append(lines, styleMuted.Render(ln))
	}
	b := sc.Breakdown
	breakdownText := fmt.Sprintf("Res %d/25 · Cod %d/25 · Bit %d/20 · Áud %d/15 · Leg %d/15", b.Resolution, b.CodecAndDepth, b.Bitrate, b.Audio, b.Subtitles)
	for _, ln := range strings.Split(wrapWords(breakdownText, w), "\n") {
		lines = append(lines, styleDim.Render(ln))
	}
	for _, ln := range formatChipLines(sc.Tags, w) {
		lines = append(lines, styleCyan.Render(ln))
	}

	lines = append(lines, dividerLine(w))
	for _, ln := range strings.Split(wrapWords(lastSeg(info.Target), w), "\n") {
		lines = append(lines, styleRowNormal.Render(ln))
	}
	dur := transfer.FormatDuration(time.Duration(info.DurationSec * float64(time.Second)))
	br := "—"
	if info.OverallBitrateBPS > 0 {
		br = fmt.Sprintf("%.2f Mbps", float64(info.OverallBitrateBPS)/1_000_000.0)
	}
	// Wrap cleanly so duration/bitrate never clip off the right edge on narrow screens.
	sizePrefix := "Tamanho: " + transfer.FormatBytes(info.FileSize)
	sizeFull := fmt.Sprintf("%s · %s · %s", sizePrefix, dur, br)
	sizeWrapped := strings.Split(wrapWords(sizeFull, w), "\n")
	for idx, ln := range sizeWrapped {
		if idx == 0 && strings.HasPrefix(ln, sizePrefix) {
			rest := strings.TrimPrefix(ln, sizePrefix)
			lines = append(lines, styleGreen.Render(sizePrefix)+styleMuted.Render(rest))
		} else if idx == 0 {
			lines = append(lines, styleGreen.Render(ln))
		} else {
			lines = append(lines, styleMuted.Render(ln))
		}
	}
	if info.FolderTotalBytes > 0 && info.FolderFileCount > 1 {
		avgStr := ""
		if info.FolderVideoCount > 0 {
			avgStr = fmt.Sprintf(" (~%s/víd)", transfer.FormatBytes(info.FolderTotalBytes/int64(info.FolderVideoCount)))
		}
		folderLine := fmt.Sprintf("Pasta: %s (%d víd/%d arq)%s",
			transfer.FormatBytes(info.FolderTotalBytes), info.FolderVideoCount, info.FolderFileCount, avgStr)
		for _, ln := range strings.Split(wrapWords(folderLine, w), "\n") {
			lines = append(lines, styleCyan.Render(ln))
		}
	}
	for _, ln := range strings.Split(wrapWords(info.Container+" · Motor: "+info.Engine, w), "\n") {
		lines = append(lines, styleMuted.Render(ln))
	}
	if info.FontCount > 0 || info.ChapterCount > 0 {
		for _, ln := range strings.Split(wrapWords(fmt.Sprintf("Fontes: %d · Capítulos: %d", info.FontCount, info.ChapterCount), w), "\n") {
			lines = append(lines, styleMuted.Render(ln))
		}
	}

	if len(info.Video) > 0 {
		lines = append(lines, "", styleAccent.Render("Vídeo:"))
		for i, v := range info.Video {
			var parts []string
			parts = append(parts, v.Codec)
			if v.Profile != "" {
				parts = append(parts, v.Profile)
			}
			if v.Width > 0 && v.Height > 0 {
				parts = append(parts, fmt.Sprintf("%dx%d", v.Width, v.Height))
			}
			if v.BitDepth > 0 {
				parts = append(parts, fmt.Sprintf("%d-bit", v.BitDepth))
			}
			if v.HDR {
				parts = append(parts, "HDR")
			}
			if v.FPS > 0 {
				parts = append(parts, fmt.Sprintf("%.2ffps", v.FPS))
			}
			if v.BitrateBPS > 0 {
				parts = append(parts, fmt.Sprintf("%.2fMbps", float64(v.BitrateBPS)/1_000_000.0))
			}
			for _, ln := range strings.Split(wrapWords(fmt.Sprintf("#%d %s", i+1, strings.Join(parts, " · ")), w), "\n") {
				lines = append(lines, styleRowNormal.Render(ln))
			}
		}
	}

	lines = append(lines, "", styleAccent.Render(fmt.Sprintf("Áudio (%d):", len(info.Audio))))
	if len(info.Audio) == 0 {
		lines = append(lines, styleMuted.Render("  (nenhum)"))
	}
	for i, a := range info.Audio {
		var parts []string
		parts = append(parts, nonEmptyStr(a.Language, "und"), a.Codec)
		if a.Layout != "" {
			parts = append(parts, a.Layout)
		} else if a.Channels > 0 {
			parts = append(parts, fmt.Sprintf("%dch", a.Channels))
		}
		if a.SampleRate > 0 {
			parts = append(parts, fmt.Sprintf("%.1fkHz", float64(a.SampleRate)/1000.0))
		}
		if a.BitrateBPS > 0 {
			parts = append(parts, fmt.Sprintf("%dkbps", a.BitrateBPS/1000))
		}
		if a.Title != "" {
			parts = append(parts, a.Title)
		}
		if a.Default {
			parts = append(parts, "[padrão]")
		}
		for _, ln := range strings.Split(wrapWords(fmt.Sprintf("#%d %s", i+1, strings.Join(parts, " · ")), w), "\n") {
			lines = append(lines, styleRowNormal.Render(ln))
		}
	}

	lines = append(lines, "", styleAccent.Render(fmt.Sprintf("Legendas (%d):", len(info.Subtitles))))
	if len(info.Subtitles) == 0 {
		lines = append(lines, styleMuted.Render("  (nenhuma)"))
	}
	for i, s := range info.Subtitles {
		var parts []string
		parts = append(parts, nonEmptyStr(s.Language, "und"), s.Codec)
		if s.Title != "" {
			parts = append(parts, s.Title)
		}
		if s.Default {
			parts = append(parts, "[padrão]")
		}
		if s.Forced {
			parts = append(parts, "[forçada]")
		}
		for _, ln := range strings.Split(wrapWords(fmt.Sprintf("#%d %s", i+1, strings.Join(parts, " · ")), w), "\n") {
			lines = append(lines, styleRowNormal.Render(ln))
		}
	}
	return lines
}

func formatSizeModalLines(sum inspect.SizeSummary, w int) []string {
	var lines []string
	lines = append(lines, styleGreen.Render("Total: "+transfer.FormatBytes(sum.TotalBytes)))
	lines = append(lines, styleRowNormal.Render(fmt.Sprintf("%d arquivo(s) · %d vídeo(s)", sum.TotalFiles, sum.VideoFiles)))
	if sum.VideoFiles > 0 {
		for _, ln := range strings.Split(wrapWords(fmt.Sprintf("Vídeos: %s (média %s/víd)",
			transfer.FormatBytes(sum.VideoBytes), transfer.FormatBytes(sum.AvgVideoBytes)), w), "\n") {
			lines = append(lines, styleCyan.Render(ln))
		}
		for _, ln := range strings.Split(wrapWords(fmt.Sprintf("Menor: %s · Maior: %s",
			transfer.FormatBytes(sum.MinVideoBytes), transfer.FormatBytes(sum.MaxVideoBytes)), w), "\n") {
			lines = append(lines, styleMuted.Render(ln))
		}
	}
	lines = append(lines, styleMuted.Render("Contêiner .tar.enc: ~"+transfer.FormatBytes(sum.EstimatedTar)))
	if len(sum.Subfolders) > 0 {
		lines = append(lines, "", styleAccent.Render(fmt.Sprintf("Pastas (%d):", len(sum.Subfolders))))
		for _, sf := range sum.Subfolders {
			head := fmt.Sprintf("%s (%d víd)", transfer.FormatBytes(sf.TotalBytes), sf.Videos)
			if sf.Videos == 0 {
				head = fmt.Sprintf("%s (%d arq)", transfer.FormatBytes(sf.TotalBytes), sf.Files)
			}
			for _, ln := range strings.Split(wrapWords("▸ "+sf.Name+" · "+head, w), "\n") {
				lines = append(lines, styleRowNormal.Render(ln))
			}
			if sf.Path != "" && sf.Path != sf.Name {
				lines = append(lines, styleDim.Render("  "+truncLeft(sf.Path, max(8, w-2))))
			}
		}
	}
	return lines
}

func scrollBadge(offset, visible, total int) string {
	if total <= visible {
		return ""
	}
	hasUp := offset > 0
	hasDown := offset+visible < total
	switch {
	case hasUp && hasDown:
		return "▲▼"
	case hasUp:
		return "▲"
	case hasDown:
		return "▼"
	default:
		return ""
	}
}

// renderListItem renders a single file/folder/search/catalog row cleanly for
// both narrow 9:20 terminals (2-line wrapped title + inline badge + focus bar)
// and wide desktop terminals (1-line aligned columns).
func renderListItem(w int, narrow, focused, checked bool, icon, name, meta string) []string {
	iconW := max(1, ansi.StringWidth(icon))
	icSt := iconStyle(icon)
	if iconW > 1 {
		icSt = styleCyan // multi-cell badges such as Nyaa "★[S:88]"
	}
	mark := styleDim.Render(glyphUnchecked)
	if checked {
		mark = styleGreen.Render(glyphChecked)
	}
	hl := func(st lipgloss.Style) lipgloss.Style { return st.Background(colorHighlight) }

	// prefix: gutter + " " + mark + " " + icon + " "
	prefixW := 4 + iconW + 1
	prefix := func(focused bool) string {
		if !focused {
			return "  " + mark + " " + icSt.Render(icon) + " "
		}
		m := hl(styleDim).Render(glyphUnchecked)
		if checked {
			m = hl(styleGreen).Render(glyphChecked)
		}
		return hl(styleAccent).Render(glyphFocusBar) + hl(styleRowFocused).Render(" ") + m +
			hl(styleRowFocused).Render(" ") + hl(icSt).Render(icon) + hl(styleRowFocused).Render(" ")
	}

	if narrow {
		textW := max(8, w-prefixW)
		l1, l2 := wrapTwoLines(name, textW)
		sub := meta
		if l2 != "" {
			if meta != "" {
				sub = truncW(l2, max(6, textW-ansi.StringWidth(meta)-3)) + " · " + meta
			} else {
				sub = l2
			}
		}
		if focused {
			gutter := hl(styleAccent).Render(glyphFocusBar)
			line1 := prefix(true) + styleRowFocused.Render(padRightW(l1, textW))
			line2 := gutter + styleRowFocusedMuted.Render(strings.Repeat(" ", prefixW-1)+padRightW(sub, textW))
			return []string{truncW(line1, w), truncW(line2, w)}
		}
		line1 := prefix(false) + styleRowNormal.Render(l1)
		line2 := strings.Repeat(" ", prefixW) + styleMuted.Render(sub)
		return []string{truncW(line1, w), truncW(line2, w)}
	}

	// Wide single-line row: name column + right-aligned meta column.
	metaW := 18
	if w >= 100 {
		metaW = 24
	}
	if mw := ansi.StringWidth(meta); mw < metaW && mw > 0 {
		metaW = max(10, mw)
	} else if meta == "" {
		metaW = 0
	}
	nameW := max(10, w-prefixW-metaW-2)
	metaCell := ""
	if metaW > 0 {
		mt := truncW(meta, metaW)
		metaCell = strings.Repeat(" ", metaW-ansi.StringWidth(mt)) + mt
	}
	if focused {
		row := prefix(true) + styleRowFocused.Render(padRightW(name, nameW)+" ") +
			styleRowFocusedMuted.Render(metaCell+" ")
		return []string{padRightW(truncW(row, w), w)}
	}
	row := prefix(false) + styleRowNormal.Render(padRightW(name, nameW)+" ") + styleMuted.Render(metaCell)
	return []string{truncW(row, w)}
}

// focusedPreviewBlock computes a wrapped bottom preview pane whenever space permits
// on narrow 9:20 screens (down to 16 rows) or when focused long titles (such as
// Nyaa releases, Lists, or Transfers) need extra reading space on wider panes.
func (m *Model) focusedPreviewBlock(w, h, topCount int, fetch func() (name, meta, fullPath string)) (string, int) {
	if h < 10 {
		return "", 0
	}
	// Wide layouts show full details in the inspector panel instead.
	if !m.isNarrow() || m.height < 16 {
		return "", 0
	}
	name, meta, fullPath := fetch()
	if strings.TrimSpace(name) == "" {
		return "", 0
	}
	if block, bh, ok := m.coverPreviewCard(w, h, topCount, name, meta, fullPath); ok {
		return block, bh
	}
	maxTotalLines := max(4, min(9, h-topCount-3), min(12, h/3))
	if maxTotalLines < 4 {
		return "", 0
	}
	block := renderFocusedPreviewBounded(w, maxTotalLines, name, meta, fullPath)
	return block, lipgloss.Height(block)
}

// renderFocusedPreview displays the complete unwrapped name and metadata of
// the focused item at the bottom of narrow screens.
func renderFocusedPreview(w int, name, meta, fullPath string) string {
	return renderFocusedPreviewBounded(w, 7, name, meta, fullPath)
}

func renderFocusedPreviewBounded(w, maxTotalLines int, name, meta, fullPath string) string {
	innerW := max(12, w-2)
	titleCap := max(2, min(6, maxTotalLines-2))
	wrapped := strings.Split(wrapWords(name, innerW), "\n")
	if len(wrapped) > titleCap {
		wrapped = capLines(wrapped, titleCap, innerW)
	}
	lines := []string{dividerLine(w)}
	for _, wl := range wrapped {
		txt := " " + wl
		pad := max(0, w-ansi.StringWidth(txt))
		lines = append(lines, stylePreviewBox.Render(txt+strings.Repeat(" ", pad)))
	}

	sub := meta
	if fullPath != "" && fullPath != name {
		if sub != "" {
			sub += " · " + fullPath
		} else {
			sub = fullPath
		}
	}
	if sub != "" {
		subLines := strings.Split(wrapWords(sub, innerW), "\n")
		subLines = capLines(subLines, max(1, maxTotalLines-len(lines)+1), innerW)
		subSt := lipgloss.NewStyle().Foreground(colorCyan).Background(colorSurface)
		for _, sl := range subLines {
			txt := " " + sl
			pad := max(0, w-ansi.StringWidth(txt))
			lines = append(lines, subSt.Render(txt+strings.Repeat(" ", pad)))
		}
	}
	return strings.Join(lines, "\n")
}

// composePane stacks topLines + listLines + vertical filler + optional bottom
// previewBlock cleanly to fill exact height h without trailing junk spaces.
func composePane(w, h int, topLines, listLines []string, bottomBlock string) string {
	var all []string
	all = append(all, topLines...)
	all = append(all, listLines...)

	bottomH := 0
	if bottomBlock != "" {
		bottomH = lipgloss.Height(bottomBlock)
	}
	maxContent := max(1, h-bottomH)
	if len(all) > maxContent {
		all = all[:maxContent]
	}
	// Safety net: no line may ever exceed the pane width (an overflowing line
	// wraps in the terminal and shifts every row below it).
	for i, l := range all {
		all[i] = truncW(l, w)
	}
	for len(all) < maxContent {
		all = append(all, "")
	}
	if bottomBlock != "" {
		all = append(all, bottomBlock)
	}
	return strings.Join(all, "\n")
}

func formatCatalogEntryMeta(e catalog.Entry) string {
	var parts []string
	if e.Year != nil {
		parts = append(parts, fmt.Sprintf("%d", *e.Year))
	}
	if e.Episodes != nil {
		parts = append(parts, fmt.Sprintf("%dep", *e.Episodes))
	}
	if e.Score != nil {
		parts = append(parts, fmt.Sprintf("★%.1f", *e.Score))
	}
	return strings.Join(parts, " · ")
}

// wrapHard cuts a link wherever a line ends, so that nothing of it is moved.
// Everything else is wrapped by words: wrapWords, wrapName.
func wrapHard(s string, width int) string {
	if width <= 0 {
		return s
	}
	runes := []rune(s)
	var b strings.Builder
	for i := 0; i < len(runes); i += width {
		end := min(len(runes), i+width)
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(string(runes[i:end]))
	}
	return b.String()
}

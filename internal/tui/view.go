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
	"anicli-tui/internal/transfer"
)

type tabSlot struct {
	tab   Tab
	label string
	start int
	end   int
}

func computeTabSlots(w int) ([]tabSlot, bool) {
	compact := w < 64
	var labels []string
	x := 1 // 1-cell left margin
	switch {
	case w < 46:
		labels = []string{"1Ac", "2Bs", "3Ct", "4ML", "5Ls", "6Rm", "7Lc", "8Tr", "9Cf"}
		x = 0
	case w < 128:
		labels = []string{"1Arq", "2Bus", "3Cat", "4MAL", "5Lst", "6Rem", "7Loc", "8Trf", "9Cfg"}
	default:
		labels = []string{"[1] Acervo", "[2] Buscar", "[3] Catálogo", "[4] MAL", "[5] Listas", "[6] Remoto", "[7] Local", "[8] Transf.", "[9] Config."}
	}

	padX := 1
	if compact {
		padX = 0
	}
	slots := make([]tabSlot, len(labels))
	for i, lbl := range labels {
		cellW := ansi.StringWidth(lbl) + padX*2
		slots[i] = tabSlot{
			tab:   Tab(i),
			label: lbl,
			start: x,
			end:   x + cellW,
		}
		x += cellW + 1 // 1-cell gap between pills
	}
	return slots, compact
}

func (m *Model) hasActiveJob() bool {
	m.jobsMu.Lock()
	defer m.jobsMu.Unlock()
	for _, j := range m.jobs {
		if !j.Done {
			return true
		}
	}
	return false
}

func (m *Model) layoutMetrics(w, h int) (bodyH, miniBarY int, hasMini bool) {
	if w < 30 {
		w = 30
	}
	if h < 12 {
		h = 12
	}
	hasMini = m.hasActiveJob()
	footerH := 2
	if m.statusMsg != "" {
		footerH = 3
	}
	usedH := 3 + footerH
	if hasMini {
		usedH++
	}
	bodyH = h - usedH
	if bodyH < 4 {
		bodyH = 4
	}
	miniBarY = -1
	if hasMini {
		miniBarY = 3 + bodyH
	}
	return bodyH, miniBarY, hasMini
}

func (m *Model) View() string {
	w := m.width
	if w < 30 {
		w = 30
	}
	h := m.height
	if h < 12 {
		h = 12
	}

	if !m.loggedIn {
		if m.modal == ModalAppSync {
			return m.viewModal(w, h)
		}
		return m.viewLogin(w, h)
	}

	header := m.viewHeader(w)
	tabs := m.viewTabs(w)
	topRule := dividerLine(w)
	footer := m.viewFooter(w)
	miniBar := m.viewMiniTransferBar(w)
	bodyH, _, _ := m.layoutMetrics(w, h)

	var body string
	if m.modal != ModalNone {
		body = m.viewModal(w, bodyH)
	} else {
		switch m.tab {
		case TabBrowser:
			body = m.viewBrowser(w, bodyH)
		case TabSearch:
			body = m.viewSearch(w, bodyH)
		case TabCatalog:
			body = m.viewCatalog(w, bodyH)
		case TabMAL:
			body = m.viewMAL(w, bodyH)
		case TabLists:
			body = m.viewLists(w, bodyH)
		case TabRemote:
			body = m.viewRemote(w, bodyH)
		case TabLocal:
			body = m.viewLocal(w, bodyH)
		case TabTransfers:
			body = m.viewTransfers(w, bodyH)
		case TabSettings:
			body = m.viewSettings(w, bodyH)
		}
	}

	parts := []string{header, tabs, topRule, body}
	if miniBar != "" {
		parts = append(parts, miniBar)
	}
	parts = append(parts, footer)
	return lipgloss.JoinVertical(lipgloss.Left, parts...)
}

func (m *Model) viewLogin(w, h int) string {
	boxW := min(w-2, 64)
	if boxW < 26 {
		boxW = max(20, w-2)
	}
	innerW := max(18, boxW-4)
	padV := 1
	if h < 16 {
		padV = 0
	}

	var lines []string
	lines = append(lines, styleAccent.Render(truncW("✦ aniCLI — Login Anitsu", innerW)))
	if m.authLoading {
		lines = append(lines, "", "Verificando sessão salva...")
	} else if m.loginURL == "" {
		lines = append(lines, "")
		lines = append(lines, strings.Split(wrapHard("Entre com sua conta Discord usada no Anitsu.", innerW), "\n")...)
		lines = append(lines, "", styleGreen.Render("[Enter] Entrar com Discord"), styleCyan.Render("[W] World Cloud (sem login)"), styleCyan.Render("[Y] Restaurar Sync (rclone)"), styleMuted.Render("[Esc/q] Sair"))
		if m.loginNote != "" {
			lines = append(lines, "")
			for _, ln := range strings.Split(wrapHard(m.loginNote, innerW), "\n") {
				lines = append(lines, styleAmber.Render(ln))
			}
		}
	} else {
		if h >= 16 {
			lines = append(lines, styleCyan.Render("Link de autorização:"))
			for _, ln := range strings.Split(wrapHard(m.loginURL, innerW), "\n") {
				lines = append(lines, ln)
			}
			lines = append(lines, "")
		}
		if m.loginNote != "" {
			for _, ln := range strings.Split(wrapHard(m.loginNote, innerW), "\n") {
				lines = append(lines, styleMuted.Render(ln))
			}
		}
		lines = append(lines, "Retorno manual (URL ou code):")
		m.loginInput.Width = max(14, innerW-2)
		lines = append(lines, m.loginInput.View())
		lines = append(lines, styleMuted.Render("[Enter] Confirmar  [Esc] Sair"))
	}

	// Keep the bottom (input box + confirm hint) visible even if terminal is tiny.
	maxBody := max(4, h-2-padV*2)
	if len(lines) > maxBody {
		lines = lines[len(lines)-maxBody:]
	}
	modalSt := lipgloss.NewStyle().
		Border(lipgloss.DoubleBorder()).
		BorderForeground(colorAccent).
		Background(colorBg).
		Padding(padV, 1).
		Width(max(18, boxW-2))
	card := modalSt.Render(strings.Join(lines, "\n"))
	return lipgloss.Place(w, h, lipgloss.Center, lipgloss.Center, card)
}

func (m *Model) viewHeader(w int) string {
	brand := styleBrand.Render(" ✦ ") + styleHeader.Render("aniCLI")
	leftW := ansi.StringWidth(brand)

	selBadge := ""
	if n := len(m.selected); n > 0 {
		selBadge = styleHeader.Render(" ") + styleBadgeSel.Render(fmt.Sprintf(" %d sel ", n))
		leftW += ansi.StringWidth(selBadge)
	}

	user := strings.TrimSpace(m.userName)
	maxUserW := max(4, w-leftW-4)
	userPlain := truncW("@"+user, maxUserW)
	if user == "" {
		userPlain = ""
	}
	right := lipgloss.NewStyle().Foreground(colorCyan).Background(colorSurface).Render(userPlain + " ")
	rightW := ansi.StringWidth(right)

	gap := w - leftW - rightW
	if gap < 1 {
		gap = 1
	}
	fill := styleHeader.Render(strings.Repeat(" ", gap))
	return truncW(brand+selBadge+fill+right, w)
}

func (m *Model) viewTabs(w int) string {
	slots, compact := computeTabSlots(w)
	bgSpace := lipgloss.NewStyle().Background(colorSurface).Render(" ")

	activeSt := styleTabActive.Padding(0, 1)
	inactiveSt := styleTabInactive.Padding(0, 1)
	if compact {
		activeSt = styleTabActive.Padding(0, 0)
		inactiveSt = styleTabInactive.Padding(0, 0)
	}

	var b strings.Builder
	if w >= 46 {
		b.WriteString(bgSpace)
	}
	for i, sl := range slots {
		if i > 0 {
			b.WriteString(bgSpace)
		}
		if sl.tab == m.tab {
			b.WriteString(activeSt.Render(sl.label))
		} else {
			b.WriteString(inactiveSt.Render(sl.label))
		}
	}
	row := b.String()
	used := ansi.StringWidth(row)
	if used < w {
		row += lipgloss.NewStyle().Background(colorSurface).Render(strings.Repeat(" ", w-used))
	}
	return truncW(row, w)
}

func (m *Model) viewBrowser(w, h int) string {
	if !m.isNarrow() {
		leftW := (w * 64) / 100
		rightW := w - leftW - 1
		return lipgloss.JoinHorizontal(lipgloss.Top, m.viewBrowserList(leftW, h), " ", m.viewSidebar(rightW, h))
	}
	return m.viewBrowserList(w, h)
}

func (m *Model) viewBrowserList(w, h int) string {
	var topLines []string

	// Breadcrumb truncated from the LEFT so the current anime/folder stays visible!
	// Also show total size of files directly inside this folder.
	var dirFileBytes int64
	dirFileCount := 0
	for _, f := range m.visFiles {
		if !f.IsDirectory && f.Size > 0 {
			dirFileCount++
			dirFileBytes += f.Size
		}
	}
	countTag := fmt.Sprintf(" (%d)", len(m.visFiles))
	if dirFileCount > 0 {
		countTag = fmt.Sprintf(" (%d·%s)", len(m.visFiles), transfer.FormatBytes(dirFileBytes))
	}
	prefix := " ▸ /"
	if m.curPath != "" {
		prefix = " ◂ "
	}
	crumbMax := max(8, w-ansi.StringWidth(prefix)-ansi.StringWidth(countTag)-1)
	crumbPath := "/"
	if strings.HasPrefix(m.curPath, paths.WorldsubTargetPrefix) {
		rel := strings.TrimPrefix(m.curPath, paths.WorldsubTargetPrefix+"/0:")
		rel = strings.TrimLeft(strings.TrimPrefix(rel, paths.WorldsubTargetPrefix), "/")
		if rel == "" {
			prefix = " ▸ "
			crumbPath = "World Cloud"
		} else {
			crumbPath = truncLeft("World/"+rel, crumbMax)
		}
	} else if m.curPath != "" {
		crumbPath = truncLeft("/"+m.curPath, crumbMax)
	}
	if m.dirLoading {
		crumbPath = truncW(crumbPath+" …", crumbMax)
	}
	topLines = append(topLines, styleCyan.Render(prefix+crumbPath)+styleMuted.Render(countTag))

	if m.filterActive && m.tab == TabBrowser {
		m.filterInput.Width = max(12, w-10)
		topLines = append(topLines, " "+styleAccent.Render("Filtro: ")+m.filterInput.View())
	} else if q := strings.TrimSpace(m.browserFilter); q != "" {
		topLines = append(topLines, " "+styleAmber.Render(truncW("Filtro: "+q+" (Esc limpa)", w-2)))
	} else if h >= 10 {
		hint := "Enter:Abrir  i:Info  z:Tam  Espaço:Marcar"
		if m.curPath != "" {
			hint = "Bksp:Voltar  i:Info  z:Tam  f:Filtrar"
		}
		topLines = append(topLines, " "+styleDim.Render(truncW(hint, w-2)))
	}

	// Build optional narrow focused-item preview footer when enough vertical space exists
	// (automatically collapses when Android/Termux software keyboard shrinks terminal height).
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
			tag = transfer.FormatBytes(f.Size)
		} else if cs, ok := m.folderSizes[strings.Trim(rp, "/")]; ok && cs.Bytes > 0 {
			tag = fmt.Sprintf("PASTA · %s (%d)", transfer.FormatBytes(cs.Bytes), cs.Files)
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
	if arrows := scrollBadge(m.browserOff, visibleRows, len(m.visFiles)); arrows != "" {
		topLines[0] = truncW(topLines[0]+" "+styleMuted.Render(arrows), w)
	}

	var listLines []string
	if len(m.visFiles) == 0 {
		if m.dirLoading {
			listLines = append(listLines, " "+styleMuted.Render("Carregando pasta..."))
		} else {
			listLines = append(listLines, " "+styleMuted.Render("(pasta vazia)"))
		}
	} else {
		end := min(len(m.visFiles), m.browserOff+visibleRows)
		for i := m.browserOff; i < end; i++ {
			f := m.visFiles[i]
			rp := paths.JoinRemote(m.curPath, f.Name)
			checked := m.selected[rp]
			focused := i == m.browserCur
			icon := "·"
			dispName := f.Name
			meta := transfer.FormatBytes(f.Size)
			if f.Name == paths.WorldsubTargetPrefix+"/0:" {
				icon = "🌐"
				dispName = "World Cloud (worldsub)"
				meta = "PÚBLICO"
			} else if f.IsDirectory {
				icon = "▸"
				meta = "PASTA"
				if cs, ok := m.folderSizes[strings.Trim(rp, "/")]; ok && cs.Bytes > 0 {
					meta = fmt.Sprintf("%s (%d)", transfer.FormatBytes(cs.Bytes), cs.Files)
				}
			}
			listLines = append(listLines, renderListItem(w, m.isNarrow(), focused, checked, icon, dispName, meta)...)
		}
	}

	return composePane(w, h, topLines, listLines, previewBlock)
}

func (m *Model) viewSearch(w, h int) string {
	if !m.isNarrow() {
		leftW := (w * 64) / 100
		rightW := w - leftW - 1
		return lipgloss.JoinHorizontal(lipgloss.Top, m.viewSearchList(leftW, h), " ", m.viewSidebar(rightW, h))
	}
	return m.viewSearchList(w, h)
}

func (m *Model) viewSearchList(w, h int) string {
	if m.searchSource == 1 {
		return m.viewNyaaSearchList(w, h)
	}
	var topLines []string
	m.gSearchInput.Width = max(12, w-12)
	promptPrefix := styleMuted.Render(" Buscar: ")
	if m.gSearchFocused {
		promptPrefix = styleAccent.Render(" Buscar: ")
	}
	topLines = append(topLines, promptPrefix+m.gSearchInput.View())

	q := strings.TrimSpace(m.gSearchQuery)
	switch {
	case q == "":
		topLines = append(topLines, " "+styleDim.Render(truncW("Anitsu+Catálogo · t/Ctrl+S: trocar p/ Nyaa", w-2)))
	case m.gSearchLoading:
		topLines = append(topLines, " "+styleCyan.Render(truncW(fmt.Sprintf("%d local • consultando nuvem...", len(m.gSearchHits)), w-2)))
	case m.gSearchErr != "":
		topLines = append(topLines, " "+styleAmber.Render(truncW(fmt.Sprintf("%d local (nuvem: %s)", len(m.gSearchHits), m.gSearchErr), w-2)))
	default:
		exactCount := 0
		for _, hit := range m.gSearchHits {
			if !hit.Approx {
				exactCount++
			}
		}
		approxCount := len(m.gSearchHits) - exactCount
		status := fmt.Sprintf("%d resultado(s)", len(m.gSearchHits))
		if approxCount > 0 {
			status = fmt.Sprintf("%d resultado(s) (%d exatos, %d aprox)", len(m.gSearchHits), exactCount, approxCount)
		}
		topLines = append(topLines, " "+styleMuted.Render(truncW(status, w-2)))
	}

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
	if arrows := scrollBadge(m.gSearchOff, visibleRows, len(m.gSearchHits)); arrows != "" && len(topLines) > 1 {
		topLines[1] = truncW(topLines[1]+" "+styleMuted.Render(arrows), w)
	}

	var listLines []string
	if q == "" {
		listLines = append(listLines, "")
		listLines = append(listLines, " "+styleMuted.Render(truncW("Digite o nome (ex.: re:zero, 86).", w-2)))
		listLines = append(listLines, " "+styleDim.Render(truncW("Enter:Resultados  Espaço:Marcar  d:Baixar", w-2)))
	} else if len(m.gSearchHits) == 0 {
		if m.gSearchLoading {
			listLines = append(listLines, " "+styleMuted.Render("Buscando na nuvem Anitsu..."))
		} else {
			listLines = append(listLines, " "+styleMuted.Render("Nenhum resultado encontrado."))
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
			meta := strings.Join(metaParts, " · ")
			listLines = append(listLines, renderListItem(w, m.isNarrow(), focused, checked, "▸", hit.Name, meta)...)
		}
	}

	return composePane(w, h, topLines, listLines, previewBlock)
}

func (m *Model) viewCatalog(w, h int) string {
	if !m.isNarrow() {
		leftW := (w * 64) / 100
		rightW := w - leftW - 1
		return lipgloss.JoinHorizontal(lipgloss.Top, m.viewCatalogList(leftW, h), " ", m.viewSidebar(rightW, h))
	}
	return m.viewCatalogList(w, h)
}

func (m *Model) viewCatalogList(w, h int) string {
	var topLines []string
	letterTag := "Todos"
	if m.catLetter != 0 {
		letterTag = string(m.catLetter)
	}
	head := fmt.Sprintf(" Catálogo [%s]", letterTag)
	if m.catLoading {
		head = " Carregando catálogo..."
	}
	topLines = append(topLines, styleCyan.Render(head)+styleMuted.Render(fmt.Sprintf(" (%d)  [ / ]Letra", len(m.catVis))))

	if m.filterActive && m.tab == TabCatalog {
		m.filterInput.Width = max(12, w-10)
		topLines = append(topLines, " "+styleAccent.Render("Filtro: ")+m.filterInput.View())
	} else if q := strings.TrimSpace(m.catFilter); q != "" {
		topLines = append(topLines, " "+styleAmber.Render(truncW("Filtro: "+q+" (Esc limpa)", w-2)))
	} else if h >= 10 {
		topLines = append(topLines, " "+styleDim.Render(truncW("Enter:Abrir  o:Local  i:Info  /:Filtrar", w-2)))
	}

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
		return e.Title, meta, e.Folder()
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
	if arrows := scrollBadge(m.catOff, visibleRows, len(m.catVis)); arrows != "" {
		topLines[0] = truncW(topLines[0]+" "+styleMuted.Render(arrows), w)
	}

	var listLines []string
	if len(m.catVis) == 0 {
		listLines = append(listLines, " "+styleMuted.Render("(sem resultados)"))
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
			listLines = append(listLines, renderListItem(w, m.isNarrow(), focused, checked, "▸", e.Title, meta)...)
		}
	}

	return composePane(w, h, topLines, listLines, previewBlock)
}

func (m *Model) viewLists(w, h int) string {
	var topLines []string
	topLines = append(topLines, " "+styleCyan.Render(truncW("Listas Salvas", w-2))+styleMuted.Render(fmt.Sprintf(" (%d)", len(m.savedLists))))
	if h >= 10 {
		topLines = append(topLines, " "+styleDim.Render(truncW("Ent:Edt n:Nov i:Imp E:Exp y:Sync d:Bax s:Str", w-2)))
	}

	var listLines []string
	if len(m.savedLists) == 0 {
		listLines = append(listLines, "", " "+styleMuted.Render("Nenhuma lista salva."))
		listLines = append(listLines, " "+styleDim.Render(truncW("Marque itens com Espaço e aperte 'w'.", w-2)))
		return composePane(w, h, topLines, listLines, "")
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
	// Reserve room for preview when tall enough, otherwise prioritize scrolling the list names cleanly.
	maxLists := max(2, availH/2)
	if availH <= 6 {
		maxLists = max(1, availH-2)
	}
	if m.listCur < m.listOff {
		m.listOff = m.listCur
	}
	if m.listCur >= m.listOff+maxLists {
		m.listOff = m.listCur - maxLists + 1
	}
	if arrows := scrollBadge(m.listOff, maxLists, len(m.savedLists)); arrows != "" {
		topLines[0] = truncW(topLines[0]+" "+styleMuted.Render(arrows), w)
	}

	end := min(len(m.savedLists), m.listOff+maxLists)
	for i := m.listOff; i < end; i++ {
		l := m.savedLists[i]
		focused := i == m.listCur
		prefix := "   "
		if focused {
			prefix = styleAccent.Render(" ┃ ")
		}
		txt := fmt.Sprintf("%s (%d itens)", l.Name, l.Count)
		if focused {
			listLines = append(listLines, prefix+styleRowFocused.Width(w-3).Render(truncW(txt, w-3)))
		} else {
			listLines = append(listLines, prefix+styleRowNormal.Render(truncW(txt, w-3)))
		}
	}

	if remain := availH - len(listLines); remain >= 3 {
		listLines = append(listLines, dividerLine(w), " "+styleAccent.Render("Conteúdo da lista:"))
		itemSlots := availH - len(listLines)
		for i, it := range m.listPreview {
			if i >= itemSlots {
				break
			}
			badge, lbl, _ := paths.FormatTargetDisplay(it)
			lineTxt := fmt.Sprintf("%d. %s %s", i+1, badge, lbl)
			if badge == "[Anitsu]" {
				lineTxt = fmt.Sprintf("%d. %s", i+1, it)
			}
			listLines = append(listLines, " "+styleMuted.Render(truncW(lineTxt, w-2)))
		}
	}
	return composePane(w, h, topLines, listLines, previewBlock)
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

func (m *Model) viewTransfers(w, h int) string {
	m.jobsMu.Lock()
	jobsCopy := append([]*TransferJob(nil), m.jobs...)
	queuedCount := len(m.jobQueue)
	m.jobsMu.Unlock()

	var topLines []string
	head := " " + styleCyan.Render("Transferências")
	if queuedCount > 0 {
		head += styleAmber.Render(fmt.Sprintf(" · %d na fila", queuedCount))
	}
	topLines = append(topLines, head)
	if h >= 10 {
		hint := "p:Pausar/Retomar  x:Cancelar  u:Priorizar  c:Limpar"
		if w < 52 {
			hint = "p:Paus x:Canc u:Fila+ c:Limp"
		}
		topLines = append(topLines, " "+styleDim.Render(truncW(hint, w-2)))
	}

	var listLines []string
	if len(jobsCopy) == 0 {
		listLines = append(listLines, "", " "+styleMuted.Render("Nenhuma transferência ativa ou recente."))
		return composePane(w, h, topLines, listLines, "")
	}

	previewBlock, previewH := m.focusedPreviewBlock(w, h, len(topLines), func() (string, string, string) {
		if len(jobsCopy) == 0 || m.transfCur >= len(jobsCopy) {
			return "", "", ""
		}
		j := jobsCopy[m.transfCur]
		snap := j.Tracker.Snapshot()
		if snap.Stage == transfer.StageDone {
			meta := fmt.Sprintf("%d/%d arq · %s · Tempo %s · Méd %s",
				snap.DoneFiles, snap.TotalFiles,
				transfer.FormatBytes(snap.DoneBytes),
				transfer.FormatElapsed(snap.Elapsed),
				transfer.FormatSpeed(snap.AvgSpeedBPS),
			)
			return j.Label, meta, snap.Message
		}
		meta := nonEmptyStr(snap.CurrentFile, snap.Message)
		extra := nonEmptyStr(snap.Activity, snap.Message)
		if snap.Err != nil {
			extra = snap.Err.Error()
		}
		return j.Label, meta, extra
	})

	availH := max(3, h-len(topLines)-previewH)
	// Compact 3-line cards on short screens (software keyboard open), 7-line cards when tall.
	compact := availH < 10
	cardH := 7
	if compact {
		cardH = 3
	}
	visibleJobs := max(1, availH/cardH)
	if m.transfCur < m.transfOff {
		m.transfOff = m.transfCur
	}
	if m.transfCur >= m.transfOff+visibleJobs {
		m.transfOff = m.transfCur - visibleJobs + 1
	}
	if arrows := scrollBadge(m.transfOff, visibleJobs, len(jobsCopy)); arrows != "" {
		topLines[0] = truncW(topLines[0]+" "+styleMuted.Render(fmt.Sprintf("(%d/%d) %s", m.transfCur+1, len(jobsCopy), arrows)), w)
	}

	barW := max(10, min(30, w-20))
	end := min(len(jobsCopy), m.transfOff+visibleJobs)
	for i := m.transfOff; i < end; i++ {
		j := jobsCopy[i]
		snap := j.Tracker.Snapshot()
		pct, speedLabel := snapshotDisplayProgress(snap)
		stageStyle := styleCyan
		switch snap.Stage {
		case transfer.StageIdle:
			stageStyle = styleMuted
		case transfer.StageDone:
			stageStyle = styleGreen
		case transfer.StageError:
			stageStyle = styleRed
		case transfer.StagePaused, transfer.StageCancelled:
			stageStyle = styleAmber
		}

		gutter := "   "
		if i == m.transfCur {
			gutter = styleAccent.Render(" ┃ ")
		}
		badge := compactStageBadge(snap.Stage)
		title := fmt.Sprintf("[%s] %s", badge, j.Label)
		if i == m.transfCur {
			listLines = append(listLines, gutter+styleRowFocused.Width(w-3).Render(truncW(title, w-3)))
		} else {
			listLines = append(listLines, gutter+stageStyle.Render(truncW(title, w-3)))
		}
		barLine := "   " + renderProgressBar(pct, barW) + styleRowNormal.Render(fmt.Sprintf(" %3.0f%% %s", pct, speedLabel))
		listLines = append(listLines, truncW(barLine, w))

		elapsedStr := transfer.FormatElapsed(snap.Elapsed)
		avgStr := transfer.FormatSpeed(snap.AvgSpeedBPS)

		if compact {
			switch {
			case snap.Stage == transfer.StageIdle:
				listLines = append(listLines, styleMuted.Render(truncW("   "+nonEmptyStr(snap.Message, "Na fila aguardando..."), w)))
			case snap.Stage == transfer.StageError && snap.Err != nil:
				listLines = append(listLines, styleRed.Render(truncW("   ✗ "+snap.Err.Error(), w)))
			case snap.Stage == transfer.StageDone:
				doneLine := fmt.Sprintf("   %d/%d · %s · %s",
					snap.DoneFiles, snap.TotalFiles,
					transfer.FormatBytes(snap.DoneBytes), elapsedStr,
				)
				listLines = append(listLines, styleGreen.Render(truncW(doneLine, w)))
			default:
				compactStat := fmt.Sprintf("   %d/%d · %s/%s · %s ETA %s",
					snap.DoneFiles, snap.TotalFiles,
					transfer.FormatBytes(snap.DoneBytes), transfer.FormatBytes(snap.TotalBytes),
					elapsedStr, transfer.FormatDuration(snap.ETA),
				)
				listLines = append(listLines, styleMuted.Render(truncW(compactStat, w)))
			}
			continue
		}

		if snap.Stage == transfer.StageIdle {
			listLines = append(listLines,
				styleMuted.Render(truncW("   "+nonEmptyStr(snap.Message, "Aguardando na fila..."), w)),
				styleDim.Render(truncW("   Inicia automaticamente após o item anterior", w)),
				"",
			)
			continue
		}

		// Non-compact card: stats + dedicated elapsed/average speed line + activity/file/error + spacer
		var statLine string
		if snap.Stage == transfer.StageDone {
			statLine = fmt.Sprintf("   %d/%d arq · %s",
				snap.DoneFiles, snap.TotalFiles,
				transfer.FormatBytes(snap.DoneBytes),
			)
		} else {
			statLine = fmt.Sprintf("   %d/%d arq · %s/%s · ETA %s",
				snap.DoneFiles, snap.TotalFiles,
				transfer.FormatBytes(snap.DoneBytes), transfer.FormatBytes(snap.TotalBytes),
				transfer.FormatDuration(snap.ETA),
			)
		}
		listLines = append(listLines, styleMuted.Render(truncW(statLine, w)))

		timingLine := fmt.Sprintf("   Tempo %s · Méd %s", elapsedStr, avgStr)
		if snap.Stage == transfer.StageDone {
			listLines = append(listLines, styleCyan.Render(truncW(timingLine, w)))
		} else {
			listLines = append(listLines, styleDim.Render(truncW(timingLine, w)))
		}

		switch {
		case snap.Stage == transfer.StageError && snap.Err != nil:
			errLines := strings.Split(wrapHard("✗ "+snap.Err.Error(), max(12, w-4)), "\n")
			maxErr := 3
			if i == m.transfCur || len(jobsCopy) == 1 {
				maxErr = 5
			}
			for li := 0; li < len(errLines) && li < maxErr; li++ {
				listLines = append(listLines, styleRed.Render(truncW("   "+errLines[li], w)))
			}
		case snap.Activity != "" && snap.Stage != transfer.StageDone:
			listLines = append(listLines, styleAmber.Render(truncW("   "+snap.Activity, w)))
			if snap.CurrentFile != "" {
				listLines = append(listLines, styleDim.Render(truncW("   » "+snap.CurrentFile, w)))
			}
		case snap.CurrentFile != "" && snap.Stage != transfer.StageDone:
			listLines = append(listLines, styleDim.Render(truncW("   » "+snap.CurrentFile, w)))
		case snap.Message != "":
			listLines = append(listLines, styleDim.Render(truncW("   "+snap.Message, w)))
		}
		listLines = append(listLines, "")
	}
	return composePane(w, h, topLines, listLines, previewBlock)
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

func (m *Model) viewSettings(w, h int) string {
	rows := m.configRows()
	var topLines []string
	topLines = append(topLines, " "+styleCyan.Render("Configurações")+styleMuted.Render(fmt.Sprintf(" (%d/%d)", m.cfgCur+1, len(rows))))
	if h >= 10 {
		topLines = append(topLines, " "+styleDim.Render(truncW("Enter/Espaço edita · ENV: ANICLI_PASSWORD", w-2)))
	}

	availH := max(2, h-len(topLines))
	rowH := 1
	if m.isNarrow() {
		rowH = 2
	}
	visibleRows := max(1, availH/rowH)
	if m.cfgCur < m.cfgOff {
		m.cfgOff = m.cfgCur
	}
	if m.cfgCur >= m.cfgOff+visibleRows {
		m.cfgOff = m.cfgCur - visibleRows + 1
	}
	if arrows := scrollBadge(m.cfgOff, visibleRows, len(rows)); arrows != "" {
		topLines[0] = truncW(topLines[0]+" "+styleMuted.Render(arrows), w)
	}

	var listLines []string
	end := min(len(rows), m.cfgOff+visibleRows)
	for i := m.cfgOff; i < end; i++ {
		r := rows[i]
		focused := i == m.cfgCur
		if m.isNarrow() {
			if focused {
				listLines = append(listLines, styleAccent.Render("┃ ")+styleRowFocused.Width(w-2).Render(truncW(r.label, w-2)))
				listLines = append(listLines, styleAccent.Render("┃ ")+styleRowFocusedMuted.Width(w-2).Render("  "+truncW(r.value, w-4)))
			} else {
				listLines = append(listLines, "  "+styleRowNormal.Render(truncW(r.label, w-2)))
				listLines = append(listLines, "  "+styleMuted.Render("  "+truncW(r.value, w-4)))
			}
		} else {
			line := fmt.Sprintf("%-26s %s", r.label+":", r.value)
			if focused {
				listLines = append(listLines, styleAccent.Render("┃ ")+styleRowFocused.Width(w-2).Render(truncW(line, w-2)))
			} else {
				listLines = append(listLines, "  "+styleRowNormal.Render(truncW(line, w-2)))
			}
		}
	}
	return composePane(w, h, topLines, listLines, "")
}

func (m *Model) viewSidebar(w, h int) string {
	innerW := max(16, w-4)
	var b strings.Builder

	// Show currently focused item's FULL unwrapped name, meta & path!
	if title, meta, fullPath := m.focusedItemDetails(); title != "" {
		b.WriteString(styleAccent.Render("Item em Foco (I: tela cheia)") + "\n")
		b.WriteString(styleRowNormal.Render(wrapHard(title, innerW)) + "\n")
		if meta != "" {
			b.WriteString(styleCyan.Render(wrapHard(meta, innerW)) + "\n")
		}
		if fullPath != "" && fullPath != title {
			b.WriteString(styleDim.Render(wrapHard(fullPath, innerW)) + "\n")
		}
		b.WriteString("\n")
	}

	b.WriteString(styleAccent.Render("Resumo & Ações") + "\n")
	b.WriteString(fmt.Sprintf("Selecionados: %d\n", len(m.selected)))
	if m.settings.DefaultRemote != "" {
		b.WriteString(styleMuted.Render(truncW("Remoto: "+m.settings.DefaultRemote, innerW)) + "\n")
	} else {
		b.WriteString(styleAmber.Render(truncW("Remoto: não definido", innerW)) + "\n")
	}
	b.WriteString(styleMuted.Render(truncW(fmt.Sprintf("Threads: %d | RAM: %d MiB", m.settings.Threads, m.settings.RAMBufferMB), innerW)) + "\n\n")

	if m.tab == TabMAL && m.malConnected {
		counts := m.malStatusCounts()
		b.WriteString(styleAccent.Render("Listas MAL") + "\n")
		b.WriteString(styleMuted.Render(truncW(fmt.Sprintf("t:Todos(%d) a:Ass(%d) p:Plan(%d)", counts[mal.StatusAll], counts[mal.StatusWatching], counts[mal.StatusPlanToWatch]), innerW)) + "\n")
		b.WriteString(styleMuted.Render(truncW(fmt.Sprintf("C:Comp(%d) h:Pausa(%d) x:Drop(%d)", counts[mal.StatusCompleted], counts[mal.StatusOnHold], counts[mal.StatusDropped]), innerW)) + "\n\n")
	}

	b.WriteString(styleCyan.Render("Atalhos:") + "\n")
	b.WriteString("  /       Busca global\n")
	b.WriteString("  o       Abrir local no Acervo\n")
	b.WriteString("  i / I   Inspecionar vídeo / Ver inteiro\n")
	b.WriteString("  z       Calcular tamanho\n")
	b.WriteString("  m       Editar no MAL\n")
	b.WriteString("  Espaço  Selecionar\n")
	b.WriteString("  e       Ver/editar seleção\n")
	b.WriteString("  d / D   Baixar (capa/OST/FFmpeg)\n")
	b.WriteString("  s / U   Stream / Upload local\n")
	b.WriteString("  v       Só capas\n")
	b.WriteString("  w       Salvar lista\n")
	b.WriteString("  ?       Ajuda completa\n")

	if len(m.selected) > 0 {
		b.WriteString("\n" + styleAccent.Render("Marcados:") + "\n")
		sel := m.selectedList()
		for i, s := range sel {
			if i >= 5 {
				b.WriteString(styleMuted.Render(fmt.Sprintf("  +%d mais...", len(sel)-i)) + "\n")
				break
			}
			badge, lbl, _ := paths.FormatTargetDisplay(s)
			b.WriteString(styleMuted.Render(truncW("• "+badge+" "+lbl, innerW)) + "\n")
		}
	}
	return styleBox.Width(max(14, w-2)).Height(max(4, h-2)).Render(b.String())
}

func (m *Model) focusedItemDetails() (title, meta, fullPath string) {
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
		if m.searchSource == 1 {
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
				meta = "CONTÊINER .TAR.ENC · " + transfer.FormatBytes(e.Size)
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
			meta := fmt.Sprintf("%d/%d arq · %s/%s · Tempo %s · Méd %s",
				snap.DoneFiles, snap.TotalFiles,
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
		rawHelp := []string{
			"1-9 / Tab    Trocar aba (6=Rem, 7=Loc)",
			"/ ou Ctrl+F  Busca global (cat + nuvem)",
			"N / t(Bus)   Buscar no Nyaa (Torrents)",
			"p / Ent(Ny)  Espiar arquivos do torrent",
			"e / m(Sel)   Ver seleção / definir destino",
			"o / O        Abrir local da pasta/arq.",
			"i / I        Inspecionar vídeo / detalhes",
			"z            Ver tamanho (misto/pasta)",
			"m            Editar MAL / Destino em Sel.",
			"a/p/C/h/x/t  Listas MAL (Ass/Plan/Comp...)",
			"S / o / O    Ordem / Só Anit / Local (MAL)",
			"E (MAL)      Exportar lista MAL",
			"i / E (Lst)  Importar / Exportar lista",
			"Y / y (Lst)  Sync app criptografado",
			"p / i / r    Espiar / Inspec. / Rest. (Rem)",
			"+ / s (Peek) Add item(ns) à seleção",
			"g (Remoto)   Trocar pasta remota rclone",
			"U / 7        Abrir aba Arquivos Locais",
			"f            Filtrar pasta atual",
			"↑↓ / j k     Mover / rolar",
			"Enter / →    Abrir pasta / confirmar",
			"Bksp / ←     Voltar pasta pai",
			"Espaço       Marcar (Anitsu/Rem/Local)",
			"a / c        Marcar todos / limpar",
			"[ / ]        Letra no Catálogo",
			"d / D        Baixar (capa/OST/FFmpeg)",
			"s / S        Stream .tar.enc (GDrive)",
			"v            Baixar apenas capas",
			"w            Salvar seleção em lista",
			"p / x / u    Pausar / cancel. / priorizar",
			"Esc          Limpar filtro / fechar",
			"q / Ctrl+C   Sair",
			"",
			"Toque/Mouse: abas, linhas, barra prog.->8Tr.",
		}
		var lines []string
		for idx, raw := range rawHelp {
			if raw == "" {
				lines = append(lines, "")
				continue
			}
			isLast := idx == len(rawHelp)-1
			for _, wl := range strings.Split(wrapWords(raw, innerW), "\n") {
				if isLast {
					lines = append(lines, styleMuted.Render(wl))
				} else {
					lines = append(lines, wl)
				}
			}
		}
		return m.renderScrollableModal(w, h, boxW, "Ajuda — aniCLI TUI", lines, "↑↓ Rolar · [Esc] Fechar", -1)

	case ModalInspect:
		var lines []string
		if m.inspectLoading {
			lines = []string{
				styleCyan.Render("Inspecionando via HTTP Range..."),
				styleMuted.Render(truncLeft(m.inspectTarget, innerW)),
				"",
				styleDim.Render("Lendo apenas cabeçalho (sem baixar vídeo)."),
			}
		} else if m.inspectErr != "" {
			lines = append(lines, styleRed.Render("Falha na inspeção:"))
			for _, ln := range strings.Split(wrapHard(m.inspectErr, innerW), "\n") {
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
			for _, ln := range strings.Split(wrapHard(m.sizeErr, innerW), "\n") {
				lines = append(lines, styleMuted.Render(ln))
			}
		} else if m.sizeSummary != nil {
			lines = formatSizeModalLines(*m.sizeSummary, innerW)
		}
		return m.renderScrollableModal(w, h, boxW, "Tamanho dos Vídeos", lines, "↑↓ Rolar · [Esc/z] Fechar", -1)

	case ModalSaveList:
		m.saveListIn.Width = max(12, innerW-2)
		lines := []string{
			styleMuted.Render(fmt.Sprintf("%d caminho(s) selecionados", len(m.saveListTargets))),
			"Nome da lista:",
			m.saveListIn.View(),
		}
		return m.renderScrollableModal(w, h, boxW, "Salvar Lista", lines, "[Enter] Salvar · [Esc] Cancelar", 2)

	case ModalEditSetting:
		m.editSettingIn.Width = max(12, innerW-2)
		lines := []string{
			m.editSettingIn.View(),
		}
		return m.renderScrollableModal(w, h, boxW, "Editar: "+m.editSettingKey, lines, "[Enter] Salvar · [Esc] Cancelar", 0)

	case ModalStream:
		m.streamContainerIn.Width = max(12, innerW-2)
		m.streamRemoteIn.Width = max(12, innerW-2)
		m.streamPassIn.Width = max(12, innerW-2)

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
			styleCyan.Render(truncW(sizeNote, innerW)),
		}
		if len(m.streamTargets) == 1 {
			_, singleName, _ := paths.FormatTargetDisplay(m.streamTargets[0])
			if cached := m.nyaaTitleCache[m.streamTargets[0]]; cached != "" {
				singleName = cached
			}
			for si, ln := range strings.Split(wrapHard(singleName, innerW), "\n") {
				if si >= 3 {
					break
				}
				lines = append(lines, styleRowNormal.Render(ln))
			}
		}
		lblStart := len(lines)
		lines = append(lines,
			lbl(0, "Contêiner (opcional):"),
			m.streamContainerIn.View(),
			lbl(1, "Destino rclone (remote:pasta):"),
			m.streamRemoteIn.View(),
			lbl(2, "Senha (vazio = ENV/padrão):"),
			m.streamPassIn.View(),
			lbl(3, fmt.Sprintf("%s Incluir capas (Espaço)", chk(m.streamCovers))),
			lbl(4, fmt.Sprintf("%s Baixar OST junto (Espaço)", chk(m.streamOST))),
			lbl(5, fmt.Sprintf("%s Re-enc FFmpeg (%s)", chk(m.streamReencode), ffHint)),
			lbl(6, "Pular: "+skipHint+" (Espaço)"),
		)
		focusLine := lblStart + m.streamFocus*2
		switch m.streamFocus {
		case 3:
			focusLine = lblStart + 6
		case 4:
			focusLine = lblStart + 7
		case 5:
			focusLine = lblStart + 8
		case 6:
			focusLine = lblStart + 9
		}
		layoutIdx, perEntryIdx, stageFirstIdx, _ := m.streamExtraFocusIndices()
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
			sf := chk(m.streamStageFirst) + " Baixar Nyaa em temp_dir antes"
			lines = append(lines, lbl(stageFirstIdx, sf))
			if m.streamFocus == stageFirstIdx {
				focusLine = len(lines) - 1
			}
		}
		return m.renderScrollableModal(w, h, boxW, "Stream .tar.enc", lines, "[Enter] Iniciar · [Ctrl+L] Layout · [Esc]", focusLine)
	}
	return ""
}

// renderScrollableModal renders any modal inside a cleanly bordered, height-safe
// box with pinned header & footer and smooth scrolling — works even when a mobile
// software keyboard leaves only 10–16 rows of vertical space.
func (m *Model) renderScrollableModal(w, h, boxW int, title string, bodyLines []string, footerHint string, pinLine int) string {
	innerW := max(18, boxW-4)
	padV := 1
	if h < 16 {
		padV = 0
	}
	// Total modal vertical chrome: 2 border + 2*padV + 1 title + 1 footer = 4 + 2*padV
	availBody := max(2, h-4-padV*2)

	maxScroll := max(0, len(bodyLines)-availBody)
	if pinLine >= 0 {
		// Auto-scroll to ensure the focused input + its label stay in view!
		if pinLine < m.modalScroll {
			m.modalScroll = max(0, pinLine-1)
		} else if pinLine+1 >= m.modalScroll+availBody {
			m.modalScroll = min(maxScroll, pinLine+2-availBody)
		}
	}
	if m.modalScroll > maxScroll {
		m.modalScroll = maxScroll
	}
	if m.modalScroll < 0 {
		m.modalScroll = 0
	}

	end := min(len(bodyLines), m.modalScroll+availBody)
	visible := bodyLines[m.modalScroll:end]

	arrows := scrollBadge(m.modalScroll, availBody, len(bodyLines))
	headerText := styleAccent.Render(truncW(title, innerW-ansi.StringWidth(arrows)-1))
	if arrows != "" {
		headerText += " " + styleMuted.Render(arrows)
	}

	var out []string
	out = append(out, headerText)
	for _, ln := range visible {
		out = append(out, truncW(ln, innerW))
	}
	out = append(out, styleMuted.Render(truncW(footerHint, innerW)))

	modalSt := lipgloss.NewStyle().
		Border(lipgloss.DoubleBorder()).
		BorderForeground(colorAccent).
		Background(colorBg).
		Padding(padV, 1).
		Width(max(18, boxW-2))

	card := modalSt.Render(strings.Join(out, "\n"))
	return lipgloss.Place(w, h, lipgloss.Center, lipgloss.Center, card)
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

func (m *Model) viewMiniTransferBar(w int) string {
	m.jobsMu.Lock()
	var active *TransferJob
	var pending []*TransferJob
	for _, j := range m.jobs {
		if j.Done {
			continue
		}
		pending = append(pending, j)
		if j.Running && active == nil {
			active = j
		}
	}
	m.jobsMu.Unlock()
	if len(pending) == 0 {
		return ""
	}
	if active == nil {
		for _, j := range pending {
			if j.Tracker.Snapshot().Stage != transfer.StageIdle {
				active = j
				break
			}
		}
		if active == nil {
			active = pending[0]
		}
	}
	queued := max(0, len(pending)-1)
	snap := active.Tracker.Snapshot()
	pct, speedLabel := snapshotDisplayProgress(snap)
	barW := 10
	if !m.isNarrow() {
		barW = 20
	}
	queueSuffix := ""
	if queued > 0 {
		queueSuffix = fmt.Sprintf(" +%d", queued)
	}
	labelMax := max(6, w-barW-22-len(queueSuffix))
	txt := " ⚡ " + renderProgressBar(pct, barW) +
		styleFooter.Render(fmt.Sprintf(" %3.0f%% %s%s %s", pct, speedLabel, queueSuffix, truncW(active.Label, labelMax)))
	used := ansi.StringWidth(txt)
	if used < w {
		txt += styleFooter.Render(strings.Repeat(" ", w-used))
	}
	return truncW(txt, w)
}

func (m *Model) viewFooter(w int) string {
	var parts []string
	parts = append(parts, dividerLine(w))

	if m.statusMsg != "" {
		st := styleGreen.Background(colorSurface)
		if m.statusIsErr {
			st = styleRed.Background(colorSurface)
		}
		toast := st.Render(" " + truncW(m.statusMsg, w-2))
		used := ansi.StringWidth(toast)
		if used < w {
			toast += styleFooter.Render(strings.Repeat(" ", w-used))
		}
		parts = append(parts, truncW(toast, w))
	}

	// Styled action bar with crisp key highlights.
	var actions [][2]string
	if w < 44 {
		actions = [][2]string{{"/", "Bus"}, {"i", "Inf"}, {"d", "Bax"}, {"s", "Str"}, {"?", "Aj"}}
	} else if m.isNarrow() {
		actions = [][2]string{{"/", "Busc"}, {"i", "Info"}, {"d", "Baix"}, {"s", "Strm"}, {"?", "Aj"}}
	} else {
		actions = [][2]string{
			{"/", "Buscar"}, {"i", "Inspecionar"}, {"Espaço", "Marcar"}, {"d", "Baixar"},
			{"s", "Stream .tar.enc"}, {"v", "Capas"}, {"w", "Lista"}, {"?", "Ajuda"}, {"q", "Sair"},
		}
	}
	var b strings.Builder
	b.WriteString(styleFooter.Render(" "))
	for i, a := range actions {
		if i > 0 {
			if w < 44 {
				b.WriteString(styleFooter.Render(" "))
			} else {
				b.WriteString(styleFooter.Render("  "))
			}
		}
		b.WriteString(styleFooterKey.Render(a[0]))
		b.WriteString(styleFooter.Render(":" + a[1]))
	}
	bar := b.String()
	used := ansi.StringWidth(bar)
	if used < w {
		bar += styleFooter.Render(strings.Repeat(" ", w-used))
	}
	parts = append(parts, truncW(bar, w))
	return strings.Join(parts, "\n")
}

// renderListItem renders a single file/folder/search/catalog row cleanly for
// both narrow 9:20 terminals (2-line wrapped title + inline badge + focus bar)
// and wide desktop terminals (1-line aligned columns).
func renderListItem(w int, narrow, focused, checked bool, icon, name, meta string) []string {
	markPlain := "○"
	markStyled := styleDim.Render("○")
	if checked {
		markPlain = "●"
		markStyled = styleGreen.Render("●")
	}

	if narrow {
		// Left prefix: "┃ ○ ▸ " (6 cells)
		textW := max(10, w-6)
		l1, l2 := wrapTwoLines(name, textW)
		if focused {
			gutter := styleAccent.Background(colorHighlight).Render("┃")
			markF := styleRowFocused.Render(" " + markPlain + " " + icon + " ")
			if checked {
				markF = styleRowFocused.Render(" ") + styleGreen.Background(colorHighlight).Render("●") + styleRowFocused.Render(" "+icon+" ")
			}
			line1 := gutter + markF + styleRowFocused.Render(padRightW(l1, textW))
			sub := meta
			if l2 != "" {
				if meta != "" {
					sub = truncW(l2, max(6, textW-ansi.StringWidth(meta)-3)) + " · " + meta
				} else {
					sub = l2
				}
			}
			line2 := gutter + styleRowFocusedMuted.Render("     "+padRightW(sub, textW))
			return []string{truncW(line1, w), truncW(line2, w)}
		}
		line1 := "  " + markStyled + " " + styleCyan.Render(icon) + " " + styleRowNormal.Render(l1)
		sub := meta
		if l2 != "" {
			if meta != "" {
				sub = truncW(l2, max(6, textW-ansi.StringWidth(meta)-3)) + " · " + meta
			} else {
				sub = l2
			}
		}
		line2 := "      " + styleMuted.Render(sub)
		return []string{truncW(line1, w), truncW(line2, w)}
	}

	// Wide single-line row
	metaW := 16
	nameW := max(14, w-metaW-8)
	if focused {
		gutter := styleAccent.Background(colorHighlight).Render("┃")
		markF := styleRowFocused.Render(" " + markPlain + " " + icon + " ")
		if checked {
			markF = styleRowFocused.Render(" ") + styleGreen.Background(colorHighlight).Render("●") + styleRowFocused.Render(" "+icon+" ")
		}
		row := gutter + markF + styleRowFocused.Render(padRightW(name, nameW)) + " " + styleRowFocusedMuted.Render(padRightW(meta, metaW))
		return []string{truncW(row, w)}
	}
	row := "  " + markStyled + " " + styleCyan.Render(icon) + " " + styleRowNormal.Render(padRightW(name, nameW)) + " " + styleMuted.Render(padRightW(meta, metaW))
	return []string{truncW(row, w)}
}

// focusedPreviewBlock computes a wrapped bottom preview pane whenever space permits
// on narrow 9:20 screens (down to 16 rows) or when focused long titles (such as
// Nyaa releases, Lists, or Transfers) need extra reading space on wider panes.
func (m *Model) focusedPreviewBlock(w, h, topCount int, fetch func() (name, meta, fullPath string)) (string, int) {
	if h < 10 {
		return "", 0
	}
	name, meta, fullPath := fetch()
	if strings.TrimSpace(name) == "" {
		return "", 0
	}
	show := m.isNarrow() && m.height >= 16
	if !show && !m.isNarrow() && h >= 12 {
		colW := max(14, w-24)
		show = ansi.StringWidth(name) > colW ||
			m.tab == TabTransfers ||
			m.tab == TabLists ||
			(m.tab == TabSearch && m.searchSource == 1)
	}
	if !show {
		return "", 0
	}
	maxTotalLines := max(4, min(9, h-topCount-3))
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
	titleCap := max(2, min(5, maxTotalLines-2))
	wrapped := strings.Split(wrapHard(name, innerW), "\n")
	if len(wrapped) > titleCap {
		wrapped = wrapped[:titleCap]
		wrapped[titleCap-1] = truncW(wrapped[titleCap-1], max(6, innerW-1)) + "…"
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
		subLines := strings.Split(wrapHard(sub, innerW), "\n")
		subCap := max(1, min(3, maxTotalLines-len(lines)+1))
		if len(subLines) > subCap {
			subLines = subLines[:subCap]
			subLines[subCap-1] = truncW(subLines[subCap-1], max(6, innerW-1)) + "…"
		}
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

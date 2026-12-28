package tui

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"

	"anicli-tui/internal/config"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/lists"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/transfer"
)

func newDownloadAndListInputs() (dlDest, dlPass, impSrc, impName, expDest textinput.Model) {
	dlDest = textinput.New()
	dlDest.CharLimit = 512

	dlPass = textinput.New()
	dlPass.EchoMode = textinput.EchoPassword
	dlPass.EchoCharacter = '•'
	dlPass.CharLimit = 256

	impSrc = textinput.New()
	impSrc.CharLimit = 512

	impName = textinput.New()
	impName.CharLimit = 120

	expDest = textinput.New()
	expDest.CharLimit = 512
	return
}

func targetsHaveRemoteArchive(targets []string) bool {
	_, _, remotes := paths.PartitionTargets(targets)
	return len(remotes) > 0
}

// --- ModalDownload (D) ---

func (m *Model) openDownloadModal(targets []string) tea.Cmd {
	if len(targets) == 0 {
		return nil
	}
	m.dlTargets = append([]string(nil), targets...)
	m.dlFromSelection = false
	m.dlHasRemote = targetsHaveRemoteArchive(targets)
	m.dlCovers = m.settings.IncludeCovers
	m.dlOST = m.settings.IncludeOST
	m.dlReencode = m.settings.FFmpegReencode
	m.dlSkipSame = m.settings.FFmpegSkipSameCodec
	m.dlSkipCodecs = config.ParseSkipCodecs(m.settings.FFmpegSkipCodecs...)
	m.dlFocus = 0
	m.modalScroll = 0
	m.dlDestIn.SetValue(m.settings.DownloadDir)
	m.dlPassIn.SetValue("")
	if m.dlHasRemote {
		switch {
		case m.remotePass != "":
			m.dlPassIn.Placeholder = i18n.T("(using the session's password)")
		case m.effectiveRemotePassword("") != "":
			m.dlPassIn.Placeholder = i18n.T("(using env/default)")
		default:
			m.dlPassIn.Placeholder = i18n.T("Password of the .tar.enc")
		}
	}
	m.syncDownloadFocus()
	m.modal = ModalDownload
	return m.sizeDownload()
}

// sizeDownload finds out how much the download window's targets have: in the
// background, unless that is known already.
func (m *Model) sizeDownload() tea.Cmd {
	m.dlSizeSeq++
	m.dlBytes, m.dlLargest = m.knownBytes(m.dlTargets), 0
	if m.dlSizing = m.dlBytes == 0; !m.dlSizing {
		return nil
	}
	return m.cmdComputeSize(m.dlSizeSeq, ModalDownload, m.dlTargets)
}

// downloadDest is where the download window downloads to.
func (m *Model) downloadDest() string {
	return nonEmptyStr(transfer.ExpandLocalPath(strings.TrimSpace(m.dlDestIn.Value())), m.settings.DownloadDir)
}

func (m *Model) syncDownloadFocus() {
	m.dlDestIn.Blur()
	m.dlPassIn.Blur()
	switch m.dlFocus {
	case 0:
		m.dlDestIn.Focus()
	case 5:
		if m.dlHasRemote {
			m.dlPassIn.Focus()
		}
	}
}

func (m *Model) dlLayoutFocusIdx() (layoutIdx, maxFocus int) {
	if m.dlHasRemote {
		return 6, 6
	}
	return 5, 5
}

func (m *Model) handleDownloadModalKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	key := msg.String()
	layoutIdx, maxFocus := m.dlLayoutFocusIdx()
	switch key {
	case "ctrl+l":
		m.openLayoutEditorFrom(ModalDownload, m.dlTargets)
		return m, nil
	case "tab", "down":
		m.dlFocus = (m.dlFocus + 1) % (maxFocus + 1)
		m.syncDownloadFocus()
		return m, nil
	case "shift+tab", "up":
		m.dlFocus = (m.dlFocus + maxFocus) % (maxFocus + 1)
		m.syncDownloadFocus()
		return m, nil
	case " ":
		switch m.dlFocus {
		case 1:
			m.dlCovers = !m.dlCovers
			return m, nil
		case 2:
			m.dlOST = !m.dlOST
			return m, nil
		case 3:
			m.dlReencode = !m.dlReencode
			return m, nil
		case 4:
			m.openSkipCodecsModal(ModalDownload)
			return m, nil
		default:
			if m.dlFocus == layoutIdx {
				m.openLayoutEditorFrom(ModalDownload, m.dlTargets)
				return m, nil
			}
		}
	case "enter":
		if m.dlFocus == layoutIdx {
			m.openLayoutEditorFrom(ModalDownload, m.dlTargets)
			return m, nil
		}
		dest := m.downloadDest()
		remotePass := ""
		if m.dlHasRemote {
			remotePass = m.effectiveRemotePassword(m.dlPassIn.Value())
			if remotePass == "" {
				m.setToast(i18n.T("Give the password of the remote items (.tar.enc)"), true)
				m.dlFocus = 5
				m.syncDownloadFocus()
				return m, nil
			}
			m.remotePass = remotePass
		}
		reenc := transfer.ReencodeOptionsFromSettings(m.settings)
		reenc.Enabled = m.dlReencode
		reenc.DisableSkipSameCodec = !m.dlSkipSame
		reenc.SkipCodecs = append([]string(nil), m.dlSkipCodecs...)
		whatFits, _ := m.roomVerdict()
		m.modal = ModalNone
		m.startDownloadJobWithOpts(m.dlTargets, dest, remotePass, m.dlCovers, m.dlOST, reenc, whatFits)
		m.dlTargets = nil
		if m.dlFromSelection {
			m.clearSelection()
			m.dlFromSelection = false
		}
		m.tab = TabTransfers
		return m, nil
	}
	switch m.dlFocus {
	case 0:
		var cmd tea.Cmd
		m.dlDestIn, cmd = m.dlDestIn.Update(msg)
		return m, cmd
	case 5:
		if m.dlHasRemote {
			var cmd tea.Cmd
			m.dlPassIn, cmd = m.dlPassIn.Update(msg)
			return m, cmd
		}
	}
	return m, nil
}

func (m *Model) viewDownloadModal(w, h, boxW, innerW int) string {
	m.dlDestIn.Width = max(12, innerW-3)
	m.dlPassIn.Width = max(12, innerW-3)

	layoutIdx, _ := m.dlLayoutFocusIdx()
	lbl := func(idx int, text string) string {
		row := tapRow(idx, m.downloadKey(idx))
		if m.dlFocus == idx {
			return row + styleAccent.Render("› "+text)
		}
		return row + styleMuted.Render("  "+text)
	}
	chk := func(b bool) string {
		if b {
			return "[✓]"
		}
		return "[ ]"
	}

	ffHint := fmt.Sprintf("%s CRF %d", nonEmptyStr(m.settings.FFmpegCodec, "libx265"), m.settings.FFmpegCRF)
	if m.settings.FFmpegHTTPInput {
		ffHint += " · HTTP"
	}
	skipHint := config.FormatSkipSummary(m.dlSkipSame, m.settings.FFmpegCodec, m.dlSkipCodecs)
	lines := []string{
		styleCyan.Render(i18n.F("%d target(s) · folder of the anime", len(m.dlTargets))),
	}
	if len(m.dlTargets) == 1 {
		_, singleName, _ := paths.FormatTargetDisplay(m.dlTargets[0])
		if cached := m.nyaaTitleCache[m.dlTargets[0]]; cached != "" {
			singleName = cached
		}
		lines = append(lines, wrapped(styleRowNormal, singleName, innerW, 6)...)
	}
	lines = append(lines, m.roomLines(innerW)...)
	lblStart := len(lines)
	lines = append(lines,
		lbl(0, i18n.T("Local destination folder:")),
		inputView(m.dlDestIn),
		lbl(1, i18n.F("%s Include covers (Space)", chk(m.dlCovers))),
		lbl(2, i18n.F("%s Download the OST too (Space)", chk(m.dlOST))),
		lbl(3, i18n.F("%s Re-enc FFmpeg (%s)", chk(m.dlReencode), ffHint)),
		lbl(4, i18n.F("Skip: %s (Space)", skipHint)),
	)
	focusLine := lblStart
	switch m.dlFocus {
	case 0:
		focusLine = lblStart + 1
	case 1:
		focusLine = lblStart + 2
	case 2:
		focusLine = lblStart + 3
	case 3:
		focusLine = lblStart + 4
	case 4:
		focusLine = lblStart + 5
	}
	if m.dlHasRemote {
		lines = append(lines, lbl(5, i18n.T("Password (remote .tar.enc):")), inputView(m.dlPassIn))
		if m.dlFocus == 5 {
			focusLine = len(lines) - 1
		}
	}
	tgDL := paths.PartitionAllTargets(m.dlTargets)
	layoutTag := i18n.T("Change folders/names (Enter/Ctrl+L)")
	if tgDL.HasCustomLayout() {
		tree := paths.BuildLayoutTree(m.dlTargets)
		layoutTag = i18n.F("Changed (%d change(s) · Enter/Ctrl+L)", tree.CustomCount)
	}
	lines = append(lines, lbl(layoutIdx, "Layout: "+layoutTag))
	if m.dlFocus == layoutIdx {
		focusLine = len(lines) - 1
	}
	return m.renderScrollableModal(w, h, boxW, i18n.T("Download Options"), lines, i18n.T("[Enter] Download · [Ctrl+L] Layout · [Esc]"), focusLine)
}

// --- ModalImportList & ModalExportList ---

func (m *Model) openImportListModal() {
	m.importSrcIn.SetValue("")
	m.importNameIn.SetValue("")
	m.importMerge = false
	m.importFocus = 0
	m.modalScroll = 0
	m.syncImportListFocus()
	m.modal = ModalImportList
}

func (m *Model) syncImportListFocus() {
	m.importSrcIn.Blur()
	m.importNameIn.Blur()
	switch m.importFocus {
	case 0:
		m.importSrcIn.Focus()
	case 1:
		m.importNameIn.Focus()
	}
}

func (m *Model) handleImportListModalKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	key := msg.String()
	const maxFocus = 2
	switch key {
	case "tab", "down":
		m.importFocus = (m.importFocus + 1) % (maxFocus + 1)
		m.syncImportListFocus()
		return m, nil
	case "shift+tab", "up":
		m.importFocus = (m.importFocus + maxFocus) % (maxFocus + 1)
		m.syncImportListFocus()
		return m, nil
	case " ":
		if m.importFocus == 2 {
			m.importMerge = !m.importMerge
			return m, nil
		}
	case "enter":
		src := strings.TrimSpace(m.importSrcIn.Value())
		if src == "" {
			m.setToast(i18n.T("Give the path of the list file"), true)
			m.importFocus = 0
			m.syncImportListFocus()
			return m, nil
		}
		name := strings.TrimSpace(m.importNameIn.Value())
		savedPath, count, err := lists.Import(src, name, m.importMerge)
		if err != nil {
			m.setToast(i18n.F("Couldn't import the list: %s", err), true)
			return m, nil
		}
		m.modal = ModalNone
		m.setToast(i18n.F("List imported: %s (%s)", filepath.Base(savedPath), nItens(count)), false)
		return m, m.cmdLoadLists()
	}
	switch m.importFocus {
	case 0:
		var cmd tea.Cmd
		m.importSrcIn, cmd = m.importSrcIn.Update(msg)
		return m, cmd
	case 1:
		var cmd tea.Cmd
		m.importNameIn, cmd = m.importNameIn.Update(msg)
		return m, cmd
	}
	return m, nil
}

func (m *Model) viewImportListModal(w, h, boxW, innerW int) string {
	m.importSrcIn.Width = max(12, innerW-3)
	m.importNameIn.Width = max(12, innerW-3)
	lbl := func(idx int, text string) string {
		row := tapRow(idx, formKey(idx, 0, 1))
		if m.importFocus == idx {
			return row + styleAccent.Render("› "+text)
		}
		return row + styleMuted.Render("  "+text)
	}
	chk := "[ ]"
	if m.importMerge {
		chk = "[✓]"
	}
	lines := []string{
		styleCyan.Render(i18n.T("Import .txt/.list (Anitsu, local:, remote:)")),
		lbl(0, i18n.T("Source file:")),
		inputView(m.importSrcIn),
		lbl(1, i18n.T("List name (optional):")),
		inputView(m.importNameIn),
		lbl(2, i18n.F("%s Merge if it exists already (Space)", chk)),
	}
	focusLine := 2
	switch m.importFocus {
	case 1:
		focusLine = 4
	case 2:
		focusLine = 5
	}
	return m.renderScrollableModal(w, h, boxW, i18n.T("Import List"), lines, i18n.T("[Enter] Import · [Tab] Field · [Esc]"), focusLine)
}

func (m *Model) openExportListModal(listName, listPath string) {
	m.exportSrcPath = listPath
	m.exportListName = listName
	baseDir := nonEmptyStr(m.defaultLocalStartDir(), ".")
	m.exportDestIn.SetValue(filepath.Join(baseDir, paths.SafeName(listName)+".txt"))
	m.exportDestIn.Focus()
	m.modalScroll = 0
	m.modal = ModalExportList
}

func (m *Model) handleExportListModalKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if msg.String() == "enter" {
		dest := strings.TrimSpace(m.exportDestIn.Value())
		if dest == "" {
			m.setToast(i18n.T("Give the destination to export the list to"), true)
			return m, nil
		}
		written, count, err := lists.Export(m.exportSrcPath, dest)
		if err != nil {
			m.setToast(i18n.F("Couldn't export the list: %s", err), true)
			return m, nil
		}
		m.modal = ModalNone
		m.setToast(i18n.F("List %q exported (%s): %s", m.exportListName, nItens(count), written), false)
		return m, nil
	}
	var cmd tea.Cmd
	m.exportDestIn, cmd = m.exportDestIn.Update(msg)
	return m, cmd
}

func (m *Model) viewExportListModal(w, h, boxW, innerW int) string {
	m.exportDestIn.Width = max(12, innerW-3)
	lines := []string{
		styleCyan.Render(i18n.F("Export list: %s", m.exportListName)),
		styleAccent.Render(i18n.T("› Destination path (.txt or folder):")),
		inputView(m.exportDestIn),
	}
	return m.renderScrollableModal(w, h, boxW, i18n.T("Export List"), lines, i18n.T("[Enter] Export · [Esc] Cancel"), 2)
}

// --- ModalSkipCodecs ---

func (m *Model) openSkipCodecsModal(returnModal ModalKind) {
	skipSame := m.settings.FFmpegSkipSameCodec
	extra := config.ParseSkipCodecs(m.settings.FFmpegSkipCodecs...)
	switch returnModal {
	case ModalDownload:
		skipSame = m.dlSkipSame
		extra = config.ParseSkipCodecs(m.dlSkipCodecs...)
	case ModalStream:
		skipSame = m.streamSkipSame
		extra = config.ParseSkipCodecs(m.streamSkipCodecs...)
	case ModalRemoteRestore:
		skipSame = m.restoreSkipSame
		extra = config.ParseSkipCodecs(m.restoreSkipCodecs...)
	}

	m.skipReturnModal = returnModal
	m.skipModalSame = skipSame
	m.skipModalSet = make(map[string]bool, len(extra))
	var order []string
	inOrder := make(map[string]bool, len(config.KnownSkipCodecs)+len(extra))
	for _, opt := range config.KnownSkipCodecs {
		order = append(order, opt.Canonical)
		inOrder[opt.Canonical] = true
	}
	for _, c := range extra {
		m.skipModalSet[c] = true
		if !inOrder[c] {
			order = append(order, c)
			inOrder[c] = true
		}
	}
	m.skipModalOrder = order
	m.skipModalCur = 0
	m.skipAddMode = false
	m.skipAddIn.SetValue("")
	m.skipAddIn.Blur()
	m.modalScroll = 0
	m.modal = ModalSkipCodecs
}

func (m *Model) applySkipCodecsModal() {
	var selected []string
	for _, c := range m.skipModalOrder {
		if m.skipModalSet[c] {
			selected = append(selected, c)
		}
	}
	selected = config.ParseSkipCodecs(selected...)

	switch m.skipReturnModal {
	case ModalDownload:
		m.dlSkipSame = m.skipModalSame
		m.dlSkipCodecs = selected
	case ModalStream:
		m.streamSkipSame = m.skipModalSame
		m.streamSkipCodecs = selected
	case ModalRemoteRestore:
		m.restoreSkipSame = m.skipModalSame
		m.restoreSkipCodecs = selected
	default:
		m.settings.FFmpegSkipSameCodec = m.skipModalSame
		m.settings.FFmpegSkipCodecs = selected
		if err := m.storeSettings(); err != nil {
			m.setToast(i18n.F("Couldn't save the codecs: %s", err), true)
		} else {
			m.setToast(i18n.F("Codecs to skip saved: %s", config.FormatSkipSummary(m.skipModalSame, m.settings.FFmpegCodec, selected)), false)
		}
	}
	m.modal = m.skipReturnModal
}

func (m *Model) handleSkipCodecsModalKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	key := msg.String()
	totalRows := 1 + len(m.skipModalOrder)

	if m.skipAddMode {
		switch key {
		case "esc":
			m.skipAddMode = false
			m.skipAddIn.Blur()
			m.skipAddIn.SetValue("")
			return m, nil
		case "enter":
			parsed := config.ParseSkipCodecs(m.skipAddIn.Value())
			m.skipAddMode = false
			m.skipAddIn.Blur()
			m.skipAddIn.SetValue("")
			for _, c := range parsed {
				if m.skipModalSet == nil {
					m.skipModalSet = make(map[string]bool)
				}
				m.skipModalSet[c] = true
				foundIdx := -1
				for i, existing := range m.skipModalOrder {
					if existing == c {
						foundIdx = i
						break
					}
				}
				if foundIdx < 0 {
					m.skipModalOrder = append(m.skipModalOrder, c)
					foundIdx = len(m.skipModalOrder) - 1
				}
				m.skipModalCur = 1 + foundIdx
			}
			return m, nil
		default:
			var cmd tea.Cmd
			m.skipAddIn, cmd = m.skipAddIn.Update(msg)
			return m, cmd
		}
	}

	switch key {
	case "up", "k":
		if m.skipModalCur > 0 {
			m.skipModalCur--
		}
	case "down", "j":
		if m.skipModalCur+1 < totalRows {
			m.skipModalCur++
		}
	case "pgup":
		m.skipModalCur = max(0, m.skipModalCur-5)
	case "pgdown":
		m.skipModalCur = min(totalRows-1, m.skipModalCur+5)
	case " ":
		if m.skipModalCur == 0 {
			m.skipModalSame = !m.skipModalSame
		} else if idx := m.skipModalCur - 1; idx >= 0 && idx < len(m.skipModalOrder) {
			c := m.skipModalOrder[idx]
			if m.skipModalSet[c] {
				delete(m.skipModalSet, c)
			} else {
				if m.skipModalSet == nil {
					m.skipModalSet = make(map[string]bool)
				}
				m.skipModalSet[c] = true
			}
		}
	case "+", "a":
		m.skipAddMode = true
		m.skipAddIn.SetValue("")
		m.skipAddIn.Focus()
	case "c":
		m.skipModalSet = make(map[string]bool)
		m.setToast(i18n.T("Extra list of codecs cleared"), false)
	case "enter":
		m.applySkipCodecsModal()
	}
	return m, nil
}

func (m *Model) viewSkipCodecsModal(w, h, boxW, innerW int) string {
	knownLabels := make(map[string]string, len(config.KnownSkipCodecs))
	for _, opt := range config.KnownSkipCodecs {
		knownLabels[opt.Canonical] = opt.Label
	}
	targetFam := nonEmptyStr(config.NormalizeVideoCodec(m.settings.FFmpegCodec), m.settings.FFmpegCodec)

	var selList []string
	for _, c := range m.skipModalOrder {
		if m.skipModalSet[c] {
			selList = append(selList, c)
		}
	}
	lines := []string{
		styleCyan.Render(i18n.F("Active: %s", config.FormatSkipSummary(m.skipModalSame, m.settings.FFmpegCodec, selList))),
	}
	focusLine := 1

	renderRow := func(rowIdx int, checked bool, label string) {
		chk := "[ ]"
		if checked {
			chk = "[✓]"
		}
		text := fmt.Sprintf("%s %s", chk, label)
		if !m.skipAddMode && m.skipModalCur == rowIdx {
			focusLine = len(lines)
			for _, l := range wrapStyled(text, max(10, innerW-2)) {
				lines = append(lines, tapRow(rowIdx, " ")+styleAccent.Render("┃ ")+styleRowFocused.Width(max(10, innerW-2)).Render(l))
			}
		} else if checked {
			lines = append(lines, tapRow(rowIdx, " ")+"  "+styleGreen.Render(text))
		} else {
			lines = append(lines, tapRow(rowIdx, " ")+"  "+styleRowNormal.Render(text))
		}
	}

	renderRow(0, m.skipModalSame, i18n.F("Same as the target (%s)", targetFam))
	for i, c := range m.skipModalOrder {
		lbl := c
		if full, ok := knownLabels[c]; ok {
			lbl = full
		}
		renderRow(1+i, m.skipModalSet[c], lbl)
	}

	if m.skipAddMode {
		m.skipAddIn.Width = max(12, innerW-3)
		lines = append(lines, rowsEnd+styleAccent.Render(i18n.T("› Add a codec (e.g. av2, vvc):")), inputView(m.skipAddIn))
		focusLine = len(lines) - 1
	}

	footer := i18n.T("Spc:Mark +:Add c:Clr Ent:Save Esc")
	if innerW < 42 {
		footer = i18n.T("Spc + c Ent:Ok Esc")
	}
	if m.skipAddMode {
		footer = i18n.T("[Enter] Add · [Esc] Cancel")
	}
	return m.renderScrollableModal(w, h, boxW, i18n.T("Skip Re-encode (Codecs)"), lines, footer, focusLine)
}

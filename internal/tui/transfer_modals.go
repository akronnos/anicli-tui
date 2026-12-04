package tui

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"

	"anicli-tui/internal/config"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/transfer"
)

type localDirEntry struct {
	Name  string
	Path  string
	IsDir bool
	Size  int64
}

func newDownloadAndUploadInputs() (dlDest, upCont, upRem, upPass, upAdd textinput.Model) {
	dlDest = textinput.New()
	dlDest.Placeholder = "Diretório de destino local"
	dlDest.CharLimit = 512

	upCont = textinput.New()
	upCont.Placeholder = "(automático: pasta comum)"
	upCont.CharLimit = 160

	upRem = textinput.New()
	upRem.Placeholder = "gdrive:Animes/Backups"
	upRem.CharLimit = 256

	upPass = textinput.New()
	upPass.Placeholder = "(vazio = env/padrão)"
	upPass.EchoMode = textinput.EchoPassword
	upPass.EchoCharacter = '•'
	upPass.CharLimit = 256

	upAdd = textinput.New()
	upAdd.Placeholder = "Ex.: ~/Videos/Re-Zero"
	upAdd.CharLimit = 512
	return
}

// --- ModalDownload (D) ---

func (m *Model) openDownloadModal(targets []string) tea.Cmd {
	if len(targets) == 0 {
		return nil
	}
	m.dlTargets = append([]string(nil), targets...)
	m.dlFromSelection = false
	m.dlCovers = m.settings.IncludeCovers
	m.dlOST = m.settings.IncludeOST
	m.dlReencode = m.settings.FFmpegReencode
	m.dlSkipSame = m.settings.FFmpegSkipSameCodec
	m.dlSkipCodecs = config.ParseSkipCodecs(m.settings.FFmpegSkipCodecs...)
	m.dlFocus = 0
	m.modalScroll = 0
	m.dlDestIn.SetValue(m.settings.DownloadDir)
	m.syncDownloadFocus()
	m.modal = ModalDownload
	return nil
}

func (m *Model) syncDownloadFocus() {
	if m.dlFocus == 0 {
		m.dlDestIn.Focus()
	} else {
		m.dlDestIn.Blur()
	}
}

func (m *Model) handleDownloadModalKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	key := msg.String()
	const maxFocus = 4
	switch key {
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
		}
	case "enter":
		dest := strings.TrimSpace(m.dlDestIn.Value())
		if dest == "" {
			dest = m.settings.DownloadDir
		} else {
			dest = transfer.ExpandLocalPath(dest)
		}
		reenc := transfer.ReencodeOptionsFromSettings(m.settings)
		reenc.Enabled = m.dlReencode
		reenc.DisableSkipSameCodec = !m.dlSkipSame
		reenc.SkipCodecs = append([]string(nil), m.dlSkipCodecs...)
		m.modal = ModalNone
		m.startDownloadJobWithOpts(m.dlTargets, dest, m.dlCovers, m.dlOST, reenc)
		m.dlTargets = nil
		if m.dlFromSelection {
			m.clearSelection()
			m.dlFromSelection = false
		}
		m.tab = TabTransfers
		return m, nil
	}
	if m.dlFocus == 0 {
		var cmd tea.Cmd
		m.dlDestIn, cmd = m.dlDestIn.Update(msg)
		return m, cmd
	}
	return m, nil
}

func (m *Model) viewDownloadModal(w, h, boxW, innerW int) string {
	m.dlDestIn.Width = max(12, innerW-2)

	lbl := func(idx int, text string) string {
		if m.dlFocus == idx {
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

	ffHint := fmt.Sprintf("%s CRF %d", nonEmptyStr(m.settings.FFmpegCodec, "libx265"), m.settings.FFmpegCRF)
	skipHint := config.FormatSkipSummary(m.dlSkipSame, m.settings.FFmpegCodec, m.dlSkipCodecs)
	lines := []string{
		styleCyan.Render(truncW(fmt.Sprintf("%d alvo(s) · pasta do anime", len(m.dlTargets)), innerW)),
		lbl(0, "Pasta local de destino:"),
		m.dlDestIn.View(),
		lbl(1, fmt.Sprintf("%s Incluir capas (Espaço)", chk(m.dlCovers))),
		lbl(2, fmt.Sprintf("%s Baixar OST junto (Espaço)", chk(m.dlOST))),
		lbl(3, fmt.Sprintf("%s Re-enc FFmpeg (%s)", chk(m.dlReencode), ffHint)),
		lbl(4, "Pular: "+skipHint+" (Espaço)"),
	}
	focusLine := 1
	switch m.dlFocus {
	case 0:
		focusLine = 2
	case 1:
		focusLine = 3
	case 2:
		focusLine = 4
	case 3:
		focusLine = 5
	case 4:
		focusLine = 6
	}
	return m.renderScrollableModal(w, h, boxW, "Opções de Download", lines, "[Enter] Baixar · [Tab] Campo · [Esc]", focusLine)
}

// --- ModalUploadLocal (U) ---

func (m *Model) openUploadLocalModal(initialTargets []string) {
	m.uploadAddMode = false
	m.uploadAddIn.SetValue("")
	m.uploadAddIn.Blur()
	m.uploadErr = ""
	m.uploadSelected = make(map[string]bool)
	for _, t := range initialTargets {
		if abs, err := filepath.Abs(transfer.ExpandLocalPath(t)); err == nil {
			m.uploadSelected[abs] = true
		}
	}
	startDir := m.uploadBrowseDir
	if startDir == "" {
		candidates := []string{m.settings.DownloadDir}
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			candidates = append(candidates, home)
		}
		if cwd, err := os.Getwd(); err == nil && cwd != "" {
			candidates = append(candidates, cwd)
		}
		for _, c := range candidates {
			if st, err := os.Stat(c); err == nil && st.IsDir() {
				startDir = c
				break
			}
		}
	}
	if startDir == "" {
		startDir = "/"
	}
	m.loadUploadLocalDir(startDir, "")

	m.uploadContainerIn.SetValue("")
	m.uploadRemoteIn.SetValue(m.settings.DefaultRemote)
	m.uploadPassIn.SetValue("")
	switch {
	case os.Getenv(config.EnvPasswordVar) != "":
		m.uploadPassIn.Placeholder = "(usando " + config.EnvPasswordVar + ")"
	case m.settings.DefaultPassword != "":
		m.uploadPassIn.Placeholder = "(usando senha padrão)"
	default:
		m.uploadPassIn.Placeholder = "Digite a senha .tar.enc"
	}
	m.uploadReencode = m.settings.FFmpegReencode
	m.uploadSkipSame = m.settings.FFmpegSkipSameCodec
	m.uploadSkipCodecs = config.ParseSkipCodecs(m.settings.FFmpegSkipCodecs...)
	m.uploadPerEntry = false
	m.uploadFocus = 0
	m.modalScroll = 0
	m.syncUploadFocus()
	m.modal = ModalUploadLocal
}

func (m *Model) loadUploadLocalDir(dir, focusName string) {
	abs, err := filepath.Abs(transfer.ExpandLocalPath(dir))
	if err != nil {
		m.uploadErr = err.Error()
		return
	}
	entries, err := os.ReadDir(abs)
	if err != nil {
		m.uploadErr = err.Error()
		return
	}
	m.uploadErr = ""
	m.uploadBrowseDir = abs

	out := make([]localDirEntry, 0, len(entries))
	for _, e := range entries {
		name := e.Name()
		isDir := e.IsDir()
		var sz int64
		if info, ierr := e.Info(); ierr == nil {
			sz = info.Size()
			if e.Type()&os.ModeSymlink != 0 {
				if targetSt, serr := os.Stat(filepath.Join(abs, name)); serr == nil {
					isDir = targetSt.IsDir()
					sz = targetSt.Size()
				}
			}
		}
		out = append(out, localDirEntry{
			Name:  name,
			Path:  filepath.Join(abs, name),
			IsDir: isDir,
			Size:  sz,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].IsDir != out[j].IsDir {
			return out[i].IsDir
		}
		return paths.NaturalCompare(out[i].Name, out[j].Name) < 0
	})
	m.uploadDirEntries = out
	m.uploadCur = 0
	if focusName != "" {
		for i, it := range out {
			if it.Name == focusName {
				m.uploadCur = i
				break
			}
		}
	}
}

func (m *Model) activeUploadTargets() []string {
	if len(m.uploadSelected) > 0 {
		out := make([]string, 0, len(m.uploadSelected))
		for p := range m.uploadSelected {
			out = append(out, p)
		}
		sort.Slice(out, func(i, j int) bool { return paths.NaturalCompare(out[i], out[j]) < 0 })
		return out
	}
	if len(m.uploadDirEntries) > 0 && m.uploadCur < len(m.uploadDirEntries) {
		return []string{m.uploadDirEntries[m.uploadCur].Path}
	}
	if m.uploadBrowseDir != "" {
		return []string{m.uploadBrowseDir}
	}
	return nil
}

func (m *Model) syncUploadFocus() {
	m.uploadContainerIn.Blur()
	m.uploadRemoteIn.Blur()
	m.uploadPassIn.Blur()
	switch m.uploadFocus {
	case 1:
		m.uploadContainerIn.Focus()
	case 2:
		m.uploadRemoteIn.Focus()
	case 3:
		m.uploadPassIn.Focus()
	}
}

func (m *Model) handleUploadModalKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	key := msg.String()

	if m.uploadAddMode {
		switch key {
		case "esc":
			m.uploadAddMode = false
			m.uploadAddIn.Blur()
			m.uploadAddIn.SetValue("")
			return m, nil
		case "enter":
			raw := transfer.ExpandLocalPath(m.uploadAddIn.Value())
			m.uploadAddMode = false
			m.uploadAddIn.Blur()
			m.uploadAddIn.SetValue("")
			if raw != "" {
				abs, err := filepath.Abs(raw)
				if err != nil {
					m.uploadErr = err.Error()
					return m, nil
				}
				if _, err := os.Stat(abs); err != nil {
					m.uploadErr = "Não encontrado: " + abs
					return m, nil
				}
				if m.uploadSelected == nil {
					m.uploadSelected = make(map[string]bool)
				}
				m.uploadSelected[abs] = true
				m.uploadErr = ""
				m.setToast("Adicionado para upload: "+filepath.Base(abs), false)
			}
			return m, nil
		default:
			var cmd tea.Cmd
			m.uploadAddIn, cmd = m.uploadAddIn.Update(msg)
			return m, cmd
		}
	}

	targets := m.activeUploadTargets()
	hasMulti := len(m.uploadSelected) > 1
	maxFocus := 6
	if hasMulti {
		maxFocus = 7
	}

	if key == "tab" {
		m.uploadFocus = (m.uploadFocus + 1) % (maxFocus + 1)
		m.syncUploadFocus()
		return m, nil
	}
	if key == "shift+tab" {
		m.uploadFocus = (m.uploadFocus + maxFocus) % (maxFocus + 1)
		m.syncUploadFocus()
		return m, nil
	}
	if key == "ctrl+u" {
		return m.submitUploadModal(targets)
	}

	if m.uploadFocus == 0 {
		switch key {
		case "up", "k":
			if m.uploadCur > 0 {
				m.uploadCur--
			}
			return m, nil
		case "down", "j":
			if m.uploadCur+1 < len(m.uploadDirEntries) {
				m.uploadCur++
			}
			return m, nil
		case "pgup":
			m.uploadCur = max(0, m.uploadCur-6)
			return m, nil
		case "pgdown":
			m.uploadCur = min(max(0, len(m.uploadDirEntries)-1), m.uploadCur+6)
			return m, nil
		case "enter", "right", "l":
			if len(m.uploadDirEntries) > 0 && m.uploadCur < len(m.uploadDirEntries) {
				entry := m.uploadDirEntries[m.uploadCur]
				if entry.IsDir {
					m.loadUploadLocalDir(entry.Path, "")
					return m, nil
				}
				if m.uploadSelected[entry.Path] {
					delete(m.uploadSelected, entry.Path)
				} else {
					m.uploadSelected[entry.Path] = true
				}
			}
			return m, nil
		case "backspace", "left", "h":
			parent := filepath.Dir(m.uploadBrowseDir)
			if parent != "" && parent != m.uploadBrowseDir {
				exited := filepath.Base(m.uploadBrowseDir)
				m.loadUploadLocalDir(parent, exited)
			}
			return m, nil
		case " ":
			if len(m.uploadDirEntries) > 0 && m.uploadCur < len(m.uploadDirEntries) {
				p := m.uploadDirEntries[m.uploadCur].Path
				if m.uploadSelected[p] {
					delete(m.uploadSelected, p)
				} else {
					m.uploadSelected[p] = true
				}
				if m.uploadCur+1 < len(m.uploadDirEntries) {
					m.uploadCur++
				}
			}
			return m, nil
		case "+", "a":
			m.uploadAddMode = true
			m.uploadAddIn.SetValue("")
			m.uploadAddIn.Focus()
			return m, nil
		case "c":
			m.uploadSelected = make(map[string]bool)
			m.setToast("Seleção local limpa", false)
			return m, nil
		}
		return m, nil
	}

	switch key {
	case "down":
		m.uploadFocus = (m.uploadFocus + 1) % (maxFocus + 1)
		m.syncUploadFocus()
		return m, nil
	case "up":
		m.uploadFocus = (m.uploadFocus + maxFocus) % (maxFocus + 1)
		m.syncUploadFocus()
		return m, nil
	case " ":
		if m.uploadFocus == 4 {
			m.uploadReencode = !m.uploadReencode
			return m, nil
		}
		if m.uploadFocus == 5 {
			m.openSkipCodecsModal(ModalUploadLocal)
			return m, nil
		}
		if hasMulti && m.uploadFocus == 6 {
			m.uploadPerEntry = !m.uploadPerEntry
			return m, nil
		}
	case "enter":
		if m.uploadFocus == 4 {
			m.uploadReencode = !m.uploadReencode
			return m, nil
		}
		if m.uploadFocus == 5 {
			m.openSkipCodecsModal(ModalUploadLocal)
			return m, nil
		}
		if hasMulti && m.uploadFocus == 6 {
			m.uploadPerEntry = !m.uploadPerEntry
			return m, nil
		}
		return m.submitUploadModal(targets)
	}

	var cmd tea.Cmd
	switch m.uploadFocus {
	case 1:
		m.uploadContainerIn, cmd = m.uploadContainerIn.Update(msg)
	case 2:
		m.uploadRemoteIn, cmd = m.uploadRemoteIn.Update(msg)
	case 3:
		m.uploadPassIn, cmd = m.uploadPassIn.Update(msg)
	}
	return m, cmd
}

func (m *Model) submitUploadModal(targets []string) (tea.Model, tea.Cmd) {
	if len(targets) == 0 {
		m.uploadErr = "Selecione um arquivo ou diretório local primeiro"
		m.uploadFocus = 0
		m.syncUploadFocus()
		return m, nil
	}
	remote := strings.TrimSpace(m.uploadRemoteIn.Value())
	if remote == "" {
		m.uploadErr = "Informe o destino rclone (ex.: gdrive:Animes)"
		m.uploadFocus = 2
		m.syncUploadFocus()
		return m, nil
	}
	pass := m.uploadPassIn.Value()
	if pass == "" {
		pass = os.Getenv(config.EnvPasswordVar)
	}
	if pass == "" {
		pass = m.settings.DefaultPassword
	}
	if pass == "" {
		m.uploadErr = "Informe uma senha (ou defina ANICLI_PASSWORD / senha padrão)"
		m.uploadFocus = 3
		m.syncUploadFocus()
		return m, nil
	}
	reenc := transfer.ReencodeOptionsFromSettings(m.settings)
	reenc.Enabled = m.uploadReencode
	reenc.DisableSkipSameCodec = !m.uploadSkipSame
	reenc.SkipCodecs = append([]string(nil), m.uploadSkipCodecs...)
	container := strings.TrimSpace(m.uploadContainerIn.Value())
	m.modal = ModalNone
	m.startUploadLocalJob(targets, remote, container, pass, m.uploadPerEntry, reenc)
	m.uploadSelected = make(map[string]bool)
	m.tab = TabTransfers
	return m, nil
}

func (m *Model) viewUploadLocalModal(w, h, boxW, innerW int) string {
	m.uploadContainerIn.Width = max(12, innerW-2)
	m.uploadRemoteIn.Width = max(12, innerW-2)
	m.uploadPassIn.Width = max(12, innerW-2)
	m.uploadAddIn.Width = max(12, innerW-2)

	lbl := func(idx int, text string) string {
		if m.uploadFocus == idx {
			return styleAccent.Render("› " + text)
		}
		return styleMuted.Render("  " + text)
	}

	targets := m.activeUploadTargets()
	hasMulti := len(m.uploadSelected) > 1
	submitIdx := 6
	if hasMulti {
		submitIdx = 7
	}

	var lines []string
	focusLine := 0

	selSummary := fmt.Sprintf("%d sel", len(m.uploadSelected))
	if len(m.uploadSelected) == 0 && len(targets) > 0 {
		selSummary = "foco: " + filepath.Base(targets[0])
	}
	lines = append(lines, styleCyan.Render(truncW("Origem: "+truncLeft(m.uploadBrowseDir, max(10, innerW-20))+" · "+selSummary, innerW)))

	if m.uploadAddMode {
		lines = append(lines, styleAccent.Render("› Adicionar caminho local:"), m.uploadAddIn.View())
		focusLine = len(lines) - 1
	} else {
		lines = append(lines, lbl(0, "Navegar local (Ent:Abr Esp:Marc +:Cam):"))
		if m.uploadFocus == 0 {
			focusLine = len(lines) - 1
		}
		maxRows := 5
		if h < 18 {
			maxRows = 3
		}
		if len(m.uploadDirEntries) == 0 {
			lines = append(lines, "  "+styleDim.Render("(diretório vazio)"))
		} else {
			off := 0
			if m.uploadCur >= maxRows {
				off = m.uploadCur - maxRows + 1
			}
			end := min(len(m.uploadDirEntries), off+maxRows)
			for i := off; i < end; i++ {
				e := m.uploadDirEntries[i]
				focused := m.uploadFocus == 0 && i == m.uploadCur
				mark := "○"
				if m.uploadSelected[e.Path] {
					mark = "●"
				}
				icon := "·"
				meta := transfer.FormatBytes(e.Size)
				if e.IsDir {
					icon = "▸"
					meta = "DIR"
				}
				rowText := fmt.Sprintf("%s %s %s · %s", mark, icon, e.Name, meta)
				if focused {
					focusLine = len(lines)
					lines = append(lines, styleAccent.Render("┃ ")+styleRowFocused.Width(max(10, innerW-2)).Render(truncW(rowText, innerW-2)))
				} else if m.uploadSelected[e.Path] {
					lines = append(lines, "  "+styleGreen.Render(truncW(rowText, innerW-2)))
				} else {
					lines = append(lines, "  "+styleRowNormal.Render(truncW(rowText, innerW-2)))
				}
			}
		}
	}

	if m.uploadFocus == 1 {
		focusLine = len(lines) + 1
	}
	lines = append(lines, lbl(1, "Contêiner (opcional):"), m.uploadContainerIn.View())

	if m.uploadFocus == 2 {
		focusLine = len(lines) + 1
	}
	lines = append(lines, lbl(2, "Destino rclone (remote:pasta):"), m.uploadRemoteIn.View())

	if m.uploadFocus == 3 {
		focusLine = len(lines) + 1
	}
	lines = append(lines, lbl(3, "Senha .tar.enc:"), m.uploadPassIn.View())

	reencChk := "[ ]"
	if m.uploadReencode {
		reencChk = "[✓]"
	}
	ffHint := fmt.Sprintf("%s CRF %d", nonEmptyStr(m.settings.FFmpegCodec, "libx265"), m.settings.FFmpegCRF)
	if m.uploadFocus == 4 {
		focusLine = len(lines)
	}
	lines = append(lines, lbl(4, fmt.Sprintf("%s Re-enc FFmpeg (%s)", reencChk, ffHint)))

	skipHint := config.FormatSkipSummary(m.uploadSkipSame, m.settings.FFmpegCodec, m.uploadSkipCodecs)
	if m.uploadFocus == 5 {
		focusLine = len(lines)
	}
	lines = append(lines, lbl(5, "Pular: "+skipHint+" (Espaço)"))

	if hasMulti {
		pe := "[ ] Lote combinado (1 .tar.enc)"
		if m.uploadPerEntry {
			pe = "[✓] Separado (1 por item)"
		}
		if m.uploadFocus == 6 {
			focusLine = len(lines)
		}
		lines = append(lines, lbl(6, pe))
	}

	if m.uploadFocus == submitIdx {
		focusLine = len(lines)
		lines = append(lines, styleAccent.Render("› ")+styleGreen.Render("[ Iniciar Upload .tar.enc ]"))
	} else {
		lines = append(lines, "  "+styleCyan.Render("[ Iniciar Upload .tar.enc ]"))
	}

	if m.uploadErr != "" {
		lines = append(lines, styleRed.Render(truncW(m.uploadErr, innerW)))
	}

	footer := "Tab:Seção Ctrl+U/Ent:Enviar +:Cam Esc"
	if innerW < 42 {
		footer = "Tab:Cmp Ctrl+U:Env +:Cam Esc"
	}
	return m.renderScrollableModal(w, h, boxW, "Upload Local -> Remoto", lines, footer, focusLine)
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
	case ModalUploadLocal:
		skipSame = m.uploadSkipSame
		extra = config.ParseSkipCodecs(m.uploadSkipCodecs...)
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
	case ModalUploadLocal:
		m.uploadSkipSame = m.skipModalSame
		m.uploadSkipCodecs = selected
	default:
		m.settings.FFmpegSkipSameCodec = m.skipModalSame
		m.settings.FFmpegSkipCodecs = selected
		if err := config.Save(m.settings); err != nil {
			m.setToast("Erro ao salvar codecs: "+err.Error(), true)
		} else {
			m.setToast("Codecs p/ pular salvos: "+config.FormatSkipSummary(m.skipModalSame, m.settings.FFmpegCodec, selected), false)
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
		m.setToast("Lista extra de codecs limpa", false)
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
		styleCyan.Render(truncW("Ativo: "+config.FormatSkipSummary(m.skipModalSame, m.settings.FFmpegCodec, selList), innerW)),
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
			lines = append(lines, styleAccent.Render("┃ ")+styleRowFocused.Width(max(10, innerW-2)).Render(truncW(text, innerW-2)))
		} else if checked {
			lines = append(lines, "  "+styleGreen.Render(truncW(text, innerW-2)))
		} else {
			lines = append(lines, "  "+styleRowNormal.Render(truncW(text, innerW-2)))
		}
	}

	renderRow(0, m.skipModalSame, fmt.Sprintf("Mesmo do destino (%s)", targetFam))
	for i, c := range m.skipModalOrder {
		lbl := c
		if full, ok := knownLabels[c]; ok {
			lbl = full
		}
		renderRow(1+i, m.skipModalSet[c], lbl)
	}

	if m.skipAddMode {
		m.skipAddIn.Width = max(12, innerW-2)
		lines = append(lines, styleAccent.Render("› Adicionar codec (ex.: av2, vvc):"), m.skipAddIn.View())
		focusLine = len(lines) - 1
	}

	footer := "Esp:Marc +:Add c:Lmp Ent:Salvar Esc"
	if innerW < 42 {
		footer = "Esp + c Ent:Ok Esc"
	}
	if m.skipAddMode {
		footer = "[Enter] Adicionar · [Esc] Cancelar"
	}
	return m.renderScrollableModal(w, h, boxW, "Pular Re-encode (Codecs)", lines, footer, focusLine)
}

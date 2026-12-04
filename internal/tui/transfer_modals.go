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
	m.dlCovers = m.settings.IncludeCovers
	m.dlOST = m.settings.IncludeOST
	m.dlReencode = m.settings.FFmpegReencode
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
	const maxFocus = 3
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
		m.modal = ModalNone
		m.startDownloadJobWithOpts(m.dlTargets, dest, m.dlCovers, m.dlOST, reenc)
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
	lines := []string{
		styleCyan.Render(truncW(fmt.Sprintf("%d alvo(s) · pasta do anime", len(m.dlTargets)), innerW)),
		lbl(0, "Pasta local de destino:"),
		m.dlDestIn.View(),
		lbl(1, fmt.Sprintf("%s Incluir capas (Espaço)", chk(m.dlCovers))),
		lbl(2, fmt.Sprintf("%s Baixar OST junto (Espaço)", chk(m.dlOST))),
		lbl(3, fmt.Sprintf("%s Re-enc FFmpeg (%s)", chk(m.dlReencode), ffHint)),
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
	maxFocus := 5
	if hasMulti {
		maxFocus = 6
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
		if hasMulti && m.uploadFocus == 5 {
			m.uploadPerEntry = !m.uploadPerEntry
			return m, nil
		}
	case "enter":
		if m.uploadFocus == 4 {
			m.uploadReencode = !m.uploadReencode
			return m, nil
		}
		if hasMulti && m.uploadFocus == 5 {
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
	container := strings.TrimSpace(m.uploadContainerIn.Value())
	m.modal = ModalNone
	m.startUploadLocalJob(targets, remote, container, pass, m.uploadPerEntry, reenc)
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
	submitIdx := 5
	if hasMulti {
		submitIdx = 6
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

	if hasMulti {
		pe := "[ ] Lote combinado (1 .tar.enc)"
		if m.uploadPerEntry {
			pe = "[✓] Separado (1 por item)"
		}
		if m.uploadFocus == 5 {
			focusLine = len(lines)
		}
		lines = append(lines, lbl(5, pe))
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

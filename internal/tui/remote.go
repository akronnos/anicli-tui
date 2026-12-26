package tui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/config"
	"anicli-tui/internal/crypto"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/player"
	"anicli-tui/internal/queue"
	"anicli-tui/internal/transfer"
)

// --- Async Bubble Tea messages for Remote Archives ---

type msgRemoteListDone struct {
	seq     int
	gen     int64 // remoteListCache.gen when the listing started
	dir     string
	entries []archive.RemoteEntry
	err     error
}

type msgRemotePeekDone struct {
	seq   int
	index *archive.ArchiveIndex
	err   error
}

// peekRow represents either a collapsible/selectable folder group header or a
// single file inside ModalRemotePeek.
type peekRow struct {
	IsDir     bool
	Path      string // folder prefix (for IsDir) or full archive entry path
	Label     string // display name
	Size      int64
	FileCount int // populated for folder headers
}

func newRemoteInputs() (pathIn, peekPassIn, peekFilterIn, restDestIn, restPassIn textinput.Model) {
	pathIn = textinput.New()
	pathIn.Placeholder = "gdrive:Animes/Backups"
	pathIn.CharLimit = 256
	pathIn.Prompt = "" // labelled by the pane

	peekPassIn = textinput.New()
	peekPassIn.Placeholder = "Senha do .tar.enc"
	peekPassIn.EchoMode = textinput.EchoPassword
	peekPassIn.EchoCharacter = '•'
	peekPassIn.CharLimit = 256

	peekFilterIn = textinput.New()
	peekFilterIn.Placeholder = "Filtrar arquivos (ex.: Season 2, ep01, .srt)..."
	peekFilterIn.CharLimit = 160

	restDestIn = textinput.New()
	restDestIn.Placeholder = "Diretório de destino"
	restDestIn.CharLimit = 512

	restPassIn = textinput.New()
	restPassIn.Placeholder = "(vazio = senha em uso/padrão)"
	restPassIn.EchoMode = textinput.EchoPassword
	restPassIn.EchoCharacter = '•'
	restPassIn.CharLimit = 256
	return
}

func (m *Model) effectiveRemotePassword(explicit string) string {
	if explicit != "" {
		return explicit
	}
	if m.remotePass != "" {
		return m.remotePass
	}
	if env := os.Getenv(config.EnvPasswordVar); env != "" {
		return env
	}
	return m.settings.DefaultPassword
}

func (m *Model) ensureRemoteLoaded() tea.Cmd {
	if m.remoteDir == "" {
		m.remoteDir = strings.TrimSpace(m.settings.DefaultRemote)
	}
	if m.remoteDir == "" || m.remoteLoading || m.remoteLoaded {
		return m.relistRemote()
	}
	return m.loadRemoteDir(m.remoteDir)
}

// relistRemote lists the folder in view again after a transfer changed what is
// on the remotes: an upload that ended, or something that was moved.
func (m *Model) relistRemote() tea.Cmd {
	if m.remoteUploads == m.uploadsDone.Load() || m.tab != TabRemote || m.modal != ModalNone ||
		!m.remoteLoaded || m.remoteLoading || m.remoteFilter != "" {
		return nil
	}
	name := ""
	if m.remoteCur < len(m.remoteVis) {
		name = m.remoteVis[m.remoteCur].Name
	}
	return m.openRemoteDir(m.remoteDir, name, true)
}

func (m *Model) loadRemoteDir(dir string) tea.Cmd {
	return m.loadRemoteDirFocus(dir, "")
}

func (m *Model) loadRemoteDirFocus(dir, focusName string) tea.Cmd {
	return m.openRemoteDir(dir, focusName, false)
}

// openRemoteDir shows dir in the remote browser, focusing focusName when
// given. A listing the browser already has for dir shows at once (see
// remote_cache.go); the folder is listed again unless that listing is
// fresh and relist is false.
func (m *Model) openRemoteDir(dir, focusName string, relist bool) tea.Cmd {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		m.remoteErr = "Nenhum remoto configurado (pressione 'g' ou configure em 9 Config.)"
		return nil
	}
	m.remoteSeq++
	seq := m.remoteSeq
	m.remoteUploads = m.uploadsDone.Load()
	m.remoteDir = dir
	m.remoteLoading = true
	m.remoteErr = ""
	m.remoteFilter = ""
	m.remoteCur = 0
	m.remoteOff = 0
	m.remotePendingFocus = strings.TrimSpace(focusName)
	m.remoteAwait = ""

	key := remoteDirKey(dir)
	lists := &m.remoteLists
	lists.syncJobs(m.jobsFinished.Load())
	if l, ok := lists.get(key); ok {
		m.showRemoteEntries(dir, l.entries, false)
		if !relist && lists.fresh(key, time.Now()) {
			m.remoteLoading = false
			m.remoteLoaded = true
			m.remotePendingFocus = ""
			return nil
		}
	}
	if gen, ok := lists.inFlight[key]; ok && gen == lists.gen && !relist {
		// Being listed ahead already, since the last change: that answer
		// serves the browser too.
		m.remoteAwait = key
		return nil
	}
	gen := lists.gen
	list := m.remoteLister(lists.takeForget())
	return func() tea.Msg {
		entries, err := list(dir)
		return msgRemoteListDone{seq: seq, gen: gen, dir: dir, entries: entries, err: err}
	}
}

func (m *Model) filterRemoteEntries() {
	q := strings.ToLower(strings.TrimSpace(m.remoteFilter))
	if q == "" {
		m.remoteVis = append([]archive.RemoteEntry(nil), m.remoteEntries...)
	} else {
		m.remoteVis = nil
		for _, e := range m.remoteEntries {
			if strings.Contains(strings.ToLower(e.Name), q) || strings.Contains(strings.ToLower(e.RelPath), q) {
				m.remoteVis = append(m.remoteVis, e)
			}
		}
	}
	if m.remoteCur >= len(m.remoteVis) {
		m.remoteCur = max(0, len(m.remoteVis)-1)
	}
	if m.remoteOff > m.remoteCur {
		m.remoteOff = m.remoteCur
	}
}

func (m *Model) openRemotePeekModal(entry archive.RemoteEntry) tea.Cmd {
	if m.peekCancel != nil {
		m.peekCancel()
		m.peekCancel = nil
	}
	m.peekIsTorrent = false
	m.nyaaPeekSource = ""
	m.peekTarget = entry.RemotePath
	m.peekName = entry.Name
	m.peekSize = entry.Size
	m.peekIndex = nil
	m.peekRows = nil
	m.peekSelected = make(map[string]bool)
	m.peekFilter = ""
	m.peekFilterMode = false
	m.peekFilterIn.SetValue("")
	m.peekFilterIn.Blur()
	m.peekCurDir = ""
	m.peekPendingFocus = ""
	m.peekCur = 0
	m.peekErr = ""
	m.modalScroll = 0
	m.modal = ModalRemotePeek
	// Inspecting an entry is a likely next step: start its daemon now.
	if parent, _ := archive.SplitRemoteParent(entry.RemotePath); parent != "" {
		archive.PrewarmInspectServeDir(m.ctx, parent, m.settings.RcloneBin, m.settings.RcloneFlags)
	}

	// Instant reopen from in-memory session cache if already peeked!
	if m.peekCache != nil {
		if cached, ok := m.peekCache[entry.RemotePath]; ok && cached.Describes(entry) {
			m.peekLoading = false
			m.peekNeedPass = false
			m.peekPassIn.Blur()
			m.peekIndex = cached
			m.rebuildPeekRows()
			return nil
		}
	}

	pass := m.effectiveRemotePassword("")
	if pass == "" {
		m.peekLoading = false
		m.peekNeedPass = true
		m.peekPassIn.SetValue("")
		m.peekPassIn.Focus()
		return nil
	}
	m.peekNeedPass = false
	m.peekPassIn.Blur()
	return m.startRemotePeek(pass)
}

// containerSize is the size of a container and, if files were added to it
// later, how many it is made of.
func containerSize(e archive.RemoteEntry) string {
	size := transfer.FormatBytes(e.TotalSize())
	if n := len(e.Parts); n > 0 {
		size += fmt.Sprintf(" (%d partes)", n+1)
	}
	return size
}

// containerModTime is when something was last sent to a container.
func containerModTime(e archive.RemoteEntry) time.Time {
	last := e.ModTime
	for _, p := range e.Parts {
		if p.ModTime.After(last) {
			last = p.ModTime
		}
	}
	return last
}

func (m *Model) startRemotePeek(password string) tea.Cmd {
	if m.peekCancel != nil {
		m.peekCancel()
		m.peekCancel = nil
	}
	m.peekSeq++
	seq := m.peekSeq
	m.peekLoading = true
	m.peekErr = ""
	m.peekNeedPass = false
	m.peekPassIn.Blur()
	m.remotePass = password

	peekCtx, cancel := context.WithCancel(m.ctx)
	m.peekCancel = cancel
	counter := &atomic.Int64{}
	m.peekDiscovered = counter
	m.peekStartedAt = time.Now()

	target := m.peekTarget
	knownSize := m.peekSize
	bin := m.settings.RcloneBin
	flags := append([]string(nil), m.settings.RcloneFlags...)
	return func() tea.Msg {
		idx, err := archive.Peek(peekCtx, target, archive.PeekOptions{
			Password:    password,
			RcloneBin:   bin,
			RcloneFlags: flags,
			KnownSize:   knownSize,
			OnEntry: func(count int, _ crypto.TarEntryMeta) {
				counter.Store(int64(count))
			},
		})
		return msgRemotePeekDone{seq: seq, index: idx, err: err}
	}
}

func (m *Model) rebuildPeekRows() {
	defer m.findPeekAlbums()
	m.peekRows = nil
	if m.peekIndex == nil {
		return
	}
	q := strings.ToLower(strings.TrimSpace(m.peekFilter))

	// When filtering (/), search recursively across directories and files.
	if q != "" {
		type dirStats struct {
			bytes int64
			count int
		}
		dirAgg := make(map[string]*dirStats)
		var dirPaths []string
		var fileRows []peekRow

		for _, e := range m.peekIndex.Entries {
			if e.IsDir {
				d := strings.Trim(e.Path, "/")
				if d != "" {
					if _, exists := dirAgg[d]; !exists {
						dirAgg[d] = &dirStats{}
						dirPaths = append(dirPaths, d)
					}
				}
				continue
			}
			// Aggregate stats for every ancestor directory.
			cur := path.Dir(e.Path)
			for cur != "." && cur != "/" && cur != "" {
				ds, ok := dirAgg[cur]
				if !ok {
					ds = &dirStats{}
					dirAgg[cur] = ds
					dirPaths = append(dirPaths, cur)
				}
				ds.bytes += e.Size
				ds.count++
				next := path.Dir(cur)
				if next == cur {
					break
				}
				cur = next
			}
			if strings.Contains(strings.ToLower(e.Path), q) {
				fileRows = append(fileRows, peekRow{
					IsDir: false,
					Path:  e.Path,
					Label: e.Path,
					Size:  e.Size,
				})
			}
		}

		var dirRows []peekRow
		for _, dp := range dirPaths {
			if strings.Contains(strings.ToLower(dp), q) {
				ds := dirAgg[dp]
				dirRows = append(dirRows, peekRow{
					IsDir:     true,
					Path:      dp,
					Label:     dp + "/",
					Size:      ds.bytes,
					FileCount: ds.count,
				})
			}
		}
		sort.Slice(dirRows, func(i, j int) bool {
			return paths.NaturalCompare(dirRows[i].Path, dirRows[j].Path) < 0
		})
		sort.Slice(fileRows, func(i, j int) bool {
			return paths.NaturalCompare(fileRows[i].Path, fileRows[j].Path) < 0
		})
		m.peekRows = append(m.peekRows, dirRows...)
		m.peekRows = append(m.peekRows, fileRows...)
		if m.peekCur >= len(m.peekRows) {
			m.peekCur = max(0, len(m.peekRows)-1)
		}
		return
	}

	// Default browse mode: show ONLY immediate subdirectories and direct files
	// inside m.peekCurDir (directories first, natural sort).
	curDir := strings.Trim(m.peekCurDir, "/")
	prefix := ""
	if curDir != "" {
		prefix = curDir + "/"
	}

	type subAgg struct {
		path  string
		name  string
		bytes int64
		count int
	}
	subMap := make(map[string]*subAgg)
	var directFiles []peekRow

	for _, e := range m.peekIndex.Entries {
		clean := strings.Trim(e.Path, "/")
		if clean == "" {
			continue
		}
		if prefix != "" && !strings.HasPrefix(clean, prefix) {
			continue
		}
		rest := strings.TrimPrefix(clean, prefix)
		if rest == "" {
			continue
		}
		if slash := strings.IndexByte(rest, '/'); slash >= 0 {
			subName := rest[:slash]
			subPath := prefix + subName
			sa, ok := subMap[subPath]
			if !ok {
				sa = &subAgg{path: subPath, name: subName}
				subMap[subPath] = sa
			}
			if !e.IsDir {
				sa.bytes += e.Size
				sa.count++
			}
			continue
		}
		if e.IsDir {
			subPath := prefix + rest
			if _, ok := subMap[subPath]; !ok {
				subMap[subPath] = &subAgg{path: subPath, name: rest}
			}
			continue
		}
		directFiles = append(directFiles, peekRow{
			IsDir: false,
			Path:  clean,
			Label: rest,
			Size:  e.Size,
		})
	}

	subRows := make([]peekRow, 0, len(subMap))
	for _, sa := range subMap {
		subRows = append(subRows, peekRow{
			IsDir:     true,
			Path:      sa.path,
			Label:     sa.name + "/",
			Size:      sa.bytes,
			FileCount: sa.count,
		})
	}
	sort.Slice(subRows, func(i, j int) bool {
		return paths.NaturalCompare(subRows[i].Label, subRows[j].Label) < 0
	})
	sort.Slice(directFiles, func(i, j int) bool {
		return paths.NaturalCompare(directFiles[i].Label, directFiles[j].Label) < 0
	})

	m.peekRows = append(m.peekRows, subRows...)
	m.peekRows = append(m.peekRows, directFiles...)

	if focus := strings.TrimSpace(m.peekPendingFocus); focus != "" {
		m.peekPendingFocus = ""
		for i, r := range m.peekRows {
			if path.Base(r.Path) == focus || strings.TrimSuffix(r.Label, "/") == focus {
				m.peekCur = i
				break
			}
		}
	}
	if m.peekCur >= len(m.peekRows) {
		m.peekCur = max(0, len(m.peekRows)-1)
	}
}

func (m *Model) setPeekDirSelected(dirPrefix string, selectOn bool) {
	if m.peekIndex == nil {
		return
	}
	prefix := strings.TrimRight(dirPrefix, "/") + "/"
	for _, e := range m.peekIndex.Entries {
		if e.IsDir {
			continue
		}
		if strings.HasPrefix(e.Path, prefix) {
			if selectOn {
				m.peekSelected[e.Path] = true
			} else {
				delete(m.peekSelected, e.Path)
			}
		}
	}
}

func (m *Model) peekDirState(dirPrefix string) (selectedCount, totalCount int) {
	if m.peekIndex == nil {
		return 0, 0
	}
	prefix := strings.TrimRight(dirPrefix, "/") + "/"
	for _, e := range m.peekIndex.Entries {
		if e.IsDir {
			continue
		}
		if strings.HasPrefix(e.Path, prefix) {
			totalCount++
			if m.peekSelected[e.Path] {
				selectedCount++
			}
		}
	}
	return selectedCount, totalCount
}

func (m *Model) togglePeekDir(dirPrefix string) {
	if m.peekIndex == nil {
		return
	}
	selCount, totCount := m.peekDirState(dirPrefix)
	selectAll := selCount < totCount
	prefix := strings.TrimRight(dirPrefix, "/") + "/"
	for _, e := range m.peekIndex.Entries {
		if e.IsDir {
			continue
		}
		if strings.HasPrefix(e.Path, prefix) {
			if selectAll {
				m.peekSelected[e.Path] = true
			} else {
				delete(m.peekSelected, e.Path)
			}
		}
	}
}

func (m *Model) peekSelectedPathsAndBytes() (selectedPaths []string, totalBytes int64) {
	if m.peekIndex == nil {
		return nil, 0
	}
	for _, e := range m.peekIndex.Entries {
		if !e.IsDir && m.peekSelected[e.Path] {
			selectedPaths = append(selectedPaths, e.Path)
			totalBytes += e.Size
		}
	}
	return selectedPaths, totalBytes
}

func (m *Model) openRemoteRestoreModal(target, name string, knownSize int64, idx *archive.ArchiveIndex, selectPaths []string, fromPeek bool) {
	m.restoreTarget = target
	m.restoreName = name
	m.restoreSize, m.restoreTotal = knownSize, knownSize
	m.restoreIndex = idx
	m.restoreSelect = append([]string(nil), selectPaths...)
	m.restorePartial = len(selectPaths) > 0
	m.restoreForce = false
	m.restoreReencode = m.settings.FFmpegReencode
	m.restoreSkipSame = m.settings.FFmpegSkipSameCodec
	m.restoreSkipCodecs = config.ParseSkipCodecs(m.settings.FFmpegSkipCodecs...)
	m.restoreHTTPInput = m.settings.FFmpegHTTPInput
	m.restoreCovers = m.settings.IncludeCovers
	m.restoreOST = m.settings.IncludeOST
	m.restoreFromPeek = fromPeek
	m.restoreFocus = 0
	m.modalScroll = 0

	m.restoreDestIn.SetValue(m.settings.DownloadDir)
	m.restorePassIn.SetValue("")
	switch {
	case m.remotePass != "":
		m.restorePassIn.Placeholder = "(usando senha da sessão)"
	case os.Getenv(config.EnvPasswordVar) != "":
		m.restorePassIn.Placeholder = "(usando " + config.EnvPasswordVar + ")"
	case m.settings.DefaultPassword != "":
		m.restorePassIn.Placeholder = "(usando senha padrão)"
	default:
		m.restorePassIn.Placeholder = "Senha do .tar.enc"
	}
	m.syncRestoreFocus()
	m.modal = ModalRemoteRestore
}

func (m *Model) restoreExtraFocusIndices() (httpIdx, coversIdx, ostIdx, partialIdx, maxFocus int) {
	httpIdx = -1
	partialIdx = -1
	maxFocus = 4
	if m.restoreReencode {
		maxFocus++
		httpIdx = maxFocus
	}
	maxFocus++
	coversIdx = maxFocus
	maxFocus++
	ostIdx = maxFocus
	if len(m.restoreSelect) > 0 {
		maxFocus++
		partialIdx = maxFocus
	}
	return httpIdx, coversIdx, ostIdx, partialIdx, maxFocus
}

func (m *Model) syncRestoreFocus() {
	m.restoreDestIn.Blur()
	m.restorePassIn.Blur()
	switch m.restoreFocus {
	case 0:
		m.restoreDestIn.Focus()
	case 1:
		m.restorePassIn.Focus()
	}
}

func (m *Model) startRestoreJob(target, name string, knownSize int64, destDir, password string, selectPaths []string, idx *archive.ArchiveIndex, force, includeCovers, includeOST bool, reenc transfer.ReencodeOptions, whatFits bool) {
	prefix := "↓ Restaurar "
	if len(selectPaths) > 0 {
		prefix = fmt.Sprintf("↓ Parcial (%d) ", len(selectPaths))
	}
	label := prefix + nonEmptyStr(name, lastSeg(target))
	m.enqueueSaved(queue.Job{
		Kind:     queue.Restore,
		Label:    label,
		Targets:  []string{target},
		Name:     name,
		Size:     knownSize,
		DestDir:  destDir,
		Select:   append([]string(nil), selectPaths...),
		Force:    force,
		Covers:   includeCovers,
		OST:      includeOST,
		Reencode: reenc,
		WhatFits: whatFits,
	}, password, password, idx)
}

// restoreDest is where the restore window restores to.
func (m *Model) restoreDest() string {
	return nonEmptyStr(transfer.ExpandLocalPath(strings.TrimSpace(m.restoreDestIn.Value())), m.settings.DownloadDir)
}

// restoreChosen is what it restores: nil for all of the container.
func (m *Model) restoreChosen() []string {
	if m.restorePartial && len(m.restoreSelect) > 0 {
		return m.restoreSelect
	}
	return nil
}

// --- Key handlers ---

type msgRemoteFsOpDone struct {
	dir       string
	focusName string
	toast     string
	err       error
}

func (m *Model) cmdMakeRemoteDir(parentDir, relNew string) tea.Cmd {
	ctx := m.ctx
	bin := m.settings.RcloneBin
	flags := append([]string(nil), m.settings.RcloneFlags...)
	cleanRel := paths.CleanDestOverride(relNew)
	target := transfer.JoinRclonePath(parentDir, cleanRel)
	topChild := strings.Split(cleanRel, "/")[0]
	return func() tea.Msg {
		err := archive.MakeRemoteDir(ctx, target, bin, flags)
		return msgRemoteFsOpDone{
			dir:       parentDir,
			focusName: topChild,
			toast:     "Pasta remota criada: " + cleanRel,
			err:       err,
		}
	}
}

// cmdRenameRemote renames srcRemote where it is, which in a backup on several
// remotes may not be under parentDir, the folder on screen.
func (m *Model) cmdRenameRemote(parentDir, srcRemote, newName string) tea.Cmd {
	ctx := m.ctx
	bin := m.settings.RcloneBin
	flags := append([]string(nil), m.settings.RcloneFlags...)
	cleanNew := paths.SafeName(strings.TrimSpace(newName))
	srcDir, _ := archive.SplitRemoteParent(srcRemote)
	dst := transfer.JoinRclonePath(srcDir, cleanNew)
	return func() tea.Msg {
		if cleanNew == "" {
			return msgRemoteFsOpDone{err: errors.New("novo nome inválido")}
		}
		err := archive.RenameRemote(ctx, srcRemote, dst, bin, flags)
		return msgRemoteFsOpDone{
			dir:       parentDir,
			focusName: cleanNew,
			toast:     "Remoto renomeado: " + cleanNew,
			err:       err,
		}
	}
}

func (m *Model) handleRemoteFsOpMsg(msg msgRemoteFsOpDone) tea.Cmd {
	if msg.err != nil {
		m.setToast("Remoto: "+msg.err.Error(), true)
		return nil
	}
	if msg.toast != "" {
		m.setToast(msg.toast, false)
	}
	m.remoteLists.forget()
	return m.loadRemoteDirFocus(msg.dir, msg.focusName)
}

func (m *Model) handleRemoteKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	key := msg.String()

	if m.remoteActionMode != "" {
		switch key {
		case "esc":
			m.remoteActionMode = ""
			m.remoteActionCtx = ""
			m.remotePathIn.Blur()
			m.remotePathIn.SetValue("")
			m.remotePathIn.Placeholder = "gdrive:Animes/Backups"
			return m, nil
		case "enter":
			mode := m.remoteActionMode
			srcCtx := m.remoteActionCtx
			val := strings.TrimSpace(m.remotePathIn.Value())
			m.remoteActionMode = ""
			m.remoteActionCtx = ""
			m.remotePathIn.Blur()
			m.remotePathIn.SetValue("")
			m.remotePathIn.Placeholder = "gdrive:Animes/Backups"
			if val == "" {
				return m, nil
			}
			curDir := nonEmptyStr(m.remoteDir, m.settings.DefaultRemote)
			if mode == "mkdir" {
				if clean := paths.CleanDestOverride(val); clean != "" && curDir != "" {
					m.setToast("Criando pasta remota...", false)
					return m, m.cmdMakeRemoteDir(curDir, clean)
				}
			} else if mode == "rename" && srcCtx != "" {
				m.setToast("Renomeando no remoto...", false)
				return m, m.cmdRenameRemote(curDir, srcCtx, val)
			}
			return m, nil
		default:
			var cmd tea.Cmd
			m.remotePathIn, cmd = m.remotePathIn.Update(msg)
			return m, cmd
		}
	}

	if m.remotePathEdit {
		switch key {
		case "esc":
			m.remotePathEdit = false
			m.remotePathIn.Blur()
			return m, nil
		case "enter":
			val := strings.TrimSpace(m.remotePathIn.Value())
			m.remotePathEdit = false
			m.remotePathIn.Blur()
			if val != "" {
				return m, m.loadRemoteDir(val)
			}
			return m, nil
		default:
			var cmd tea.Cmd
			m.remotePathIn, cmd = m.remotePathIn.Update(msg)
			return m, cmd
		}
	}

	switch key {
	case "up", "k":
		if m.remoteCur > 0 {
			m.remoteCur--
		}
	case "down", "j":
		if m.remoteCur+1 < len(m.remoteVis) {
			m.remoteCur++
		}
	case "pgup":
		m.remoteCur = max(0, m.remoteCur-10)
	case "pgdown":
		m.remoteCur = min(max(0, len(m.remoteVis)-1), m.remoteCur+10)
	case "o":
		return m, m.openRemotes()
	case "g":
		m.remotePathEdit = true
		m.remotePathIn.Placeholder = "gdrive:Animes/Backups"
		m.remotePathIn.SetValue(nonEmptyStr(m.remoteDir, m.settings.DefaultRemote))
		m.remotePathIn.Focus()
		return m, nil
	case "n":
		if dir := nonEmptyStr(m.remoteDir, m.settings.DefaultRemote); dir != "" {
			m.remoteActionMode = "mkdir"
			m.remoteActionCtx = dir
			m.remotePathIn.Placeholder = "Nova pasta remota (ex.: Letra N)"
			m.remotePathIn.SetValue("")
			m.remotePathIn.Focus()
		} else {
			m.setToast("Configure o remoto padrão em 9 Config. ou pressione 'g'", true)
		}
		return m, nil
	case "R":
		if len(m.remoteVis) > 0 && m.remoteCur < len(m.remoteVis) {
			e := m.remoteVis[m.remoteCur]
			m.remoteActionMode = "rename"
			m.remoteActionCtx = e.RemotePath
			m.remotePathIn.Placeholder = "Novo nome"
			m.remotePathIn.SetValue(e.Name)
			m.remotePathIn.CursorEnd()
			m.remotePathIn.Focus()
		}
		return m, nil
	case " ":
		if len(m.remoteVis) > 0 && m.remoteCur < len(m.remoteVis) {
			e := m.remoteVis[m.remoteCur]
			if e.IsArchive {
				m.toggleSelected(paths.FormatRemotePartialTarget(e.RemotePath, ""))
				if m.remoteCur+1 < len(m.remoteVis) {
					m.remoteCur++
				}
			} else {
				m.setToast("Entre na pasta ou selecione um .tar.enc", false)
			}
		}
	case "c":
		m.clearSelection()
		m.setToast("Seleção limpa", false)
	case "x", "delete":
		return m, m.deleteFromRemote()
	case "m":
		return m, m.openMove(false)
	case "J":
		return m, m.openMove(true)
	case "C":
		if targets := m.remoteTargets(); len(targets) > 0 {
			return m, m.openSecond(targets)
		}
	case "P":
		return m, m.playFromRemote()
	case "b":
		m.watchedFromRemote()
	case "d", "s", "w", "z", "v", "O":
		targets := m.selectedList()
		if len(targets) == 0 && len(m.remoteVis) > 0 && m.remoteCur < len(m.remoteVis) {
			e := m.remoteVis[m.remoteCur]
			if e.IsArchive {
				targets = []string{paths.FormatRemotePartialTarget(e.RemotePath, "")}
			} else if key == "v" || key == "O" {
				targets = []string{e.RemotePath}
			}
		}
		if len(targets) > 0 {
			if key == "z" {
				return m, m.openSizeModal(targets)
			}
			if key == "O" {
				m.startExtrasJob(targets, true, true)
				if len(m.selected) > 0 {
					m.clearSelection()
				}
				m.tab = TabTransfers
				return m, nil
			}
			cmd, _ := m.dispatchTargetAction(key, targets, false, len(m.selected) > 0)
			return m, cmd
		}
	case "f":
		m.filterActive = true
		m.filterInput.Placeholder = "Filtrar arquivos remotos..."
		m.filterInput.SetValue(m.remoteFilter)
		m.filterInput.Focus()
		return m, nil
	case "u":
		dir := nonEmptyStr(m.remoteDir, m.settings.DefaultRemote)
		if dir != "" {
			focusName := ""
			if len(m.remoteVis) > 0 && m.remoteCur < len(m.remoteVis) {
				focusName = m.remoteVis[m.remoteCur].Name
			}
			m.remoteLists.forget()
			return m, m.openRemoteDir(dir, focusName, true)
		}
		m.setToast("Configure o remoto padrão em 9 Config. ou pressione 'g'", true)
	case "backspace", "left", "h":
		if parent, ok := archive.ParentRemoteDir(m.remoteDir, ""); ok {
			_, exited := archive.SplitRemoteParent(strings.TrimRight(m.remoteDir, "/"))
			return m, m.loadRemoteDirFocus(parent, exited)
		}
	case "enter", "right", "l":
		if len(m.remoteVis) > 0 && m.remoteCur < len(m.remoteVis) {
			entry := m.remoteVis[m.remoteCur]
			if entry.IsDir {
				return m, m.loadRemoteDir(entry.RemotePath)
			}
			if entry.IsArchive {
				return m, m.openRemotePeekModal(entry)
			}
			m.setToast("Apenas contêineres .tar.enc podem ser inspecionados", true)
		}
	case "p":
		if len(m.remoteVis) > 0 && m.remoteCur < len(m.remoteVis) {
			entry := m.remoteVis[m.remoteCur]
			if entry.IsArchive {
				return m, m.openRemotePeekModal(entry)
			}
			m.setToast("Selecione um arquivo .tar.enc para espiar", true)
		}
	case "i":
		if len(m.remoteVis) > 0 && m.remoteCur < len(m.remoteVis) {
			entry := m.remoteVis[m.remoteCur]
			if entry.IsArchive {
				if m.effectiveRemotePassword("") == "" {
					cmd := m.openRemotePeekModal(entry)
					m.setToast("Informe a senha do .tar.enc para inspecionar", false)
					return m, cmd
				}
				return m, m.openInspectModal(paths.FormatRemotePartialTarget(entry.RemotePath, ""))
			}
			if !entry.IsDir {
				return m, m.openInspectPlainRemoteModal(ModalNone, entry.RemotePath, entry.Size)
			}
			m.setToast("Entre na pasta e escolha um .tar.enc ou vídeo", true)
		}
	case "r":
		if len(m.remoteVis) > 0 && m.remoteCur < len(m.remoteVis) {
			entry := m.remoteVis[m.remoteCur]
			if entry.IsArchive {
				var cachedIdx *archive.ArchiveIndex
				if m.peekCache != nil {
					cachedIdx = m.peekCache[entry.RemotePath]
				}
				m.openRemoteRestoreModal(entry.RemotePath, entry.Name, entry.Size, cachedIdx, nil, false)
				m.restoreTotal = entry.TotalSize()
				return m, nil
			}
			m.setToast("Selecione um arquivo .tar.enc para restaurar", true)
		}
	case "esc":
		if m.remoteFilter != "" {
			m.remoteFilter = ""
			m.filterRemoteEntries()
		}
	}
	return m, nil
}

func (m *Model) handleRemotePeekModalKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	key := msg.String()

	if m.peekNeedPass {
		switch key {
		case "esc":
			m.modal = ModalNone
			return m, nil
		case "enter":
			pass := m.peekPassIn.Value()
			if pass == "" {
				m.peekErr = "Informe a senha para abrir o índice"
				return m, nil
			}
			return m, m.startRemotePeek(pass)
		default:
			var cmd tea.Cmd
			m.peekPassIn, cmd = m.peekPassIn.Update(msg)
			return m, cmd
		}
	}

	if m.peekFilterMode {
		switch key {
		case "esc":
			m.peekFilterMode = false
			m.peekFilterIn.Blur()
			m.peekFilter = ""
			m.peekFilterIn.SetValue("")
			m.rebuildPeekRows()
			return m, nil
		case "enter":
			m.peekFilterMode = false
			m.peekFilterIn.Blur()
			return m, nil
		default:
			var cmd tea.Cmd
			m.peekFilterIn, cmd = m.peekFilterIn.Update(msg)
			m.peekFilter = m.peekFilterIn.Value()
			m.rebuildPeekRows()
			return m, cmd
		}
	}

	switch key {
	case "esc":
		if m.peekFilter != "" {
			m.peekFilter = ""
			m.peekFilterIn.SetValue("")
			m.rebuildPeekRows()
			return m, nil
		}
		m.modal = ModalNone
		return m, nil
	case "q":
		if m.peekCancel != nil {
			m.peekCancel()
			m.peekCancel = nil
		}
		m.peekLoading = false
		m.goBack()
		return m, nil
	case "t":
		m.modal = ModalNone
		m.tab = TabTransfers
		return m, nil
	case "u":
		if m.peekIsTorrent {
			return m, m.startNyaaPeek(m.nyaaPeekSource, m.peekName, m.peekSize)
		}
		if m.peekCache != nil {
			delete(m.peekCache, m.peekTarget)
		}
		if pass := m.effectiveRemotePassword(""); pass != "" {
			return m, m.startRemotePeek(pass)
		}
		m.peekNeedPass = true
		m.peekPassIn.SetValue("")
		m.peekPassIn.Focus()
		return m, nil
	case "up", "k":
		if m.peekCur > 0 {
			m.peekCur--
		}
	case "down", "j":
		if m.peekCur+1 < len(m.peekRows) {
			m.peekCur++
		}
	case "pgup":
		m.peekCur = max(0, m.peekCur-8)
	case "pgdown":
		m.peekCur = min(max(0, len(m.peekRows)-1), m.peekCur+8)
	case "/", "f":
		if m.peekIndex != nil {
			m.peekFilterMode = true
			m.peekFilterIn.SetValue(m.peekFilter)
			m.peekFilterIn.Focus()
		}
	case "p":
		if m.peekIsTorrent {
			return m, nil
		}
		// Re-prompt for password (e.g. if wrong password was used for this archive).
		m.peekNeedPass = true
		m.peekErr = ""
		m.peekPassIn.SetValue("")
		m.peekPassIn.Focus()
	case " ":
		if m.peekIndex != nil && len(m.peekRows) > 0 && m.peekCur < len(m.peekRows) {
			row := m.peekRows[m.peekCur]
			if row.IsDir {
				m.togglePeekDir(row.Path)
			} else {
				if m.peekSelected[row.Path] {
					delete(m.peekSelected, row.Path)
				} else {
					m.peekSelected[row.Path] = true
				}
			}
		}
	case "P":
		return m, m.playFromPeek()
	case "V":
		if m.inPeek() {
			m.openCoverModal()
		}
	case "b":
		m.watchedFromPeek()
	case "M":
		m.muxFromPeek()
	case "i":
		if m.peekIsTorrent {
			if m.peekIndex != nil && m.peekCur < len(m.peekRows) {
				return m, m.openInspectModalFrom(ModalRemotePeek, m.nyaaPeekTargets([]string{m.peekRows[m.peekCur].Path})[0])
			}
			return m, nil
		}
		if m.peekIndex != nil && len(m.peekRows) > 0 && m.peekCur < len(m.peekRows) {
			row := m.peekRows[m.peekCur]
			return m, m.openInspectModalFrom(ModalRemotePeek, paths.FormatRemotePartialTarget(m.peekTarget, row.Path))
		}
	case "I":
		if m.peekIndex != nil && len(m.peekRows) > 0 && m.peekCur < len(m.peekRows) {
			row := m.peekRows[m.peekCur]
			kind := "Arquivo"
			if row.IsDir {
				kind = fmt.Sprintf("Pasta (%s)", nItens(row.FileCount))
			}
			m.openFullDetailsModal("Item em foco (Peek)", []string{
				"Alvo:", m.peekName,
				"", "Item (" + kind + "):", row.Label,
				"", "Caminho completo:", row.Path,
				"", "Tamanho:", transfer.FormatBytes(row.Size),
			})
		} else if m.peekName != "" {
			m.openFullDetailsModal("Alvo (Peek)", []string{"Alvo:", m.peekName, "", "Origem:", m.peekTarget})
		}
	case "a":
		if m.peekIndex != nil {
			for _, row := range m.peekRows {
				if row.IsDir {
					m.setPeekDirSelected(row.Path, true)
				} else {
					m.peekSelected[row.Path] = true
				}
			}
		}
	case "c":
		m.peekSelected = make(map[string]bool)
	case "backspace", "left", "h":
		if m.peekIndex != nil && m.peekCurDir != "" {
			parent, exited := splitRemoteParent(m.peekCurDir)
			m.peekCurDir = parent
			m.peekPendingFocus = exited
			m.peekCur = 0
			m.modalScroll = 0
			m.rebuildPeekRows()
		}
	case "enter", "right", "l":
		if m.peekIndex == nil {
			return m, nil
		}
		if len(m.peekRows) > 0 && m.peekCur < len(m.peekRows) {
			row := m.peekRows[m.peekCur]
			if row.IsDir {
				m.peekFilter = ""
				m.peekFilterMode = false
				m.peekFilterIn.SetValue("")
				m.peekFilterIn.Blur()
				m.peekCurDir = row.Path
				m.peekPendingFocus = ""
				m.peekCur = 0
				m.modalScroll = 0
				m.rebuildPeekRows()
				return m, nil
			}
		}
		sel, _ := m.peekSelectedPathsAndBytes()
		if len(sel) == 0 && len(m.peekRows) > 0 && m.peekCur < len(m.peekRows) {
			sel = []string{m.peekRows[m.peekCur].Path}
		}
		if m.peekIsTorrent {
			targets := m.nyaaPeekTargets(sel)
			return m, m.openDownloadModal(targets)
		}
		m.openRemoteRestoreModal(m.peekTarget, m.peekName, m.peekSize, m.peekIndex, sel, true)
	case "+", "s":
		if m.peekIndex == nil {
			return m, nil
		}
		sel, _ := m.peekSelectedPathsAndBytes()
		if len(sel) == 0 && len(m.peekRows) > 0 && m.peekCur < len(m.peekRows) {
			sel = []string{m.peekRows[m.peekCur].Path}
		}
		if m.peekIsTorrent && key == "s" {
			targets := m.nyaaPeekTargets(sel)
			return m, m.openStreamModal(targets, false)
		}
		if len(sel) > 0 {
			if m.selected == nil {
				m.selected = make(map[string]bool)
			}
			for _, p := range sel {
				if m.peekIsTorrent {
					t := paths.FormatNyaaTarget(m.nyaaPeekSource, p)
					m.cacheNyaaTitle(t, m.peekName+" › "+p)
					m.selected[t] = true
				} else {
					m.selected[paths.FormatRemotePartialTarget(m.peekTarget, p)] = true
				}
			}
			m.peekSelected = make(map[string]bool)
			if m.peekIsTorrent {
				m.setToast(fmt.Sprintf("+%d item(ns) %s na seleção (total: %d)", len(sel), torrentSiteName(m.nyaaPeekSource), len(m.selected)), false)
			} else {
				m.setToast(fmt.Sprintf("+%d item(ns) remotos na seleção (total: %d)", len(sel), len(m.selected)), false)
			}
		}
	case "d", "R":
		if m.peekIsTorrent {
			var sel []string
			if key == "d" {
				sel, _ = m.peekSelectedPathsAndBytes()
				if len(sel) == 0 && len(m.peekRows) > 0 && m.peekCur < len(m.peekRows) {
					sel = []string{m.peekRows[m.peekCur].Path}
				}
			}
			return m, m.openDownloadModal(m.nyaaPeekTargets(sel))
		}
		if key == "R" && m.peekIndex != nil {
			m.openRemoteRestoreModal(m.peekTarget, m.peekName, m.peekSize, m.peekIndex, nil, true)
		}
	case "r":
		if m.peekIndex == nil {
			return m, nil
		}
		sel, _ := m.peekSelectedPathsAndBytes()
		if len(sel) == 0 && len(m.peekRows) > 0 && m.peekCur < len(m.peekRows) {
			// Restore the currently focused folder or file directly!
			sel = []string{m.peekRows[m.peekCur].Path}
		}
		if m.peekIsTorrent {
			return m, m.openDownloadModal(m.nyaaPeekTargets(sel))
		}
		m.openRemoteRestoreModal(m.peekTarget, m.peekName, m.peekSize, m.peekIndex, sel, true)
	}
	return m, nil
}

func (m *Model) nyaaPeekTargets(sel []string) []string {
	if len(sel) == 0 {
		t := paths.FormatNyaaTarget(m.nyaaPeekSource, "")
		m.cacheNyaaTitle(t, m.peekName)
		return []string{t}
	}
	out := make([]string, 0, len(sel))
	for _, p := range sel {
		t := paths.FormatNyaaTarget(m.nyaaPeekSource, p)
		m.cacheNyaaTitle(t, m.peekName+" › "+p)
		out = append(out, t)
	}
	return out
}

func (m *Model) handleRemoteRestoreModalKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	key := msg.String()
	httpIdx, coversIdx, ostIdx, partialIdx, maxField := m.restoreExtraFocusIndices()

	toggleFocused := func() bool {
		switch m.restoreFocus {
		case 2:
			m.restoreForce = !m.restoreForce
			return true
		case 3:
			m.restoreReencode = !m.restoreReencode
			_, _, _, _, newMax := m.restoreExtraFocusIndices()
			if m.restoreFocus > newMax {
				m.restoreFocus = newMax
			}
			return true
		case 4:
			m.openSkipCodecsModal(ModalRemoteRestore)
			return true
		case coversIdx:
			m.restoreCovers = !m.restoreCovers
			return true
		case ostIdx:
			m.restoreOST = !m.restoreOST
			return true
		default:
			if httpIdx >= 0 && m.restoreFocus == httpIdx {
				m.restoreHTTPInput = !m.restoreHTTPInput
				return true
			}
			if partialIdx >= 0 && m.restoreFocus == partialIdx {
				m.restorePartial = !m.restorePartial
				return true
			}
		}
		return false
	}

	switch key {
	case "tab", "down":
		m.restoreFocus = (m.restoreFocus + 1) % (maxField + 1)
		m.syncRestoreFocus()
		return m, nil
	case "shift+tab", "up":
		m.restoreFocus = (m.restoreFocus + maxField) % (maxField + 1)
		m.syncRestoreFocus()
		return m, nil
	case " ":
		if toggleFocused() {
			return m, nil
		}
	case "enter":
		if toggleFocused() {
			return m, nil
		}
		dest := m.restoreDest()
		pass := m.effectiveRemotePassword(m.restorePassIn.Value())
		if pass == "" {
			m.setToast("Informe a senha do contêiner .tar.enc", true)
			m.restoreFocus = 1
			m.syncRestoreFocus()
			return m, nil
		}
		m.remotePass = pass
		whatFits, no := m.roomVerdict()
		if no != "" {
			m.setToast(no, true)
			m.restoreFocus = 0
			m.syncRestoreFocus()
			return m, nil
		}

		sel := m.restoreChosen()
		reenc := transfer.ReencodeOptionsFromSettings(m.settings)
		reenc.Enabled = m.restoreReencode
		reenc.DisableSkipSameCodec = !m.restoreSkipSame
		reenc.SkipCodecs = append([]string(nil), m.restoreSkipCodecs...)
		reenc.HTTPInput = m.restoreHTTPInput

		m.startRestoreJob(m.restoreTarget, m.restoreName, m.restoreSize, dest, pass, sel, m.restoreIndex, m.restoreForce, m.restoreCovers, m.restoreOST, reenc, whatFits)

		// Keep the peeked archive open after starting a partial restore so the
		// user can continue browsing or queuing more files without re-peeking!
		if m.restoreFromPeek && len(sel) > 0 && m.peekIndex != nil {
			m.peekSelected = make(map[string]bool)
			m.modal = ModalRemotePeek
			m.setToast(fmt.Sprintf("Restauração parcial iniciada (%d seleção(ões)) · 't' abre 7Trf", len(sel)), false)
			return m, nil
		}
		m.modal = ModalNone
		m.tab = TabTransfers
		return m, nil
	}

	var cmd tea.Cmd
	switch m.restoreFocus {
	case 0:
		m.restoreDestIn, cmd = m.restoreDestIn.Update(msg)
	case 1:
		m.restorePassIn, cmd = m.restorePassIn.Update(msg)
	}
	return m, cmd
}

// --- Views ---

func (m *Model) viewRemoteList(w, h int) string {
	topLines := []string{""}

	curDir := nonEmptyStr(m.remoteDir, m.settings.DefaultRemote)
	shownDir := curDir
	if _, rel, ok := archive.BackupRemoteOf(curDir); ok && m.spread() {
		// The folder is that of every remote.
		shownDir = rel
		if rel == "" {
			shownDir = fmt.Sprintf("Backup em %d remotos", len(m.settings.Remotes()))
		}
	}
	var archCount int
	var totalBytes int64
	for _, e := range m.remoteVis {
		if e.IsArchive {
			archCount++
			totalBytes += e.TotalSize()
		}
	}
	detail := ""
	if archCount > 0 {
		detail = fmt.Sprintf("%d .tar.enc · %s", archCount, transfer.FormatBytes(totalBytes))
	} else if len(m.remoteVis) > 0 {
		detail = nItens(len(m.remoteVis))
	}
	title := truncLeft(glyphArchive+" "+nonEmptyStr(shownDir, "(remoto não configurado)"), max(10, w-ansi.StringWidth(detail)-6))

	switch {
	case m.remoteActionMode == "mkdir":
		m.remotePathIn.Width = max(8, w-14)
		topLines = append(topLines, " "+styleAccent.Render("Nova pasta ")+inputView(m.remotePathIn))
	case m.remoteActionMode == "rename":
		m.remotePathIn.Width = max(8, w-12)
		topLines = append(topLines, " "+styleAccent.Render("Renomear ")+inputView(m.remotePathIn))
	case m.remotePathEdit:
		m.remotePathIn.Width = max(8, w-10)
		topLines = append(topLines, " "+styleAccent.Render("Remoto ")+inputView(m.remotePathIn))
	default:
		if fl, ok := m.filterLine(w, m.filterActive && m.tab == TabRemote, m.remoteFilter); ok {
			topLines = append(topLines, fl)
		}
		if m.remoteWarn != "" && m.remoteErr == "" {
			for _, ln := range wrapped(styleAmber, "⚠ "+m.remoteWarn, max(12, w-2), 3) {
				topLines = append(topLines, " "+ln)
			}
		}
	}

	previewBlock, previewH := m.focusedPreviewBlock(w, h, len(topLines), func() (string, string, string) {
		if len(m.remoteVis) == 0 || m.remoteCur >= len(m.remoteVis) {
			return "", "", ""
		}
		e := m.remoteVis[m.remoteCur]
		tag := "PASTA"
		if e.IsArchive {
			tag = "TAR.ENC · " + containerSize(e)
		} else if !e.IsDir {
			tag = transfer.FormatBytes(e.Size)
		}
		return e.Name, tag, e.RemotePath
	})

	availH := max(2, h-len(topLines)-previewH)
	rowH := 1
	if m.isNarrow() {
		rowH = 2
	}
	visibleRows := max(1, availH/rowH)
	if m.remoteCur < m.remoteOff {
		m.remoteOff = m.remoteCur
	}
	if m.remoteCur >= m.remoteOff+visibleRows {
		m.remoteOff = m.remoteCur - visibleRows + 1
	}
	if maxOff := max(0, len(m.remoteVis)-visibleRows); m.remoteOff > maxOff {
		m.remoteOff = maxOff
	}
	topLines[0] = m.paneHeader(w, title, detail, m.remoteLoading, scrollBadge(m.remoteOff, visibleRows, len(m.remoteVis)))

	var lb listBuf
	switch {
	case m.remoteLoading && len(m.remoteVis) == 0:
		lb.text("", " "+styleCyan.Render(m.spin())+styleMuted.Render(truncW(" Listando arquivos do remoto…", w-4)))
	case m.remoteErr != "":
		lb.text("")
		for _, ln := range strings.Split(wrapWords(glyphErr+" "+m.remoteErr, max(12, w-2)), "\n") {
			lb.text(" " + styleRed.Render(ln))
		}
		lb.text("")
		lb.note(styleDim, "g informar caminho · u tentar de novo · 9 configurar", w)
	case curDir == "":
		lb.text("")
		lb.note(styleAmber, "Nenhum remoto rclone configurado.", w)
		lb.note(styleMuted, "Pressione g para abrir um remoto (ex.: gdrive:Animes)", w)
		lb.note(styleDim, "ou defina 'Remoto nuvem padrão' na aba 9 Config.", w)
	case len(m.remoteVis) == 0:
		lb.text("")
		lb.note(styleMuted, "Nenhum contêiner .tar.enc nesta pasta.", w)
		lb.note(styleDim, "u atualizar · g outro caminho · Bksp subir", w)
	default:
		end := min(len(m.remoteVis), m.remoteOff+visibleRows)
		for i := m.remoteOff; i < end; i++ {
			e := m.remoteVis[i]
			focused := i == m.remoteCur
			icon := m.fileIcon(player.RemoteFile(e.RemotePath, e.Size))
			meta := transfer.FormatBytes(e.Size)
			if e.IsDir {
				icon, meta = glyphDir, ""
			} else if e.IsArchive {
				icon = glyphArchive
				if !e.ModTime.IsZero() && !m.isNarrow() {
					meta = containerSize(e) + " · " + containerModTime(e).Local().Format("02/01")
				} else {
					meta = "ENC · " + containerSize(e)
				}
			}
			if tag := remoteTag(e); tag != "" {
				meta = strings.TrimSuffix(tag+" · "+meta, " · ")
			}
			checked := e.IsArchive && m.selected[paths.FormatRemotePartialTarget(e.RemotePath, "")]
			lb.add(i, renderListItem(w, m.isNarrow(), focused, checked, icon, e.Name, meta)...)
		}
	}
	m.recordList(len(topLines), w, availH, &lb)
	return composePane(w, h, topLines, lb.lines, previewBlock)
}

func (m *Model) viewRemotePeekModal(w, h, boxW, innerW int) string {
	var lines []string
	focusLine := -1

	if m.peekNeedPass {
		lines = append(lines, styleCyan.Render("Arquivo: "+m.peekName))
		if m.peekSize > 0 {
			lines = append(lines, styleMuted.Render("Tamanho: "+transfer.FormatBytes(m.peekSize)))
		}
		lines = append(lines, "", styleAccent.Render("› Senha do contêiner .tar.enc:"))
		m.peekPassIn.Width = max(12, innerW-3)
		lines = append(lines, inputView(m.peekPassIn))
		focusLine = len(lines) - 1
		if m.peekErr != "" {
			lines = append(lines, styleRed.Render(m.peekErr))
		}
		return m.renderScrollableModal(w, h, boxW, "Espiar Contêiner Remoto", lines, "[Enter] Abrir índice · [Esc] Fechar", focusLine)
	}

	if m.peekLoading {
		elapsedStr := ""
		if !m.peekStartedAt.IsZero() {
			elapsedStr = " · " + transfer.FormatElapsed(time.Since(m.peekStartedAt))
		}
		if m.peekIsTorrent {
			lines = append(lines,
				styleCyan.Render("Carregando arquivos do torrent…"+elapsedStr),
				styleMuted.Render(m.peekName),
				styleDim.Render("Baixando .torrent ou metadados DHT/magnet."),
			)
			return m.renderScrollableModal(w, h, boxW, torrentSiteName(m.nyaaPeekSource)+" — Arquivos", lines, "[Esc] Cancelar", -1)
		}
		progLine := "Conectando ao remoto (acesso aleatório AES-CBC)…" + elapsedStr
		if m.peekDiscovered != nil {
			if n := m.peekDiscovered.Load(); n > 0 {
				progLine = fmt.Sprintf("Lendo índice: %d arquivo(s) descoberto(s)…%s", n, elapsedStr)
			}
		}
		lines = append(lines,
			styleCyan.Render(progLine),
			styleMuted.Render(m.peekName),
			styleDim.Render("Apenas cabeçalhos tar são lidos (~8 KiB/arq)."),
		)
		return m.renderScrollableModal(w, h, boxW, "Espiar Contêiner", lines, "[Esc] Cancelar", -1)
	}

	if m.peekErr != "" {
		for _, ln := range strings.Split(wrapHard("Erro: "+m.peekErr, innerW), "\n") {
			lines = append(lines, styleRed.Render(ln))
		}
		if m.peekIsTorrent {
			return m.renderScrollableModal(w, h, boxW, torrentSiteName(m.nyaaPeekSource)+" — Arquivos", lines, "[u] Tentar de novo · [Esc] Fechar", -1)
		}
		lines = append(lines, "", styleDim.Render("Pressione 'p' para informar outra senha."))
		return m.renderScrollableModal(w, h, boxW, "Espiar Contêiner", lines, "[p] Outra senha · [Esc] Fechar", -1)
	}

	if m.peekIndex == nil {
		return m.renderScrollableModal(w, h, boxW, "Espiar Contêiner", []string{styleMuted.Render("Sem dados.")}, "[Esc] Fechar", -1)
	}

	selPaths, selBytes := m.peekSelectedPathsAndBytes()
	summary := fmt.Sprintf("%d arq · %s", m.peekIndex.TotalFiles, transfer.FormatBytes(m.peekIndex.TotalBytes))
	if len(selPaths) > 0 {
		summary += fmt.Sprintf(" · %d sel (%s)", len(selPaths), transfer.FormatBytes(selBytes))
	}
	if len(m.peekName) > max(10, innerW-10) {
		for ni, nl := range strings.Split(wrapHard(m.peekName, innerW), "\n") {
			if ni >= 3 {
				break
			}
			lines = append(lines, styleRowNormal.Render(nl))
		}
	}
	lines = append(lines, styleCyan.Render(summary))
	for _, w := range m.peekIndex.Warnings {
		lines = append(lines, wrapped(styleAmber, "⚠ "+w, innerW, 3)...)
	}
	if m.peekCurDir != "" {
		lines = append(lines, styleDim.Render("◂ "+truncLeft("/"+m.peekCurDir, max(8, innerW-2))))
	}

	if m.peekFilterMode {
		m.peekFilterIn.Width = max(12, innerW-9)
		lines = append(lines, styleAccent.Render("Filtro: ")+inputView(m.peekFilterIn))
		focusLine = len(lines) - 1
	} else if m.peekFilter != "" {
		lines = append(lines, styleAmber.Render("Filtro: "+m.peekFilter+" (Esc limpa)"))
	}

	if len(m.peekRows) == 0 {
		emptyMsg := "Pasta vazia."
		if m.peekFilter != "" {
			emptyMsg = "Nenhum arquivo corresponde ao filtro."
		}
		lines = append(lines, "", styleMuted.Render(emptyMsg))
	} else {
		for i, row := range m.peekRows {
			focused := !m.peekFilterMode && i == m.peekCur
			mark := "○"
			markSt := styleDim.Render("○")
			if row.IsDir {
				sc, tc := m.peekDirState(row.Path)
				if tc > 0 && sc == tc {
					mark = "●"
					markSt = styleGreen.Render("●")
				} else if sc > 0 {
					mark = "◐"
					markSt = styleAmber.Render("◐")
				}
			} else if m.peekSelected[row.Path] {
				mark = "●"
				markSt = styleGreen.Render("●")
			}

			sizeStr := transfer.FormatBytes(row.Size)
			name, seen := strings.TrimSpace(row.Label), ""
			if !row.IsDir && m.watch.Watched(m.peekFile(row.Path, row.Size)) {
				seen = glyphOK + " "
			}
			var text string
			if row.IsDir {
				text = fmt.Sprintf("▸ %s (%d·%s)", row.Label, row.FileCount, sizeStr)
			} else {
				nameMax := max(8, innerW-len(sizeStr)-7-ansi.StringWidth(seen))
				text = fmt.Sprintf("%s · %s", truncW(name, nameMax), sizeStr)
			}

			if focused {
				focusLine = len(lines)
				fullText := mark + " "
				if row.IsDir {
					fullText += fmt.Sprintf("▸ %s (%d·%s)", name, row.FileCount, sizeStr)
				} else {
					fullText += fmt.Sprintf("%s%s · %s", seen, name, sizeStr)
				}
				rowW := max(10, innerW-2)
				for _, wl := range strings.Split(wrapHard(fullText, rowW), "\n") {
					lines = append(lines, styleAccent.Render("┃ ")+styleRowFocused.Width(rowW).Render(wl))
				}
				if row.Path != "" && row.Path != row.Label && len(row.Path) > len(row.Label)+2 {
					for pi, pl := range strings.Split(wrapHard(row.Path, rowW-2), "\n") {
						if pi >= 2 {
							break
						}
						lines = append(lines, styleAccent.Render("┃ ")+styleRowFocusedMuted.Width(rowW).Render("  "+pl))
					}
				}
			} else if row.IsDir {
				lines = append(lines, "  "+markSt+" "+styleCyan.Render(truncW(text, max(8, innerW-4))))
			} else {
				lines = append(lines, "  "+markSt+" "+styleGreen.Render(seen)+styleRowNormal.Render(truncW(text, max(8, innerW-4-ansi.StringWidth(seen)))))
			}
		}
	}

	hint := "Ent:Abr P:▶ b:Visto i:Insp +/s:Sel r:Rst R:Td Esc"
	titlePrefix := "Espiar: "
	if m.peekIsTorrent {
		hint = "Ent/d:Bax P:▶ b:Visto Esp:Mc +:Sel s:Str /:Fl Esc"
		titlePrefix = torrentSiteName(m.nyaaPeekSource) + ": "
		if innerW < 46 {
			hint = "Ent/d P:▶ b:✓ +:Sel s Esc"
		}
	} else if innerW < 46 {
		hint = "Ent P:▶ b:✓ i +/s r:Rst Esc"
	}
	if innerW >= 56 {
		if m.inPeek() {
			hint = strings.TrimSuffix(hint, "Esc") + "V:Capa Esc"
		}
		hint = strings.TrimSuffix(hint, "Esc") + "M:Mux Esc"
	}
	return m.renderListModal(w, h, boxW, titlePrefix+truncW(m.peekName, max(10, innerW-10)), lines, hint,
		inView{head: m.peekCard(h, innerW), first: focusLine, last: focusLine})
}

func (m *Model) viewRemoteRestoreModal(w, h, boxW, innerW int) string {
	m.restoreDestIn.Width = max(14, innerW-3)
	m.restorePassIn.Width = max(14, innerW-3)

	lbl := func(idx int, text string) string {
		if m.restoreFocus == idx {
			return styleAccent.Render("› " + text)
		}
		return styleMuted.Render("  " + text)
	}

	var lines []string
	focusLine := 0

	for ci, ln := range strings.Split(wrapHard("Contêiner: "+m.restoreName, innerW), "\n") {
		if ci >= 3 {
			break
		}
		lines = append(lines, styleCyan.Render(ln))
	}
	if m.restorePartial && len(m.restoreSelect) > 0 {
		var selBytes int64
		if m.restoreIndex != nil {
			for _, e := range archive.FilterEntries(m.restoreIndex.Entries, m.restoreSelect) {
				selBytes += e.Size
			}
		}
		modeInfo := fmt.Sprintf("Modo: PARCIAL (%d seleção(ões)", len(m.restoreSelect))
		if selBytes > 0 {
			modeInfo += " · " + transfer.FormatBytes(selBytes)
		}
		modeInfo += ")"
		lines = append(lines, styleGreen.Render(modeInfo))
	} else {
		sz := ""
		if idx := m.restoreIndex; idx != nil {
			sz = " (" + transfer.FormatBytes(idx.TotalCipherSize()) + ")"
		} else if m.restoreTotal > 0 {
			sz = " (" + transfer.FormatBytes(m.restoreTotal) + ")"
		}
		lines = append(lines, styleGreen.Render("Modo: COMPLETO"+sz))
	}
	lines = append(lines, m.roomLines(innerW)...)

	if m.restoreFocus == 0 {
		focusLine = len(lines) + 1
	}
	lines = append(lines, lbl(0, "Destino local:"), inputView(m.restoreDestIn))

	if m.restoreFocus == 1 {
		focusLine = len(lines) + 1
	}
	lines = append(lines, lbl(1, "Senha .tar.enc:"), inputView(m.restorePassIn))

	chk := func(b bool) string {
		if b {
			return "[✓]"
		}
		return "[ ]"
	}
	if m.restoreFocus == 2 {
		focusLine = len(lines)
	}
	lines = append(lines, lbl(2, chk(m.restoreForce)+" Refazer já extraídos"))

	ffHint := fmt.Sprintf("%s CRF %d", nonEmptyStr(m.settings.FFmpegCodec, "libx265"), m.settings.FFmpegCRF)
	skipHint := config.FormatSkipSummary(m.restoreSkipSame, m.settings.FFmpegCodec, m.restoreSkipCodecs)

	if m.restoreFocus == 3 {
		focusLine = len(lines)
	}
	lines = append(lines, lbl(3, fmt.Sprintf("%s Re-enc FFmpeg (%s)", chk(m.restoreReencode), ffHint)))

	if m.restoreFocus == 4 {
		focusLine = len(lines)
	}
	lines = append(lines, lbl(4, "Pular: "+skipHint+" (Espaço)"))

	httpIdx, coversIdx, ostIdx, partialIdx, _ := m.restoreExtraFocusIndices()
	if httpIdx >= 0 {
		if m.restoreFocus == httpIdx {
			focusLine = len(lines)
		}
		lines = append(lines, lbl(httpIdx, fmt.Sprintf("%s Entrada HTTP direto (zero .src)", chk(m.restoreHTTPInput))))
	}

	if m.restoreFocus == coversIdx {
		focusLine = len(lines)
	}
	lines = append(lines, lbl(coversIdx, fmt.Sprintf("%s Baixar capa (cover.jpg)", chk(m.restoreCovers))))

	if m.restoreFocus == ostIdx {
		focusLine = len(lines)
	}
	lines = append(lines, lbl(ostIdx, fmt.Sprintf("%s Baixar OST (Anitsu)", chk(m.restoreOST))))

	if partialIdx >= 0 && len(m.restoreSelect) > 0 {
		partChk := fmt.Sprintf("[✓] Restaurar só seleção (%d)", len(m.restoreSelect))
		if !m.restorePartial {
			partChk = "[ ] Restaurar arquivo inteiro"
		}
		if m.restoreFocus == partialIdx {
			focusLine = len(lines)
		}
		lines = append(lines, lbl(partialIdx, partChk))
	}

	return m.renderScrollableModal(w, h, boxW, "Restaurar do Remoto", lines, "[Enter] Iniciar · [Tab] Campo · [Esc] Voltar", focusLine)
}

// handleRemoteListMsg and handleRemotePeekMsg process async messages cleanly.
func (m *Model) handleRemoteListMsg(msg msgRemoteListDone) {
	warning, err := archive.Partial(msg.err)
	if msg.err == nil { // one that lacks a remote is asked again
		m.remoteLists.put(msg.dir, msg.entries, time.Now(), msg.gen)
	}
	if msg.seq != m.remoteSeq {
		return
	}
	m.remoteLoading = false
	m.remoteLoaded = true
	m.remoteAwait = ""
	m.remoteWarn = warning
	if err != nil {
		m.remoteErr = err.Error()
		m.remoteEntries = nil
		m.remoteVis = nil
		m.remoteShown = ""
		m.remotePendingFocus = ""
		return
	}
	m.showRemoteEntries(msg.dir, msg.entries, true)
}

// showRemoteEntries puts dir's entries in the browser. A pending focus moves
// the cursor to its entry; otherwise, when the browser already shows dir (a
// cached listing that a fresh one replaces), the cursor stays on its entry.
// final marks the folder's latest listing, after which no focus stays
// pending.
func (m *Model) showRemoteEntries(dir string, entries []archive.RemoteEntry, final bool) {
	key := remoteDirKey(dir)
	keepName := ""
	if m.remoteShown == key && m.remoteCur >= 0 && m.remoteCur < len(m.remoteVis) {
		keepName = m.remoteVis[m.remoteCur].Name
	}
	m.remoteErr = ""
	m.remoteDir = dir
	m.remoteShown = key
	m.remoteEntries = entries
	m.filterRemoteEntries()
	hasInspectable := false
	for _, e := range entries {
		if !e.IsDir {
			hasInspectable = true
			break
		}
	}
	if hasInspectable {
		archive.PrewarmServeDir(m.ctx, dir, m.settings.RcloneBin, m.settings.RcloneFlags)
	}
	if target := strings.TrimSpace(m.remotePendingFocus); target != "" {
		idx := m.remoteVisIndex(target)
		if idx >= 0 || final {
			m.remotePendingFocus = ""
		}
		if idx >= 0 {
			m.remoteCur = idx
			m.remoteOff = max(0, idx-2)
		}
		return
	}
	if keepName != "" {
		if idx := m.remoteVisIndex(keepName); idx >= 0 {
			m.remoteCur = idx
		}
	}
}

// remoteVisIndex finds a shown entry by name, preferring an exact match.
func (m *Model) remoteVisIndex(name string) int {
	for i, e := range m.remoteVis {
		if e.Name == name {
			return i
		}
	}
	for i, e := range m.remoteVis {
		if strings.EqualFold(e.Name, name) {
			return i
		}
	}
	return -1
}

func (m *Model) handleRemotePeekMsg(msg msgRemotePeekDone) {
	if msg.seq != m.peekSeq {
		return
	}
	if m.peekCancel != nil {
		m.peekCancel()
		m.peekCancel = nil
	}
	m.peekLoading = false
	if msg.err != nil {
		if errors.Is(msg.err, context.Canceled) {
			return
		}
		if errors.Is(msg.err, crypto.ErrInvalidPadding) {
			m.remotePass = ""
			m.peekNeedPass = true
			m.peekErr = "Senha incorreta — digite a senha correta para este arquivo."
			m.peekPassIn.SetValue("")
			m.peekPassIn.Focus()
			return
		}
		m.peekErr = msg.err.Error()
		return
	}
	m.peekErr = ""
	m.peekIndex = msg.index
	if m.peekCache == nil {
		m.peekCache = make(map[string]*archive.ArchiveIndex)
	}
	if msg.index != nil && msg.index.Target != "" {
		m.peekCache[msg.index.Target] = msg.index
	}
	m.peekCurDir = ""
	m.peekPendingFocus = ""
	m.peekCur = 0
	m.rebuildPeekRows()
}

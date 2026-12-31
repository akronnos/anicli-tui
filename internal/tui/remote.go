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
	"anicli-tui/internal/i18n"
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
	FileCount int   // populated for folder headers
	Alike     alike // what its name has in common with those beside it
}

func newRemoteInputs() (pathIn, peekPassIn, peekFilterIn, restDestIn, restPassIn textinput.Model) {
	pathIn = textinput.New()
	pathIn.Placeholder = "gdrive:Animes/Backups"
	pathIn.CharLimit = 256
	pathIn.Prompt = "" // labelled by the pane

	peekPassIn = textinput.New()
	peekPassIn.EchoMode = textinput.EchoPassword
	peekPassIn.EchoCharacter = '•'
	peekPassIn.CharLimit = 256

	peekFilterIn = textinput.New()
	peekFilterIn.CharLimit = 160

	restDestIn = textinput.New()
	restDestIn.CharLimit = 512

	restPassIn = textinput.New()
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
		m.remoteErr = i18n.T("No remote is set (press 'g' or set it in 9 Settings)")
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
	m.peekOf, m.peekFor, m.peekLoose = peekContainer, nil, false
	m.nyaaPeekSource = ""
	m.peekTarget = entry.RemotePath
	m.peekName = entry.Name
	m.peekSize = entry.Size
	m.peekIndex = nil
	m.peekRows = nil
	m.peekSelected = make(map[string]bool)
	m.stopEditTyping()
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
		size += i18n.F(" (%d parts)", n+1)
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
	defer m.markAlike()
	m.countMerged()
	m.peekRows, m.peekWas = nil, nil
	if m.peekIndex == nil {
		return
	}
	for _, e := range m.peekIndex.Entries {
		if e.Was != "" {
			if m.peekWas == nil {
				m.peekWas = make(map[string]string)
			}
			m.peekWas[strings.Trim(e.Path, "/")] = e.Was
		}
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
		m.restorePassIn.Placeholder = i18n.T("(using the session's password)")
	case os.Getenv(config.EnvPasswordVar) != "":
		m.restorePassIn.Placeholder = i18n.F("(using %s)", config.EnvPasswordVar)
	case m.settings.DefaultPassword != "":
		m.restorePassIn.Placeholder = i18n.T("(using the default password)")
	default:
		m.restorePassIn.Placeholder = i18n.T("Password of the .tar.enc")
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
	prefix := i18n.T("↓ Restore ")
	if len(selectPaths) > 0 {
		prefix = i18n.F("↓ Partial (%d) ", len(selectPaths))
	}
	label := prefix + nonEmptyStr(name, lastSeg(target))
	m.enqueueSaved(queue.Job{
		Kind:      queue.Restore,
		Label:     label,
		Targets:   []string{target},
		Name:      name,
		Size:      knownSize,
		DestDir:   destDir,
		Select:    append([]string(nil), selectPaths...),
		Force:     force,
		Covers:    includeCovers,
		OST:       includeOST,
		OSTFormat: m.settings.OSTFormat,
		Reencode:  reenc,
		WhatFits:  whatFits,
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
			toast:     i18n.F("Remote folder created: %s", cleanRel),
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
			return msgRemoteFsOpDone{err: i18n.Error("invalid new name")}
		}
		err := archive.RenameRemote(ctx, srcRemote, dst, bin, flags)
		return msgRemoteFsOpDone{
			dir:       parentDir,
			focusName: cleanNew,
			toast:     i18n.F("Renamed on the remote: %s", cleanNew),
			err:       err,
		}
	}
}

func (m *Model) handleRemoteFsOpMsg(msg msgRemoteFsOpDone) tea.Cmd {
	if msg.err != nil {
		m.setToast(i18n.F("Remote: %s", msg.err), true)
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
					m.setToast(i18n.T("Creating remote folder..."), false)
					return m, m.cmdMakeRemoteDir(curDir, clean)
				}
			} else if mode == "rename" && srcCtx != "" {
				m.setToast(i18n.T("Renaming on the remote..."), false)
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
			m.remotePathIn.Placeholder = i18n.T("New remote folder (e.g. Letra N)")
			m.remotePathIn.SetValue("")
			m.remotePathIn.Focus()
		} else {
			m.setToast(i18n.T("Set the default remote in 9 Settings or press 'g'"), true)
		}
		return m, nil
	case "R":
		if len(m.remoteVis) > 0 && m.remoteCur < len(m.remoteVis) {
			e := m.remoteVis[m.remoteCur]
			m.remoteActionMode = "rename"
			m.remoteActionCtx = e.RemotePath
			m.remotePathIn.Placeholder = i18n.T("New name")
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
				m.setToast(i18n.T("Go into the folder or select a .tar.enc"), false)
			}
		}
	case "c":
		m.clearSelection()
		m.setToast(i18n.T("Selection cleared"), false)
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
			cmd, _ := m.dispatchTargetAction(key, targets, true, len(m.selected) > 0)
			return m, cmd
		}
	case "f":
		m.filterActive = true
		m.filterInput.Placeholder = i18n.T("Filter remote files...")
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
		m.setToast(i18n.T("Set the default remote in 9 Settings or press 'g'"), true)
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
			m.setToast(i18n.T("Only .tar.enc containers can be inspected"), true)
		}
	case "p":
		if len(m.remoteVis) > 0 && m.remoteCur < len(m.remoteVis) {
			entry := m.remoteVis[m.remoteCur]
			if entry.IsArchive {
				return m, m.openRemotePeekModal(entry)
			}
			m.setToast(i18n.T("Select a .tar.enc file to peek into"), true)
		}
	case "i":
		if len(m.remoteVis) > 0 && m.remoteCur < len(m.remoteVis) {
			entry := m.remoteVis[m.remoteCur]
			if entry.IsArchive {
				if m.effectiveRemotePassword("") == "" {
					cmd := m.openRemotePeekModal(entry)
					m.setToast(i18n.T("Give the password of the .tar.enc to inspect"), false)
					return m, cmd
				}
				return m, m.openInspectModal(paths.FormatRemotePartialTarget(entry.RemotePath, ""))
			}
			if !entry.IsDir {
				return m, m.openInspectPlainRemoteModal(ModalNone, entry.RemotePath, entry.Size)
			}
			m.setToast(i18n.T("Go into the folder and choose a .tar.enc or video"), true)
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
			m.setToast(i18n.T("Select a .tar.enc file to restore"), true)
		}
	case "esc":
		if m.remoteFilter != "" {
			m.remoteFilter = ""
			m.filterRemoteEntries()
		}
	}
	return m, nil
}

// leavePeek closes the window with the contents, and stops what is read for it.
func (m *Model) leavePeek() {
	if m.peekCancel != nil {
		m.peekCancel()
		m.peekCancel = nil
	}
	m.peekLoading = false
	m.stopRightNames()
	m.goBack()
}

func (m *Model) handleRemotePeekModalKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	key := msg.String()

	if m.edit.typing {
		return m.handleEditKey(msg)
	}
	if m.peekNeedPass {
		switch key {
		case "esc":
			m.modal = ModalNone
			return m, nil
		case "enter":
			pass := m.peekPassIn.Value()
			if pass == "" {
				m.peekErr = i18n.T("Give the password to open the index")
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
		m.leavePeek()
		return m, nil
	case "t":
		m.stopRightNames()
		m.modal = ModalNone
		m.tab = TabTransfers
		return m, nil
	case "u":
		switch m.peekOf {
		case peekTorrent:
			return m, m.startNyaaPeek(m.nyaaPeekSource, m.peekName, m.peekSize)
		case peekFolder:
			return m, m.startFolderPeek(m.ctx, m.peekName, m.peekFolder.Targets("")) // not what the comparison was told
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
		if m.peekOf != peekContainer {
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
	case "m":
		m.openPeekMove()
	case "x":
		m.deleteInPeek()
	case "N":
		return m, m.findRightNames()
	case "Z":
		m.undoInPeek()
	case "J":
		if !m.editing() {
			break
		}
		if len(m.peekIndex.Parts) == 0 {
			m.setToast(i18n.F("%s is a single file already", m.peekName), false)
			break
		}
		return m, m.openMoveOf([]string{m.peekTarget}, true)
	case "i":
		if m.peekIndex != nil && len(m.peekRows) > 0 && m.peekCur < len(m.peekRows) {
			row := m.peekRows[m.peekCur]
			target := m.peekTargetOf(row.Path)
			if kind, at, _, _ := player.Locate(target); kind == player.SourceRclone {
				if row.IsDir {
					m.setToast(i18n.T("Go into the folder and choose a .tar.enc or video"), true)
					return m, nil
				}
				return m, m.openInspectPlainRemoteModal(ModalRemotePeek, at, row.Size)
			}
			return m, m.openInspectModalFrom(ModalRemotePeek, target)
		}
	case "I":
		if m.peekIndex != nil && len(m.peekRows) > 0 && m.peekCur < len(m.peekRows) {
			row := m.peekRows[m.peekCur]
			kind := i18n.T("File")
			if row.IsDir {
				kind = i18n.F("Folder (%s)", nItens(row.FileCount))
			}
			m.openFullDetailsModal(i18n.T("Item in focus (Peek)"), []string{
				i18n.T("Target:"), m.peekName,
				"", i18n.F("Item (%s):", kind), row.Label,
				"", i18n.T("Full path:"), row.Path,
				"", i18n.T("Size:"), transfer.FormatBytes(row.Size),
			})
		} else if m.peekName != "" {
			m.openFullDetailsModal(i18n.T("Target (Peek)"), []string{i18n.T("Target:"), m.peekName, "", i18n.T("Source:"), m.peekTarget})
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
		if m.peekLoose {
			m.tellLoose()
			return m, nil
		}
		sel, _ := m.peekSelectedPathsAndBytes()
		if len(sel) == 0 && len(m.peekRows) > 0 && m.peekCur < len(m.peekRows) {
			sel = []string{m.peekRows[m.peekCur].Path}
		}
		if m.peekOf != peekContainer {
			return m, m.openDownloadModal(m.peekTargets(sel))
		}
		m.openRemoteRestoreModal(m.peekTarget, m.peekName, m.peekSize, m.peekIndex, sel, true)
	case "+", "s":
		if m.peekIndex == nil {
			return m, nil
		}
		if m.peekLoose {
			m.tellLoose()
			return m, nil
		}
		sel, _ := m.peekSelectedPathsAndBytes()
		if len(sel) == 0 && len(m.peekRows) > 0 && m.peekCur < len(m.peekRows) {
			sel = []string{m.peekRows[m.peekCur].Path}
		}
		if m.peekOf != peekContainer && key == "s" {
			return m, m.openStreamModal(m.peekTargets(sel), false)
		}
		if len(sel) > 0 {
			if m.selected == nil {
				m.selected = make(map[string]bool)
			}
			targets := m.peekTargets(sel)
			for _, t := range targets {
				m.selected[t] = true
			}
			m.peekSelected = make(map[string]bool)
			switch m.peekOf {
			case peekTorrent:
				m.setToast(i18n.F("+%d %s item(s) in the selection (total: %d)", len(sel), torrentSiteName(m.nyaaPeekSource), len(m.selected)), false)
			case peekFolder:
				m.setToast(i18n.F("+%d item(s) in the selection (total: %d)", len(targets), len(m.selected)), false)
			default:
				m.setToast(i18n.F("+%d remote item(s) in the selection (total: %d)", len(sel), len(m.selected)), false)
			}
		}
	case "d", "R":
		if m.peekLoose {
			m.tellLoose()
			return m, nil
		}
		if m.peekOf != peekContainer {
			var sel []string
			if key == "d" {
				sel, _ = m.peekSelectedPathsAndBytes()
				if len(sel) == 0 && len(m.peekRows) > 0 && m.peekCur < len(m.peekRows) {
					sel = []string{m.peekRows[m.peekCur].Path}
				}
			}
			return m, m.openDownloadModal(m.peekTargets(sel))
		}
		if key == "R" && m.peekIndex != nil {
			m.openRemoteRestoreModal(m.peekTarget, m.peekName, m.peekSize, m.peekIndex, nil, true)
		}
	case "r":
		if m.peekIndex == nil {
			return m, nil
		}
		if m.peekLoose {
			m.tellLoose()
			return m, nil
		}
		sel, _ := m.peekSelectedPathsAndBytes()
		if len(sel) == 0 && len(m.peekRows) > 0 && m.peekCur < len(m.peekRows) {
			// Restore the currently focused folder or file directly!
			sel = []string{m.peekRows[m.peekCur].Path}
		}
		if m.peekOf != peekContainer {
			return m, m.openDownloadModal(m.peekTargets(sel))
		}
		m.openRemoteRestoreModal(m.peekTarget, m.peekName, m.peekSize, m.peekIndex, sel, true)
	}
	return m, nil
}

// peekKeys says what can be done with what a container or a torrent has.
func (m *Model) peekKeys() [][2]string {
	if m.peekNeedPass || m.peekLoading || m.peekErr != "" || m.peekIndex == nil {
		return nil
	}
	var out [][2]string
	add := func(key, what string) { out = append(out, [2]string{key, what}) }
	row, some := m.focusedPeekRow()
	switch {
	case !some:
	case row.IsDir:
		add("Enter", i18n.T("opens the folder"))
	case m.peekLoose:
	case m.peekOf != peekContainer:
		add("Enter", i18n.T("downloads"))
	default:
		add("Enter", i18n.T("restores"))
	}
	add("P", i18n.T("watches")) // all of it, with none in focus
	if some {
		add(i18n.T("Space"), i18n.T("marks"))
	}
	if m.peekLoose {
		// neither downloaded nor sent
	} else if m.peekOf != peekContainer {
		if some {
			add("d", i18n.T("downloads what is marked, or in focus"))
			add("s", i18n.T("sends what is marked, or in focus"))
		}
		add("R", i18n.T("downloads all of it"))
	} else {
		if some {
			add("r", i18n.T("restores what is marked, or in focus"))
		}
		add("R", i18n.T("restores all of it"))
	}
	if some {
		switch {
		case m.peekLoose:
		case m.peekOf != peekContainer:
			add("+", i18n.T("adds it to the selection"))
		default:
			add("+/s", i18n.T("adds it to the selection"))
		}
		add("b", i18n.T("marks as watched"))
		add("i", i18n.T("inspects the video"))
	}
	if m.canEdit() {
		if some {
			add("m", i18n.T("moves or renames what is marked, or in focus"))
			add("x", i18n.T("deletes what is marked, or in focus"))
		}
		if m.edit.merged > 0 {
			add("N", i18n.T("gives merged files the names of today"))
		}
		if m.peekIndex.Changes() > 0 {
			add("Z", i18n.T("undoes the last change"))
		}
		if len(m.peekIndex.Parts) > 0 {
			add("J", i18n.T("joins it into a single file"))
		}
	}
	add("/", i18n.T("filters by name"))
	if m.inPeek() {
		add("V", i18n.T("shows the cover"))
	}
	add("I", i18n.T("shows the whole name"))
	add("M", i18n.T("takes it to a merge"))
	if some {
		add("a", i18n.T("marks them all"))
	}
	if len(m.peekSelected) > 0 {
		add("c", i18n.T("takes the marks off"))
	}
	if m.peekCurDir != "" && (some || m.peekFilter == "") {
		add("Bksp", i18n.T("goes up a folder"))
	}
	if m.peekOf == peekContainer {
		add("p", i18n.T("asks for another password"))
	}
	add("u", i18n.T("reads again"))
	add("t", i18n.T("shows the transfers"))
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
			m.setToast(i18n.T("Give the password of the .tar.enc container"), true)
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
			m.setToast(i18n.F("Partial restore started (%d selected) · 't' opens 7Trf", len(sel)), false)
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
			shownDir = i18n.F("Backup on %d remotes", len(m.settings.Remotes()))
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
	title := truncLeft(glyphArchive+" "+nonEmptyStr(shownDir, i18n.T("(no remote is set)")), max(10, w-ansi.StringWidth(detail)-6))

	switch {
	case m.remoteActionMode == "mkdir":
		m.remotePathIn.Width = max(8, w-14)
		topLines = append(topLines, " "+styleAccent.Render(i18n.T("New folder "))+inputView(m.remotePathIn))
	case m.remoteActionMode == "rename":
		m.remotePathIn.Width = max(8, w-12)
		topLines = append(topLines, " "+styleAccent.Render(i18n.T("Rename "))+inputView(m.remotePathIn))
	case m.remotePathEdit:
		m.remotePathIn.Width = max(8, w-10)
		topLines = append(topLines, " "+styleAccent.Render(i18n.T("Remote "))+inputView(m.remotePathIn))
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
		tag := i18n.T("FOLDER")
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
		lb.text("", " "+styleCyan.Render(m.spin())+styleMuted.Render(truncW(i18n.T(" Listing the files of the remote…"), w-4)))
	case m.remoteErr != "":
		lb.text("")
		for _, ln := range strings.Split(wrapWords(glyphErr+" "+m.remoteErr, max(12, w-2)), "\n") {
			lb.text(" " + styleRed.Render(ln))
		}
		lb.text("")
		lb.note(styleDim, i18n.T("g give a path · u try again · 9 settings"), w)
	case curDir == "":
		lb.text("")
		lb.note(styleAmber, i18n.T("No rclone remote is set."), w)
		lb.note(styleMuted, i18n.T("Press g to open a remote (e.g. gdrive:Animes)"), w)
		lb.note(styleDim, i18n.T("or set 'Default cloud remote' in tab 9 Settings."), w)
	case len(m.remoteVis) == 0:
		lb.text("")
		lb.note(styleMuted, i18n.T("No .tar.enc container in this folder."), w)
		lb.note(styleDim, i18n.T("u list again · g another path · Bksp up"), w)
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
					meta = containerSize(e) + " · " + containerModTime(e).Local().Format(i18n.T("Jan 2"))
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
	if m.edit.typing {
		return m.viewPeekMove(w, h, boxW, innerW)
	}
	var lines []string
	focusLine, lastLine := -1, -1 // of the row in focus

	if m.peekNeedPass {
		lines = append(lines, styleCyan.Render(i18n.F("File: %s", m.peekName)))
		if m.peekSize > 0 {
			lines = append(lines, styleMuted.Render(i18n.F("Size: %s", transfer.FormatBytes(m.peekSize))))
		}
		lines = append(lines, "", styleAccent.Render(i18n.T("› Password of the .tar.enc container:")))
		m.peekPassIn.Width = max(12, innerW-3)
		lines = append(lines, inputView(m.peekPassIn))
		focusLine = len(lines) - 1
		if m.peekErr != "" {
			lines = append(lines, styleRed.Render(m.peekErr))
		}
		return m.renderScrollableModal(w, h, boxW, i18n.T("Peek into Remote Container"), lines, i18n.T("[Enter] Open the index · [Esc] Close"), focusLine)
	}

	if m.peekLoading {
		elapsedStr := ""
		if !m.peekStartedAt.IsZero() {
			elapsedStr = " · " + transfer.FormatElapsed(time.Since(m.peekStartedAt))
		}
		switch m.peekOf {
		case peekTorrent:
			lines = append(lines,
				styleCyan.Render(i18n.F("Loading the files of the torrent…%s", elapsedStr)),
				styleMuted.Render(m.peekName),
				styleDim.Render(i18n.T("Downloading the .torrent or the DHT/magnet metadata.")),
			)
		case peekFolder:
			lines = append(lines, styleCyan.Render(i18n.F("Listing the files…%s", elapsedStr)), styleMuted.Render(m.peekName))
		}
		if m.peekOf != peekContainer {
			return m.renderScrollableModal(w, h, boxW, i18n.F("%s — Files", m.peekPlace()), lines, i18n.T("[Esc] Cancel"), -1)
		}
		progLine := i18n.F("Connecting to the remote (AES-CBC random access)…%s", elapsedStr)
		if m.peekDiscovered != nil {
			if n := m.peekDiscovered.Load(); n > 0 {
				progLine = i18n.F("Reading the index: %d file(s) found…%s", n, elapsedStr)
			}
		}
		lines = append(lines,
			styleCyan.Render(progLine),
			styleMuted.Render(m.peekName),
			styleDim.Render(i18n.T("Only tar headers are read (~8 KiB/file).")),
		)
		return m.renderScrollableModal(w, h, boxW, i18n.T("Peek into Container"), lines, i18n.T("[Esc] Cancel"), -1)
	}

	if m.peekErr != "" {
		for _, ln := range strings.Split(wrapWords(i18n.F("Error: %s", m.peekErr), innerW), "\n") {
			lines = append(lines, styleRed.Render(ln))
		}
		if m.peekOf != peekContainer {
			return m.renderScrollableModal(w, h, boxW, i18n.F("%s — Files", m.peekPlace()), lines, i18n.T("[u] Try again · [Esc] Close"), -1)
		}
		lines = append(lines, "", styleDim.Render(i18n.T("Press 'p' to give another password.")))
		return m.renderScrollableModal(w, h, boxW, i18n.T("Peek into Container"), lines, i18n.T("[p] Another password · [Esc] Close"), -1)
	}

	if m.peekIndex == nil {
		return m.renderScrollableModal(w, h, boxW, i18n.T("Peek into Container"), []string{styleMuted.Render(i18n.T("No data."))}, i18n.T("[Esc] Close"), -1)
	}

	selPaths, selBytes := m.peekSelectedPathsAndBytes()
	summary := i18n.F("%d files · %s", m.peekIndex.TotalFiles, transfer.FormatBytes(m.peekIndex.TotalBytes))
	if len(selPaths) > 0 {
		summary += fmt.Sprintf(" · %d sel (%s)", len(selPaths), transfer.FormatBytes(selBytes))
	}
	if len(m.peekName) > max(10, innerW-10) || m.peekOf == peekFolder && ansi.StringWidth(m.peekPlace()+": "+m.peekName) > innerW-4 {
		for _, nl := range capLines(wrapName(m.peekName, innerW), 3, innerW) {
			lines = append(lines, styleRowNormal.Render(nl))
		}
	}
	lines = append(lines, styleCyan.Render(summary))
	for _, w := range m.peekIndex.Warnings {
		lines = append(lines, wrapped(styleAmber, "⚠ "+w, innerW, 3)...)
	}
	lines = append(lines, m.editLines(innerW)...)
	if m.peekCurDir != "" && strings.TrimSpace(m.peekFilter) == "" { // a filter looks everywhere
		for _, dl := range folderLines(m.peekCurDir, innerW) {
			lines = append(lines, tapRow(rowBack, "")+styleDim.Render(dl))
		}
	}

	if m.peekFilterMode {
		m.peekFilterIn.Width = max(12, innerW-9)
		lines = append(lines, rowsEnd+styleAccent.Render(i18n.T("Filter: "))+inputView(m.peekFilterIn))
		focusLine = len(lines) - 1
	} else if m.peekFilter != "" {
		lines = append(lines, rowsEnd+styleAmber.Render(i18n.F("Filter: %s (Esc clears)", m.peekFilter)))
	}

	if len(m.peekRows) == 0 {
		emptyMsg := i18n.T("Empty folder.")
		if m.peekFilter != "" {
			emptyMsg = i18n.T("No file matches the filter.")
		}
		lines = append(lines, rowsEnd, styleMuted.Render(emptyMsg))
	} else {
		for i, row := range m.peekRows {
			focused, tap := !m.peekFilterMode && i == m.peekCur, tapRow(i, "enter")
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
				text = "▸ " + shortFolder(row.Label, fmt.Sprintf(" (%d·%s)", row.FileCount, sizeStr), row.Alike, max(8, innerW-6))
			} else {
				nameMax := max(8, innerW-len(sizeStr)-7-ansi.StringWidth(seen))
				text = fmt.Sprintf("%s · %s", shortName(name, row.Alike, nameMax), sizeStr)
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
				for _, wl := range wrapName(fullText, rowW) {
					lines = append(lines, tap+styleAccent.Render("┃ ")+styleRowFocused.Width(rowW).Render(wl))
				}
				lastLine = len(lines) - 1
			} else if row.IsDir {
				lines = append(lines, tap+"  "+markSt+" "+styleCyan.Render(truncW(text, max(8, innerW-4))))
			} else {
				lines = append(lines, tap+"  "+markSt+" "+styleGreen.Render(seen)+styleRowNormal.Render(truncW(text, max(8, innerW-4-ansi.StringWidth(seen)))))
			}
		}
	}

	hint := i18n.T("Ent:Open P:▶ b:Seen i:Insp +/s:Sel r:Rst R:All Esc")
	titlePrefix := i18n.T("Peek: ")
	if m.peekLoose {
		hint = i18n.T("Ent:Open P:▶ b:Seen i:Insp Spc:Mk /:Fl Esc")
		titlePrefix = m.peekPlace() + ": "
		if innerW < 46 {
			hint = "Ent P:▶ b:✓ i M:Mux Esc"
		}
	} else if m.peekOf != peekContainer {
		hint = i18n.T("Ent/d:Get P:▶ b:Seen Spc:Mk +:Sel s:Str /:Fl Esc")
		titlePrefix = m.peekPlace() + ": "
		if innerW < 46 {
			hint = "Ent/d P:▶ b:✓ +:Sel s Esc"
		}
	} else if innerW < 46 {
		hint = "Ent P:▶ b:✓ i +/s r:Rst Esc"
	}
	if innerW >= 56 {
		if m.inPeek() {
			hint = i18n.F("%sV:Cover Esc", strings.TrimSuffix(hint, "Esc"))
		}
		hint = strings.TrimSuffix(hint, "Esc") + "M:Mux Esc"
		if m.canEdit() {
			hint = i18n.F("%sm:Move x:Del Esc", strings.TrimSuffix(hint, "Esc"))
		}
	}
	title := titlePrefix + truncW(m.peekName, max(10, innerW-10))
	if m.peekOf == peekFolder && ansi.StringWidth(titlePrefix+m.peekName) > innerW-4 {
		title = i18n.F("%s — Files", m.peekPlace())
	}
	return m.renderListModal(w, h, boxW, title, lines, hint,
		inView{head: m.peekCard(h, innerW), first: focusLine, last: max(focusLine, lastLine)})
}

func (m *Model) viewRemoteRestoreModal(w, h, boxW, innerW int) string {
	m.restoreDestIn.Width = max(14, innerW-3)
	m.restorePassIn.Width = max(14, innerW-3)

	lbl := func(idx int, text string) string {
		row := tapRow(idx, formKey(idx, 0, 1))
		if m.restoreFocus == idx {
			return row + styleAccent.Render("› "+text)
		}
		return row + styleMuted.Render("  "+text)
	}

	var lines []string
	focusLine := 0

	for _, ln := range capLines(wrapName(i18n.F("Container: %s", m.restoreName), innerW), 3, innerW) {
		lines = append(lines, styleCyan.Render(ln))
	}
	if m.restorePartial && len(m.restoreSelect) > 0 {
		var selBytes int64
		if m.restoreIndex != nil {
			for _, e := range archive.FilterEntries(m.restoreIndex.Entries, m.restoreSelect) {
				selBytes += e.Size
			}
		}
		modeInfo := i18n.F("Mode: PARTIAL (%d selected", len(m.restoreSelect))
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
		lines = append(lines, styleGreen.Render(i18n.F("Mode: FULL%s", sz)))
	}
	lines = append(lines, m.roomLines(innerW)...)

	if m.restoreFocus == 0 {
		focusLine = len(lines) + 1
	}
	lines = append(lines, lbl(0, i18n.T("Local destination:")), inputView(m.restoreDestIn))

	if m.restoreFocus == 1 {
		focusLine = len(lines) + 1
	}
	lines = append(lines, lbl(1, i18n.T(".tar.enc password:")), inputView(m.restorePassIn))

	chk := func(b bool) string {
		if b {
			return "[✓]"
		}
		return "[ ]"
	}
	if m.restoreFocus == 2 {
		focusLine = len(lines)
	}
	lines = append(lines, lbl(2, i18n.F("%s Do extracted ones again", chk(m.restoreForce))))

	ffHint := fmt.Sprintf("%s CRF %d", nonEmptyStr(m.settings.FFmpegCodec, "libx265"), m.settings.FFmpegCRF)
	skipHint := config.FormatSkipSummary(m.restoreSkipSame, m.settings.FFmpegCodec, m.restoreSkipCodecs)

	if m.restoreFocus == 3 {
		focusLine = len(lines)
	}
	lines = append(lines, lbl(3, i18n.F("%s Re-enc FFmpeg (%s)", chk(m.restoreReencode), ffHint)))

	if m.restoreFocus == 4 {
		focusLine = len(lines)
	}
	lines = append(lines, lbl(4, i18n.F("Skip: %s (Space)", skipHint)))

	httpIdx, coversIdx, ostIdx, partialIdx, _ := m.restoreExtraFocusIndices()
	if httpIdx >= 0 {
		if m.restoreFocus == httpIdx {
			focusLine = len(lines)
		}
		lines = append(lines, lbl(httpIdx, i18n.F("%s Direct HTTP input (zero .src)", chk(m.restoreHTTPInput))))
	}

	if m.restoreFocus == coversIdx {
		focusLine = len(lines)
	}
	lines = append(lines, lbl(coversIdx, i18n.F("%s Get cover (cover.jpg)", chk(m.restoreCovers))))

	if m.restoreFocus == ostIdx {
		focusLine = len(lines)
	}
	ost := i18n.F("%s Get OST (Anitsu)", chk(m.restoreOST))
	if format := m.ostFormat(); format != "" {
		ost = i18n.F("%s Get OST in %s (Anitsu)", chk(m.restoreOST), format)
	}
	lines = append(lines, lbl(ostIdx, ost))

	if partialIdx >= 0 && len(m.restoreSelect) > 0 {
		partChk := i18n.F("[✓] Restore only the selection (%d)", len(m.restoreSelect))
		if !m.restorePartial {
			partChk = i18n.T("[ ] Restore the whole file")
		}
		if m.restoreFocus == partialIdx {
			focusLine = len(lines)
		}
		lines = append(lines, lbl(partialIdx, partChk))
	}

	return m.renderScrollableModal(w, h, boxW, i18n.T("Restore from Remote"), lines, i18n.T("[Enter] Start · [Tab] Field · [Esc] Back"), focusLine)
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
			m.peekErr = i18n.T("Wrong password — type the right one for this file.")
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
	m.goInPeek()
}

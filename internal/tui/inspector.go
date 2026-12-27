package tui

import (
	"fmt"
	"strings"

	"anicli-tui/internal/backup"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/mal"
	"anicli-tui/internal/nyaa"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/transfer"
)

// kindForFile labels a file by its type glyph.
func kindForFile(name string) string {
	switch fileIcon(name, false) {
	case glyphVideo:
		return i18n.T("VIDEO")
	case glyphAudio:
		return i18n.T("AUDIO")
	case glyphImage:
		return i18n.T("PICTURE")
	case glyphArchive:
		return i18n.T("CONTAINER")
	case glyphText:
		return i18n.T("TEXT / SUBTITLES")
	}
	return i18n.T("FILE")
}

// mark says how much of the item is in the backup.
func (d *inspectorData) mark(k backup.Mark) {
	if text := markText(k); text != "" {
		d.fields = append(d.fields, [2]string{"Backup", text})
	}
}

// inspectorInfo gathers what the details panel shows for the focused item of
// the current tab, and of its anime if it is one or the folder of one.
func (m *Model) inspectorInfo() inspectorData {
	d := m.focusInfo()
	e, ok := m.focusedEntry()
	if !ok {
		return d
	}
	for _, f := range [][2]string{{i18n.T("Type"), catalog.TypeLabel(e.Type)}, {i18n.T("Studio"), strings.Join(e.Studios, ", ")}, {i18n.T("Genres"), strings.Join(e.GenreLabels(), ", ")}} {
		if f[1] != "" {
			d.fields = append(d.fields, f)
		}
	}
	d.about = m.synopsis(e)
	return d
}

func (m *Model) focusInfo() inspectorData {
	d := inspectorData{progress: -1}
	switch m.tab {
	case TabBrowser:
		if len(m.visFiles) == 0 || m.browserCur >= len(m.visFiles) {
			if m.dirLoading {
				d.title = i18n.T("Loading…")
			}
			return d
		}
		f := m.visFiles[m.browserCur]
		rp := paths.JoinRemote(m.curPath, f.Name)
		d.title = f.Name
		d.path = rp
		switch {
		case f.Name == paths.WorldsubTargetPrefix+"/0:":
			d.title = "World Cloud (worldsub)"
			d.kind, d.kindColor = i18n.T("PUBLIC CLOUD"), colorGreen
			d.note = []string{i18n.T("World Fansub's public catalog — no login. Enter opens it.")}
		case f.IsDirectory:
			d.kind = i18n.T("FOLDER")
			if cs, ok := m.folderSizes[strings.Trim(rp, "/")]; ok && cs.Bytes > 0 {
				d.fields = append(d.fields,
					[2]string{i18n.T("Size"), transfer.FormatBytes(cs.Bytes)},
					[2]string{i18n.T("Files"), i18n.F("%d (%d videos)", cs.Files, cs.Videos)})
			} else {
				d.fields = append(d.fields, [2]string{i18n.T("Size"), i18n.T("z computes it")})
			}
			d.mark(m.folderMark(f.Name))
		default:
			d.kind = kindForFile(f.Name)
			if fileIcon(f.Name, false) == glyphVideo {
				d.kindColor = colorAccent
			}
			d.fields = append(d.fields, [2]string{i18n.T("Size"), transfer.FormatBytes(f.Size)})
		}
		if m.selected[rp] {
			d.fields = append(d.fields, [2]string{i18n.T("Selection"), glyphChecked + " " + i18n.T("marked")})
		}

	case TabSearch:
		if m.searchSource == searchTosho {
			it, ok := m.focusedToshoItem()
			if !ok {
				return d
			}
			d.title = it.Title
			d.kind, d.kindColor = "TORRENT · ANIMETOSHO", colorPink
			if it.SeaDex {
				d.kind, d.kindColor = "TORRENT ★ SEADEX", colorGreen
			}
			d.fields = append(d.fields,
				[2]string{i18n.T("Size"), transfer.FormatBytes(it.SizeBytes)},
				[2]string{"Seeds", fmt.Sprintf("%d · leech %d", it.Seeders, it.Leechers)})
			if it.NumFiles > 0 {
				d.fields = append(d.fields, [2]string{i18n.T("Files"), fmt.Sprintf("%d", it.NumFiles)})
			}
			if it.Origin != "" {
				d.fields = append(d.fields, [2]string{i18n.T("Origin"), it.Origin})
			}
			if !it.Date.IsZero() {
				d.fields = append(d.fields, [2]string{i18n.T("Date"), it.Date.Local().Format("2006-01-02 15:04")})
			}
			if it.AniDBID > 0 {
				d.fields = append(d.fields, [2]string{"AniDB", i18n.F("%d (a: all its releases)", it.AniDBID)})
			}
			d.fields = append(d.fields, [2]string{i18n.T("Destination"), nyaa.ExtractCleanAnimeTitle(it.Title) + "/"})
			if m.selected[toshoItemTarget(it)] {
				d.fields = append(d.fields, [2]string{i18n.T("Selection"), glyphChecked + " " + i18n.T("marked")})
			}
			d.path = it.ViewURL
			return d
		}
		if m.searchSource == searchNyaa {
			if len(m.nyaaItems) == 0 || m.nyaaCur >= len(m.nyaaItems) {
				return d
			}
			it := m.nyaaItems[m.nyaaCur]
			d.title = it.Title
			d.kind, d.kindColor = "TORRENT", colorPink
			if it.Trusted {
				d.kind, d.kindColor = i18n.T("TORRENT ★ TRUSTED"), colorGreen
			} else if it.Remake {
				d.kind, d.kindColor = "TORRENT · REMAKE", colorAmber
			}
			d.fields = append(d.fields,
				[2]string{i18n.T("Size"), it.SizeText},
				[2]string{"Seeds", fmt.Sprintf("%d · leech %d", it.Seeders, it.Leechers)},
				[2]string{i18n.T("Destination"), nyaa.ExtractCleanAnimeTitle(it.Title) + "/"})
			d.path = it.ViewURL
			return d
		}
		if len(m.gSearchHits) == 0 || m.gSearchCur >= len(m.gSearchHits) {
			return d
		}
		h := m.gSearchHits[m.gSearchCur]
		d.title = h.Name
		d.kind = strings.ToUpper(hitKind(h))
		if h.Approx {
			d.kind += i18n.T(" · CLOSE")
			d.kindColor = colorAmber
		}
		if paths.IsWorldsubTarget(h.Path) {
			d.fields = append(d.fields, [2]string{i18n.T("Source##place"), "World Cloud"})
		}
		if h.Year != nil {
			d.fields = append(d.fields, [2]string{i18n.T("Year"), fmt.Sprintf("%d", *h.Year)})
		}
		if h.Score != nil {
			d.fields = append(d.fields, [2]string{i18n.T("Score"), fmt.Sprintf("★ %.2f", *h.Score)})
		}
		if m.malConnected {
			if mit, ok := m.malIndex.Lookup(h.MALID, h.Path); ok {
				d.fields = append(d.fields, [2]string{"MAL", mal.FormatInlineBadge(mit)})
			}
		}
		d.mark(m.hitMark(h))
		if cs, ok := m.folderSizes[strings.Trim(h.Path, "/")]; ok && cs.Bytes > 0 {
			d.fields = append(d.fields, [2]string{i18n.T("Size"), transfer.FormatBytes(cs.Bytes)})
		}
		d.path = h.Path

	case TabCatalog:
		if len(m.catVis) == 0 || m.catCur >= len(m.catVis) {
			return d
		}
		e := m.catVis[m.catCur]
		d.title = e.Title
		d.kind = "ANIME"
		if paths.IsWorldsubTarget(e.Folder()) {
			d.kind, d.kindColor = "ANIME · WORLD CLOUD", colorGreen
		}
		if e.Year != nil {
			d.fields = append(d.fields, [2]string{i18n.T("Year"), fmt.Sprintf("%d", *e.Year)})
		}
		if e.Episodes != nil {
			d.fields = append(d.fields, [2]string{i18n.T("Episodes"), fmt.Sprintf("%d", *e.Episodes)})
		}
		if e.Score != nil {
			d.fields = append(d.fields, [2]string{i18n.T("Score"), fmt.Sprintf("★ %.2f", *e.Score)})
		}
		if m.malConnected {
			if mit, ok := m.malIndex.Lookup(e.MALID, e.Folder()); ok {
				d.fields = append(d.fields, [2]string{"MAL", mal.FormatInlineBadge(mit)})
			}
		}
		d.mark(m.animeMark(e.Folder(), e.MALID, e.Title, e.Year))
		if cs, ok := m.folderSizes[strings.Trim(e.Folder(), "/")]; ok && cs.Bytes > 0 {
			d.fields = append(d.fields, [2]string{i18n.T("Size"), transfer.FormatBytes(cs.Bytes)})
		}
		d.path = e.Folder()

	case TabMAL:
		if !m.malConnected {
			d.title = "MyAnimeList"
			d.kind, d.kindColor = i18n.T("NOT CONNECTED"), colorAmber
			d.note = []string{i18n.T("Enter connects your account, to match your list with Anitsu, show badges and update episodes/scores.")}
			return d
		}
		if len(m.malVis) == 0 || m.malCur >= len(m.malVis) {
			return d
		}
		it := m.malVis[m.malCur]
		d.title = it.Item.Node.Title
		d.kind = strings.ToUpper(mal.StatusLabel(it.Item.ListStatus.Status))
		d.fields = append(d.fields, [2]string{i18n.T("List##stats"), formatMALItemMeta(it)})
		d.mark(m.malMark(it.Item.Node.ID))
		if f := it.AnitsuFolder(); f != "" {
			d.kindColor = colorGreen
			d.path = f
			if it.IsFranchiseMatch() {
				d.note = []string{i18n.T("Found by the folder of the franchise.")}
			}
		} else {
			d.kindColor = colorAmber
			d.note = []string{i18n.F("MAL #%d wasn't found on Anitsu — O searches its title.", it.Item.Node.ID)}
		}

	case TabLists:
		if len(m.savedLists) == 0 || m.listCur >= len(m.savedLists) {
			return d
		}
		l := m.savedLists[m.listCur]
		d.title = l.Name
		d.kind = i18n.T("LIST")
		d.fields = append(d.fields, [2]string{i18n.T("Items"), fmt.Sprintf("%d", l.Count)})
		d.path = l.Path
		for i, it := range m.listPreview {
			if i >= 12 {
				d.note = append(d.note, i18n.F("+%d more…", len(m.listPreview)-i))
				break
			}
			badge, lbl, _ := paths.FormatTargetDisplay(it)
			d.note = append(d.note, fmt.Sprintf("%d. %s %s", i+1, badge, lbl))
		}

	case TabRemote:
		if len(m.remoteVis) == 0 || m.remoteCur >= len(m.remoteVis) {
			if m.remoteErr != "" {
				d.title = i18n.T("Remote not available")
				d.note, d.noteErr = []string{m.remoteErr}, true
			}
			return d
		}
		e := m.remoteVis[m.remoteCur]
		d.title = e.Name
		d.path = e.RemotePath
		switch {
		case e.IsArchive:
			d.kind, d.kindColor = i18n.T(".TAR.ENC CONTAINER"), colorGreen
			d.fields = append(d.fields, [2]string{i18n.T("Size"), containerSize(e)})
			if m.peekCache[e.RemotePath].Describes(e) {
				d.fields = append(d.fields, [2]string{i18n.T("Index"), i18n.T("in the cache (instant peek)")})
			}
		case e.IsDir:
			d.kind = i18n.T("REMOTE FOLDER")
		default:
			d.kind = kindForFile(e.Name)
			d.fields = append(d.fields, [2]string{i18n.T("Size"), transfer.FormatBytes(e.Size)})
		}
		if !e.ModTime.IsZero() {
			d.fields = append(d.fields, [2]string{i18n.T("Modified"), containerModTime(e).Local().Format(i18n.T("2006-01-02 15:04"))})
		}

	case TabLocal:
		if len(m.localVis) == 0 || m.localCur >= len(m.localVis) {
			if m.localErr != "" {
				d.title = i18n.T("Error##stage")
				d.note, d.noteErr = []string{m.localErr}, true
			}
			return d
		}
		e := m.localVis[m.localCur]
		d.title = e.Name
		d.path = e.Path
		if e.IsDir {
			d.kind = i18n.T("LOCAL FOLDER")
		} else {
			d.kind = kindForFile(e.Name)
			d.fields = append(d.fields, [2]string{i18n.T("Size"), transfer.FormatBytes(e.Size)})
		}

	case TabTransfers:
		m.jobsMu.Lock()
		var j *TransferJob
		if m.transfCur >= 0 && m.transfCur < len(m.jobs) {
			j = m.jobs[m.transfCur]
		}
		m.jobsMu.Unlock()
		if j == nil {
			return d
		}
		if j.Kind == jobKindPlay {
			m.playInspectorFields(&d, j)
			return d
		}
		snap := j.Tracker.Snapshot()
		pct, speed := snapshotDisplayProgress(snap)
		isDone := snap.Stage == transfer.StageDone
		isErr := snap.Stage == transfer.StageError
		isPaused := snap.Stage == transfer.StagePaused || snap.Stage == transfer.StageCancelled
		isIdle := snap.Stage == transfer.StageIdle
		d.title = j.Label
		d.kind = strings.ToUpper(compactStageBadge(snap.Stage))
		d.kindColor = stageColor(isDone, isErr, isPaused, isIdle)
		d.progress = pct
		d.progColor = d.kindColor
		d.fields = append(d.fields,
			[2]string{i18n.T("Data"), fmt.Sprintf("%s / %s", transfer.FormatBytes(snap.DoneBytes), transfer.FormatBytes(snap.TotalBytes))},
			[2]string{i18n.T("Files"), fmt.Sprintf("%d / %d", snap.DoneFiles, snap.TotalFiles)},
		)
		if !isDone && !isIdle {
			d.fields = append(d.fields, [2]string{i18n.T("Speed"), speed}, [2]string{"ETA", transfer.FormatDuration(snap.ETA)})
		}
		d.fields = append(d.fields,
			[2]string{i18n.T("Time"), transfer.FormatElapsed(snap.Elapsed)},
			[2]string{i18n.T("Average"), transfer.FormatSpeed(snap.AvgSpeedBPS)},
		)
		if snap.ActiveWorkers > 0 && !isDone {
			d.fields = append(d.fields, [2]string{i18n.T("Connections"), fmt.Sprintf("%d", snap.ActiveWorkers)})
		}
		if snap.CurrentFile != "" && !isDone {
			d.path = snap.CurrentFile
		}
		if snap.Err != nil {
			d.note, d.noteErr = []string{snap.Err.Error()}, true
		} else {
			if snap.Activity != "" && !isDone {
				d.note = append(d.note, snap.Activity)
			}
			if snap.Message != "" && snap.Message != snap.Activity {
				d.note = append(d.note, snap.Message)
			}
			if snap.Caution != "" {
				d.note = append(d.note, "⚠ "+snap.Caution)
			}
			for _, w := range snap.Warnings {
				d.note = append(d.note, "⚠ "+w)
			}
		}

	case TabSettings:
		rows := m.configRows()
		if m.cfgCur >= len(rows) {
			return d
		}
		r := rows[m.cfgCur]
		d.title = r.label
		d.kind = r.key
		d.kindColor = colorDim
		d.fields = append(d.fields, [2]string{i18n.T("Value"), r.value})
		if r.desc != "" {
			d.note = []string{r.desc}
		}
		if r.key == "default_password" {
			d.note = append(d.note, i18n.T("The variable ANICLI_PASSWORD wins over this password."))
		}
	}
	return d
}

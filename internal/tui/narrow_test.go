package tui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"

	"anicli-tui/internal/anitsu/anitsutest"
	"anicli-tui/internal/appsync"
	"anicli-tui/internal/archive"
	"anicli-tui/internal/backup"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/compare"
	"anicli-tui/internal/crypto"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/mal"
	"anicli-tui/internal/mux"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/player"
	"anicli-tui/internal/queue"
	"anicli-tui/internal/transfer"
	"anicli-tui/internal/watch"
)

// cutTexts returns the lines of a view where a text lost its end: they have
// an ellipsis the sources of this package don't write themselves. Paths may
// lose their beginning ("…/Letra A/Show").
func cutTexts(t *testing.T, view string) []string {
	t.Helper()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	if i18n.Lang() == i18n.Portuguese {
		files = append(files, "../i18n/pt.json")
	}
	var src strings.Builder
	for _, f := range files {
		if !strings.HasSuffix(f, "_test.go") {
			b, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			src.Write(b)
		}
	}
	var out []string
	for _, ln := range strings.Split(view, "\n") {
		for i, part := range strings.SplitAfter(ln, "…") {
			before, cut := strings.CutSuffix(part, "…")
			if !cut || i == 0 && strings.Trim(before, " │▌┃") == "" {
				continue
			}
			if r := []rune(before); !strings.Contains(src.String(), string(r[max(0, len(r)-5):])+"…") {
				out = append(out, ln)
				break
			}
		}
	}
	return out
}

type narrowScreen struct {
	name string
	open func(m *Model)
}

// narrowScreens are windows, and tabs, with what they have to say.
func narrowScreens(t *testing.T) []narrowScreen {
	const anime = "Animes/Letra A/Ano"
	peek := &archive.ArchiveIndex{Target: "g:A/Ano.tar.enc", Entries: []crypto.TarEntryMeta{{Path: "Ano/01.mkv", Size: 1 << 30}}}
	screens := []narrowScreen{
		{"stream", func(m *Model) { m.openStreamModal([]string{anime}, false) }},
		{"stream list", func(m *Model) { m.openStreamModal([]string{anime, "nyaa:12", "Animes/Letra B/Bo"}, true) }},
		{"stream replace", func(m *Model) {
			m.openStreamModal([]string{anime}, false)
			m.streamFocus, m.streamIfExists = 7, archive.IfExistsReplace
		}},
		{"download", func(m *Model) { m.openDownloadModal([]string{anime, "remote:g:A/Ano.tar.enc"}) }},
		{"codecs", func(m *Model) { m.openSkipCodecsModal(ModalStream) }},
		{"import", func(m *Model) { m.openImportListModal() }},
		{"export", func(m *Model) { m.openExportListModal("todo", "/l/todo.json") }},
		{"save list", func(m *Model) { m.openSaveListModal([]string{anime}) }},
		{"help", func(m *Model) { m.modal = ModalHelp }},
		{"palette", func(m *Model) { m.openPalette() }},
		{"mal login", func(m *Model) { m.openMALLoginModal() }},
		{"mal code", func(m *Model) {
			m.openMALLoginModal()
			m.malLoginStep, m.malLoginURL, m.malLoginNote = 1, "https://myanimelist.net/v1/oauth2/authorize?x=1", "Waiting for the authorisation in the browser"
		}},
		{"mal edit", func(m *Model) { m.malConnected = true; m.openMALEditFor(1, "Ano", 12, nil) }},
		{"catalog filter", func(m *Model) { filterScreen(m) }},
		{"catalog filter, genres", func(m *Model) { filterScreen(m); keys(m, "enter") }},
		{"selection", func(m *Model) { m.selected[anime] = true; m.openSelectionModal() }},
		{"layout", func(m *Model) { m.openLayoutEditorFrom(ModalNone, []string{anime}) }},
		{"sync", func(m *Model) {
			m.openAppSyncModal(false)
			m.syncReport = &appsync.Report{RemoteTarget: "g:.anicli/sync.tar.enc", Items: []appsync.PlanItem{{Key: "settings", Action: appsync.ActionMerge, Detail: "this device's is newer than the remote's"}}}
		}},
		{"restore", func(m *Model) { m.openRemoteRestoreModal("g:A/Ano.tar.enc", "Ano.tar.enc", 1<<30, nil, nil, false) }},
		{"peek", func(m *Model) {
			m.modal, m.peekName, m.peekTarget, m.peekIndex = ModalRemotePeek, "Ano.tar.enc", peek.Target, peek
			m.rebuildPeekRows()
		}},
		{"peek, move one", func(m *Model) { peekMoveScreen(m) }},
		{"peek, move several to a long folder", func(m *Model) {
			peekMoveScreen(m, "Ano/extra.mkv", "Ano/S1/01.mkv")
			for range 40 {
				if keys(m, "tab"); strings.Contains(m.edit.in.Value(), "Season 01") {
					break
				}
			}
		}},
		{"peek, move refused", func(m *Model) {
			peekMoveScreen(m)
			m.edit.in.SetValue("Ano/extra.mkv/In a file/[Group] A rather long name of a release")
			keys(m, "enter")
		}},
		{"peek, saving a change", func(m *Model) { peekMoveScreen(m); keys(m, "esc"); m.edit.busy = m.peekTarget }},
		{"peek error", func(m *Model) {
			m.modal, m.peekName, m.peekErr = ModalRemotePeek, "Ano.tar.enc", "wrong password or damaged container: couldn't read the index"
		}},
		{"peek password", func(m *Model) {
			m.modal, m.peekName, m.peekNeedPass, m.peekErr = ModalRemotePeek, "Ano.tar.enc", true, "Wrong password: try again with the container's password"
		}},
		{"peek loading", func(m *Model) { m.modal, m.peekName, m.peekLoading = ModalRemotePeek, "Ano.tar.enc", true }},
		{"torrent loading", func(m *Model) {
			m.modal, m.peekOf, m.peekName, m.peekLoading, m.nyaaPeekSource = ModalRemotePeek, peekTorrent, "Ano", true, "nyaa:12"
		}},
		{"release loading", func(m *Model) {
			m.compare.ctx = context.Background()
			m.openRelease("[#AnimeNSK] [Blu-Ray 1920x1080] [HEVC 10Bit]", []string{anime})
		}},
		{"release that is gone", func(m *Model) {
			m.compare.ctx = context.Background()
			m.openRelease("[#AnimeNSK] [Blu-Ray 1920x1080] [HEVC 10Bit]", []string{anime})
			m.handleFolderPeek(msgFolderPeek{seq: m.peekSeq, err: errors.New("the cloud didn't answer: it took too long (try again in a moment)")})
		}},
		{"release of two seasons", func(m *Model) { releaseOnScreen(m, anime) }},
		{"release on a remote", func(m *Model) { releaseOnScreen(m, "g:Animes/Letra A/Ano") }},
		{"mux", func(m *Model) { m.openMux(ModalNone, []string{anime}, false) }},
		{"mux delay", func(m *Model) {
			m.openMux(ModalNone, []string{anime}, false)
			m.mux.src[muxAudio] = []string{"local:/home/x/Dub", "local:/home/x/Dub2"}
			m.mux.setFocus(mfAudioDelay)
		}},
		{"mux review, different cut", func(m *Model) {
			m.openMux(ModalNone, []string{anime}, false)
			m.mux.phase = muxReview
			m.mux.review = muxPlanView{target: "/home/x/Animes", rows: []muxRow{{
				job: &mux.Job{}, name: "Kage/[Me] Kage no Jitsuryokusha ni Naritakute! - 02 [CRC32].mkv", ep: "S01E02", off: true,
				from:   []muxFrom{{muxVideo, "[BD] Kage - 02.mkv"}, {muxAudio, "[TV] Kage - 02.mkv"}},
				tracks: "video HEVC 1080p · audio jpn Opus (of the video) · audio por AAC",
				sync:   "audio −1.25 s · subtitle same as the video (up to the change)",
				notes:  []string{"the sync of [TV] Kage no Jitsuryokusha ni Naritakute! - 02 (1080p).mkv changes between 09:27 and 10:37 (from −1.25 s to +1.25 s): they were cut differently, and it changes again later"},
			}, {job: &mux.Job{}, name: "Kage/[Me] K 01.mkv", ep: "S01E01", off: true}}}
		}},
		{"mux review, in parts", func(m *Model) {
			m.openMux(ModalNone, []string{anime}, false)
			m.mux.phase = muxReview
			m.mux.review = muxPlanView{target: "/home/x/Animes", rows: []muxRow{{
				job: &mux.Job{}, name: "Bake/[Me] Bakemonogatari - 01 [CRC32].mkv", ep: "S01E01", off: true,
				from:   []muxFrom{{muxVideo, "[BD] Bakemonogatari - 01.mkv"}, {muxAudio, "[gg]_Bakemonogatari_-_01_[CC0CF5D2].mkv"}},
				tracks: "video HEVC 1080p · audio por AAC → Opus · audio jpn Opus (of the video)",
				sync:   i18n.T("same as the video") + ", " + i18n.F("%s from %s on", "+90.04 s", "04:16") + ", " + i18n.F("%s from %s on", "+83.04 s", "15:00"),
				aside: []string{i18n.F("%s was cut differently, and is put in step part by part: %s", "[gg]_Bakemonogatari_-_01_[CC0CF5D2].mkv", i18n.F("at %s it lacks %s", "02:46", "1 min 30 s")+"; "+i18n.F("at %s it has %s more, which are cut out", "15:00", "7.0 s")),
					i18n.T("the video's own audio plays where the source has nothing")},
			}}}
		}},
		{"mux review, what is lacking", func(m *Model) {
			m.openMux(ModalNone, []string{anime}, false)
			m.mux.phase = muxReview
			dub := i18n.F("%d of %d episodes have %s to add. Missing in: %s", 22, 24, i18n.F("%s in %s", i18n.T("audio"), "por/eng"), "S01E05, S01E09–S01E12, S01E17–S01E24")
			m.mux.review = muxPlanView{target: "/home/x/Animes", lacks: []muxLack{{dub, true}, {i18n.F("no %s to add: the video's own stays", i18n.T("subtitles")), false}}, rows: []muxRow{{
				job: &mux.Job{}, name: "K/[Me] Kage no Jitsuryokusha ni Naritakute! - 05 [CRC32].mkv", ep: "S01E05", off: true,
				from:   []muxFrom{{muxVideo, "[BD] Kage - 05.mkv"}, {muxAudio, "[TV] Kage - 05.mkv"}},
				tracks: "video HEVC 1080p · audio jpn Opus (of the video)",
				notes:  []string{i18n.F("%v. The merged file won't have %s", i18n.Errorf("%s has no %s track", "[BD] Kage no Jitsuryokusha ni Naritakute! - 05 [1080p][HEVC][10bit][FLAC][63AB320D].mkv", i18n.T("audio")), i18n.F("%s in %s", i18n.T("audio"), "jpn"))},
				aside:  []string{i18n.F("%s has no %s in %s (it has: %s)", "[TV] Kage no Jitsuryokusha ni Naritakute! - 05 (1080p).mkv", i18n.T("audio"), "por/eng", "jpn")},
			}}}
		}},
		{"mux review, left out", func(m *Model) {
			m.openMux(ModalNone, []string{anime}, false)
			m.mux.phase = muxReview
			m.mux.review = muxPlanView{target: "/home/x/Animes", rows: []muxRow{{job: &mux.Job{}, name: "K/K 01.mkv", ep: "S01E01", unread: true, off: true}, {
				name: "[Reaktor] 91 Days - E13 - Special [1080p][x265][10-bit][Dual-Audio].mkv", ep: "E13", video: true,
				reason: i18n.F("%d files of %s for the same episode in a single source (%s)", 2, i18n.T("audio"), "[Anirrent] 91 Days - 13 Especial [BDRip][1920x1080][AV1][Opus][B34F14DF][PT-BR].mkv, [Erai-raws] 91 Days - 13 Sp [1080p].mkv"),
			}}}
			m.mux.cur = 1
		}},
		{"mux review, by hand", func(m *Model) {
			m.openMux(ModalNone, []string{anime}, false)
			m.mux.phase = muxReview
			m.mux.match = &muxMatch{video: true, ep: "S01E13", name: "E13 · [Reaktor] 91 Days - E13 - Special [1080p][x265][10-bit][Dual-Audio].mkv", cur: 1, alike: make([]mux.Match, 12), byHand: true, list: []mux.Candidate{
				{Name: "91 Days 01.mkv", Episode: "E01", Folder: "91 Days", Kinds: [2]bool{true, false}},
				{Name: "[Anirrent] 91 Days - 13 Especial [BDRip][1920x1080][AV1][Opus][B34F14DF][PT-BR].mkv", Episode: "E13", Folder: "91 Days - Especial", Kinds: [2]bool{true, true}, With: "S01E13"},
				{Name: "13.ass", Episode: "E13", Folder: "Subs", Kinds: [2]bool{false, true}},
			}}
		}},
		{"compare", func(m *Model) {
			long := compareSource("nyaa:12", "[Judas] Kage no Jitsuryokusha ni Naritakute! (Season 02) [1080p][HEVC x265 10bit][Dual-Audio]", 12, 25, 87, "jpn por eng spa", "por por eng spa fre ger")
			short := compareSource(anime, "Ano", 10, 20, 70, "jpn por", "por")
			c := &m.compare
			c.rows = []compareRow{{target: "nyaa:12", src: long}, {target: anime, src: short}, {target: "tosho:3", reading: true},
				{target: "nyaa:4", src: compare.Source{Target: "nyaa:4", Label: "Bo", Err: "it took too long (a torrent without peers?)"}}}
			c.rows[0].src.Info.DurationSec, c.rows[1].src.Info.DurationSec = 50*60, 24*60
			c.want, c.query = 12, "Kage"
			c.in.SetValue("Kage no Jitsuryokusha ni Naritakute! 2nd Season")
			c.found = []compare.Found{{Target: "nyaa:5", Title: "[A] Kage S2", Site: "Nyaa", Size: 23 << 30, Seeders: 139, SeaDex: true}, {Target: "nyaa:6", Title: "[S] Kage S2 - 05", Site: "AnimeTosho", Size: 1 << 30, Seeders: 545, Loose: 12}}
			c.warnings = []string{"AnimeTosho: the site didn't answer: it took too long (try again in a moment)"}
			c.suggest()
			c.role = [muxRoles][]string{{"nyaa:12"}, {anime}, {anime}}
			c.covers = map[string]string{"nyaa:12\n\n" + anime: i18n.F("%d of %d ep", 10, 12)}
			m.modal = ModalCompare
		}},
		{"compare, nothing to merge", func(m *Model) {
			m.compare.rows = []compareRow{{target: "nyaa:12", src: compareSource("nyaa:12", "Ano", 12, 25, 87, "por", "por")}, {target: anime, src: compareSource(anime, "Ano", 12, 20, 70, "por", "por")}}
			m.compare.cur = 2
			m.compare.searchErr = "the site didn't answer: it took too long (try again in a moment)"
			m.modal = ModalCompare
		}},
		{"compare, several releases", func(m *Model) {
			c, rels := &m.compare, ubwReleases()
			all := compare.Join(rels)
			all[1].Name = "[Anitsu-EA] [BD]" // the names of those that aren't in focus may be shortened
			c.rels[ubw], c.names[ubw] = rels, "[Anitsu] [2014] UBW"
			whole, one := compareSource(ubw, all[0].Name, 26, 25, 87, "jpn por eng spa", "por"), compareSource(ubw, all[1].Name, 13, 20, 70, "jpn", "")
			whole.Seasons, one.Seasons = all[0].Seasons, []string{"[2015.1] Fate-stay night Unlimited Blade Works 2nd Season"}
			c.rows = []compareRow{{target: ubw, choice: &all[0], src: whole}, {target: ubw, choice: &all[1], src: one}, {target: anime, asks: true}}
			c.rels[anime] = rels
			m.modal = ModalCompare
		}},
		{"compare, one to choose from", func(m *Model) {
			m.compare.rows, m.compare.rels[anime] = []compareRow{{target: anime, asks: true}}, ubwReleases()
			m.modal = ModalCompare
		}},
		{"releases to compare", func(m *Model) {
			rels := ubwReleases()
			for i := range rels {
				rels[i].Season = strings.ReplaceAll(rels[i].Season, "UBW", "Fate-stay night Unlimited Blade Works")
				if i != 2 { // the one in focus
					rels[i].Name = "[Anitsu-EA] [BD]"
				}
			}
			m.compare.rows, m.compare.rels[anime] = []compareRow{{target: anime, asks: true}}, rels
			m.pickReleases(m.compare.rows[0])
			m.compare.pick.move(1) // from the name of its season
			m.modal = ModalCompare
		}},
		{"releases of one season to compare", func(m *Model) {
			rels := ubwReleases()[2:4]
			rels[0].SeasonNo, rels[1].SeasonNo, rels[1].Name = 0, 0, rels[0].Name+" [Dual-Audio]"
			m.compare.rows, m.compare.rels[anime] = []compareRow{{target: anime, asks: true}}, rels
			m.pickReleases(m.compare.rows[0])
			m.compare.pick.cur = 1
			m.modal = ModalCompare
		}},
		{"backup, missing", func(m *Model) { openTestBackup(t, m, backupMissing) }},
		{"backup, partial", func(m *Model) {
			openTestBackup(t, m, backupPartial)
			m.backup.feed, m.backup.done, m.backup.total = &backupFeed{}, 12, 37
		}},
		{"backup, whole", func(m *Model) {
			openTestBackup(t, m, backupWhole)
			m.backup.warning = "dropbox:Animes didn't answer (rclone: exit status 1). What is on it doesn't show here."
		}},
		{"backup, copies", func(m *Model) { openTestBackup(t, m, backupCopies) }},
		{"backup, upgrades", func(m *Model) { upgradesOnScreen(t, m) }},
		{"backup, the last of the upgrades", func(m *Model) { upgradesOnScreen(t, m); _ = m.View(); keys(m, "end") }},
		{"backup, upgrades being looked into", func(m *Model) {
			upgradesOnScreen(t, m)
			m.backup.ups.look = &lookingInside{}
			m.backup.ups.look.done.Store(12)
			m.backup.ups.look.total.Store(113)
		}},
		{"backup, upgrades not there yet", func(m *Model) { openTestBackup(t, m, backupUpgrades); m.cmdUpgrades() }},
		{"backup, unread", func(m *Model) { openTestBackup(t, m, backupUnread) }},
		{"backup, nothing set up", func(m *Model) { m.settings.DefaultRemote = ""; m.openBackup() }},
		{"backup, no MAL", func(m *Model) {
			openTestBackup(t, m, backupMissing)
			m.malConnected = false
			m.malMatched = nil
			m.refreshBackup()
		}},
		{"compare, typing", func(m *Model) { m.openCompare(nil) }},
		{"delete, looking", func(m *Model) { m.modal, m.del.stop = ModalDelete, func() {} }},
		{"delete", func(m *Model) { deleteScreen(m, true, false) }},
		{"delete for good", func(m *Model) { deleteScreen(m, true, false); m.del.forever = true }},
		{"delete, some without a trash", func(m *Model) { deleteScreen(m, true, true) }},
		{"delete, no trash", func(m *Model) { deleteScreen(m, false, false) }},
		{"delete, local", func(m *Model) { deleteScreen(m, false, false); m.del.found.local = true }},
		{"deleting", func(m *Model) { deleteScreen(m, true, false); m.del.total, m.del.done = 3, new(atomic.Int32) }},
		{"delete, failed", func(m *Model) {
			deleteScreen(m, true, false)
			m.del.over = true
			m.del.found.items[0].gone, m.del.found.items[1].err = true, errors.New("rclone deletefile failed: exit status 1 (googleapi: Error 403: The user does not have sufficient permissions for this file., insufficientFilePermissions)")
		}},
		{"move, looking", func(m *Model) { m.modal, m.move.stop = ModalMove, func() {} }},
		{"move", func(m *Model) { moveScreen(m, bigSpace, someSpace, noSpace) }},
		{"move, not all of it", func(m *Model) { moveScreen(m, bigSpace, someSpace); m.move.cur = 1 }},
		{"move, no room", func(m *Model) { moveScreen(m, bigSpace, someSpace, noSpace); m.move.cur = 2 }},
		{"move, room unknown", func(m *Model) { moveScreen(m, oddSpace); m.move.found.to[0].late = true }},
		{"move for good", func(m *Model) { moveScreen(m, bigSpace); m.move.forever = true }},
		{"move, nowhere to", func(m *Model) { moveScreen(m) }},
		{"join", func(m *Model) { moveScreen(m, bigSpace, someSpace, noSpace); m.move.join = true }},
		{"join, no room", func(m *Model) { moveScreen(m, bigSpace, someSpace, noSpace); m.move.join, m.move.cur = true, 2 }},
		{"join, one remote", func(m *Model) { moveScreen(m, bigSpace); m.move.join = true }},
		{"join, nothing to do", func(m *Model) { moveScreen(m); m.move.join = true }},
		{"join, a password to type", func(m *Model) {
			moveScreen(m, bigSpace)
			m.move.join, m.settings.DefaultPassword = true, ""
			m.move.found.items = []archive.Found{{Entry: archive.RemoteEntry{Name: "SG.tar.enc", RemotePath: "gdrive:Animes/Letra S/SG.tar.enc", IsArchive: true}}}
			m.startMove(m.move.found.to[0])
		}},
		{"joined", func(m *Model) {
			m.tab = TabTransfers
			j, _ := m.addJobAt(-1, "join", "Join SG → g2", &queue.Job{}, "", "")
			j.Done = true
			j.Tracker.SetStage(transfer.StageDone, "Elfen_Lied.tar.enc is now a single file, of 14.2 GiB, on gdrive-second-account:Animes; the old ones are in the trash of gdrive:Animes")
		}},
		{"moving", func(m *Model) {
			m.tab = TabTransfers
			j, _ := m.addJobAt(-1, "move", "SG → g2", &queue.Job{}, "", "")
			j.Tracker.InitFiles([]string{"Elfen_Lied.tar.enc"}, []int64{4 << 30})
			j.Tracker.SetStage(transfer.StageMoving, "Moving Elfen_Lied.tar.enc to gdrive:Animes")
			j.Tracker.SetActivity("Passing through here: gdrive doesn't see the backup folder of gdrive-second-account")
			j.Tracker.SetFileBytes("Elfen_Lied.tar.enc", 1<<30, 4<<30)
		}},
		{"moved", func(m *Model) {
			m.tab = TabTransfers
			j, _ := m.addJobAt(-1, "move", "Move SG → g2", &queue.Job{}, "", "")
			j.Done = true
			j.Tracker.SetStage(transfer.StageDone, "3 file(s) moved to gdrive-second-account:Animes; the originals are in the trash of gdrive:Animes")
		}},
		{"remotes, one over its limit", func(m *Model) {
			m.settings.DefaultRemote, m.settings.ExtraRemotes = "gdrive:Animes", []string{"dropbox:Animes"}
			m.openRemotes()
			m.remotes.room = map[string]remoteRoom{"gdrive:Animes": roomOf(archive.Space{Free: 14 << 30, Total: 15 << 30, Used: 1 << 30, Trashed: 2 << 20}, nil), "dropbox:Animes": roomOf(archive.Space{Total: 15 << 30, Used: 1772 << 30, Trashed: 620 << 30}, nil)}
		}},
		{"inspect torrent", func(m *Model) { m.modal, m.inspectLoading, m.inspectTarget = ModalInspect, true, "nyaa:12" }},
		{"play", func(m *Model) { m.modal = ModalPlay }},
		{"remotes", func(m *Model) {
			m.settings.DefaultRemote, m.settings.ExtraRemotes = "gdrive:Animes", []string{"gdrive-second-account:Animes"}
			m.openRemotes()
			m.remotes.room = map[string]remoteRoom{"gdrive:Animes": {said: "1,20 GiB free of 15,00 GiB"}, "gdrive-second-account:Animes": {said: "the free space is unknown"}}
		}},
		{"remotes adding", func(m *Model) { m.openRemotes(); keys(m, "a") }},
		{"no remotes", func(m *Model) { m.openRemotes() }},
		{"remotes adding, some to choose", func(m *Model) { m.openRemotes(); keys(m, "a"); someRemotes(m, "") }},
		{"a remote among the settings", func(m *Model) { m.editSetting("default_remote"); someRemotes(m, "") }},
		{"one chosen among the settings", func(m *Model) { m.editSetting("temp_remote"); someRemotes(m, ""); keys(m, "down", "down") }},
		{"no other remote", func(m *Model) { m.editSetting("second_copy"); m.rcloneHas = rcloneRemotes{looked: true} }},
		{"no rclone", func(m *Model) {
			m.editSetting("sync_remote")
			someRemotes(m, "`rclone` wasn't found in PATH: install rclone first")
		}},
		{"remotes, one with doubts", func(m *Model) {
			m.settings.DefaultRemote, m.settings.ExtraRemotes = "gdrive:Animes", []string{"gdrive-second-account:Animes"}
			m.openRemotes()
			m.openRemotesAt(1)
			m.remotes.doubts = map[string]string{"gdrive-second-account:Animes": "gdrive-second-account seems to be on the same account as gdrive:Animes: their space doesn't add up. To use another account, take it off the backup and make one more"}
		}},
		{"remotes, one that rclone doesn't know", func(m *Model) {
			m.settings.DefaultRemote, m.settings.ExtraRemotes = "gdrive:Animes", []string{"gdrive-second-account:Animes"}
			m.openRemotes()
			m.remotes.room = map[string]remoteRoom{"gdrive:Animes": {said: "1,20 GiB free of 15,00 GiB"}, "gdrive-second-account:Animes": {missing: true}}
		}},
		{"new drive, looking", func(m *Model) { m.openNewRemote("") }},
		{"new drive", func(m *Model) { newDriveScreen(m) }},
		{"new drive, a client", func(m *Model) { newDriveScreen(m); keys(m, "down", "down") }},
		{"new drive, rclone's client", func(m *Model) { newDriveScreen(m); keys(m, "down", "down", "left") }},
		{"new drive, a typed client", func(m *Model) { newDriveScreen(m); keys(m, "down", "down", "right", "right", "down") }},
		{"new drive, the button", func(m *Model) { newDriveScreen(m); keys(m, "down", "down", "down") }},
		{"new drive, with an error", func(m *Model) {
			newDriveScreen(m)
			m.newRemote.err = "that client is of the type Web, and Google wouldn't return to rclone: make one of the type Desktop app, or let it return to http://127.0.0.1:53682/ and download the file again"
		}},
		{"new drive, asking", func(m *Model) { newDriveScreen(m); m.newRemote.looked = false }},
		{"new drive, the link", func(m *Model) { signInScreen(m) }},
		{"new drive, an address pasted", func(m *Model) {
			signInScreen(m)
			keys(m, "enter")
			m.newRemote.in[nrPaste].SetValue("http://127.0.0.1:53682/?state=1234567890&code=4%2F0AbCdEfGhIjKlMnOpQrStUvWxYz")
			m.newRemote.err = "that isn't the address where the browser ended, which begins with http://127.0.0.1:53682/"
		}},
		{"new drive, being made", func(m *Model) {
			newDriveScreen(m)
			m.newRemote.of.Name, m.newRemote.making = "gdrive-second-account", true
		}},
		{"trash", func(m *Model) { trashScreen(m) }},
		{"trash, all told", func(m *Model) { trashScreen(m); m.trash.found.stage = trashTold }},
		{"trash, before the backup", func(m *Model) {
			trashScreen(m)
			m.trash.found.stage = trashWaits
			m.backup.done, m.backup.total = 3, 34
			m.backup.inv = &backup.Inventory{Containers: []backup.Container{{Name: "The_Eminence_in_Shadow_2nd.tar.enc", Found: 120}}}
		}},
		{"trash, not compared", func(m *Model) {
			trashScreen(m)
			f := m.trash.found
			f.stage, f.unread, f.trash.Crypt, f.trash.Whole = trashTold, "I don't know whether the backup has what is in these containers. Couldn't read the backup: it took too long", true, false
			f.fates.Store(nil)
		}},
		{"trash, asked again", func(m *Model) { trashScreen(m); m.askEmptyTrash() }},
		{"trash being emptied", func(m *Model) { trashScreen(m); m.trash.going = "Emptying…" }},
		{"trash, one in focus", func(m *Model) { trashScreen(m); m.trash.cur, m.trash.follow = "c", true }},
		{"trash, marked", func(m *Model) {
			trashScreen(m)
			_ = m.View()
			m.markKept()
			m.trash.cur, m.trash.follow, m.trash.button = "d", true, "x"
		}},
		{"trash, looking how to restore", func(m *Model) { trashScreen(m); m.trash.cur = "a"; m.askUntrash() }},
		{"trash, asked to restore", func(m *Model) { untrashScreen(m) }},
		{"trash, asked to restore, the end", func(m *Model) { untrashScreen(m); _ = m.View(); keys(m, "end") }},
		{"trash, asked to delete some", func(m *Model) {
			trashScreen(m)
			m.trash.marked = map[string]bool{"a": true, "b": true, "e": true, "g": true}
			m.askTrashDelete()
		}},
		{"trash, asked to delete some, the end", func(m *Model) {
			trashScreen(m)
			m.trash.marked = map[string]bool{"a": true, "b": true, "e": true, "g": true}
			m.askTrashDelete()
			_ = m.View()
			keys(m, "end")
		}},
		{"trash, not all restored", func(m *Model) {
			trashScreen(m)
			m.trash.note = "Couldn't restore. " + m.trash.found.containers[0].Name + ": Google answered: The user does not have sufficient permissions for this file"
		}},
		{"trash that changed", func(m *Model) {
			trashScreen(m)
			m.trash.failed = "Couldn't empty it: " + archive.ErrChanged.Error()
		}},
		{"trash, not there", func(m *Model) { trashScreen(m); m.trash.found = &trashFound{err: archive.ErrNoTrash} }},
		{"trash, empty", func(m *Model) { trashScreen(m); m.trash.found = new(trashFound) }},
		{"trash, being listed", func(m *Model) { trashScreen(m); m.trash.found = nil }},
		{"remotes, one just emptied", func(m *Model) {
			m.settings.DefaultRemote = "gdrive:Animes"
			m.openRemotes()
			m.remotes.room = map[string]remoteRoom{"gdrive:Animes": roomOf(archive.Space{Total: 15 << 30, Used: 1772 << 30, Trashed: 620 << 30}, nil)}
			m.remotes.emptied = map[string]time.Time{"gdrive:Animes": time.Now()}
		}},
		{"watching", func(m *Model) {
			m.watch = newWatch(t, nil)
			m.watch.Put(watch.Episode{Anime: "Kage no Jitsuryokusha ni Naritakute! 2nd Season", Rel: "S2/ep05.mkv", Season: 2, Number: "5", Watched: true})
			m.watch.Put(watch.Episode{Anime: "Ano", Rel: "OVA/ova1.mkv", Number: "1", Kind: "ova", Duration: 1500, Position: 700, At: time.Now().Add(-26 * time.Hour)})
			m.malConnected = false
			m.openWatch()
		}},
		{"watching, one looked up", func(m *Model) {
			m.watch = newWatch(t, nil)
			m.watch.Put(watch.Episode{Anime: "Kage no Jitsuryokusha ni Naritakute! 2nd Season", Rel: "ep05.mkv", Number: "5", Target: "Animes/Letra K/Kage/ep05.mkv", Dir: "Animes/Letra K/Kage", Watched: true})
			m.openWatch()
			m.watchUI.rows[0].props = []watch.Proposal{{Node: mal.AnimeNode{Title: "Kage no Jitsuryokusha ni Naritakute! 2nd Season", NumEpisodes: 12}, InList: true, From: 4, To: 5}}
			m.watchedNext(m.watchUI.rows[0].c)
			m.watchedNext(m.watchUI.rows[0].c)
		}},
		{"watching, no password", func(m *Model) {
			m.watch = newWatch(t, nil)
			m.watch.Put(watch.Episode{Anime: "Ano", Rel: "ep05.mkv", Number: "5", Target: "remote:g:A/Ano.tar.enc|Ano/ep05.mkv", Dir: "remote:g:A/Ano.tar.enc|Ano", Watched: true})
			m.openWatch()
			m.watchedNext(m.watchUI.rows[0].c)
		}},
		{"watching, on another device", func(m *Model) {
			m.watch = newWatch(t, nil)
			m.watch.Put(watch.Episode{Anime: "Kage no Jitsuryokusha ni Naritakute! 2nd Season", Rel: "ep05.mkv", Number: "5", Target: "/home/other/Kage/ep05.mkv", Dir: "/home/other/Kage", Watched: true})
			m.openWatch()
			keys(m, "enter")
		}},
		{"sync", func(m *Model) { m.openAppSyncModal(false) }},
		{"sync of nothing", func(m *Model) {
			m.settings.SyncRemote, m.settings.DefaultPassword = "gdrive:AnitsuSync", "password"
			m.openAppSyncModal(false)
			m.syncLists, m.syncSettings, m.syncSessions, m.syncWatched, m.syncReleases, m.syncStats = false, false, false, false, false, false
			keys(m, "enter")
		}},
		{"watching, nothing to take back", func(m *Model) {
			m.watch = newWatch(t, nil)
			m.watch.Put(watch.Episode{Anime: "Kage no Jitsuryokusha ni Naritakute! 2nd Season", Rel: "ep05.mkv", Number: "5", Duration: 1440, Position: 700})
			m.openWatch()
			m.unwatchLast(m.watchUI.rows[0].c)
		}},
		{"container, one watched", func(m *Model) {
			m.watch = newWatch(t, nil)
			m.modal, m.peekName, m.peekTarget, m.peekIndex = ModalRemotePeek, "Ano.tar.enc", peek.Target, peek
			m.rebuildPeekRows()
			keys(m, "enter", "b")
		}},
		{"b on a folder", func(m *Model) { m.toggleWatched([]listedFile{{}}, 0, nil) }},
		{"queue password", func(m *Model) {
			m.openQueuePass([]*TransferJob{{Label: "↑ Stream Kage no Jitsuryokusha ni Naritakute! 2nd Season"}})
		}},
		{"transfer tried again", func(m *Model) {
			m.tab = TabTransfers
			j, _ := m.addJobAt(-1, "stream", "↑ Stream Kage S2", &queue.Job{Attempts: 2, Retry: true}, "", "")
			j.Tracker.SetError(errors.New("rclone rcat failed: exit status 1 (googleapi: Error 503: Backend Error, backendError)"))
			j.retryAt = time.Now().Add(4 * time.Minute)
			l, _ := m.addJobAt(-1, "download", "↓ Sousou no Frieren", &queue.Job{}, "", "")
			l.left = true
			l.Tracker.SetStage(transfer.StageIdle, "Left from last time · failed: wrong password or corrupted file")
		}},
		{"watching, nothing yet", func(m *Model) {
			m.watch = newWatch(t, nil)
			m.openWatch()
		}},
		{"remote warning", func(m *Model) {
			m.tab, m.settings.DefaultRemote, m.remoteDir = TabRemote, "gdrive:Animes", "gdrive:Animes"
			m.remoteWarn = "gdrive2:Animes didn't answer: it took too long"
		}},
		{"library off", func(m *Model) { m.openLibrary() }},
		{"library error", func(m *Model) {
			m.openLibrary()
			m.library.err = "port 8730 is taken: the library is on in another anicli window, or another program uses that port (library_port changes it)"
		}},
		{"library on", func(m *Model) {
			testLibrary(t, m)
			m.openLibrary()
			m.startLibrary()
		}},
		{"inspect loading", func(m *Model) { m.modal, m.inspectLoading, m.inspectTarget = ModalInspect, true, "Ano/01.mkv" }},
		{"size loading", func(m *Model) { m.modal, m.sizeLoading = ModalSize, true }},
		{"cover", func(m *Model) { m.modal = ModalCover }},
		{"toast", func(m *Model) {
			m.setToast("Couldn't save the list: no permission to write to /home/x/lists/todo.json", true)
		}},
		{"nyaa error", func(m *Model) {
			m.tab, m.searchSource, m.nyaaErr = TabSearch, searchNyaa, "the site didn't answer: it took too long (try again in a moment)"
		}},
		{"nyaa empty", func(m *Model) { m.tab, m.searchSource = TabSearch, searchNyaa }},
		{"tosho error", func(m *Model) {
			m.tab, m.searchSource, m.tosho.err = TabSearch, searchTosho, "AnimeTosho didn't answer: it took too long (try again)"
		}},
		{"tosho empty", func(m *Model) { m.tab, m.searchSource = TabSearch, searchTosho }},
		{"login", func(m *Model) { m.loggedIn, m.loginCur = false, 2 }},
		{"login link", func(m *Model) {
			m.loggedIn, m.loginURL, m.loginNote = false, "https://discord.com/oauth2/authorize?client_id=1", "Open the link on any device and paste the answer here"
		}},
		{"local error", func(m *Model) {
			m.tab, m.localErr = TabLocal, "open /home/x/animes: permission denied for lack of access"
		}},
	}
	for tab := TabBrowser; tab <= TabSettings; tab++ {
		screens = append(screens, narrowScreen{fmt.Sprintf("empty tab %d", tab), func(m *Model) { m.tab = tab }})
	}
	return screens
}

// filterScreen opens the filters of a small catalog.
func filterScreen(m *Model) {
	year := int64(2009)
	m.Update(msgCatalogLoaded{entries: []catalog.Entry{
		{ID: 3, Name: "K-On", Path: "Animes/Letra K", Title: "K-On!", Year: &year, Type: "TV", Genres: []string{"Comedy", "School"}, Studios: []string{"Kyoto Animation"}},
		{ID: 4, Name: "Air", Path: "Animes/Letra A", Title: "Air", Year: &year, Type: "TV", Genres: []string{"Drama", "Romance"}, Studios: []string{"Kyoto Animation"}},
	}})
	m.tab = TabCatalog
	keys(m, "f")
}

// draw opens the screen on a terminal of w by h.
func (s narrowScreen) draw(t *testing.T, w, h int) *Model {
	m := muxTestModel(t, w, h)
	m.settings.DownloadDir, m.settings.TempDir = "/home/x/Animes", "/home/x/tmp"
	s.open(m)
	return m
}

// On a phone, messages, hints and labels go on to the next line instead of
// losing their end. Only names in lists are shortened: the panel under the
// list has them whole.
func TestNothingIsCutOnNarrowScreens(t *testing.T) {
	inEveryLanguage(t, func(t *testing.T) {
		for _, sc := range narrowScreens(t) {
			for _, dim := range [][2]int{{42, 60}, {36, 64}} {
				m := sc.draw(t, dim[0], dim[1])
				assertFits(t, m.View(), dim[0], dim[1], sc.name)
				if cut := cutTexts(t, screen(m)); len(cut) > 0 {
					t.Errorf("%s at %d columns:\n%s", sc.name, dim[0], strings.Join(cut, "\n"))
				}
			}
		}
	})
}

// deleteScreen asks about three things that have everything to say.
func deleteScreen(m *Model, trash, mixed bool) {
	m.modal = ModalDelete
	m.del = deleteState{stop: func() {}, found: &deleteFound{trash: trash, mixed: mixed, doubt: []string{"dropbox:Animes/Letra W/When_They_Cry.tar.enc"}, items: []deleteItem{
		{name: "[Shadow_Garden]_Kage_no_Jitsuryokusha_ni_Naritakute!_2nd_Season_[BDRip_1080p_HEVC_FLAC].tar.enc", where: "gdrive:Animes/0-9", what: "in 3 parts", size: 45 << 30, loses: true, lines: []string{
			"✗ You lose: Kage no Jitsuryokusha ni Naritakute! 2nd season (12 ep)", "! You lose 20 extras (openings, specials, menus)", "! 4.1 GiB aren't video (songs, covers): that wasn't compared"}},
		{name: "Letra C", where: "gdrive:Animes", what: "2 containers and 1 other file", size: 25 << 30, lines: []string{
			glyphArchive + " Charlotte.tar.enc · 14.1 GiB", "  ✓ Charlotte (13 ep): another version stays in Charlotte: 14 ep · 7.0 GiB · [Anitsu] [BD 1080p]",
			glyphArchive + " Other.tar.enc · 1.0 GiB", "  ? It changed after it was read, so I don't know what is in it. D reads it again."}},
		{name: "SG.tar.enc", where: "gdrive:Animes/Letra S", err: errors.New("it is in use: ↓ Steins;Gate")},
	}}}
}

// trashScreen has a trash with something of each kind.
func trashScreen(m *Model) {
	m.settings.DefaultRemote = "gdrive-second-account:Animes"
	m.modal = ModalTrash
	f := &trashFound{stage: trashReads, trash: archive.Trash{Root: "gdrive-second-account:", Whole: true, Files: make([]archive.RemoteEntry, 107)}, hidden: 3 << 30,
		missing: []string{"gdrive-second-account:Animes/Letra K/[Shadow_Garden]_Kage_no_Jitsuryokusha_ni_Naritakute!.tar.enc"},
		ours:    []trashPlace{{"Animes/", 15, 384 << 20}}, rest: []trashPlace{{"Uploads/", 68, 213 << 30}, {"A presentation for college with quite a long name to it.pptx", 1, 5 << 30}}}
	in := []string{"gdrive-second-account:Animes/Letra K/Kage_no_Jitsuryokusha_ni_Naritakute!_2nd_Season.tar.enc"}
	g := &backup.Group{Title: "Kage no Jitsuryokusha ni Naritakute! 2nd season"}
	read := backup.Container{Read: true}
	fates := []backup.Fate{
		{Container: read, Seasons: []backup.SeasonFate{{Group: g, Has: 1, Lost: []string{"1"}}}, Extras: 20, Other: 4 << 30},
		{Container: backup.Container{Err: "another password, or the file is incomplete"}},
		{Container: read, Kept: 20, KeptIn: in, Other: 4 << 30},
		{Container: read, Seasons: []backup.SeasonFate{{Group: g, Has: 1, In: in, Other: &backup.Share{Episodes: []string{"1"}, Size: 10 << 30, Release: "[Emmid & Ot4co] [BD 1080p]"}}}},
		{Container: read, Seasons: []backup.SeasonFate{{Group: g, Has: 1, In: in}}},
		{Container: read, Seasons: []backup.SeasonFate{{Group: g, Has: 1, In: in}}},
		{},
	}
	for i := range fates {
		f.containers = append(f.containers, archive.RemoteEntry{ID: string(rune('a' + i)), Name: "[Shadow_Garden]_Kage_no_Jitsuryokusha_ni_Naritakute!_2nd_Season_[BDRip_1080p_HEVC_FLAC].tar.enc", RelPath: "Animes/Letra K/X.tar.enc", Size: 45 << 30, ModTime: time.Now()})
	}
	f.fates.Store(&backup.TrashFates{Fates: fates, Read: 6, Doubt: in, Slow: backup.Slow([]backup.Container{{Name: "The_Eminence_in_Shadow_2nd.tar.enc", Found: 120}})})
	m.trash = trashState{remote: "gdrive-second-account:Animes", ctx: context.Background(), stop: func() {}, found: f, marked: make(map[string]bool)}
}

// untrashScreen asks whether to bring back some of it, with everything there
// is to say about that.
func untrashScreen(m *Model) {
	trashScreen(m)
	f := m.trash.found
	f.containers[1].Name, f.containers[1].RelPath = "X.part2.tar.enc", "Animes/Letra K/X.part2.tar.enc"
	f.containers[2].RelPath = "Animes/Letra K/Y.tar.enc"
	f.containers[6].RelPath = "Animes/Letra K/Z.tar.enc"
	m.handleUntrashFound(msgUntrashFound{found: &archive.Untrash{
		Files: []archive.RemoteEntry{f.containers[0], f.containers[2], f.containers[6]},
		Errs:  []error{nil, nil, errors.New("the folder it was in, Animes/Letra K/[Shadow_Garden]_Kage_no_Jitsuryokusha_ni_Naritakute!, is in the trash too, and there already is another in its place: you can restore it on the website, drive.google.com, and join the two there")},
		Dirs:  []string{"Animes/Letra K/[Shadow_Garden]_Kage_no_Jitsuryokusha_ni_Naritakute!"}, Along: []archive.RemoteEntry{{ID: "x", Size: 3 << 30}},
	}})
}

func TestTransferCardsShowWholeMessages(t *testing.T) {
	inEveryLanguage(t, func(t *testing.T) {
		job := func(m *Model, label string, set func(*transfer.Tracker)) {
			tr := transfer.NewTracker("", nil)
			set(tr)
			m.jobs = append(m.jobs, &TransferJob{Label: label, Tracker: tr, Done: true, ID: len(m.jobs) + 1})
		}
		for _, w := range []int{42, 36} {
			m := muxTestModel(t, w, 44)
			m.tab = TabTransfers
			job(m, "↑ Stream Ano [BD]", func(tr *transfer.Tracker) {
				tr.Warn("damaged part: Corpse_Party_Tortured_Souls.part2.tar.enc")
				tr.SetStage(transfer.StageDone, "3 file(s) added to Corpse_Party_Tortured_Souls.tar.enc; 1 already there")
			})
			job(m, "↑ Stream Bo", func(tr *transfer.Tracker) {
				tr.SetStage(transfer.StageDone, "Encrypted upload done: gdrive:Animes/Letra C/Corpse_Party_Tortured_Souls.tar.enc")
			})
			job(m, "↓ Cid", func(tr *transfer.Tracker) {
				tr.SetError(errors.New("rclone rcat failed: googleapi: Error 403: The user's Drive storage quota has been exceeded"))
			})
			view := screen(m)
			assertFits(t, m.View(), w, 44, "transfers")
			if cut := cutTexts(t, view); len(cut) > 0 {
				t.Errorf("cut at %d columns:\n%s", w, strings.Join(cut, "\n"))
			}
			flat := strings.ReplaceAll(strings.Join(strings.Fields(view), ""), "│", "")
			for _, want := range []string{"addedtoCorpse_Party_Tortured_Souls.tar.enc;1alreadythere", "part2.tar.enc", "LetraC/Corpse_Party_Tortured_Souls.tar.enc", "quotahasbeenexceeded"} {
				if !strings.Contains(flat, want) {
					t.Errorf("%d columns: no %q in\n%s", w, want, view)
				}
			}
		}
	})
}

// A path that is wider than a line breaks after a "/", and what comes after it
// goes on in its last line.
func TestWrapWordsBreaksLongPaths(t *testing.T) {
	for in, want := range map[string]string{
		"up to 4 GiB in /home/username/.cache/anicli/temp, with 1 GiB": "up to 4 GiB in|/home/username/.cache/|anicli/temp, with 1 GiB",
		"/home/username/.cache/anicli and more":                        "/home/username/.cache/|anicli and more",
		"in /home/person/Downloads/Anitsu/":                            "in|/home/person/Downloads/|Anitsu/",
		"abcdefghijklmnopqrstuvwxyzabcdefghijklmnopqrstuvwxyz end":     "abcdefghijklmnopqrstuvwx|yzabcdefghijklmnopqrstuv|wxyz end",
	} {
		if got := strings.ReplaceAll(wrapWords(in, 24), "\n", "|"); got != want {
			t.Errorf("wrapWords(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestWrapStyledKeepsTextAndAlignment(t *testing.T) {
	red := func(s string) string { return "\x1b[31m" + s + "\x1b[0m" }
	for _, c := range []struct {
		in   string
		w    int
		want []string
	}{
		{"short", 10, []string{"short"}},
		{red("  [ ] Get the OST too (Space)"), 20, []string{"  [ ] Get the OST", "      too (Space)"}},
		{red("› Layout: Customise"), 16, []string{"› Layout:", "  Customise"}},
		{"g:Letra C/Corpse_Party_Tortured.tar.enc", 20, []string{"g:Letra C/Corpse_", "Party_Tortured.tar.e", "nc"}},
		{"short 2 GiB in /tmp/anicli: only", 17, []string{"short 2 GiB in", "/tmp/anicli: only"}},
		{"日本語のタイトル", 6, []string{"日本語", "のタイ", "トル"}},
	} {
		got := wrapStyled(c.in, c.w)
		for i, l := range got {
			if lw := ansi.StringWidth(l); lw > c.w {
				t.Errorf("%q: line %d is %d wide", c.in, i, lw)
			}
			if strings.Contains(c.in, "\x1b") && !strings.Contains(l, "\x1b[31m") {
				t.Errorf("%q: line %d lost its color: %q", c.in, i, l)
			}
			got[i] = strings.TrimRight(ansi.Strip(l), " ")
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("wrapStyled(%q, %d) = %q, want %q", ansi.Strip(c.in), c.w, got, c.want)
		}
	}
}

func TestFitHintDropsWholeKeys(t *testing.T) {
	for _, c := range []struct {
		in   string
		w    int
		want string
	}{
		{"[Enter] Start · [Ctrl+L] Layout · [Esc]", 60, "[Enter] Start · [Ctrl+L] Layout · [Esc]"},
		{"[Enter] Start · [Ctrl+L] Layout · [Esc]", 34, "↵ Start · ^L Layout · Esc"},
		{"↵ Merge · ␣ · t Tracks · Esc", 27, "↵ Merge · t Tracks · Esc"},
		{"[Enter] Authorise · [Tab] Field · [Esc]", 28, "↵ Authorise · Esc"},
		{"[u] Try again · [Esc] Close", 20, "u Try again · Esc"},
		{"n:Dir r:Ren m:Mov u:Up L:Lst Esc", 31, "n:Dir r:Ren m:Mov u:Up Esc"},
	} {
		if got := fitHint(c.in, "", c.w); got != c.want {
			t.Errorf("fitHint(%q, %d) = %q, want %q", c.in, c.w, got, c.want)
		}
	}
}

// How to see the keys that don't fit stays with the way out, whatever else goes.
func TestFitHintKeepsTheWayToTheOthers(t *testing.T) {
	const tracks, short = "↵ Mux · v/a/l Use · d Download · x Remove · Esc", "L:Lay n:Dir m:Dst Esc:Ok"
	for _, c := range []struct {
		in   string
		w    int
		want string
	}{
		{tracks, 80, "↵ Mux · v/a/l Use · d Download · x Remove · ? More · Esc"},
		{tracks, 40, "↵ Mux · v/a/l Use · ? More · Esc"},
		{tracks, 22, "↵ Mux · ? More · Esc"},
		{tracks, 14, "? More · Esc"},
		{"↵ Compare · Esc Back to the list", 28, "↵ Compare · ? More · Esc"},
		{short, 34, "L:Lay n:Dir m:Dst ?:More Esc:Ok"},
		{short, 24, "L:Lay ?:More Esc:Ok"},
		{"↵ Use · + Type", 30, "↵ Use · + Type · ? More"}, // no way out to keep
		{"Esc", 30, "? More · Esc"},
	} {
		if got := fitHint(c.in, "? More", c.w); got != c.want {
			t.Errorf("fitHint(%q, %d) = %q, not %q", c.in, c.w, got, c.want)
		}
	}
}

func TestScrollWindowKeepsTheFocusedItemWhole(t *testing.T) {
	heights := []int{6, 9, 4, 6, 3}
	for _, c := range [][5]int{ // off, cur, avail, want off, want end
		{0, 0, 20, 0, 3},
		{0, 3, 20, 1, 4},
		{4, 4, 28, 0, 5},
		{3, 1, 9, 1, 2},
		{0, 1, 5, 1, 2}, // taller than the pane: still there
	} {
		if off, end := scrollWindow(c[0], c[1], c[2], heights); off != c[3] || end != c[4] {
			t.Errorf("scrollWindow(%d, %d, %d) = %d, %d; want %d, %d", c[0], c[1], c[2], off, end, c[3], c[4])
		}
	}
	if off, end := scrollWindow(3, 2, 10, nil); off != 0 || end != 0 {
		t.Errorf("no items: %d, %d", off, end)
	}
}

func TestLongFieldsShowTheirValue(t *testing.T) {
	const remote = "gdrive:Backups/Animes/Dubbings/Season of the Winter"
	m := muxTestModel(t, 36, 50)
	m.settings.DefaultRemote = remote
	m.openStreamModal([]string{"Animes/Letra A/Ano"}, false)
	flat := func() string { return strings.ReplaceAll(strings.Join(strings.Fields(screen(m)), ""), "│", "") }
	want := strings.ReplaceAll(remote, " ", "")
	if !strings.Contains(flat(), want) {
		t.Errorf("not whole while another field is edited:\n%s", screen(m))
	}
	keys(m, "down")
	if view := flat(); strings.Contains(view, want) || !strings.Contains(view, "SeasonoftheWinter") {
		t.Errorf("the field being edited doesn't show its end:\n%s", screen(m))
	}
	assertFits(t, m.View(), 36, 50, "stream")
}

// Of the row in focus everything is on screen, what is said under it too, and
// the first one brings what the window has above it.
func TestFocusedRowIsWholeOnScreen(t *testing.T) {
	const w = 42
	body := []string{"Heading", ""}
	starts, ends := []int{}, []int{}
	for i := range 9 {
		starts = append(starts, len(body))
		body = append(body, fmt.Sprintf("› line %d", i), strings.Repeat("word ", 4+6*(i%3)), fmt.Sprintf("    end %d", i))
		ends = append(ends, len(body)-1)
	}
	for _, h := range []int{40, 18, 13} {
		m := muxTestModel(t, w, h)
		show := func(i int) string {
			return ansi.Strip(m.renderListModal(w, h, w-2, "T", body, "Esc", inView{first: starts[i], last: ends[i], top: i == 0}))
		}
		down, up := []int{0, 1, 2, 3, 4, 5, 6, 7, 8}, []int{7, 6, 5, 4, 3, 2, 1, 0, 8, 0}
		for _, i := range append(down, up...) {
			view := show(i)
			if !strings.Contains(view, fmt.Sprintf("line %d", i)) || !strings.Contains(view, fmt.Sprintf("end %d", i)) {
				t.Fatalf("%d rows: row %d isn't whole:\n%s", h, i, view)
			}
			if i == 0 && !strings.Contains(view, "Heading") {
				t.Fatalf("%d rows: the first row leaves the top out:\n%s", h, view)
			}
		}
		// Without room for all of it, the start is what is seen.
		tall := ansi.Strip(m.renderListModal(w, h, w-2, "T", append(slices.Clone(body), "› tall", strings.Repeat("word ", 400), "end"), "Esc", inView{first: len(body), last: len(body) + 2}))
		if !strings.Contains(tall, "› tall") {
			t.Fatalf("%d rows: the start of a tall row isn't on screen:\n%s", h, tall)
		}
	}
}

// The names of files break between words, or after what joins them, and never
// are wider than a line.
func TestWrapNameKeepsWordsWhole(t *testing.T) {
	for _, c := range []struct {
		in   string
		w    int
		want string
	}{
		{"○ Nipponsei - Charlotte Original Soundtrack.txt", 34, "○ Nipponsei - Charlotte Original|  Soundtrack.txt"},
		{"○ [Group]_Show_-_S01E01_(1920x1080_FLAC)_[ABCD1234].mkv", 34, "○ [Group]_Show_-_S01E01_|  (1920x1080_FLAC)_[ABCD1234].mkv"},
		{"01 Show.Name.S01E01.1080p.WEB-DL.DDP5.1.H.264-GROUP.mkv", 36, "01 Show.Name.S01E01.1080p.WEB-DL.|DDP5.1.H.264-GROUP.mkv"},
		{"Name_of_groups_and_anime_01.mkv", 28, "Name_of_groups_and_anime_|01.mkv"}, // not "….|mkv"
		{"○ 魔法使いの夜オリジナル.flac", 16, "○ 魔法使いの夜オ|  リジナル.flac"},
		{"○ ▸ OST do anime (3·2 GiB)", 16, "○ ▸ OST do anime|    (3·2 GiB)"},
		{"魔法使いの夜Soundtrack", 14, "魔法使いの夜|Soundtrack"},
		{"Anime_The_Name_DDP5.1sounds", 21, "Anime_The_Name_|DDP5.1sounds"},
		{"01 abcdefghijklmnopqrstuvwxyz", 12, "01 abcdefghi|jklmnopqrstu|vwxyz"},
		{"01 abcdefghijk", 12, "01|abcdefghijk"}, // whole on a line of its own
		{"exactly right", 7, "exactly|right"},
		{"            • item low in a forest", 18, "• item low in a|  forest"},
		{"か\u3099か\u3099か\u3099", 4, "か\u3099か\u3099|か\u3099"}, // an accent stays with its letter
		{"○ ", 10, "○"}, {"", 10, ""}, {"abc", 1, "a|b|c"},
	} {
		got := wrapName(c.in, c.w)
		if strings.Join(got, "|") != c.want {
			t.Errorf("wrapName(%q, %d) = %q, want %q", c.in, c.w, got, c.want)
		}
		for _, l := range got {
			if ansi.StringWidth(l) > c.w {
				t.Errorf("%q: %q is %d wide", c.in, l, ansi.StringWidth(l))
			}
		}
	}
}

// The folder of a list has its own name whole, in two lines if it takes them.
func TestFolderLines(t *testing.T) {
	const album = "2005.11.25 - Tomoyo After Original SoundTrack (KSLA-0020) VN"
	for _, c := range []struct {
		dir  string
		w    int
		want string
	}{
		{"Clannad/OST", 36, "◂ /Clannad/OST"},
		{"Clannad/OST/" + album, 80, "◂ /Clannad/OST/" + album},
		{"Clannad/OST/" + album, 36, "◂ …/OST/2005.11.25 - Tomoyo After|  Original SoundTrack (KSLA-0020) VN"},
		{"Clannad/OST/Album/CD1", 16, "◂ /Clannad/OST/|  Album/CD1"},
		{"A/" + album, 20, "◂ …/2005.11.25 -|  Tomoyo After…"},
	} {
		if got := strings.Join(folderLines(c.dir, c.w), "|"); got != c.want {
			t.Errorf("%q in %d columns: %q, want %q", c.dir, c.w, got, c.want)
		}
	}
}

// The windows with files show all of the name in focus without cutting its
// words, wherever in the list it is and with the keyboard of the phone open.
func TestWindowsShowTheNameInFocusWhole(t *testing.T) {
	const dir = "Animes/Letra A/Ano/OST"
	var names []string
	files := make(map[string][]byte)
	idx := &archive.ArchiveIndex{Target: "g:A/Ano.tar.enc"}
	for i := range 9 {
		n := fmt.Sprintf("%02d - Nipponsei Charlotte Original Soundtrack EndingThemes%d 日本語のタイトル Instrumental%d.mp3", i+1, i, i)
		names = append(names, n)
		files[dir+"/"+n] = []byte("ID3")
		idx.Entries = append(idx.Entries, crypto.TarEntryMeta{Path: dir + "/" + n, Size: 34 << 20})
	}
	for _, h := range []int{37, 21} {
		m := muxTestModel(t, 42, h)
		cloud := anitsutest.Serve(t, files)
		m.client = cloud.Client
		m.playLauncher = func(string) (player.Launcher, error) { return player.Launcher{Name: "none"}, nil }
		check := func(window string, cur func(i int)) {
			t.Helper()
			for _, i := range []int{0, 1, 2, 3, 4, 5, 6, 7, 8, 7, 6, 5, 4, 3, 2, 1, 0} {
				cur(i)
				view := ansi.Strip(m.View())
				assertFits(t, view, 42, h, window)
				var row []string
				for _, l := range strings.Split(view, "\n") {
					if _, l, ok := strings.Cut(l, "┃ "); ok {
						row = append(row, strings.Fields(strings.TrimRight(l, " │▌"))...)
					}
				}
				for _, word := range strings.Fields(names[i]) {
					if !slices.Contains(row, word) {
						t.Fatalf("%s, %d rows: %q isn't whole in row %d:\n%s", window, h, word, i, view)
					}
				}
			}
		}

		m.modal, m.peekName, m.peekTarget, m.peekIndex, m.peekCurDir = ModalRemotePeek, "Ano", idx.Target, idx, dir
		m.rebuildPeekRows()
		at := slices.IndexFunc(m.peekRows, func(r peekRow) bool { return strings.HasSuffix(r.Path, names[0]) })
		check("contents", func(i int) { m.peekCur = at + i })
		if n := strings.Count(strings.Join(strings.Fields(ansi.Strip(m.View())), ""), "LetraA/Ano/OST"); n != 1 {
			t.Errorf("%d rows: the folder is there %d times:\n%s", h, n, ansi.Strip(m.View()))
		}
		m.peekFilter = "instrumental3" // the row in focus tells where it is
		m.rebuildPeekRows()
		m.peekCur = 0
		if row := strings.Join(strings.Fields(strings.NewReplacer("│", "", "┃", "").Replace(ansi.Strip(m.View()))), ""); len(m.peekRows) != 1 || !strings.Contains(row, "○"+strings.Join(strings.Fields(dir+"/"+names[3]), "")) {
			t.Errorf("%d rows: no path in what was found:\n%s", h, ansi.Strip(m.View()))
		}
		m.peekFilter = ""

		for _, n := range names {
			m.selected[dir+"/"+n] = true
		}
		m.openSelectionModal()
		check("selection", func(i int) { m.selCur = i })
		m.openLayoutEditorFrom(ModalNone, m.selectedList())
		nodes := paths.BuildLayoutTree(m.activeLayoutTargets()).Nodes
		at = slices.IndexFunc(nodes, func(n paths.LayoutNode) bool { return strings.HasSuffix(n.Name, names[0]) })
		check("layout", func(i int) { m.selLayoutCur = at + i })

		m.Update(readyFrom(t, m.startPlay(playRequest{targets: []string{dir}})))
		if m.play.sess == nil {
			t.Fatalf("no session: %s", m.play.err)
		}
		t.Cleanup(m.play.sess.Close)
		m.modal = ModalPlay
		check("play", func(i int) { m.play.cur = i })
	}
}

// The matches of a merge show which files go together: the names are whole, up to
// the number that tells two extras apart, and only the folders are shortened.
func TestMuxReviewShowsTheNamesWhole(t *testing.T) {
	const folder = "Dr. Stone/Dr.STONE.S01.1080p.BluRay.Opus2.0.x265-akronnos/Extras/"
	inEveryLanguage(t, func(t *testing.T) {
		for _, h := range []int{37, 21} {
			m := muxTestModel(t, 42, h)
			m.openMux(ModalNone, []string{"local:/home/x/Dr. Stone"}, false)
			m.mux.phase = muxReview
			m.mux.review = muxPlanView{target: "/home/x/Animes"}
			var names [][]string
			for i := range 9 {
				video := fmt.Sprintf("Dr.STONE.S01NCED%d.1080p.BluRay.Opus2.0.x265-akronnos.mkv", i)
				subs := fmt.Sprintf("[Judas] Dr. Stone - S01 Creditless Ending %d.mkv", i)
				names = append(names, []string{video, subs})
				m.mux.review.rows = append(m.mux.review.rows, muxRow{
					job: &mux.Job{}, name: folder + video, ep: fmt.Sprintf("S01 NCED%d", i), off: true,
					from:   []muxFrom{{muxVideo, "Extras/" + video}, {muxSubs, "[Judas] Dr. Stone (Seasons 1-2) [BD 1080p]/[Judas] Dr. Stone S1/Extras/" + subs}},
					tracks: "video HEVC 1080p · audio jpn Opus (of the video) · subtitle eng PGS", sync: "−1.01 s",
				})
			}
			for _, i := range []int{0, 1, 2, 3, 4, 5, 6, 7, 8, 7, 6, 5, 4, 3, 2, 1, 0} {
				m.mux.cur = i
				view := screen(m)
				assertFits(t, view, 42, h, "mux review")
				var row []string
				for _, l := range strings.Split(view, "\n") {
					if _, l, ok := strings.Cut(l, "┃ "); ok {
						row = append(row, strings.TrimSpace(strings.TrimRight(l, " │▌")))
					}
				}
				all := strings.ReplaceAll(strings.Join(row, ""), " ", "")
				for name, times := range map[string]int{names[i][0]: 2, names[i][1]: 1} {
					if n := strings.Count(all, strings.ReplaceAll(name, " ", "")); n != times {
						t.Fatalf("%d rows: %q is there %d times in row %d, want %d:\n%s", h, name, n, i, times, view)
					}
				}
				for _, whole := range []string{"= video HEVC 1080p", "audio jpn Opus (of the video)", "subtitle eng PGS", muxFrom{role: muxVideo}.label() + "Extras/"} {
					if !slices.Contains(row, whole) {
						t.Fatalf("%d rows: no line with %q alone in row %d:\n%s", h, whole, i, view)
					}
				}
				if !strings.Contains(view, "S1/Extras/") || !strings.Contains(view, "−1.01 s") {
					t.Fatalf("%d rows: row %d lacks its folder or its sync:\n%s", h, i, view)
				}
			}
		}
	})
}

func TestWrapPartsKeepsThemWhole(t *testing.T) {
	for _, c := range []struct {
		in   string
		w    int
		want string
	}{
		{"video HEVC 1080p · audio jpn Opus", 40, "video HEVC 1080p · audio jpn Opus"},
		{"video HEVC 1080p · audio jpn Opus", 32, "video HEVC 1080p|audio jpn Opus"},
		{"a b · c d · e f", 9, "a b · c d|e f"},
		{"audio jpn Opus (of the video) · x", 16, "audio jpn Opus|(of the video)|x"},
		{"alone", 9, "alone"}, {"", 9, ""},
	} {
		if got := strings.Join(wrapParts(c.in, c.w), "|"); got != c.want {
			t.Errorf("wrapParts(%q, %d) = %q, want %q", c.in, c.w, got, c.want)
		}
	}
}

func TestTimeLeftStaysInOnePiece(t *testing.T) {
	if got := etaText(5 * time.Second); got != " · ETA\u00a000:05" {
		t.Errorf("5s: %q", got)
	}
	if got := etaText(0); got != "" {
		t.Errorf("unknown: %q", got)
	}
	for w := 24; w < 60; w++ {
		for _, l := range cardLines(styleMuted, "0/1 files · 25.0 MiB/114.4 MiB"+etaText(12*time.Hour+7*time.Second), w, 6) {
			if l = ansi.Strip(l); strings.Contains(l, "ETA") != strings.Contains(l, "12h00m07s") {
				t.Errorf("%d columns: %q", w, l)
			}
		}
	}
}

// releaseOnScreen opens the window on a release with a folder in each season.
func releaseOnScreen(m *Model, anime string) {
	m.compare.ctx = context.Background()
	m.openRelease("[#AnimeNSK] [Blu-Ray 1920x1080] [HEVC 10Bit]", []string{anime + "/Season 1/NSK", anime + "/Season 2/NSK"})
	what := m.peekFolder
	for _, p := range []string{"Season 1/NSK/[#AnimeNSK]_Ano_-_01_[Blu-Ray_1920x1080]_[HEVC_10Bit]_(7988BC5A).mkv", "Season 2/NSK/[#AnimeNSK]_Ano_-_13_[Blu-Ray_1920x1080]_[HEVC_10Bit]_(1D3EFC9D).mkv"} {
		what.Files = append(what.Files, compare.File{Path: p, Size: 1 << 30})
	}
	m.handleFolderPeek(msgFolderPeek{seq: m.peekSeq, what: what})
}

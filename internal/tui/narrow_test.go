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
	"anicli-tui/internal/compare"
	"anicli-tui/internal/crypto"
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

// On a phone, messages, hints and labels go on to the next line instead of
// losing their end. Only names in lists are shortened: the panel under the
// list has them whole.
func TestNothingIsCutOnNarrowScreens(t *testing.T) {
	const anime = "Animes/Letra A/Ano"
	peek := &archive.ArchiveIndex{Target: "g:A/Ano.tar.enc", Entries: []crypto.TarEntryMeta{{Path: "Ano/01.mkv", Size: 1 << 30}}}
	screens := []struct {
		name string
		open func(m *Model)
	}{
		{"stream", func(m *Model) { m.openStreamModal([]string{anime}, false) }},
		{"stream list", func(m *Model) { m.openStreamModal([]string{anime, "nyaa:12", "Animes/Letra B/Bo"}, true) }},
		{"stream replace", func(m *Model) {
			m.openStreamModal([]string{anime}, false)
			m.streamFocus, m.streamIfExists = 7, archive.IfExistsReplace
		}},
		{"download", func(m *Model) { m.openDownloadModal([]string{anime, "remote:g:A/Ano.tar.enc"}) }},
		{"codecs", func(m *Model) { m.openSkipCodecsModal(ModalStream) }},
		{"import", func(m *Model) { m.openImportListModal() }},
		{"export", func(m *Model) { m.openExportListModal("fila", "/l/fila.json") }},
		{"save list", func(m *Model) { m.openSaveListModal([]string{anime}) }},
		{"help", func(m *Model) { m.modal = ModalHelp }},
		{"palette", func(m *Model) { m.openPalette() }},
		{"mal login", func(m *Model) { m.openMALLoginModal() }},
		{"mal code", func(m *Model) {
			m.openMALLoginModal()
			m.malLoginStep, m.malLoginURL, m.malLoginNote = 1, "https://myanimelist.net/v1/oauth2/authorize?x=1", "Aguardando a autorização no navegador"
		}},
		{"mal edit", func(m *Model) { m.openMALEditFor(1, "Ano", 12, nil) }},
		{"selection", func(m *Model) { m.selected[anime] = true; m.openSelectionModal() }},
		{"layout", func(m *Model) { m.openLayoutEditorFrom(ModalNone, []string{anime}) }},
		{"sync", func(m *Model) {
			m.openAppSyncModal(false)
			m.syncReport = &appsync.Report{RemoteTarget: "g:.anicli/sync.tar.enc", Items: []appsync.PlanItem{{Key: "settings", Action: appsync.ActionMerge, Detail: "local mais novo que o remoto"}}}
		}},
		{"restore", func(m *Model) { m.openRemoteRestoreModal("g:A/Ano.tar.enc", "Ano.tar.enc", 1<<30, nil, nil, false) }},
		{"peek", func(m *Model) { m.modal, m.peekName, m.peekIndex = ModalRemotePeek, "Ano.tar.enc", peek }},
		{"peek error", func(m *Model) {
			m.modal, m.peekName, m.peekErr = ModalRemotePeek, "Ano.tar.enc", "senha incorreta ou contêiner danificado: não foi possível ler o índice"
		}},
		{"peek password", func(m *Model) {
			m.modal, m.peekName, m.peekNeedPass, m.peekErr = ModalRemotePeek, "Ano.tar.enc", true, "Senha incorreta: tente de novo com a senha do contêiner"
		}},
		{"peek loading", func(m *Model) { m.modal, m.peekName, m.peekLoading = ModalRemotePeek, "Ano.tar.enc", true }},
		{"torrent loading", func(m *Model) {
			m.modal, m.peekName, m.peekLoading, m.nyaaPeekSource = ModalRemotePeek, "Ano", true, "nyaa:12"
		}},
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
				job: &mux.Job{}, name: "Kage/[Eu] Kage no Jitsuryokusha ni Naritakute! - 02 [CRC32].mkv", ep: "S01E02", off: true,
				from:   []string{"vídeo: [BD] Kage - 02.mkv", "áudio: [TV] Kage - 02.mkv"},
				tracks: "vídeo HEVC 1080p · áudio jpn Opus (do vídeo) · áudio por AAC",
				sync:   "áudio −1,25 s · legenda igual ao vídeo (até a mudança)",
				notes:  []string{"a sincronia de [TV] Kage no Jitsuryokusha ni Naritakute! - 02 (1080p).mkv muda entre 09:27 e 10:37 (de −1,25 s para +1,25 s): os cortes são diferentes, e muda de novo depois"},
			}, {job: &mux.Job{}, name: "Kage/[Eu] K 01.mkv", ep: "S01E01", off: true}}}
		}},
		{"compare", func(m *Model) {
			long := compareSource("nyaa:12", "[Judas] Kage no Jitsuryokusha ni Naritakute! (Season 02) [1080p][HEVC x265 10bit][Dual-Audio]", 12, 25, 87, "jpn por eng spa", "por por eng spa fre ger")
			short := compareSource(anime, "Ano", 10, 20, 70, "jpn por", "por")
			c := &m.compare
			c.rows = []compareRow{{target: "nyaa:12", src: long}, {target: anime, src: short}, {target: "tosho:3", reading: true},
				{target: "nyaa:4", src: compare.Source{Target: "nyaa:4", Label: "Bo", Err: "demorou demais (torrent sem peers?)"}}}
			c.rows[0].src.Info.DurationSec, c.rows[1].src.Info.DurationSec = 50*60, 24*60
			c.want, c.query = 12, "Kage"
			c.in.SetValue("Kage no Jitsuryokusha ni Naritakute! 2nd Season")
			c.found = []compare.Found{{Target: "nyaa:5", Title: "[A] Kage S2", Site: "Nyaa", Size: 23 << 30, Seeders: 139, SeaDex: true}, {Target: "nyaa:6", Title: "[S] Kage S2 - 05", Site: "AnimeTosho", Size: 1 << 30, Seeders: 545, Loose: 12}}
			c.warnings = []string{"AnimeTosho: o site não respondeu: tempo esgotado (tente de novo em instantes)"}
			c.suggest()
			m.modal = ModalCompare
		}},
		{"compare, nothing to merge", func(m *Model) {
			m.compare.rows = []compareRow{{target: "nyaa:12", src: compareSource("nyaa:12", "Ano", 12, 25, 87, "por", "por")}, {target: anime, src: compareSource(anime, "Ano", 12, 20, 70, "por", "por")}}
			m.compare.cur = 2
			m.compare.searchErr = "o site não respondeu: tempo esgotado (tente de novo em instantes)"
			m.modal = ModalCompare
		}},
		{"backup, missing", func(m *Model) { openTestBackup(t, m, backupMissing) }},
		{"backup, partial", func(m *Model) {
			openTestBackup(t, m, backupPartial)
			m.backup.feed, m.backup.done, m.backup.total = &backupFeed{}, 12, 37
		}},
		{"backup, whole", func(m *Model) {
			openTestBackup(t, m, backupWhole)
			m.backup.warning = "dropbox:Animes não respondeu (rclone: exit status 1). O que há nele não aparece aqui."
		}},
		{"backup, copies", func(m *Model) { openTestBackup(t, m, backupCopies) }},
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
			m.del.found.items[0].gone, m.del.found.items[1].err = true, errors.New("rclone deletefile falhou: exit status 1 (googleapi: Error 403: The user does not have sufficient permissions for this file., insufficientFilePermissions)")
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
			j, _ := m.addJobAt(-1, "join", "Juntar SG → g2", &queue.Job{}, "", "")
			j.Done = true
			j.Tracker.SetStage(transfer.StageDone, "Elfen_Lied.tar.enc agora é um arquivo só, de 14.2 GiB, em gdrive-da-outra-conta:Animes; os antigos estão na lixeira de gdrive:Animes")
		}},
		{"moving", func(m *Model) {
			m.tab = TabTransfers
			j, _ := m.addJobAt(-1, "move", "SG → g2", &queue.Job{}, "", "")
			j.Tracker.InitFiles([]string{"Elfen_Lied.tar.enc"}, []int64{4 << 30})
			j.Tracker.SetStage(transfer.StageMoving, "Movendo Elfen_Lied.tar.enc para gdrive:Animes")
			j.Tracker.SetActivity("Passando por aqui: gdrive não vê a pasta do backup de gdrive-da-outra-conta")
			j.Tracker.SetFileBytes("Elfen_Lied.tar.enc", 1<<30, 4<<30)
		}},
		{"moved", func(m *Model) {
			m.tab = TabTransfers
			j, _ := m.addJobAt(-1, "move", "Mover SG → g2", &queue.Job{}, "", "")
			j.Done = true
			j.Tracker.SetStage(transfer.StageDone, "3 arquivo(s) movido(s) para gdrive-da-outra-conta:Animes; os originais estão na lixeira de gdrive:Animes")
		}},
		{"remotes, one over its limit", func(m *Model) {
			m.settings.DefaultRemote, m.settings.ExtraRemotes = "gdrive:Animes", []string{"dropbox:Animes"}
			m.openRemotes()
			m.remotes.room = map[string]remoteRoom{"gdrive:Animes": roomOf(archive.Space{Free: 14 << 30, Total: 15 << 30, Used: 1 << 30, Trashed: 2 << 20}, nil), "dropbox:Animes": roomOf(archive.Space{Total: 15 << 30, Used: 1772 << 30, Trashed: 620 << 30}, nil)}
		}},
		{"inspect torrent", func(m *Model) { m.modal, m.inspectLoading, m.inspectTarget = ModalInspect, true, "nyaa:12" }},
		{"play", func(m *Model) { m.modal = ModalPlay }},
		{"remotes", func(m *Model) {
			m.settings.DefaultRemote, m.settings.ExtraRemotes = "gdrive:Animes", []string{"gdrive-da-outra-conta:Animes"}
			m.openRemotes()
			m.remotes.room = map[string]remoteRoom{"gdrive:Animes": {said: "1,20 GiB livres de 15,00 GiB"}, "gdrive-da-outra-conta:Animes": {said: "espaço livre desconhecido"}}
		}},
		{"remotes adding", func(m *Model) { m.openRemotes() }},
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
			f.stage, f.unread, f.trash.Crypt, f.trash.Whole = trashTold, "Não sei se o backup tem o que há nestes contêineres. Não deu para ler o backup: tempo esgotado", true, false
			f.fates.Store(nil)
		}},
		{"trash, asked again", func(m *Model) { trashScreen(m); m.askEmptyTrash() }},
		{"trash being emptied", func(m *Model) { trashScreen(m); m.trash.going = "Esvaziando…" }},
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
			m.trash.note = "Não deu para restaurar. " + m.trash.found.containers[0].Name + ": o Google respondeu: The user does not have sufficient permissions for this file"
		}},
		{"trash that changed", func(m *Model) {
			trashScreen(m)
			m.trash.failed = "Não deu para esvaziar: " + archive.ErrChanged.Error()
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
			m.settings.SyncRemote, m.settings.DefaultPassword = "gdrive:AnitsuSync", "senha"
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
			j.Tracker.SetError(errors.New("rclone rcat falhou: exit status 1 (googleapi: Error 503: Backend Error, backendError)"))
			j.retryAt = time.Now().Add(4 * time.Minute)
			l, _ := m.addJobAt(-1, "download", "↓ Sousou no Frieren", &queue.Job{}, "", "")
			l.left = true
			l.Tracker.SetStage(transfer.StageIdle, "Ficou da última vez · falhou: senha incorreta ou arquivo corrompido")
		}},
		{"watching, nothing yet", func(m *Model) {
			m.watch = newWatch(t, nil)
			m.openWatch()
		}},
		{"remote warning", func(m *Model) {
			m.tab, m.settings.DefaultRemote, m.remoteDir = TabRemote, "gdrive:Animes", "gdrive:Animes"
			m.remoteWarn = "gdrive2:Animes não respondeu: demorou demais"
		}},
		{"library off", func(m *Model) { m.openLibrary() }},
		{"library error", func(m *Model) {
			m.openLibrary()
			m.library.err = "a porta 8730 já está em uso: a biblioteca está ligada em outra janela do anicli, ou outro programa usa essa porta (library_port muda)"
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
			m.setToast("Erro ao salvar a lista: sem permissão para gravar em /home/x/listas/fila.json", true)
		}},
		{"nyaa error", func(m *Model) {
			m.tab, m.searchSource, m.nyaaErr = TabSearch, searchNyaa, "o site não respondeu: tempo esgotado (tente de novo em instantes)"
		}},
		{"nyaa empty", func(m *Model) { m.tab, m.searchSource = TabSearch, searchNyaa }},
		{"tosho error", func(m *Model) {
			m.tab, m.searchSource, m.tosho.err = TabSearch, searchTosho, "o AnimeTosho não respondeu: tempo esgotado (tente de novo)"
		}},
		{"tosho empty", func(m *Model) { m.tab, m.searchSource = TabSearch, searchTosho }},
		{"login", func(m *Model) { m.loggedIn, m.loginCur = false, 2 }},
		{"login link", func(m *Model) {
			m.loggedIn, m.loginURL, m.loginNote = false, "https://discord.com/oauth2/authorize?client_id=1", "Abra o link em qualquer aparelho e cole a resposta aqui"
		}},
		{"local error", func(m *Model) {
			m.tab, m.localErr = TabLocal, "open /home/x/animes: permission denied por falta de acesso"
		}},
	}
	for tab := TabBrowser; tab <= TabSettings; tab++ {
		screens = append(screens, struct {
			name string
			open func(m *Model)
		}{fmt.Sprintf("empty tab %d", tab), func(m *Model) { m.tab = tab }})
	}
	for _, dim := range [][2]int{{42, 60}, {36, 64}} {
		for _, sc := range screens {
			m := muxTestModel(t, dim[0], dim[1])
			m.settings.DownloadDir, m.settings.TempDir = "/home/x/Animes", "/home/x/tmp"
			sc.open(m)
			view := m.View()
			assertFits(t, view, dim[0], dim[1], sc.name)
			if cut := cutTexts(t, screen(m)); len(cut) > 0 {
				t.Errorf("%s at %d columns:\n%s", sc.name, dim[0], strings.Join(cut, "\n"))
			}
		}
	}
}

// deleteScreen asks about three things that have everything to say.
func deleteScreen(m *Model, trash, mixed bool) {
	m.modal = ModalDelete
	m.del = deleteState{stop: func() {}, found: &deleteFound{trash: trash, mixed: mixed, doubt: []string{"dropbox:Animes/Letra W/When_They_Cry.tar.enc"}, items: []deleteItem{
		{name: "[Shadow_Garden]_Kage_no_Jitsuryokusha_ni_Naritakute!_2nd_Season_[BDRip_1080p_HEVC_FLAC].tar.enc", where: "gdrive:Animes/0-9", what: "em 3 partes", size: 45 << 30, loses: true, lines: []string{
			"✗ Você perde: Kage no Jitsuryokusha ni Naritakute! 2nd season (12 ep)", "! Você perde 20 extras (aberturas, especiais, menus)", "! 4.1 GiB não são vídeo (músicas, capas): isso não foi comparado"}},
		{name: "Letra C", where: "gdrive:Animes", what: "2 contêineres e 1 outro arquivo", size: 25 << 30, lines: []string{
			glyphArchive + " Charlotte.tar.enc · 14.1 GiB", "  ✓ Charlotte (13 ep): fica outra versão em Charlotte: 14 ep · 7.0 GiB · [Anitsu] [BD 1080p]",
			glyphArchive + " Outro.tar.enc · 1.0 GiB", "  ? Mudou depois que foi lido, então não sei o que há nele. D lê de novo."}},
		{name: "SG.tar.enc", where: "gdrive:Animes/Letra S", err: errors.New("está em uso: ↓ Steins;Gate")},
	}}}
}

// trashScreen has a trash with something of each kind.
func trashScreen(m *Model) {
	m.settings.DefaultRemote = "gdrive-da-outra-conta:Animes"
	m.modal = ModalTrash
	f := &trashFound{stage: trashReads, trash: archive.Trash{Root: "gdrive-da-outra-conta:", Whole: true, Files: make([]archive.RemoteEntry, 107)}, hidden: 3 << 30,
		missing: []string{"gdrive-da-outra-conta:Animes/Letra K/[Shadow_Garden]_Kage_no_Jitsuryokusha_ni_Naritakute!.tar.enc"},
		ours:    []trashPlace{{"Animes/", 15, 384 << 20}}, rest: []trashPlace{{"Uploads/", 68, 213 << 30}, {"Uma apresentação da faculdade com um nome bem comprido.pptx", 1, 5 << 30}}}
	in := []string{"gdrive-da-outra-conta:Animes/Letra K/Kage_no_Jitsuryokusha_ni_Naritakute!_2nd_Season.tar.enc"}
	g := &backup.Group{Title: "Kage no Jitsuryokusha ni Naritakute! 2nd season"}
	read := backup.Container{Read: true}
	fates := []backup.Fate{
		{Container: read, Seasons: []backup.SeasonFate{{Group: g, Has: 1, Lost: []string{"1"}}}, Extras: 20, Other: 4 << 30},
		{Container: backup.Container{Err: "outra senha, ou o arquivo está incompleto"}},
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
	m.trash = trashState{remote: "gdrive-da-outra-conta:Animes", ctx: context.Background(), stop: func() {}, found: f, marked: make(map[string]bool)}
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
		Errs:  []error{nil, nil, errors.New("a pasta em que estava, Animes/Letra K/[Shadow_Garden]_Kage_no_Jitsuryokusha_ni_Naritakute!, também está na lixeira, e já há outra no lugar dela: dá para restaurar pelo site, drive.google.com, e juntar as duas lá")},
		Dirs:  []string{"Animes/Letra K/[Shadow_Garden]_Kage_no_Jitsuryokusha_ni_Naritakute!"}, Along: []archive.RemoteEntry{{ID: "x", Size: 3 << 30}},
	}})
}

func TestTransferCardsShowWholeMessages(t *testing.T) {
	job := func(m *Model, label string, set func(*transfer.Tracker)) {
		tr := transfer.NewTracker("", nil)
		set(tr)
		m.jobs = append(m.jobs, &TransferJob{Label: label, Tracker: tr, Done: true, ID: len(m.jobs) + 1})
	}
	for _, w := range []int{42, 36} {
		m := muxTestModel(t, w, 44)
		m.tab = TabTransfers
		job(m, "↑ Stream Ano [BD]", func(tr *transfer.Tracker) {
			tr.Warn("parte danificada: Corpse_Party_Tortured_Souls.part2.tar.enc")
			tr.SetStage(transfer.StageDone, "3 arquivo(s) adicionado(s) a Corpse_Party_Tortured_Souls.tar.enc; 1 já estava(m) lá")
		})
		job(m, "↑ Stream Bo", func(tr *transfer.Tracker) {
			tr.SetStage(transfer.StageDone, "Upload criptografado concluído: gdrive:Animes/Letra C/Corpse_Party_Tortured_Souls.tar.enc")
		})
		job(m, "↓ Cid", func(tr *transfer.Tracker) {
			tr.SetError(errors.New("rclone rcat falhou: googleapi: Error 403: The user's Drive storage quota has been exceeded"))
		})
		view := screen(m)
		assertFits(t, m.View(), w, 44, "transfers")
		if cut := cutTexts(t, view); len(cut) > 0 {
			t.Errorf("cut at %d columns:\n%s", w, strings.Join(cut, "\n"))
		}
		flat := strings.ReplaceAll(strings.Join(strings.Fields(view), ""), "│", "")
		for _, want := range []string{"adicionado(s)aCorpse_Party_Tortured_Souls.tar.enc;1jáestava(m)lá", "part2.tar.enc", "LetraC/Corpse_Party_Tortured_Souls.tar.enc", "quotahasbeenexceeded"} {
			if !strings.Contains(flat, want) {
				t.Errorf("%d columns: no %q in\n%s", w, want, view)
			}
		}
	}
}

// A path that is wider than a line breaks after a "/", and what comes after it
// goes on in its last line.
func TestWrapWordsBreaksLongPaths(t *testing.T) {
	for in, want := range map[string]string{
		"até 4 GiB em /home/fulano/.cache/anicli/temp, e há 1 GiB": "até 4 GiB em|/home/fulano/.cache/|anicli/temp, e há 1 GiB",
		"/home/fulano/.cache/anicli e mais":                        "/home/fulano/.cache/|anicli e mais",
		"em /home/fulano/Downloads/Anitsu/":                        "em|/home/fulano/Downloads/|Anitsu/",
		"abcdefghijklmnopqrstuvwxyzabcdefghijklmnopqrstuvwxyz fim": "abcdefghijklmnopqrstuvwx|yzabcdefghijklmnopqrstuv|wxyz fim",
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
		{"curto", 10, []string{"curto"}},
		{red("  [ ] Baixar OST junto (Espaço)"), 20, []string{"  [ ] Baixar OST", "      junto (Espaço)"}},
		{red("› Layout: Personalizar"), 16, []string{"› Layout:", "  Personalizar"}},
		{"g:Letra C/Corpse_Party_Tortured.tar.enc", 20, []string{"g:Letra C/Corpse_", "Party_Tortured.tar.e", "nc"}},
		{"faltam 2 GiB em /tmp/anicli e há", 17, []string{"faltam 2 GiB em", "/tmp/anicli e há"}},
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
		{"[Enter] Iniciar · [Ctrl+L] Layout · [Esc]", 60, "[Enter] Iniciar · [Ctrl+L] Layout · [Esc]"},
		{"[Enter] Iniciar · [Ctrl+L] Layout · [Esc]", 34, "↵ Iniciar · ^L Layout · Esc"},
		{"↵ Mesclar · ␣ · t Faixas · Esc", 28, "↵ Mesclar · t Faixas · Esc"},
		{"[Enter] Autorizar · [Tab] Campo · [Esc]", 28, "↵ Autorizar · Esc"},
		{"[u] Tentar de novo · [Esc] Fechar", 28, "u Tentar de novo · Esc"},
		{"n:Pasta r:Ren m:Mov u:Sub L:Lst Esc", 34, "n:Pasta r:Ren m:Mov u:Sub Esc"},
	} {
		if got := fitHint(c.in, c.w); got != c.want {
			t.Errorf("fitHint(%q, %d) = %q, want %q", c.in, c.w, got, c.want)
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
	const remote = "gdrive:Backups/Animes/Dublados/Temporada de Inverno"
	m := muxTestModel(t, 36, 50)
	m.settings.DefaultRemote = remote
	m.openStreamModal([]string{"Animes/Letra A/Ano"}, false)
	flat := func() string { return strings.ReplaceAll(strings.Join(strings.Fields(screen(m)), ""), "│", "") }
	want := strings.ReplaceAll(remote, " ", "")
	if !strings.Contains(flat(), want) {
		t.Errorf("not whole while another field is edited:\n%s", screen(m))
	}
	keys(m, "down")
	if view := flat(); strings.Contains(view, want) || !strings.Contains(view, "TemporadadeInverno") {
		t.Errorf("the field being edited doesn't show its end:\n%s", screen(m))
	}
	assertFits(t, m.View(), 36, 50, "stream")
}

// Of the row in focus everything is on screen, what is said under it too, and
// the first one brings what the window has above it.
func TestFocusedRowIsWholeOnScreen(t *testing.T) {
	const w = 42
	body := []string{"Cabeçalho", ""}
	starts, ends := []int{}, []int{}
	for i := range 9 {
		starts = append(starts, len(body))
		body = append(body, fmt.Sprintf("› linha %d", i), strings.Repeat("palavra ", 4+6*(i%3)), fmt.Sprintf("    fim %d", i))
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
			if !strings.Contains(view, fmt.Sprintf("linha %d", i)) || !strings.Contains(view, fmt.Sprintf("fim %d", i)) {
				t.Fatalf("%d rows: row %d isn't whole:\n%s", h, i, view)
			}
			if i == 0 && !strings.Contains(view, "Cabeçalho") {
				t.Fatalf("%d rows: the first row leaves the top out:\n%s", h, view)
			}
		}
		// Without room for all of it, the start is what is seen.
		tall := ansi.Strip(m.renderListModal(w, h, w-2, "T", append(slices.Clone(body), "› alta", strings.Repeat("palavra ", 400), "fim"), "Esc", inView{first: len(body), last: len(body) + 2}))
		if !strings.Contains(tall, "› alta") {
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
		{"○ [Grupo]_Show_-_S01E01_(1920x1080_FLAC)_[ABCD1234].mkv", 34, "○ [Grupo]_Show_-_S01E01_|  (1920x1080_FLAC)_[ABCD1234].mkv"},
		{"01 Show.Name.S01E01.1080p.WEB-DL.DDP5.1.H.264-GROUP.mkv", 36, "01 Show.Name.S01E01.1080p.WEB-DL.|DDP5.1.H.264-GROUP.mkv"},
		{"Nome_do_grupo_e_do_anime_01.mkv", 28, "Nome_do_grupo_e_do_anime_|01.mkv"}, // not "….|mkv"
		{"○ 魔法使いの夜オリジナル.flac", 16, "○ 魔法使いの夜オ|  リジナル.flac"},
		{"○ ▸ OST do anime (3·2 GiB)", 16, "○ ▸ OST do anime|    (3·2 GiB)"},
		{"魔法使いの夜Soundtrack", 14, "魔法使いの夜|Soundtrack"},
		{"Anime_Com_Nome_DDP5.1canais", 21, "Anime_Com_Nome_|DDP5.1canais"},
		{"01 abcdefghijklmnopqrstuvwxyz", 12, "01 abcdefghi|jklmnopqrstu|vwxyz"},
		{"01 abcdefghijk", 12, "01|abcdefghijk"}, // whole on a line of its own
		{"palavra exata", 7, "palavra|exata"},
		{"            • item fundo na árvore", 18, "• item fundo na|  árvore"},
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
		n := fmt.Sprintf("%02d - Nipponsei Charlotte Original Soundtrack Encerramento%d 日本語のタイトル Instrumental%d.mp3", i+1, i, i)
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

func TestTimeLeftStaysInOnePiece(t *testing.T) {
	if got := etaText(5 * time.Second); got != " · ETA\u00a000:05" {
		t.Errorf("5s: %q", got)
	}
	if got := etaText(0); got != "" {
		t.Errorf("unknown: %q", got)
	}
	for w := 24; w < 60; w++ {
		for _, l := range cardLines(styleMuted, "0/1 arq · 25.0 MiB/114.4 MiB"+etaText(12*time.Hour+7*time.Second), w, 6) {
			if l = ansi.Strip(l); strings.Contains(l, "ETA") != strings.Contains(l, "12h00m07s") {
				t.Errorf("%d columns: %q", w, l)
			}
		}
	}
}

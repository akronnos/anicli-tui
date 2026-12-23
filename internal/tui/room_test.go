package tui

import (
	"archive/tar"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/archive"
	"anicli-tui/internal/crypto"
	"anicli-tui/internal/inspect"
	"anicli-tui/internal/nyaa"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/transfer"
)

// smallDisk makes dir a disk of size bytes.
func smallDisk(t *testing.T, dir string, size int64) {
	t.Helper()
	old := transfer.RoomAt
	t.Cleanup(func() { transfer.RoomAt = old })
	transfer.RoomAt = func(string) transfer.Room {
		left := size
		_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				left -= transfer.OnDisk(p)
			}
			return nil
		})
		return transfer.Room{Bytes: max(0, left)}
	}
}

const roomPass = "senha"

// boxOf writes a container with episodes of 8 KiB, and reads its index.
func boxOf(t *testing.T, episodes int) (target string, idx *archive.ArchiveIndex) {
	t.Helper()
	target = filepath.Join(t.TempDir(), "Show.tar.enc")
	f, err := os.Create(target)
	if err != nil {
		t.Fatal(err)
	}
	ew, err := crypto.NewEncryptWriter(f, roomPass)
	if err != nil {
		t.Fatal(err)
	}
	tw := tar.NewWriter(ew)
	for i := range episodes {
		err = errors.Join(err, tw.WriteHeader(&tar.Header{Name: fmt.Sprintf("Show/ep%d.mkv", i+1), Mode: 0o644, Size: 8 << 10}))
		_, werr := tw.Write(make([]byte, 8<<10))
		err = errors.Join(err, werr)
	}
	if err := errors.Join(err, tw.Close(), ew.Close(), f.Close()); err != nil {
		t.Fatal(err)
	}
	if idx, err = archive.Peek(t.Context(), target, archive.PeekOptions{Password: roomPass}); err != nil {
		t.Fatal(err)
	}
	return target, idx
}

func restored(dest string) int {
	left, _ := os.ReadDir(filepath.Join(dest, "Show"))
	return len(left)
}

// seeRoom lets the open window hear about the disk.
func seeRoom(t *testing.T, m *Model) {
	t.Helper()
	msg, ok := next[msgRoom](runCmd(m.syncRoom()), 10*time.Second)
	if !ok {
		t.Fatal("the disk wasn't looked at")
	}
	m.Update(msg)
}

func openRestore(m *Model, target string, idx *archive.ArchiveIndex, dest string) {
	m.openRemoteRestoreModal(target, "Show.tar.enc", 30<<10, idx, nil, false)
	m.restoreDestIn.SetValue(dest)
	m.restorePassIn.SetValue(roomPass)
	m.room = roomState{}
}

// flat is the screen as a single line of text.
func flat(m *Model) string {
	return strings.Join(strings.Fields(strings.NewReplacer("│", " ", "┃", " ").Replace(screen(m))), " ")
}

// The restore window says what doesn't fit, and Enter then brings only what
// does. Once there is room, r brings the rest.
func TestRestoreWindowBringsWhatFits(t *testing.T) {
	file := filepath.Join(t.TempDir(), "queue.json")
	m := queueModel(t, file)
	target, idx := boxOf(t, 3)
	dest := t.TempDir()
	smallDisk(t, dest, 20<<10)
	openRestore(m, target, idx, dest)
	if v := flat(m); !strings.Contains(v, "Vendo o espaço livre") {
		t.Errorf("before the answer:\n%s", v)
	}
	seeRoom(t, m)
	if v := flat(m); !strings.Contains(v, "! Não cabe tudo: são 24.0 KiB e há 20.0 KiB livres. Só vêm 2 arquivos, de 3") {
		t.Fatalf("says:\n%s", v)
	}
	m.tab = TabTransfers
	keys(m, "enter")
	if m.modal != ModalNone || len(m.jobs) != 1 {
		t.Fatalf("Enter didn't start it: modal %v, %d jobs", m.modal, len(m.jobs))
	}
	snap := waitJob(t, m, m.jobs[0])
	if snap.Stage != transfer.StageError || restored(dest) != 2 || !strings.Contains(snap.Message, "não cabe mais em") {
		t.Fatalf("ended in %v (%s) with %d files", snap.Stage, snap.Message, restored(dest))
	}
	if v := flat(m); !strings.Contains(v, "Fica guardada: r traz o que couber · x descarta") {
		t.Errorf("the card says:\n%s", v)
	}
	if jobs := kept(t, file); len(jobs) != 1 || !jobs[0].WhatFits || !jobs[0].NoRoom || jobs[0].Retry {
		t.Errorf("kept %+v", jobs)
	}

	smallDisk(t, dest, 24<<10)
	keys(m, "r")
	waitUntil(t, "the rest", func() bool { return len(kept(t, file)) == 0 })
	if restored(dest) != 3 {
		t.Errorf("then has %d files", restored(dest))
	}

	openRestore(m, target, idx, dest)
	seeRoom(t, m)
	if v := flat(m); !strings.Contains(v, "✓ Já está tudo lá") {
		t.Errorf("with all of it there:\n%s", v)
	}
	keys(m, "esc")
}

func TestRestoreWindowWhenNothingFits(t *testing.T) {
	file := filepath.Join(t.TempDir(), "queue.json")
	m := queueModel(t, file)
	target, idx := boxOf(t, 2)
	dest := t.TempDir()
	smallDisk(t, dest, 5<<10)
	openRestore(m, target, idx, dest)
	seeRoom(t, m)
	if v := flat(m); !strings.Contains(v, "✗ Não cabe: são 16.0 KiB e há 5.0 KiB livres") {
		t.Errorf("says:\n%s", v)
	}
	keys(m, "enter")
	if m.modal != ModalRemoteRestore || len(m.jobs) != 0 || !strings.Contains(flat(m), "Nada cabe lá") || m.restoreFocus != 0 {
		t.Fatalf("Enter: modal %v, %d jobs, focus %d:\n%s", m.modal, len(m.jobs), m.restoreFocus, flat(m))
	}

	// Another folder is another question: the answer above isn't about it.
	other := t.TempDir()
	m.restoreDestIn.SetValue(other)
	if _, no := m.roomVerdict(); no != "" {
		t.Error("another folder was refused too")
	}
	smallDisk(t, other, 16<<10)
	seeRoom(t, m)
	if v := flat(m); !strings.Contains(v, "✓ Cabe: são 16.0 KiB e há lugar para 16.0 KiB") {
		t.Errorf("in another folder:\n%s", v)
	}
	keys(m, "enter")
	waitUntil(t, "the restore", func() bool { return len(m.jobs) == 1 && len(kept(t, file)) == 0 })
	if restored(other) != 2 || restored(dest) != 0 {
		t.Errorf("has %d files there and %d in the full one", restored(other), restored(dest))
	}
}

// Enter before the window knows: the job looks for itself, brings nothing and
// is kept. r then brings what fits, and that is remembered.
func TestRefusedRestoreBringsWhatFitsWithR(t *testing.T) {
	file := filepath.Join(t.TempDir(), "queue.json")
	m := queueModel(t, file)
	target, _ := boxOf(t, 3)
	dest := t.TempDir()
	smallDisk(t, dest, 10<<10)
	openRestore(m, target, nil, dest)
	m.tab = TabTransfers
	keys(m, "enter")
	snap := waitJob(t, m, m.jobs[0])
	if want := "não cabe em " + dest + ": são 24.0 KiB e há 10.0 KiB livres"; snap.Message != want || restored(dest) != 0 {
		t.Fatalf("ended with %q and %d files", snap.Message, restored(dest))
	}
	if jobs := kept(t, file); len(jobs) != 1 || jobs[0].WhatFits || !jobs[0].NoRoom {
		t.Errorf("kept %+v", jobs)
	}
	m.jobsMu.Lock()
	first := m.jobs[0]
	m.jobsMu.Unlock()
	keys(m, "r")
	waitUntil(t, "what fits", func() bool {
		m.jobsMu.Lock()
		j := m.jobs[0]
		done := j != first && j.Done
		m.jobsMu.Unlock()
		return done && restored(dest) == 1
	})
	if jobs := kept(t, file); len(jobs) != 1 || !jobs[0].WhatFits || !jobs[0].NoRoom {
		t.Errorf("then kept %+v", jobs)
	}
}

func TestDownloadWindowTellsWhatFits(t *testing.T) {
	file := filepath.Join(t.TempDir(), "queue.json")
	m := queueModel(t, file)
	target, idx := boxOf(t, 3)
	m.peekCache = map[string]*archive.ArchiveIndex{target: idx}
	m.folderSizes = map[string]cachedFolderSize{"Animes/Letra S/Show": {Bytes: 5 << 30}}
	m.curPath, m.allFiles = "Animes/Letra S", []anitsu.FileInfo{{Name: "Show", IsDirectory: true}, {Name: "filme.mkv", Size: 3 << 30}}
	item := nyaa.TorrentItem{ID: "123", Title: "[Sub] Show", ViewURL: "https://nyaa.si/view/123", SizeBytes: 2 << 30}
	m.nyaaItems = []nyaa.TorrentItem{item}
	for _, tc := range []struct {
		targets []string
		want    int64
	}{
		{[]string{"Animes/Letra S/Show"}, 5 << 30},
		{[]string{"Animes/Letra S/filme.mkv", "Animes/Letra S/Show"}, 8 << 30},
		{[]string{"Animes/Letra S/Outro"}, 0},
		{[]string{"Animes/Letra S/Show", "Animes/Letra S/Outro"}, 0},
		{[]string{paths.FormatRemotePartialTarget(target, "")}, 24 << 10},
		{[]string{paths.FormatRemotePartialTarget(target, "Show/ep2.mkv")}, 8 << 10},
		{[]string{"remote:g:A/Outro.tar.enc"}, 0},
		{[]string{torrentItemTarget(item)}, 2 << 30},
		{[]string{"nyaa:999"}, 0},
	} {
		if got := m.knownBytes(tc.targets); got != tc.want {
			t.Errorf("%q have %d bytes, want %d", tc.targets, got, tc.want)
		}
	}

	dest := t.TempDir()
	smallDisk(t, dest, 10<<10)
	open := func(size int64) string {
		smallDisk(t, dest, size)
		m.openDownloadModal([]string{paths.FormatRemotePartialTarget(target, "")})
		m.dlDestIn.SetValue(dest)
		m.dlPassIn.SetValue(roomPass)
		m.room = roomState{}
		seeRoom(t, m)
		return flat(m)
	}
	if v := open(30 << 10); !strings.Contains(v, "✓ Cabe: são até 24.0 KiB e há lugar para 30.0 KiB") {
		t.Errorf("with room says:\n%s", v)
	}
	if v := open(10 << 10); !strings.Contains(v, "! Pode não caber tudo: são até 24.0 KiB e há 10.0 KiB livres. Vem o que couber") {
		t.Errorf("says:\n%s", v)
	}
	keys(m, "enter")
	if len(m.jobs) != 1 {
		t.Fatalf("Enter didn't start it:\n%s", screen(m))
	}
	if snap := waitJob(t, m, m.jobs[0]); snap.Stage != transfer.StageError || restored(dest) != 1 {
		t.Errorf("ended with %q and %d files", snap.Message, restored(dest))
	}
}

// The download window adds up by itself what isn't known yet.
func TestDownloadWindowAddsUpTheSize(t *testing.T) {
	m := queueModel(t, filepath.Join(t.TempDir(), "queue.json"))
	show := filepath.Join(t.TempDir(), "Show")
	for _, f := range []string{"ep1.mkv", "ep2.mkv", "OST/1.flac"} {
		p := filepath.Join(show, filepath.FromSlash(f))
		if err := errors.Join(os.MkdirAll(filepath.Dir(p), 0o755), os.WriteFile(p, make([]byte, 8<<10), 0o644)); err != nil {
			t.Fatal(err)
		}
	}
	dest := t.TempDir()
	smallDisk(t, dest, 30<<10)
	open := func(name string) tea.Cmd {
		cmd := m.openDownloadModal([]string{paths.FormatLocalTarget(filepath.Join(show, name))})
		m.dlDestIn.SetValue(dest)
		return cmd
	}
	says := func(want string) {
		t.Helper()
		m.room = roomState{}
		seeRoom(t, m)
		if v := flat(m); !strings.Contains(v, want) {
			t.Errorf("doesn't say %q:\n%s", want, screen(m))
		}
	}
	first := open("")
	says("Somando o tamanho. Lá há lugar para 30.0 KiB")
	if !m.isAnimating() {
		t.Error("the spinner stands still")
	}
	second := open("ep1.mkv")
	m.Update(first())
	says("Somando o tamanho. Lá") // that was about what another window had
	m.Update(second())
	says("✓ Cabe: são até 8.0 KiB e há lugar para 30.0 KiB")

	m.Update(open("")())
	says("✓ Cabe: são até 24.0 KiB e há lugar para 30.0 KiB")
	m.openLayoutEditorFrom(ModalDownload, m.dlTargets)
	m.selLayoutTargets = []string{paths.FormatLocalTarget(filepath.Join(show, "OST"))}
	m.Update(m.finishLayoutReturn()())
	says("✓ Cabe: são até 8.0 KiB e há lugar para 30.0 KiB")

	m.Update(open("sumiu")())
	says("Lá há lugar para 30.0 KiB")
	if strings.Contains(flat(m), "Somando") || m.isAnimating() {
		t.Errorf("still adds up:\n%s", screen(m))
	}
}

// A folder is remembered with all that is in it, and only if all of it was
// added up.
func TestSizesRememberedAreOfWholeFolders(t *testing.T) {
	const world = "worldsub:/0:/Show [BD]"
	for _, tc := range []struct {
		targets []string
		files   []string // each is 1 GiB
		want    map[string]cachedFolderSize
	}{
		{[]string{"A/Show/ep1.mkv"}, []string{"A/Show/ep1.mkv"}, map[string]cachedFolderSize{"A/Show/ep1.mkv": {1 << 30, 1, 1}}},
		{[]string{"A/Show"}, []string{"A/Show/ep1.mkv", "A/Show/OST/1.flac", "A/Show/S2/BD/ep1.mkv"}, map[string]cachedFolderSize{
			"A/Show": {3 << 30, 3, 2}, "A/Show/OST": {1 << 30, 1, 0}, "A/Show/S2": {1 << 30, 1, 1}, "A/Show/S2/BD": {1 << 30, 1, 1},
		}},
		{[]string{"A/Show", "/B/Outro/", "local:/tmp/C"}, []string{"A/Show/S1/ep1.mkv", "B/Outro/ep1.mkv", "C/ep1.mkv"}, map[string]cachedFolderSize{
			"A/Show": {1 << 30, 1, 1}, "A/Show/S1": {1 << 30, 1, 1}, "B/Outro": {1 << 30, 1, 1},
		}},
		{[]string{world}, []string{world + "/ep1.mkv", world + "/Extras/1.mkv"}, map[string]cachedFolderSize{
			world: {2 << 30, 2, 2}, world + "/Extras": {1 << 30, 1, 1},
		}},
	} {
		files := make([]anitsu.RemoteFile, len(tc.files))
		for i, f := range tc.files {
			files[i] = anitsu.RemoteFile{RemotePath: f, Size: 1 << 30}
		}
		m := &Model{}
		m.cacheSizesFromSummary(inspect.SummarizeFiles(tc.targets, files))
		if !maps.Equal(m.folderSizes, tc.want) {
			t.Errorf("%q: remembers %v, want %v", tc.targets, m.folderSizes, tc.want)
		}
	}
}

// The disk is looked at once in a while, never while the window is drawn.
func TestRoomIsLookedAtInTheBackground(t *testing.T) {
	m := queueModel(t, filepath.Join(t.TempDir(), "queue.json"))
	target, idx := boxOf(t, 1)
	looks := 0
	old := transfer.RoomAt
	t.Cleanup(func() { transfer.RoomAt = old })
	transfer.RoomAt = func(string) transfer.Room { looks++; return transfer.Room{Bytes: -1} }
	if m.syncRoom() != nil {
		t.Error("looks with no window open")
	}
	openRestore(m, target, idx, t.TempDir())
	cmd := m.syncRoom()
	if cmd == nil || m.syncRoom() != nil || looks != 0 {
		t.Fatalf("doesn't ask exactly once: %d looks", looks)
	}
	msg := cmd()
	m.Update(msg)
	_ = m.View()
	if v := flat(m); looks != 1 || !strings.Contains(v, "? Espaço livre desconhecido: são 8.0 KiB") {
		t.Errorf("%d looks:\n%s", looks, v)
	}
	if m.syncRoom() != nil {
		t.Error("asks again right away")
	}
	m.room.at = m.room.at.Add(-roomFresh)

	// An answer that comes after the question changed is no answer.
	cmd = m.syncRoom()
	m.restoreDestIn.SetValue(t.TempDir())
	if m.syncRoom() != nil {
		t.Error("asks twice at the same time")
	}
	msg = cmd()
	if m.Update(msg); m.room.seen != nil || !m.room.busy {
		t.Error("took the answer about another folder, or didn't ask about this one")
	}
}

func TestRoomTexts(t *testing.T) {
	const gib = 1 << 30
	host := transfer.Room{Bytes: 44 * gib, Host: "C:", HostFree: 46 * gib}
	for _, tc := range []struct {
		seen roomSeen
		want string
	}{
		{roomSeen{room: host, need: 3 * gib, files: 1, fit: 1}, "✓ Cabe: são 3.0 GiB e há lugar para 44.0 GiB"},
		{roomSeen{room: host, upTo: true}, "Lá há lugar para 44.0 GiB"},
		{roomSeen{room: host, need: 60 * gib, files: 1}, "✗ Não cabe: são 60.0 GiB e só cabem 44.0 GiB (o disco do Linux fica no C: do Windows: 46.0 GiB livres, menos uma reserva)"},
		{roomSeen{room: transfer.Room{Bytes: gib}, need: 3 * gib, files: 3, fit: 1}, "! Não cabe tudo: são 3.0 GiB e há 1.0 GiB livres. Só vem 1 arquivo, de 3"},
		{roomSeen{room: transfer.Room{Bytes: -1}, upTo: true}, "? Espaço livre desconhecido"},
		{roomSeen{room: host, need: 3 * gib, upTo: true, about: true}, "✓ Cabe: são cerca de 3.0 GiB e há lugar para 44.0 GiB"},
	} {
		if got, _ := tc.seen.line(); got != tc.want {
			t.Errorf("says %q, want %q", got, tc.want)
		}
	}
}

// Every size of screen shows whether it fits, the longest text included.
func TestRoomOnNarrowScreens(t *testing.T) {
	target, idx := boxOf(t, 2)
	old := transfer.RoomAt
	t.Cleanup(func() { transfer.RoomAt = old })
	transfer.RoomAt = func(string) transfer.Room { return transfer.Room{Bytes: 9 << 10, Host: "C:", HostFree: 3 << 30} }
	for _, size := range [][2]int{{36, 20}, {42, 21}, {42, 37}, {44, 37}, {100, 30}} {
		m := muxTestModel(t, size[0], size[1])
		for name, w := range map[string]struct {
			open func()
			want string
		}{
			"restore": {func() { openRestore(m, target, idx, t.TempDir()) }, "menos uma reserva)"},
			"download": {func() {
				m.peekCache = map[string]*archive.ArchiveIndex{target: idx}
				m.openDownloadModal([]string{paths.FormatRemotePartialTarget(target, "")})
			}, "menos uma reserva)"},
			"download being added up": {func() { m.openDownloadModal([]string{"Animes/Letra S/Show"}) }, "Somando o tamanho. Lá há lugar para 9.0 KiB"},
		} {
			w.open()
			seeRoom(t, m)
			m.Update(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
			assertFits(t, m.View(), size[0], size[1], name)
			if cut := cutTexts(t, screen(m)); size[0] < 50 && len(cut) > 0 { // wider, the page behind shows
				t.Errorf("%s at %v cuts %q", name, size, cut)
			}
			if v := flat(m); size[1] > 30 && !strings.Contains(v, w.want) {
				t.Errorf("%s at %v:\n%s", name, size, screen(m))
			}
			m.modal = ModalNone
		}
	}
}

package archive

import (
	"os"
	"path/filepath"
	"testing"

	"anicli-tui/internal/paths"
	"anicli-tui/internal/transfer"
)

// A torrent file is skipped when its copy already sits where the mixed plan
// places it, including under the shared anime folder of an Anitsu target.
func TestSkipTorrentFilesAt(t *testing.T) {
	dest := t.TempDir()
	write := func(rel string, size int) {
		p := filepath.Join(dest, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, make([]byte, size), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("Frieren/[Grp] Frieren/ep01.mkv", 100)
	write("Frieren/[Grp] Frieren/ep02.mkv", 50) // an earlier, partial copy
	write("Sousou no Frieren/Frieren/[Grp] Frieren/ep03.mkv", 100)

	item := func(rel string) paths.PlannedItem { return paths.PlannedItem{RelPath: rel, Size: 100} }
	skip := skipTorrentFilesAt(dest, "", false, transfer.ReencodeOptions{})
	if !skip(item("Frieren/[Grp] Frieren/ep01.mkv")) {
		t.Error("a same-size copy should be skipped")
	}
	if skip(item("Frieren/[Grp] Frieren/ep02.mkv")) {
		t.Error("a copy of another size should be downloaded again")
	}
	if skip(item("Frieren/[Grp] Frieren/ep05.mkv")) {
		t.Error("a missing file should be downloaded")
	}
	underAnime := skipTorrentFilesAt(dest, "Sousou no Frieren", false, transfer.ReencodeOptions{})
	if !underAnime(item("Frieren/[Grp] Frieren/ep03.mkv")) {
		t.Error("the copy under the shared anime folder should be found")
	}
	if skipTorrentFilesAt(dest, "", true, transfer.ReencodeOptions{}) != nil {
		t.Error("--force should download everything")
	}

	// Where a release goes on is told by any file, also with --force.
	has := hasTorrentFileAt(dest, "")
	if !has(item("Frieren/[Grp] Frieren/ep02.mkv")) || has(item("Frieren/[Grp] Frieren/ep05.mkv")) || has(item("Frieren/[Grp] Frieren")) {
		t.Error("only files that are there should be found, whatever their size")
	}
	if !hasTorrentFileAt(dest, "Sousou no Frieren")(item("Frieren/[Grp] Frieren/ep03.mkv")) {
		t.Error("the copy under the shared anime folder should be found, also for where the release goes on")
	}
	if !has(item("Frieren/[Grp] Frieren/ep02.mp4")) {
		t.Error("what was re-encoded from it should be found")
	}

	write("Frieren/[Grp] Frieren/ep06.mkv", 30) // re-encoded output, smaller
	reenc := skipTorrentFilesAt(dest, "", false, transfer.ReencodeOptions{Enabled: true})
	if !reenc(item("Frieren/[Grp] Frieren/ep06.mkv")) {
		t.Error("with re-encoding on, the re-encoded copy should count")
	}
}

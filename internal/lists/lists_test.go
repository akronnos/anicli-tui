package lists

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestListSaveLoadAddRemove(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("ANICLI_DATA_DIR", tmp)
	t.Setenv("ANICLI_CONFIG_DIR", tmp)

	p, err := Save("favoritos", []string{
		"Animes/Letra R/Re-Zero",
		"Animes/Letra B/Bleach",
		"Animes/Letra R/Re-Zero", // dup
	})
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(p) != "favoritos.txt" {
		t.Fatalf("unexpected path: %s", p)
	}
	items, err := Load("favoritos")
	if err != nil || len(items) != 2 {
		t.Fatalf("Load = (%v, %v)", items, err)
	}
	_, count, err := Add("favoritos", []string{"Animes/0-9/86 Eighty-Six"})
	if err != nil || count != 3 {
		t.Fatalf("Add = (%d, %v)", count, err)
	}
	removed, err := Remove("favoritos", []string{"Animes/Letra B/Bleach"})
	if err != nil || removed != 1 {
		t.Fatalf("Remove = (%d, %v)", removed, err)
	}
	saved, err := ListSaved()
	if err != nil || len(saved) != 1 || saved[0].Count != 2 {
		t.Fatalf("ListSaved = (%+v, %v)", saved, err)
	}
}

func TestMixedListImportExportAndRoundTrip(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("ANICLI_DATA_DIR", tmp)
	t.Setenv("ANICLI_CONFIG_DIR", tmp)

	mixed := []string{
		"Animes/Letra R/Re-Zero",
		"local:/tmp/videos/Bonus.mkv",
		"remote:gdrive:Animes/Letra R/Re-Zero.tar.enc|Re-Zero/ep12.mkv",
	}
	if _, err := Save("mista", mixed); err != nil {
		t.Fatal(err)
	}
	loaded, err := Load("mista")
	if err != nil || len(loaded) != 3 {
		t.Fatalf("Load mixed = (%v, %v)", loaded, err)
	}
	if loaded[1] != "local:/tmp/videos/Bonus.mkv" || loaded[2] != "remote:gdrive:Animes/Letra R/Re-Zero.tar.enc|Re-Zero/ep12.mkv" {
		t.Fatalf("mixed prefixes altered during Save/Load: %+v", loaded)
	}

	// Export into a directory creates <name>.txt inside it.
	exportDir := filepath.Join(tmp, "exports")
	if err := os.MkdirAll(exportDir, 0o755); err != nil {
		t.Fatal(err)
	}
	expPath, expCount, err := Export("mista", exportDir)
	if err != nil || expCount != 3 {
		t.Fatalf("Export = (%q, %d, %v)", expPath, expCount, err)
	}
	if filepath.Base(expPath) != "mista.txt" {
		t.Fatalf("expected exported file mista.txt, got %q", expPath)
	}

	// Import into new list name + merge another file cleanly.
	impPath, impCount, err := Import(expPath, "importada", false)
	if err != nil || impCount != 3 {
		t.Fatalf("Import = (%q, %d, %v)", impPath, impCount, err)
	}
	extraFile := filepath.Join(tmp, "extra.txt")
	if err := os.WriteFile(extraFile, []byte("# comment\nAnimes/Letra L/Lain\nlocal:/tmp/videos/Bonus.mkv\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, mergedCount, err := Import(extraFile, "importada", true)
	if err != nil || mergedCount != 4 {
		t.Fatalf("Import merge = (%d, %v)", mergedCount, err)
	}

	var buf bytes.Buffer
	wCount, err := ExportToWriter("importada", &buf)
	if err != nil || wCount != 4 || !strings.Contains(buf.String(), "Animes/Letra L/Lain") {
		t.Fatalf("ExportToWriter = (%d, %v): %s", wCount, err, buf.String())
	}

	ovrLine := "remote:gdrive:Animes/Letra N/NGNL_Extras.tar.enc|Extras => No Game No Life/[2014] No Game No Life/[Anitsu] No Game No Life [BD 1080p x265 FLAC] [DUAL]/Extras"
	if _, err := Save("ngnl", []string{"Animes/Letra N/No Game No Life", ovrLine}); err != nil {
		t.Fatal(err)
	}
	ngnlLoaded, err := Load("ngnl")
	if err != nil || len(ngnlLoaded) != 2 || ngnlLoaded[1] != ovrLine {
		t.Fatalf("Save/Load altered override line: %+v err=%v", ngnlLoaded, err)
	}
}

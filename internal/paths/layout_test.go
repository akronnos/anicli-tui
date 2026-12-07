package paths

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLayoutCreateRenameUnwrapWrapReset(t *testing.T) {
	tmp := t.TempDir()
	localEp := filepath.Join(tmp, "OVA.mkv")
	if err := os.WriteFile(localEp, []byte("mkv"), 0o644); err != nil {
		t.Fatal(err)
	}
	localSubDir := filepath.Join(tmp, "Soundtrack")
	if err := os.MkdirAll(localSubDir, 0o755); err != nil {
		t.Fatal(err)
	}

	targets := []string{
		"Animes/Letra N/No Game No Life/[2014] No Game No Life/[Anitsu] NGNL [BD]",
		"worldsub:/0:/No Game No Life Zero [BD]",
		FormatLocalTarget(localEp),
		FormatLocalTarget(localSubDir),
		FormatRemotePartialTarget("gdrive:Animes/Letra N/NGNL.tar.enc", "Extras"),
	}

	// Create custom nested folders (empty folders added via mkdir: prefix).
	targets, created1 := LayoutCreateFolder(targets, "CustomRoot/EmptyNotes")
	if created1 != "CustomRoot/EmptyNotes" {
		t.Fatalf("LayoutCreateFolder = %q", created1)
	}
	targets, created2 := LayoutCreateFolder(targets, "No Game No Life/Bonus/Wallpapers")
	if created2 != "No Game No Life/Bonus/Wallpapers" {
		t.Fatalf("LayoutCreateFolder(nested) = %q", created2)
	}

	// Renaming leaf folder "[2014] No Game No Life" -> "Season 1" keeps parent "No Game No Life".
	var changed int
	targets, changed = LayoutRenameFolder(targets, "No Game No Life/[2014] No Game No Life", "Season 1")
	if changed != 1 {
		t.Fatalf("expected 1 target affected by Season 1 rename, got %d (%+v)", changed, targets)
	}
	// Verify Anitsu target moved cleanly under "No Game No Life/Season 1/[Anitsu] NGNL [BD]".
	foundRenamed := false
	for _, tgt := range targets {
		if strings.Contains(tgt, "=> No Game No Life/Season 1/[Anitsu] NGNL [BD]") {
			foundRenamed = true
			break
		}
	}
	if !foundRenamed {
		t.Fatalf("expected renamed Anitsu subfolder inside targets: %+v", targets)
	}

	// Renaming ancestor folder "No Game No Life" -> "NGNL Collection" cascades to BOTH content and empty folders.
	targets, changed = LayoutRenameFolder(targets, "No Game No Life", "NGNL Collection")
	if changed < 2 {
		t.Fatalf("expected >=2 targets updated when renaming ancestor, got %d (%+v)", changed, targets)
	}
	tree := BuildLayoutTree(targets)
	hasEmptyWallpapers := false
	for _, f := range tree.Folders {
		if f == "NGNL Collection/Bonus/Wallpapers" {
			hasEmptyWallpapers = true
		}
	}
	if !hasEmptyWallpapers {
		t.Fatalf("expected renamed empty dir NGNL Collection/Bonus/Wallpapers in %+v", tree.Folders)
	}

	// Unwrap "NGNL Collection/Season 1" lifts "[Anitsu] NGNL [BD]" directly up under "NGNL Collection".
	targets, changed = LayoutUnwrapFolder(targets, "NGNL Collection/Season 1")
	if changed != 1 {
		t.Fatalf("expected 1 item unwrapped from Season 1, got %d (%+v)", changed, targets)
	}
	foundUnwrapped := false
	for _, tgt := range targets {
		if strings.Contains(tgt, "=> NGNL Collection/[Anitsu] NGNL [BD]") {
			foundUnwrapped = true
		}
	}
	if !foundUnwrapped {
		t.Fatalf("expected unwrapped path under NGNL Collection: %+v", targets)
	}

	// Wrap all targets cleanly under "Archive_Master" without double wrapping.
	targets, changed = LayoutWrapAll(targets, "Archive_Master")
	if changed == 0 {
		t.Fatalf("expected LayoutWrapAll to wrap items")
	}
	wrappedTree := BuildLayoutTree(targets)
	if wrappedTree.CommonRoot != "Archive_Master" || wrappedTree.ContainerName != "Archive_Master.tar.enc" {
		t.Fatalf("expected wrapped root Archive_Master, got CommonRoot=%q Container=%q",
			wrappedTree.CommonRoot, wrappedTree.ContainerName)
	}
	// Wrapping a second time with the same name must be a no-op (no double nesting!).
	targets2, changed2 := LayoutWrapAll(targets, "Archive_Master")
	if changed2 != 0 || len(targets2) != len(targets) {
		t.Fatalf("expected idempotent LayoutWrapAll, changed=%d", changed2)
	}

	// Moving empty dir target into another folder & pruning when content arrives at same folder.
	targets, _ = LayoutRenameFolder(targets, "Archive_Master/Extras", "Archive_Master/NGNL Collection/Bonus/Wallpapers")
	for _, raw := range targets {
		pt := ParseTarget(raw)
		if pt.Kind == TargetDir && strings.EqualFold(pt.DirPath, "Archive_Master/NGNL Collection/Bonus/Wallpapers") {
			t.Fatalf("expected populated mkdir: directory to be automatically pruned: %q", raw)
		}
	}

	// ParseRenameSpec validation.
	if o, n, err := ParseRenameSpec("Animes/S1 = Temporada 1"); err != nil || o != "Animes/S1" || n != "Temporada 1" {
		t.Fatalf("ParseRenameSpec = (%q, %q, %v)", o, n, err)
	}
	if _, _, err := ParseRenameSpec("invalid_spec"); err == nil {
		t.Fatalf("expected error on invalid --rename spec")
	}

	// Reset clears all custom layout overrides and empty dirs cleanly.
	resetTargets, resetCount := LayoutResetFolder(targets, "")
	if resetCount == 0 {
		t.Fatalf("expected LayoutResetFolder to clear overrides")
	}
	tg := PartitionAllTargets(resetTargets)
	if tg.HasCustomLayout() {
		t.Fatalf("expected no custom layout after full reset, got %+v", tg)
	}
}

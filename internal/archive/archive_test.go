package archive_test

import (
	"archive/tar"
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/crypto"
)

func buildTestArchiveFile(t *testing.T, destPath, password string, entries map[string][]byte, order []string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(destPath), 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(destPath)
	if err != nil {
		t.Fatal(err)
	}
	ew, err := crypto.NewEncryptWriter(f, password)
	if err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	tw := tar.NewWriter(ew)
	now := time.Now().UTC().Truncate(time.Second)
	for _, name := range order {
		data := entries[name]
		if err := tw.WriteHeader(&tar.Header{
			Name:     name,
			Mode:     0o644,
			Size:     int64(len(data)),
			ModTime:  now,
			Typeflag: tar.TypeReg,
			Format:   tar.FormatPAX,
		}); err != nil {
			_ = f.Close()
			t.Fatal(err)
		}
		if len(data) > 0 {
			if _, err := tw.Write(data); err != nil {
				_ = f.Close()
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	if err := ew.Close(); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func makePattern(n int, seed byte) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte((i*41 + int(seed)) % 251)
	}
	return b
}

func TestSplitRemoteParentAndFilterEntries(t *testing.T) {
	cases := []struct {
		in     string
		parent string
		name   string
	}{
		{"gdrive:Animes/Backups/SAO.tar.enc", "gdrive:Animes/Backups", "SAO.tar.enc"},
		{"gdrive:Animes/Re:Zero.tar.enc", "gdrive:Animes", "Re:Zero.tar.enc"},
		{"gdrive:SAO.tar.enc", "gdrive:", "SAO.tar.enc"},
		{":local:/tmp/testdir/Re:Zero.tar.enc", ":local:/tmp/testdir", "Re:Zero.tar.enc"},
		{"/tmp/testdir/Re:Zero.tar.enc", "/tmp/testdir", "Re:Zero.tar.enc"},
	}
	for _, tc := range cases {
		p, n := archive.SplitRemoteParent(tc.in)
		if p != tc.parent || n != tc.name {
			t.Errorf("SplitRemoteParent(%q) = (%q, %q), want (%q, %q)", tc.in, p, n, tc.parent, tc.name)
		}
	}

	metas := []crypto.TarEntryMeta{
		{Path: "SAO/Season 1/ep01.mkv", Size: 100},
		{Path: "SAO/Season 1/ep02.mkv", Size: 200},
		{Path: "SAO/Season 2/ep01.mkv", Size: 300},
		{Path: "SAO/cover.jpg", Size: 50},
	}

	if got := archive.FilterEntries(metas, []string{"SAO/Season 2"}); len(got) != 1 || got[0].Path != "SAO/Season 2/ep01.mkv" {
		t.Fatalf("folder prefix filter failed: %+v", got)
	}
	if got := archive.FilterEntries(metas, []string{"*.jpg"}); len(got) != 1 || got[0].Path != "SAO/cover.jpg" {
		t.Fatalf("glob extension filter failed: %+v", got)
	}
	if got := archive.FilterEntries(metas, []string{"*ep01*"}); len(got) != 2 {
		t.Fatalf("wildcard filter failed: got %d, want 2", len(got))
	}

	// Verify ParseServeBaseURL handles both legacy and modern rclone [http://...] slice format!
	serveCases := []struct {
		line string
		want string
		ok   bool
	}{
		{"2026/12/02 21:00:00 NOTICE: Google drive root 'Animes': Serving on [http://127.0.0.1:43210/]", "http://127.0.0.1:43210", true},
		{"2026/12/02 21:00:00 NOTICE: Local file system: Serving on http://127.0.0.1:38811/", "http://127.0.0.1:38811", true},
		{"no url on this line", "", false},
	}
	for _, sc := range serveCases {
		got, ok := archive.ParseServeBaseURL(sc.line)
		if ok != sc.ok || got != sc.want {
			t.Errorf("ParseServeBaseURL(%q) = (%q, %v), want (%q, %v)", sc.line, got, ok, sc.want, sc.ok)
		}
	}
}

func TestLocalPeekPartialAndFullRestore(t *testing.T) {
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	const pass = "archive-local-test!"
	ep1 := makePattern(1200*1024+17, 1)
	ep2 := makePattern(900*1024+23, 2)
	ep3 := makePattern(700*1024+11, 3)
	cover := []byte("jpeg-cover-bytes-ok")
	empty := []byte{}

	payloads := map[string][]byte{
		"SAO/Season 1/ep01.mkv": ep1,
		"SAO/Season 1/ep02.mkv": ep2,
		"SAO/Season 2/ep03.mkv": ep3,
		"SAO/cover.jpg":         cover,
		"SAO/notes.txt":         empty,
	}
	order := []string{
		"SAO/Season 1/ep01.mkv",
		"SAO/Season 1/ep02.mkv",
		"SAO/Season 2/ep03.mkv",
		"SAO/cover.jpg",
		"SAO/notes.txt",
	}

	archPath := filepath.Join(t.TempDir(), "SAO.tar.enc")
	buildTestArchiveFile(t, archPath, pass, payloads, order)

	// 1. Peek (cold) + Peek (disk cache hit) + wrong password rejected even when cached
	idx, err := archive.Peek(context.Background(), archPath, archive.PeekOptions{Password: pass})
	if err != nil {
		t.Fatalf("Peek failed: %v", err)
	}
	if idx.TotalFiles != 5 {
		t.Fatalf("TotalFiles = %d, want 5", idx.TotalFiles)
	}
	idx2, err := archive.Peek(context.Background(), archPath, archive.PeekOptions{Password: pass})
	if err != nil || idx2.TotalFiles != 5 {
		t.Fatalf("Cached Peek failed: err=%v idx=%+v", err, idx2)
	}
	if _, err := archive.Peek(context.Background(), archPath, archive.PeekOptions{Password: "wrong-password"}); err == nil {
		t.Fatal("expected wrong password to fail even when peek disk cache exists")
	}

	// 2. Partial restore: Season 2 + cover.jpg + notes.txt (coalesced run + non-contiguous skip of Season 1!)
	partDir := t.TempDir()
	res, err := archive.Restore(context.Background(), archPath, archive.RestoreOptions{
		DestDir:     partDir,
		Password:    pass,
		SelectPaths: []string{"SAO/Season 2", "*.jpg", "SAO/notes.txt"},
		Index:       idx,
	})
	if err != nil {
		t.Fatalf("Partial Restore failed: %v", err)
	}
	if !res.Partial || res.Files != 3 {
		t.Fatalf("unexpected partial result: %+v", res)
	}
	if _, err := os.Stat(filepath.Join(partDir, "SAO", "Season 1", "ep01.mkv")); !os.IsNotExist(err) {
		t.Fatalf("Season 1 ep01 should NOT have been extracted in partial restore")
	}
	gotEp3, _ := os.ReadFile(filepath.Join(partDir, "SAO", "Season 2", "ep03.mkv"))
	gotCov, _ := os.ReadFile(filepath.Join(partDir, "SAO", "cover.jpg"))
	gotEmpty, err := os.ReadFile(filepath.Join(partDir, "SAO", "notes.txt"))
	if !bytes.Equal(gotEp3, ep3) || !bytes.Equal(gotCov, cover) || err != nil || len(gotEmpty) != 0 {
		t.Fatal("partial restore content mismatch")
	}

	// 3. Re-running partial restore without Force skips already-restored files
	resSkip, err := archive.Restore(context.Background(), archPath, archive.RestoreOptions{
		DestDir:     partDir,
		Password:    pass,
		SelectPaths: []string{"SAO/Season 2", "*.jpg"},
		Index:       idx,
	})
	if err != nil {
		t.Fatalf("Partial Restore skip pass failed: %v", err)
	}
	if resSkip.Skipped != 2 || resSkip.Files != 0 {
		t.Fatalf("expected 2 skipped, got %+v", resSkip)
	}

	// 4. Full restore
	fullDir := t.TempDir()
	fullRes, err := archive.Restore(context.Background(), archPath, archive.RestoreOptions{
		DestDir:  fullDir,
		Password: pass,
	})
	if err != nil {
		t.Fatalf("Full Restore failed: %v", err)
	}
	if fullRes.Partial || fullRes.Files != 5 {
		t.Fatalf("unexpected full result: %+v", fullRes)
	}
	gotEp1, _ := os.ReadFile(filepath.Join(fullDir, "SAO", "Season 1", "ep01.mkv"))
	gotEp2, _ := os.ReadFile(filepath.Join(fullDir, "SAO", "Season 1", "ep02.mkv"))
	if !bytes.Equal(gotEp1, ep1) || !bytes.Equal(gotEp2, ep2) {
		t.Fatal("full restore content mismatch")
	}
}

func TestRemoteRcloneListPeekAndPartialFullRestore(t *testing.T) {
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	rcloneBin, err := exec.LookPath("rclone")
	if err != nil {
		t.Skip("rclone not available")
	}

	const pass = "rclone-remote-pass!"
	ep1 := makePattern(1024*1024+9, 10)
	ep2 := makePattern(600*1024+5, 20)
	cover := []byte("remote-cover-jpg")

	remoteDir := t.TempDir()
	archFile := filepath.Join(remoteDir, "Re:Zero.tar.enc")
	buildTestArchiveFile(t, archFile, pass, map[string][]byte{
		"ReZero/ep01.mkv":  ep1,
		"ReZero/ep02.mkv":  ep2,
		"ReZero/cover.jpg": cover,
	}, []string{"ReZero/ep01.mkv", "ReZero/ep02.mkv", "ReZero/cover.jpg"})
	// Non-archive file + subdir to verify filtering
	_ = os.WriteFile(filepath.Join(remoteDir, "readme.txt"), []byte("ignore"), 0o644)
	_ = os.MkdirAll(filepath.Join(remoteDir, "OVAs"), 0o755)

	// Use ":local:" on-the-fly rclone remote syntax to exercise the full rclone lsjson / serve http / cat paths!
	rcloneRemoteDir := ":local:" + remoteDir
	rcloneTarget := ":local:" + archFile

	// 1. ListRemote
	list, err := archive.ListRemote(context.Background(), archive.ListOptions{
		RemoteDir: rcloneRemoteDir,
		RcloneBin: rcloneBin,
	})
	if err != nil {
		t.Fatalf("ListRemote failed: %v", err)
	}
	if len(list) != 2 || !list[0].IsDir || list[0].Name != "OVAs" || !list[1].IsArchive || list[1].Name != "Re:Zero.tar.enc" {
		t.Fatalf("unexpected ListRemote result: %+v", list)
	}

	// 2. Peek remote archive via rclone
	idx, err := archive.Peek(context.Background(), rcloneTarget, archive.PeekOptions{
		Password:  pass,
		RcloneBin: rcloneBin,
	})
	if err != nil {
		t.Fatalf("Remote Peek failed: %v", err)
	}
	if idx.TotalFiles != 3 {
		t.Fatalf("Remote Peek TotalFiles = %d, want 3", idx.TotalFiles)
	}

	// 3. Partial restore ONLY ep02.mkv + cover.jpg from rclone remote
	partOut := t.TempDir()
	partRes, err := archive.Restore(context.Background(), rcloneTarget, archive.RestoreOptions{
		DestDir:     partOut,
		Password:    pass,
		SelectPaths: []string{"*ep02*", "ReZero/cover.jpg"},
		Index:       idx,
		RcloneBin:   rcloneBin,
	})
	if err != nil {
		t.Fatalf("Remote Partial Restore failed: %v", err)
	}
	if !partRes.Partial || partRes.Files != 2 {
		t.Fatalf("unexpected remote partial result: %+v", partRes)
	}
	gotEp2, _ := os.ReadFile(filepath.Join(partOut, "ReZero", "ep02.mkv"))
	gotCov, _ := os.ReadFile(filepath.Join(partOut, "ReZero", "cover.jpg"))
	if !bytes.Equal(gotEp2, ep2) || !bytes.Equal(gotCov, cover) {
		t.Fatal("remote partial restore content mismatch")
	}

	// 4. Full restore via rclone cat
	fullOut := t.TempDir()
	fullRes, err := archive.Restore(context.Background(), rcloneTarget, archive.RestoreOptions{
		DestDir:   fullOut,
		Password:  pass,
		RcloneBin: rcloneBin,
	})
	if err != nil {
		t.Fatalf("Remote Full Restore failed: %v", err)
	}
	if fullRes.Partial || fullRes.Files != 3 {
		t.Fatalf("unexpected remote full result: %+v", fullRes)
	}
	gotEp1, _ := os.ReadFile(filepath.Join(fullOut, "ReZero", "ep01.mkv"))
	if !bytes.Equal(gotEp1, ep1) {
		t.Fatal("remote full restore ep01 mismatch")
	}

	// 5. ResolveRemoteArchiveTarget resolves bare names inside Anitsu bucket subfolders (0-9, Letra X).
	bucketFile := filepath.Join(remoteDir, "0-9", "86 Eighty-Six.tar.enc")
	if err := os.MkdirAll(filepath.Dir(bucketFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bucketFile, []byte("placeholder"), 0o644); err != nil {
		t.Fatal(err)
	}
	resolved := archive.ResolveRemoteArchiveTarget(context.Background(), rcloneRemoteDir, "86 Eighty-Six.tar.enc", rcloneBin)
	if resolved != rcloneRemoteDir+"/0-9/86 Eighty-Six.tar.enc" {
		t.Fatalf("ResolveRemoteArchiveTarget = %q, want .../0-9/86 Eighty-Six.tar.enc", resolved)
	}
}

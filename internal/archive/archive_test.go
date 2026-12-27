package archive_test

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/archive"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/crypto"
	"anicli-tui/internal/inspect"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/transfer"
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
		// A remote reached over loopback names its own URL first.
		{"2026/12/19 15:42:31 NOTICE: http://127.0.0.1:36443/Backups/Letra%20A/: HTTP Server started on [http://127.0.0.1:42465/]", "http://127.0.0.1:42465", true},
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
	resolved := archive.ResolveRemoteArchiveTarget(context.Background(), rcloneRemoteDir, "86 Eighty-Six.tar.enc", rcloneBin, nil)
	if resolved != rcloneRemoteDir+"/0-9/86 Eighty-Six.tar.enc" {
		t.Fatalf("ResolveRemoteArchiveTarget = %q, want .../0-9/86 Eighty-Six.tar.enc", resolved)
	}
}

// A bare archive name is looked up in its bucket folder with the user's extra
// rclone flags, which can decide which remote the name refers to (--config).
func TestResolveRemoteArchiveTargetPassesExtraRcloneFlags(t *testing.T) {
	rcloneBin, err := exec.LookPath("rclone")
	if err != nil {
		t.Skip("rclone not installed")
	}
	t.Setenv("RCLONE_CONFIG", filepath.Join(t.TempDir(), "absent.conf"))
	conf := filepath.Join(t.TempDir(), "rclone.conf")
	if err := os.WriteFile(conf, []byte("[aniclitest]\ntype = local\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	bucketFile := filepath.Join(root, "Letra O", "Overlord.tar.enc")
	if err := os.MkdirAll(filepath.Dir(bucketFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bucketFile, []byte("placeholder"), 0o644); err != nil {
		t.Fatal(err)
	}
	remoteDir := "aniclitest:" + root
	got := archive.ResolveRemoteArchiveTarget(context.Background(), remoteDir, "Overlord.tar.enc", rcloneBin, []string{"--config", conf})
	if want := remoteDir + "/Letra O/Overlord.tar.enc"; got != want {
		t.Fatalf("ResolveRemoteArchiveTarget = %q, want %q", got, want)
	}
}

func TestMixedDownloadAndStreamAnitsuRemoteAndLocal(t *testing.T) {
	rcloneBin, err := exec.LookPath("rclone")
	if err != nil {
		t.Skip("rclone not installed")
	}

	anitsuBytes := []byte("ANITSU-EP01-DATA-FOR-MIXED-TEST")
	remPartBytes := []byte("REMOTE-PARTIAL-EP02-DATA-FROM-TAR-ENC")
	remSkipBytes := []byte("SHOULD-NOT-BE-INCLUDED-EP99")
	localBytes := []byte("LOCAL-BONUS-EP03-DATA")

	// 1. Mock Anitsu server serving /api/files and /api/download.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/files":
			p := strings.Trim(r.URL.Query().Get("path"), "/")
			if p == "Animes/Letra R/Re-Zero" {
				_ = json.NewEncoder(w).Encode(anitsu.DirectoryListing{
					Path: p,
					Files: []anitsu.FileInfo{
						{Name: "ep01.mkv", Size: int64(len(anitsuBytes)), IsDirectory: false},
					},
				})
				return
			}
			w.WriteHeader(http.StatusNotFound)
		case "/api/download":
			p := strings.Trim(r.URL.Query().Get("path"), "/")
			if p != "Animes/Letra R/Re-Zero/ep01.mkv" {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			total := int64(len(anitsuBytes))
			if rng := r.Header.Get("Range"); strings.HasPrefix(rng, "bytes=") {
				spec := strings.TrimPrefix(rng, "bytes=")
				a, b, _ := strings.Cut(spec, "-")
				start, _ := strconv.ParseInt(strings.TrimSpace(a), 10, 64)
				end := total - 1
				if strings.TrimSpace(b) != "" {
					if parsed, perr := strconv.ParseInt(strings.TrimSpace(b), 10, 64); perr == nil && parsed < total {
						end = parsed
					}
				}
				slice := anitsuBytes[start : end+1]
				w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, total))
				w.Header().Set("Content-Length", strconv.Itoa(len(slice)))
				w.WriteHeader(http.StatusPartialContent)
				_, _ = w.Write(slice)
				return
			}
			w.Header().Set("Content-Length", strconv.FormatInt(total, 10))
			_, _ = w.Write(anitsuBytes)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client, err := anitsu.NewClientWithCookie(srv.URL, "session=mixedtest")
	if err != nil {
		t.Fatal(err)
	}

	// 2. Remote encrypted archive containing ep02 (partial target) + ep99 (excluded).
	const pass = "mixed-secret-pass"
	srcRemoteDir := t.TempDir()
	srcArch := filepath.Join(srcRemoteDir, "Re-Zero.tar.enc")
	buildTestArchiveFile(t, srcArch, pass, map[string][]byte{
		"Re-Zero/ep02.mkv": remPartBytes,
		"Re-Zero/ep99.mkv": remSkipBytes,
	}, []string{"Re-Zero/ep02.mkv", "Re-Zero/ep99.mkv"})

	// 3. Local file on disk.
	localSrcDir := t.TempDir()
	localEp := filepath.Join(localSrcDir, "ep03_local.mkv")
	if err := os.WriteFile(localEp, localBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	targets := []string{
		"Animes/Letra R/Re-Zero",
		paths.FormatRemotePartialTarget(":local:"+srcArch, "Re-Zero/ep02.mkv"),
		paths.FormatLocalTarget(localEp),
	}

	// 4. ComputeMixedSize sums all 3 sources accurately.
	sum, err := archive.ComputeMixedSize(context.Background(), client, targets, nil, rcloneBin, nil, pass)
	if err != nil {
		t.Fatalf("ComputeMixedSize failed: %v", err)
	}
	wantTotal := int64(len(anitsuBytes) + len(remPartBytes) + len(localBytes))
	if sum.TotalFiles != 3 || sum.TotalBytes != wantTotal {
		t.Fatalf("ComputeMixedSize = (%d files, %d bytes), want (3, %d)", sum.TotalFiles, sum.TotalBytes, wantTotal)
	}

	// 5. DownloadMixed consolidates Anitsu + Remote partial + Local into destDir cleanly.
	dlOut := t.TempDir()
	err = archive.DownloadMixed(context.Background(), client, targets, archive.MixedDownloadOptions{
		DestDir:        dlOut,
		RemotePassword: pass,
		RcloneBin:      rcloneBin,
		Threads:        2,
		Concurrency:    2,
	})
	if err != nil {
		t.Fatalf("DownloadMixed failed: %v", err)
	}
	for rel, want := range map[string][]byte{
		filepath.Join("Re-Zero", "ep01.mkv"):       anitsuBytes,
		filepath.Join("Re-Zero", "ep02.mkv"):       remPartBytes,
		filepath.Join("Re-Zero", "ep03_local.mkv"): localBytes,
	} {
		got, rerr := os.ReadFile(filepath.Join(dlOut, rel))
		if rerr != nil || !bytes.Equal(got, want) {
			t.Fatalf("DownloadMixed file %s = (%q, %v), want %q", rel, got, rerr, want)
		}
	}
	if _, serr := os.Stat(filepath.Join(dlOut, "Re-Zero", "ep99.mkv")); !os.IsNotExist(serr) {
		t.Fatalf("DownloadMixed leaked non-selected ep99.mkv")
	}

	// 6. StreamMixed merges Anitsu + Remote partial + Local into ONE .tar.enc under Letra R.
	streamRemoteDir := t.TempDir()
	res, err := archive.StreamMixed(context.Background(), client, targets, archive.MixedStreamOptions{
		StreamOptions: transfer.StreamOptions{
			RemoteDir:      ":local:" + streamRemoteDir,
			ContainerName:  "Re-Zero-Mixed",
			Password:       pass,
			RcloneBin:      rcloneBin,
			Threads:        2,
			ChunkSizeMB:    1,
			RAMBufferMB:    8,
			DriveChunkSize: "16M",
		},
		SourcePassword: pass,
	})
	if err != nil {
		t.Fatalf("StreamMixed failed: %v", err)
	}
	wantRemoteTarget := ":local:" + streamRemoteDir + "/Letra R/Re-Zero-Mixed.tar.enc"
	if res.RemoteTarget != wantRemoteTarget || res.FilesCount != 3 {
		t.Fatalf("StreamMixed unexpected result: %+v", res)
	}

	verifyOut := t.TempDir()
	if _, err := archive.Restore(context.Background(), res.RemoteTarget, archive.RestoreOptions{
		DestDir:   verifyOut,
		Password:  pass,
		RcloneBin: rcloneBin,
	}); err != nil {
		t.Fatalf("Restore of streamed mixed container failed: %v", err)
	}
	for rel, want := range map[string][]byte{
		filepath.Join("Re-Zero", "ep01.mkv"):       anitsuBytes,
		filepath.Join("Re-Zero", "ep02.mkv"):       remPartBytes,
		filepath.Join("Re-Zero", "ep03_local.mkv"): localBytes,
	} {
		got, rerr := os.ReadFile(filepath.Join(verifyOut, rel))
		if rerr != nil || !bytes.Equal(got, want) {
			t.Fatalf("StreamMixed restored file %s = (%q, %v), want %q", rel, got, rerr, want)
		}
	}
}

func TestMergeMixedPlansRebasesLocalReleaseSubfoldersIntoAnimeDir(t *testing.T) {
	animeRoot := "Re-Zero kara Hajimeru Isekai Seikatsu"
	anitsuPlan := paths.BuildPlan([]paths.PlannedItem{
		{RemotePath: "Animes/Letra R/" + animeRoot + "/[2019] Shin Henshuu-ban/ep01.mkv", Size: 10},
		{RemotePath: "Animes/Letra R/" + animeRoot + "/[2020] 2nd Season/ep01.mkv", Size: 10},
	})

	// Case 1: Local path on disk sits inside Downloads/Anitsu/<AnimeRoot>/[2024] 3rd Season/[akronnos] ...
	localDiskPath := "/home/akron/Downloads/Anitsu/" + animeRoot + "/[2024] 3rd Season/[akronnos] 3rd Season/ep01.mkv"
	localPlan := paths.Plan{
		CommonDirName: "[akronnos] 3rd Season",
		Items: []paths.PlannedItem{
			{LocalPath: localDiskPath, RelPath: "[akronnos] 3rd Season/ep01.mkv", Size: 20},
		},
	}
	merged := archive.MergeMixedPlans(anitsuPlan, nil, localPlan, "")
	if merged.CommonDirName != animeRoot || len(merged.Items) != 3 {
		t.Fatalf("unexpected merged plan: %+v", merged)
	}
	wantRel := animeRoot + "/[2024] 3rd Season/[akronnos] 3rd Season/ep01.mkv"
	found := false
	for _, it := range merged.Items {
		if it.RelPath == wantRel {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected local subfolder nested as %q inside anime dir, got %+v", wantRel, merged.Items)
	}

	// Case 2: Local folder from arbitrary path without <AnimeRoot> in ancestor nests directly under <AnimeRoot>/...
	extPlan := paths.Plan{
		CommonDirName: "BonusOVA",
		Items: []paths.PlannedItem{
			{LocalPath: "/tmp/usb/BonusOVA/ova01.mkv", RelPath: "BonusOVA/ova01.mkv", Size: 15},
		},
	}
	mergedExt := archive.MergeMixedPlans(anitsuPlan, nil, extPlan, "")
	wantExtRel := animeRoot + "/BonusOVA/ova01.mkv"
	foundExt := false
	for _, it := range mergedExt.Items {
		if it.RelPath == wantExtRel {
			foundExt = true
			break
		}
	}
	if !foundExt {
		t.Fatalf("expected external local folder nested as %q, got %+v", wantExtRel, mergedExt.Items)
	}

	// Case 3: Multi-anime batch ("Animes" bucket) keeps distinct anime roots at top level without nesting under "Animes/".
	multiAnitsu := paths.BuildPlan([]paths.PlannedItem{
		{RemotePath: "Animes/Letra R/Re-Zero/ep01.mkv", Size: 10},
		{RemotePath: "Animes/Letra B/Bleach/ep01.mkv", Size: 10},
	})
	otherLocal := paths.Plan{
		CommonDirName: "Lain",
		Items: []paths.PlannedItem{
			{LocalPath: "/tmp/Lain/ep01.mkv", RelPath: "Lain/ep01.mkv", Size: 10},
		},
	}
	mergedMulti := archive.MergeMixedPlans(multiAnitsu, nil, otherLocal, "")
	if mergedMulti.CommonDirName != "Animes" {
		t.Fatalf("expected multi-anime CommonDirName=Animes, got %q", mergedMulti.CommonDirName)
	}
	for _, it := range mergedMulti.Items {
		if strings.HasPrefix(it.RelPath, "Animes/") {
			t.Fatalf("did not expect items nested under Animes/ bucket in multi-anime batch: %q", it.RelPath)
		}
	}
}

func TestListRemoteFiltersInternalSyncDir(t *testing.T) {
	rcloneBin, err := exec.LookPath("rclone")
	if err != nil {
		t.Skip("rclone not installed")
	}

	remDir := t.TempDir()
	syncDir := filepath.Join(remDir, ".anicli")
	if err := os.MkdirAll(syncDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(syncDir, "anicli-sync.tar.enc"), []byte("enc"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(remDir, ".anicli-sync.tar.enc"), []byte("enc"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(remDir, "Re-Zero.tar.enc"), []byte("enc"), 0o644); err != nil {
		t.Fatal(err)
	}

	entries, err := archive.ListRemote(context.Background(), archive.ListOptions{
		RemoteDir: ":local:" + remDir,
		Recursive: true,
		RcloneBin: rcloneBin,
	})
	if err != nil {
		t.Fatalf("ListRemote failed: %v", err)
	}
	if len(entries) != 1 || entries[0].Name != "Re-Zero.tar.enc" {
		t.Fatalf("expected only Re-Zero.tar.enc (hidden .anicli filtered), got %+v", entries)
	}

	allEntries, err := archive.ListRemote(context.Background(), archive.ListOptions{
		RemoteDir:  ":local:" + remDir,
		Recursive:  true,
		IncludeAll: true,
		RcloneBin:  rcloneBin,
	})
	if err != nil {
		t.Fatalf("ListRemote IncludeAll failed: %v", err)
	}
	if len(allEntries) < 3 {
		t.Fatalf("expected IncludeAll=true to expose .anicli entries too, got %+v", allEntries)
	}
}

func TestMergeMixedPlansWithNyaaRebasesIntoSingleAnimeDir(t *testing.T) {
	animeRoot := "Re-Zero kara Hajimeru Isekai Seikatsu"
	anitsuPlan := paths.BuildPlan([]paths.PlannedItem{
		{RemotePath: "Animes/Letra R/" + animeRoot + "/[2019] Shin Henshuu-ban/ep01.mkv", Size: 10},
	})
	nyaaPlan := paths.Plan{
		CommonDirName: "Re Zero 3rd Season",
		Items: []paths.PlannedItem{
			{RelPath: "Re Zero 3rd Season/[akronnos] Re Zero 3rd Season/ep01.mkv", Size: 20},
		},
	}
	merged := archive.MergeMixedPlansWithNyaa(anitsuPlan, nil, paths.Plan{}, nyaaPlan, "")
	if merged.CommonDirName != animeRoot || len(merged.Items) != 2 {
		t.Fatalf("unexpected merged plan: %+v", merged)
	}
	wantRel := animeRoot + "/Re Zero 3rd Season/[akronnos] Re Zero 3rd Season/ep01.mkv"
	found := false
	for _, it := range merged.Items {
		if it.RelPath == wantRel {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected Nyaa plan nested under %q, got %+v", wantRel, merged.Items)
	}
}

func TestRestoreWithFFmpegHTTPReencodeAndSkip(t *testing.T) {
	ffmpegBin, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not available")
	}
	rcloneBin, err := exec.LookPath("rclone")
	if err != nil {
		t.Skip("rclone not available")
	}

	tmp := t.TempDir()
	inMP4 := filepath.Join(tmp, "ep01.mp4")
	buildCmd := exec.Command(ffmpegBin,
		"-y", "-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "testsrc2=s=160x120:d=1",
		"-c:v", "libx264", "-preset", "ultrafast", "-pix_fmt", "yuv420p",
		inMP4,
	)
	if out, cerr := buildCmd.CombinedOutput(); cerr != nil {
		t.Skipf("unable to create H264 input: %v (%s)", cerr, string(out))
	}
	rawMP4, err := os.ReadFile(inMP4)
	if err != nil {
		t.Fatal(err)
	}

	const pass = "restore-reenc-pass!"
	archFile := filepath.Join(tmp, "remote", "Show.tar.enc")
	buildTestArchiveFile(t, archFile, pass, map[string][]byte{
		"Show/cover.jpg": []byte("JPEG"),
		"Show/ep01.mp4":  rawMP4,
	}, []string{"Show/cover.jpg", "Show/ep01.mp4"})

	rcloneTarget := ":local:" + archFile

	// 1. Restore with FFmpeg re-encode via loopback HTTP (zero raw .src extraction!).
	outReenc := filepath.Join(tmp, "out-reenc")
	tracker := transfer.NewTracker("t", nil)
	res, err := archive.Restore(context.Background(), rcloneTarget, archive.RestoreOptions{
		DestDir:   outReenc,
		Password:  pass,
		RcloneBin: rcloneBin,
		Tracker:   tracker,
		Reencode: transfer.ReencodeOptions{
			Enabled:    true,
			HTTPInput:  true,
			VideoCodec: "libx265",
			CRF:        30,
			Preset:     "ultrafast",
			AudioCodec: "copy",
		},
	})
	if err != nil {
		t.Fatalf("Restore with FFmpeg HTTPInput failed: %v", err)
	}
	if res.Partial {
		t.Fatalf("expected full restore Partial=false when SelectPaths is empty")
	}
	if w := tracker.Snapshot().Work; w.Received.Bytes != int64(len(rawMP4)+4) || w.Encoded != 1 || w.Before != int64(len(rawMP4)) {
		t.Errorf("counted as %+v: %d bytes came with the cover, and the video was re-encoded", w, len(rawMP4)+4)
	}
	gotCov, err := os.ReadFile(filepath.Join(outReenc, "Show", "cover.jpg"))
	if err != nil || string(gotCov) != "JPEG" {
		t.Fatalf("expected cover.jpg extracted cleanly, got (%q, %v)", gotCov, err)
	}
	outMKV := filepath.Join(outReenc, "Show", "ep01.mkv")
	vinfo, err := inspect.InspectLocal(context.Background(), outMKV)
	if err != nil || len(vinfo.Video) == 0 || vinfo.Video[0].Codec != "HEVC" {
		t.Fatalf("expected re-encoded HEVC Show/ep01.mkv, got info=%+v err=%v", vinfo, err)
	}
	if _, serr := os.Stat(outMKV + ".src"); serr == nil {
		t.Fatalf("expected no leftover .src temp file")
	}

	// 2. Skip-codecs rule ("h264") must extract original ep01.mp4 directly without re-encoding to .mkv!
	outSkip := filepath.Join(tmp, "out-skip")
	if _, err := archive.Restore(context.Background(), rcloneTarget, archive.RestoreOptions{
		DestDir:     outSkip,
		Password:    pass,
		SelectPaths: []string{"Show/ep01.mp4"},
		RcloneBin:   rcloneBin,
		Reencode: transfer.ReencodeOptions{
			Enabled:    true,
			HTTPInput:  true,
			SkipCodecs: []string{"h264"},
			VideoCodec: "libx265",
			Preset:     "ultrafast",
		},
	}); err != nil {
		t.Fatalf("Restore with skip_codecs failed: %v", err)
	}
	rawExtracted := filepath.Join(outSkip, "Show", "ep01.mp4")
	gotRaw, err := os.ReadFile(rawExtracted)
	if err != nil || !bytes.Equal(gotRaw, rawMP4) {
		t.Fatalf("expected skipped H264 entry extracted verbatim as ep01.mp4, err=%v len=%d/%d", err, len(gotRaw), len(rawMP4))
	}
}

// Rerunning a restore with re-encoding must skip the videos the codec rules
// kept as they were. Those are restored byte for byte under their own name,
// and the check for a finished re-encode (a file whose size differs from the
// original) never matched them, so every rerun downloaded them again.
func TestRestoreRerunSkipsVideosTheCodecRulesKept(t *testing.T) {
	ffmpegBin, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not available")
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe not available")
	}
	rcloneBin, err := exec.LookPath("rclone")
	if err != nil {
		t.Skip("rclone not available")
	}

	// Both H.264, which the rules below keep: an .mp4 (a re-encode would be
	// written as ep01.mkv) and an .mkv (a re-encode would take its name).
	tmp := t.TempDir()
	files := map[string][]byte{}
	for _, name := range []string{"ep01.mp4", "ep02.mkv"} {
		p := filepath.Join(tmp, name)
		out, cerr := exec.Command(ffmpegBin, "-y", "-hide_banner", "-loglevel", "error",
			"-f", "lavfi", "-i", "testsrc2=s=160x120:d=1",
			"-c:v", "libx264", "-preset", "ultrafast", "-pix_fmt", "yuv420p", p).CombinedOutput()
		if cerr != nil {
			t.Skipf("unable to create H.264 input %s: %v (%s)", name, cerr, out)
		}
		data, rerr := os.ReadFile(p)
		if rerr != nil {
			t.Fatal(rerr)
		}
		files["Show/"+name] = data
	}
	const pass = "rerun-skip-pass!"
	archFile := filepath.Join(tmp, "remote", "Show.tar.enc")
	buildTestArchiveFile(t, archFile, pass, files, []string{"Show/ep01.mp4", "Show/ep02.mkv"})

	for _, httpInput := range []bool{true, false} {
		t.Run(fmt.Sprintf("http_input=%v", httpInput), func(t *testing.T) {
			out := filepath.Join(tmp, fmt.Sprintf("out-%v", httpInput))
			opts := archive.RestoreOptions{
				DestDir:   out,
				Password:  pass,
				RcloneBin: rcloneBin,
				Reencode: transfer.ReencodeOptions{
					Enabled:    true,
					HTTPInput:  httpInput,
					SkipCodecs: []string{"h264"},
					VideoCodec: "libx265",
					Preset:     "ultrafast",
				},
			}
			first, err := archive.Restore(context.Background(), ":local:"+archFile, opts)
			if err != nil {
				t.Fatalf("first restore: %v", err)
			}
			if first.Files != 2 || first.Skipped != 0 {
				t.Fatalf("first restore: files=%d skipped=%d, want both videos restored", first.Files, first.Skipped)
			}
			for rel, want := range files {
				got, rerr := os.ReadFile(filepath.Join(out, filepath.FromSlash(rel)))
				if rerr != nil || !bytes.Equal(got, want) {
					t.Fatalf("%s not restored verbatim (err=%v)", rel, rerr)
				}
			}

			second, err := archive.Restore(context.Background(), ":local:"+archFile, opts)
			if err != nil {
				t.Fatalf("rerun: %v", err)
			}
			if second.Files != 0 || second.Bytes != 0 || second.Skipped != 2 {
				t.Fatalf("rerun: files=%d (%d bytes) skipped=%d, want both videos skipped instead of downloaded again", second.Files, second.Bytes, second.Skipped)
			}
		})
	}

	// A byte-for-byte copy the rules would re-encode (here left by a restore
	// without re-encoding; only HEVC is kept) still gets re-encoded.
	t.Run("copy the rules re-encode", func(t *testing.T) {
		out := filepath.Join(tmp, "out-plain")
		if _, err := archive.Restore(context.Background(), ":local:"+archFile, archive.RestoreOptions{
			DestDir: out, Password: pass, RcloneBin: rcloneBin, SelectPaths: []string{"Show/ep01.mp4"},
		}); err != nil {
			t.Fatalf("plain restore: %v", err)
		}
		res, err := archive.Restore(context.Background(), ":local:"+archFile, archive.RestoreOptions{
			DestDir: out, Password: pass, RcloneBin: rcloneBin, SelectPaths: []string{"Show/ep01.mp4"},
			Reencode: transfer.ReencodeOptions{Enabled: true, VideoCodec: "libx265", CRF: 30, Preset: "ultrafast"},
		})
		if err != nil {
			t.Fatalf("re-encode restore: %v", err)
		}
		if res.Files != 1 || res.Skipped != 0 {
			t.Fatalf("re-encode restore: files=%d skipped=%d, want the H.264 copy re-encoded", res.Files, res.Skipped)
		}
		vinfo, err := inspect.InspectLocal(context.Background(), filepath.Join(out, "Show", "ep01.mkv"))
		if err != nil || len(vinfo.Video) == 0 || vinfo.Video[0].Codec != "HEVC" {
			t.Fatalf("expected HEVC Show/ep01.mkv, got info=%+v err=%v", vinfo, err)
		}
	})
}

func TestMixedDownloadAndStreamDestOverridePlacesRemoteAndLocalInsideTargetSubfolder(t *testing.T) {
	rcloneBin, err := exec.LookPath("rclone")
	if err != nil {
		t.Skip("rclone not installed")
	}

	t.Setenv("ANICLI_CONFIG_DIR", t.TempDir())
	t.Setenv("ANICLI_DATA_DIR", t.TempDir())

	epData := []byte("NGNL-EP01-DATA")
	movieData := []byte("NGNL-ZERO-MOVIE-DATA")
	ncopData := []byte("NGNL-EXTRAS-NCOP")
	menuData := []byte("NGNL-EXTRAS-MENU")
	localNote := []byte("LOCAL-BOOKLET-PDF")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/files":
			p := strings.Trim(r.URL.Query().Get("path"), "/")
			if p == "Animes/Letra N/No Game No Life/[2014] No Game No Life/[Anitsu] No Game No Life [BD 1080p x265 FLAC] [DUAL]" {
				_ = json.NewEncoder(w).Encode(anitsu.DirectoryListing{
					Path: p,
					Files: []anitsu.FileInfo{
						{Name: "NGNL - 01.mkv", Size: int64(len(epData)), IsDirectory: false},
					},
				})
				return
			}
			w.WriteHeader(http.StatusNotFound)
		case "/api/download":
			p := strings.Trim(r.URL.Query().Get("path"), "/")
			var payload []byte
			switch p {
			case "Animes/Letra N/No Game No Life/[2014] No Game No Life/[Anitsu] No Game No Life [BD 1080p x265 FLAC] [DUAL]/NGNL - 01.mkv":
				payload = epData
			case "Animes/Letra N/No Game No Life/[2017] No Game No Life - Zero/[Anitsu] No Game No Life Zero [BD 1080p x265 Opus] [DUAL][D92C8EC5].mkv":
				payload = movieData
			default:
				w.WriteHeader(http.StatusNotFound)
				return
			}
			total := int64(len(payload))
			if r.Method == http.MethodHead {
				w.Header().Set("Content-Length", strconv.FormatInt(total, 10))
				w.WriteHeader(http.StatusOK)
				return
			}
			if rng := r.Header.Get("Range"); strings.HasPrefix(rng, "bytes=") {
				spec := strings.TrimPrefix(rng, "bytes=")
				a, b, _ := strings.Cut(spec, "-")
				start, _ := strconv.ParseInt(strings.TrimSpace(a), 10, 64)
				end := total - 1
				if strings.TrimSpace(b) != "" {
					if parsed, perr := strconv.ParseInt(strings.TrimSpace(b), 10, 64); perr == nil && parsed < total {
						end = parsed
					}
				}
				slice := payload[start : end+1]
				w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, total))
				w.Header().Set("Content-Length", strconv.Itoa(len(slice)))
				w.WriteHeader(http.StatusPartialContent)
				_, _ = w.Write(slice)
				return
			}
			w.Header().Set("Content-Length", strconv.FormatInt(total, 10))
			_, _ = w.Write(payload)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client, err := anitsu.NewClientWithCookie(srv.URL, "session=ngnltest")
	if err != nil {
		t.Fatal(err)
	}

	const pass = "ngnl-pass"
	srcRemoteDir := t.TempDir()
	extrasArch := filepath.Join(srcRemoteDir, "NGNL_Extras.tar.enc")
	buildTestArchiveFile(t, extrasArch, pass, map[string][]byte{
		"Extras/NCOP.mkv":         ncopData,
		"Extras/Menus/Menu01.mkv": menuData,
		"Unwanted/Trailer.mkv":    []byte("SKIP-ME"),
	}, []string{"Extras/NCOP.mkv", "Extras/Menus/Menu01.mkv", "Unwanted/Trailer.mkv"})

	localSrcDir := t.TempDir()
	bookletPath := filepath.Join(localSrcDir, "Booklet.txt")
	if err := os.WriteFile(bookletPath, localNote, 0o644); err != nil {
		t.Fatal(err)
	}

	destExtrasSub := "No Game No Life/[2014] No Game No Life/[Anitsu] No Game No Life [BD 1080p x265 FLAC] [DUAL]/Extras"
	targets := []string{
		"Animes/Letra N/No Game No Life/[2014] No Game No Life/[Anitsu] No Game No Life [BD 1080p x265 FLAC] [DUAL]",
		"Animes/Letra N/No Game No Life/[2017] No Game No Life - Zero/[Anitsu] No Game No Life Zero [BD 1080p x265 Opus] [DUAL][D92C8EC5].mkv",
		paths.FormatRemotePartialTarget(":local:"+extrasArch, "Extras") + " => " + destExtrasSub,
		paths.FormatLocalTarget(bookletPath) + " => " + destExtrasSub,
	}

	// 1. DownloadMixed places Extras & local file directly under [Anitsu] ... [DUAL]/Extras/.
	dlOut := t.TempDir()
	if err := archive.DownloadMixed(context.Background(), client, targets, archive.MixedDownloadOptions{
		DestDir:        dlOut,
		RemotePassword: pass,
		RcloneBin:      rcloneBin,
		Threads:        2,
		Concurrency:    2,
	}); err != nil {
		t.Fatalf("DownloadMixed with => override failed: %v", err)
	}

	wantMap := map[string][]byte{
		filepath.Join("No Game No Life", "[2014] No Game No Life", "[Anitsu] No Game No Life [BD 1080p x265 FLAC] [DUAL]", "NGNL - 01.mkv"):                 epData,
		filepath.Join("No Game No Life", "[2017] No Game No Life - Zero", "[Anitsu] No Game No Life Zero [BD 1080p x265 Opus] [DUAL][D92C8EC5].mkv"):        movieData,
		filepath.Join("No Game No Life", "[2014] No Game No Life", "[Anitsu] No Game No Life [BD 1080p x265 FLAC] [DUAL]", "Extras", "NCOP.mkv"):            ncopData,
		filepath.Join("No Game No Life", "[2014] No Game No Life", "[Anitsu] No Game No Life [BD 1080p x265 FLAC] [DUAL]", "Extras", "Menus", "Menu01.mkv"): menuData,
		filepath.Join("No Game No Life", "[2014] No Game No Life", "[Anitsu] No Game No Life [BD 1080p x265 FLAC] [DUAL]", "Extras", "Booklet.txt"):         localNote,
	}
	for rel, want := range wantMap {
		got, rerr := os.ReadFile(filepath.Join(dlOut, rel))
		if rerr != nil || !bytes.Equal(got, want) {
			t.Fatalf("DownloadMixed file %s = (%q, %v), want %q", rel, got, rerr, want)
		}
	}
	if _, serr := os.Stat(filepath.Join(dlOut, "Extras")); !os.IsNotExist(serr) {
		t.Fatalf("expected Extras NOT to be extracted at top-level %s", filepath.Join(dlOut, "Extras"))
	}

	// 2. StreamMixed bundles all entries into Letra N/No_Game_No_Life.tar.enc with exact nested Extras layout
	//    without prematurely setting StageDone during remote partial pre-staging.
	streamRemoteDir := t.TempDir()
	var stagesSeen []transfer.Stage
	streamTracker := transfer.NewTracker("NGNL Stream", func(s transfer.Snapshot) {
		if len(stagesSeen) == 0 || stagesSeen[len(stagesSeen)-1] != s.Stage {
			stagesSeen = append(stagesSeen, s.Stage)
		}
	})
	res, err := archive.StreamMixed(context.Background(), client, targets, archive.MixedStreamOptions{
		StreamOptions: transfer.StreamOptions{
			RemoteDir:   ":local:" + streamRemoteDir,
			Password:    pass,
			RcloneBin:   rcloneBin,
			Threads:     2,
			ChunkSizeMB: 1,
			RAMBufferMB: 8,
			Tracker:     streamTracker,
		},
		SourcePassword: pass,
	})
	if err != nil {
		t.Fatalf("StreamMixed with => override failed: %v", err)
	}
	doneCount := 0
	for i, st := range stagesSeen {
		if st == transfer.StageDone {
			doneCount++
			if i != len(stagesSeen)-1 {
				t.Fatalf("expected StageDone only at final completion, saw stages: %v", stagesSeen)
			}
		}
	}
	if doneCount != 1 {
		t.Fatalf("expected exactly one StageDone at end of StreamMixed, got stages=%v", stagesSeen)
	}
	wantRemote := ":local:" + streamRemoteDir + "/Letra N/No_Game_No_Life.tar.enc"
	if res.RemoteTarget != wantRemote || res.FilesCount != 5 {
		t.Fatalf("StreamMixed got %+v, want target=%q FilesCount=5", res, wantRemote)
	}

	verifyOut := t.TempDir()
	if _, err := archive.Restore(context.Background(), res.RemoteTarget, archive.RestoreOptions{
		DestDir:   verifyOut,
		Password:  pass,
		RcloneBin: rcloneBin,
	}); err != nil {
		t.Fatalf("Restore streamed archive failed: %v", err)
	}
	for rel, want := range wantMap {
		got, rerr := os.ReadFile(filepath.Join(verifyOut, rel))
		if rerr != nil || !bytes.Equal(got, want) {
			t.Fatalf("StreamMixed restored %s = (%q, %v), want %q", rel, got, rerr, want)
		}
	}
}

func TestInspectRemoteEntryAndPlainFileWithRealFFprobeAndRclone(t *testing.T) {
	rcloneBin, err := exec.LookPath("rclone")
	if err != nil {
		t.Skip("rclone not installed")
	}
	ffmpegBin, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not installed")
	}
	ffprobeBin, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("ffprobe not installed")
	}

	tmp := t.TempDir()
	sampleMKV := filepath.Join(tmp, "ncop.mkv")
	cmd := exec.Command(ffmpegBin,
		"-y", "-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "color=c=black:s=640x360:d=0.4",
		"-c:v", "libx264", "-preset", "ultrafast",
		sampleMKV,
	)
	if out, cerr := cmd.CombinedOutput(); cerr != nil {
		t.Skipf("ffmpeg sample generation failed: %v (%s)", cerr, out)
	}
	mkvBytes, err := os.ReadFile(sampleMKV)
	if err != nil {
		t.Fatal(err)
	}

	const pass = "inspect-rem-pass"
	archPath := filepath.Join(tmp, "NGNL_Extras.tar.enc")
	buildTestArchiveFile(t, archPath, pass, map[string][]byte{
		"Extras/readme.txt": []byte("notes"),
		"Extras/NCOP.mkv":   mkvBytes,
	}, []string{"Extras/readme.txt", "Extras/NCOP.mkv"})

	// 1. Inspecting folder selector picks first video file inside container and returns Peek index.
	info, idx, err := archive.InspectRemoteEntry(context.Background(), ":local:"+archPath, "Extras", archive.RemoteInspectOptions{
		Password:   pass,
		FFprobeBin: ffprobeBin,
		RcloneBin:  rcloneBin,
	})
	if err != nil {
		t.Fatalf("InspectRemoteEntry(folder) failed: %v", err)
	}
	if idx == nil || len(idx.Entries) != 2 || info.Target != "Extras/NCOP.mkv" {
		t.Fatalf("unexpected InspectRemoteEntry result: target=%q idx=%+v", info.Target, idx)
	}
	if len(info.Video) == 0 || info.Video[0].Height != 360 || info.FolderFileCount != 2 || info.FolderVideoCount != 1 {
		t.Fatalf("unexpected inspected video/folder specs: %+v", info)
	}

	// 2. Inspecting standalone unencrypted remote video via rclone range access.
	plainInfo, err := archive.InspectRemotePlainFile(context.Background(), ":local:"+sampleMKV, archive.RemoteInspectOptions{
		FFprobeBin: ffprobeBin,
		RcloneBin:  rcloneBin,
	})
	if err != nil {
		t.Fatalf("InspectRemotePlainFile failed: %v", err)
	}
	if len(plainInfo.Video) == 0 || plainInfo.Video[0].Height != 360 {
		t.Fatalf("unexpected plain remote video specs: %+v", plainInfo)
	}
}

func TestStreamMixedZeroDiskRemoteArchiveAndDestOverride(t *testing.T) {
	rcloneBin, err := exec.LookPath("rclone")
	if err != nil {
		t.Skip("rclone not installed")
	}

	tmp := t.TempDir()
	const pass = "zero-disk-remote-pass"
	srcArch := filepath.Join(tmp, "SRC", "TNK.tar.enc")
	mainData := bytes.Repeat([]byte("Tenki-No-Ko-4K-Stream-"), 60000) // ~1.3 MiB
	extraData := []byte("cover-or-ncop-bytes")
	buildTestArchiveFile(t, srcArch, pass, map[string][]byte{
		"Tenki no Ko/[Anitsu] Tenki no Ko.mkv": mainData,
		"Extras/NCOP.mkv":                      extraData,
	}, []string{
		"Tenki no Ko/[Anitsu] Tenki no Ko.mkv",
		"Extras/NCOP.mkv",
	})

	// Point Reencode.TempDir to a regular file: any code attempting to create a
	// temp staging dir on disk would fail immediately, proving zero-disk execution!
	nonDirSentinel := filepath.Join(tmp, "not-a-dir")
	if err := os.WriteFile(nonDirSentinel, []byte("no-disk-stage"), 0o644); err != nil {
		t.Fatal(err)
	}

	outRemoteDir := filepath.Join(tmp, "out-remote")
	if err := os.MkdirAll(outRemoteDir, 0o755); err != nil {
		t.Fatal(err)
	}

	var stages []transfer.Stage
	var mu sync.Mutex
	tracker := transfer.NewTracker("TNK ZeroDisk", func(s transfer.Snapshot) {
		mu.Lock()
		if len(stages) == 0 || stages[len(stages)-1] != s.Stage {
			stages = append(stages, s.Stage)
		}
		mu.Unlock()
	})

	targets := []string{
		paths.FormatRemotePartialTarget(":local:"+srcArch, "Tenki no Ko"),
		paths.FormatRemotePartialTarget(":local:"+srcArch, "Extras") + " => Tenki no Ko/Extras",
	}
	res, err := archive.StreamMixed(context.Background(), nil, targets, archive.MixedStreamOptions{
		StreamOptions: transfer.StreamOptions{
			RemoteDir:   ":local:" + outRemoteDir,
			Flat:        true,
			Password:    pass,
			RcloneBin:   rcloneBin,
			Threads:     2,
			ChunkSizeMB: 1,
			RAMBufferMB: 8,
			Tracker:     tracker,
			Reencode: transfer.ReencodeOptions{
				Enabled: false,
				TempDir: nonDirSentinel,
			},
		},
		SourcePassword: pass,
	})
	if err != nil {
		t.Fatalf("zero-disk remote StreamMixed failed: %v", err)
	}
	for _, st := range stages {
		if st == transfer.StageRunning {
			t.Fatalf("expected zero-disk remote StreamMixed to never enter StageRunning (disk download), got stages=%v", stages)
		}
	}

	verifyOut := t.TempDir()
	if _, err := archive.Restore(context.Background(), res.RemoteTarget, archive.RestoreOptions{
		DestDir:   verifyOut,
		Password:  pass,
		RcloneBin: rcloneBin,
		Threads:   2,
	}); err != nil {
		t.Fatalf("Restore streamed output failed: %v", err)
	}
	gotMain, err := os.ReadFile(filepath.Join(verifyOut, "Tenki no Ko", "[Anitsu] Tenki no Ko.mkv"))
	if err != nil || !bytes.Equal(gotMain, mainData) {
		t.Fatalf("main entry mismatch: len=%d want=%d err=%v", len(gotMain), len(mainData), err)
	}
	gotExtra, err := os.ReadFile(filepath.Join(verifyOut, "Tenki no Ko", "Extras", "NCOP.mkv"))
	if err != nil || !bytes.Equal(gotExtra, extraData) {
		t.Fatalf("extra override mismatch: got=%q err=%v", gotExtra, err)
	}
}

func TestRemoteSourceServeFlagsAndRangeRecovery(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh unavailable")
	}

	tmp := t.TempDir()
	const payloadLen = 1024*1024 + 12345
	payload := bytes.Repeat([]byte("RCLONE-SERVE-HTTP-PARALLEL-CHUNK-"), payloadLen/33+1)[:payloadLen]

	var (
		mu             sync.Mutex
		rangeReqs      int
		failFirstChunk bool = true
		truncSecond    bool = true
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rangeHdr := r.Header.Get("Range")
		if rangeHdr == "" {
			http.Error(w, "missing range", http.StatusBadRequest)
			return
		}
		var start, end int64
		if _, err := fmt.Sscanf(rangeHdr, "bytes=%d-%d", &start, &end); err != nil {
			http.Error(w, "bad range", http.StatusBadRequest)
			return
		}
		if end >= int64(len(payload)) {
			end = int64(len(payload)) - 1
		}

		// Skip fault injection on initial 16-byte OpenSSL header probe (0-15).
		if end-start > 32 {
			mu.Lock()
			rangeReqs++
			if start == 0 && failFirstChunk {
				failFirstChunk = false
				mu.Unlock()
				http.Error(w, "transient 503", http.StatusServiceUnavailable)
				return
			}
			if start > 0 && truncSecond {
				truncSecond = false
				mu.Unlock()
				slice := payload[start : end+1]
				w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(payload)))
				w.Header().Set("Content-Length", strconv.Itoa(len(slice)))
				w.WriteHeader(http.StatusPartialContent)
				_, _ = w.Write(slice[:len(slice)/2]) // premature disconnect mid-chunk
				return
			}
			mu.Unlock()
		}

		slice := payload[start : end+1]
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(payload)))
		w.Header().Set("Content-Length", strconv.Itoa(len(slice)))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(slice)
	}))
	defer srv.Close()

	port := strings.TrimPrefix(srv.URL, "http://127.0.0.1:")
	argsLog := filepath.Join(tmp, "rclone-args.log")
	fakeRclone := filepath.Join(tmp, "rclone")
	script := fmt.Sprintf(`#!/bin/sh
echo "$@" >> %q
if [ "$1" = "serve" ]; then
  echo "2026/12/06 00:00:00 NOTICE: Serving on [http://127.0.0.1:%s/]" >&2
  exec sleep 60
fi
exit 1
`, argsLog, port)
	if err := os.WriteFile(fakeRclone, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	// Without an rclone rcd, a peek comes from a server of the folder that
	// reads little ahead.
	peekSrc, err := archive.OpenRemoteSource(context.Background(), "gdrive:Bucket/movie.mkv", fakeRclone, nil, int64(len(payload)))
	if err != nil {
		t.Fatalf("OpenRemoteSource failed: %v", err)
	}
	_ = peekSrc.Close()

	// A stream comes from one with chunks that grow: each is a request.
	streamSrc, err := archive.OpenRemoteStreamSource(context.Background(), "gdrive:Bucket/movie.mkv", fakeRclone, nil, int64(len(payload)))
	if err != nil {
		t.Fatalf("OpenRemoteStreamSource failed: %v", err)
	}
	defer streamSrc.Close()

	// The first request gets a 503, and the one from 1000 on is cut halfway.
	for _, r := range [][2]int64{{0, payloadLen}, {1000, 128 * 1024}} {
		rc, err := streamSrc.OpenRangeStream(context.Background(), r[0], r[1], nil)
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil || !bytes.Equal(got, payload[r[0]:r[0]+r[1]]) {
			t.Fatalf("read %d of %d bytes from %d on, %v", len(got), r[1], r[0], err)
		}
	}
	mu.Lock()
	if rangeReqs != 4 || failFirstChunk || truncSecond {
		t.Errorf("%d requests, want each of the two once more", rangeReqs)
	}
	mu.Unlock()

	logged, err := os.ReadFile(argsLog)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(logged)), "\n")
	if len(lines) != 4 || !strings.HasPrefix(lines[0], "rcd ") || !strings.HasPrefix(lines[2], "rcd ") {
		t.Fatalf("expected an rcd and a server for the peek, and the same for the stream, got %q", string(logged))
	}
	if !strings.Contains(lines[1], "--vfs-read-chunk-size 64K") || !strings.Contains(lines[1], "--vfs-read-chunk-size-limit 64K") {
		t.Fatalf("expected peek mode to pass 64K VFS chunk flags, got %q", lines[1])
	}
	if !strings.Contains(lines[3], "--buffer-size 0") || !strings.Contains(lines[3], "--vfs-read-chunk-size 8M") || !strings.Contains(lines[3], "--vfs-read-chunk-size-limit off") {
		t.Fatalf("expected stream mode to pass doubling VFS chunk flags, got %q", lines[3])
	}
}

func TestCustomLayoutEmptyDirsAndArchiveRoundTrip(t *testing.T) {
	rcloneBin, err := exec.LookPath("rclone")
	if err != nil {
		t.Skip("rclone not installed; skipping tar.enc round-trip test")
	}

	srcDir := filepath.Join(t.TempDir(), "OriginalFolder")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	epData := []byte("MKV-CUSTOM-LAYOUT-PAYLOAD")
	if err := os.WriteFile(filepath.Join(srcDir, "ep01.mkv"), epData, 0o644); err != nil {
		t.Fatal(err)
	}

	rawTargets := []string{
		paths.FormatLocalTarget(srcDir) + " => RenamedCollection/Season 1",
		"mkdir:RenamedCollection/EmptyNotes",
	}

	// 1. DownloadMixed creates both renamed subfolders and explicit empty directories on disk.
	dlOut := t.TempDir()
	if err := archive.DownloadMixed(context.Background(), nil, rawTargets, archive.MixedDownloadOptions{
		DestDir: dlOut,
	}); err != nil {
		t.Fatalf("DownloadMixed custom layout failed: %v", err)
	}
	gotEp, err := os.ReadFile(filepath.Join(dlOut, "RenamedCollection", "Season 1", "ep01.mkv"))
	if err != nil || !bytes.Equal(gotEp, epData) {
		t.Fatalf("expected renamed downloaded episode, got=%q err=%v", gotEp, err)
	}
	if st, serr := os.Stat(filepath.Join(dlOut, "RenamedCollection", "EmptyNotes")); serr != nil || !st.IsDir() {
		t.Fatalf("expected DownloadMixed to create empty layout directory EmptyNotes: err=%v", serr)
	}

	// 2. StreamMixed packs both custom folders and empty tar.TypeDir directory into .tar.enc, then Peek+Restore verify them.
	remoteDir := ":local:" + filepath.Join(t.TempDir(), "cloud")
	const pass = "layout-test-pass"
	res, err := archive.StreamMixed(context.Background(), nil, rawTargets, archive.MixedStreamOptions{
		StreamOptions: transfer.StreamOptions{
			RemoteDir:      remoteDir,
			Password:       pass,
			RcloneBin:      rcloneBin,
			DriveChunkSize: "16M",
		},
	})
	if err != nil {
		t.Fatalf("StreamMixed custom layout failed: %v", err)
	}
	if res.ContainerName != "RenamedCollection.tar.enc" {
		t.Fatalf("ContainerName = %q, want RenamedCollection.tar.enc", res.ContainerName)
	}

	idx, err := archive.Peek(context.Background(), res.RemoteTarget, archive.PeekOptions{
		Password:  pass,
		RcloneBin: rcloneBin,
	})
	if err != nil {
		t.Fatalf("Peek custom layout failed: %v", err)
	}
	var sawFile, sawEmptyDir bool
	for _, e := range idx.Entries {
		if e.Path == "RenamedCollection/Season 1/ep01.mkv" && !e.IsDir {
			sawFile = true
		}
		if e.Path == "RenamedCollection/EmptyNotes" && e.IsDir {
			sawEmptyDir = true
		}
	}
	if !sawFile || !sawEmptyDir {
		t.Fatalf("Peek entries missing custom file/dir (file=%v dir=%v): %+v", sawFile, sawEmptyDir, idx.Entries)
	}

	restOut := t.TempDir()
	if _, err := archive.Restore(context.Background(), res.RemoteTarget, archive.RestoreOptions{
		DestDir:   restOut,
		Password:  pass,
		RcloneBin: rcloneBin,
	}); err != nil {
		t.Fatalf("Restore custom layout failed: %v", err)
	}
	restEp, err := os.ReadFile(filepath.Join(restOut, "RenamedCollection", "Season 1", "ep01.mkv"))
	if err != nil || !bytes.Equal(restEp, epData) {
		t.Fatalf("restored episode mismatch: got=%q err=%v", restEp, err)
	}
	if st, serr := os.Stat(filepath.Join(restOut, "RenamedCollection", "EmptyNotes")); serr != nil || !st.IsDir() {
		t.Fatalf("expected Restore to recreate empty layout directory EmptyNotes: err=%v", serr)
	}
}

func TestRemoteRestoreDownloadMixedAndStreamMixedWithCoversAndOST(t *testing.T) {
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	rcloneBin, err := exec.LookPath("rclone")
	if err != nil {
		t.Skip("rclone not installed")
	}

	ngnlCover := []byte("ngnl-cover-jpeg-payload")
	ngnlTrack := []byte("ngnl-ost-flac-payload")
	epData := bytes.Repeat([]byte("ngnl-ep01-stream-"), 1024)

	dirs := map[string][]anitsu.FileInfo{
		"":                                 {{Name: "OSTs", IsDirectory: true}},
		"OSTs":                             {{Name: "Letra N", IsDirectory: true}},
		"OSTs/Letra N":                     {{Name: "No Game No Life OST", IsDirectory: true}},
		"OSTs/Letra N/No Game No Life OST": {{Name: "01.flac", Size: int64(len(ngnlTrack))}},
	}
	downloads := map[string][]byte{
		"OSTs/Letra N/No Game No Life OST/01.flac": ngnlTrack,
	}

	var asked atomic.Int32 // for the cover
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/cover.jpg":
			asked.Add(1)
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write(ngnlCover)
		case "/api/files":
			p := strings.Trim(r.URL.Query().Get("path"), "/")
			files, ok := dirs[p]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_ = json.NewEncoder(w).Encode(anitsu.DirectoryListing{Path: p, Files: files})
		case "/api/search":
			_ = json.NewEncoder(w).Encode(anitsu.SearchResponse{})
		case "/api/download":
			p := r.URL.Query().Get("path")
			data, ok := downloads[p]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Length", strconv.Itoa(len(data)))
			_, _ = w.Write(data)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client, err := anitsu.NewClientWithCookie(srv.URL, "sb-auth-auth-token.0=test")
	if err != nil {
		t.Fatal(err)
	}
	cat := []catalog.Entry{
		{ID: 101, Name: "No Game No Life", Path: "Animes/Letra N", Title: "No Game No Life", Image: srv.URL + "/cover.jpg"},
	}

	tmp := t.TempDir()
	const pass = "remote-extras-pass"
	srcArch := filepath.Join(tmp, "SRC", "No_Game_No_Life.tar.enc")
	buildTestArchiveFile(t, srcArch, pass, map[string][]byte{
		"No Game No Life/ep01.mkv": epData,
	}, []string{"No Game No Life/ep01.mkv"})

	// 1. Restore with IncludeCovers + IncludeOST attaches cover.jpg and OST/01.flac alongside extracted episodes.
	restOut := filepath.Join(tmp, "restored")
	resRest, err := archive.Restore(context.Background(), ":local:"+srcArch, archive.RestoreOptions{
		DestDir:       restOut,
		Password:      pass,
		RcloneBin:     rcloneBin,
		IncludeCovers: true,
		IncludeOST:    true,
		Client:        client,
		Catalog:       cat,
	})
	if err != nil {
		t.Fatalf("Restore with covers/OST failed: %v", err)
	}
	if len(resRest.ExtractedRoots) != 1 || resRest.ExtractedRoots[0] != "No Game No Life" {
		t.Fatalf("ExtractedRoots = %v, want [No Game No Life]", resRest.ExtractedRoots)
	}
	for rel, want := range map[string][]byte{
		"No Game No Life/ep01.mkv":      epData,
		"No Game No Life/cover.jpg":     ngnlCover,
		"No Game No Life/OST/01.flac":   ngnlTrack,
		"No Game No Life/OST/cover.jpg": ngnlCover,
	} {
		got, gerr := os.ReadFile(filepath.Join(restOut, filepath.FromSlash(rel)))
		if gerr != nil || !bytes.Equal(got, want) {
			t.Fatalf("Restore extra %s mismatch: err=%v len=%d", rel, gerr, len(got))
		}
	}

	// An OST that doesn't fit is left out, but not the covers, and that is told.
	small := t.TempDir()
	smallDisk(t, small, 4096*int64((len(epData)+4095)/4096)) // the episode; covers aren't counted
	tracker := transfer.NewTracker("t", nil)
	if _, err := archive.Restore(context.Background(), ":local:"+srcArch, archive.RestoreOptions{
		DestDir: small, Password: pass, RcloneBin: rcloneBin, IncludeCovers: true, IncludeOST: true, Client: client, Catalog: cat, Tracker: tracker,
	}); err != nil {
		t.Fatalf("Restore without room for the OST failed: %v", err)
	}
	if got := names(readTree(t, small)); got != "No Game No Life/OST/cover.jpg No Game No Life/cover.jpg No Game No Life/ep01.mkv" {
		t.Errorf("without room for the OST: %s", got)
	}
	if w := tracker.Snapshot().Warnings; len(w) != 1 || !strings.HasPrefix(w[0], "Cover/OST in part: it doesn't fit") {
		t.Errorf("warned of %q", w)
	}
	smallDisk(t, small, 1<<40)

	// 2. DownloadMixed on remote:... target attaches cover.jpg + OST/01.flac on disk.
	dlOut := filepath.Join(tmp, "downloaded")
	rawTargets := []string{paths.FormatRemotePartialTarget(":local:"+srcArch, "")}
	if err := archive.DownloadMixed(context.Background(), client, rawTargets, archive.MixedDownloadOptions{
		DestDir:        dlOut,
		RemotePassword: pass,
		RcloneBin:      rcloneBin,
		IncludeCovers:  true,
		IncludeOST:     true,
		Catalog:        cat,
	}); err != nil {
		t.Fatalf("DownloadMixed remote extras failed: %v", err)
	}
	for rel, want := range map[string][]byte{
		"No Game No Life/ep01.mkv":    epData,
		"No Game No Life/cover.jpg":   ngnlCover,
		"No Game No Life/OST/01.flac": ngnlTrack,
	} {
		got, gerr := os.ReadFile(filepath.Join(dlOut, filepath.FromSlash(rel)))
		if gerr != nil || !bytes.Equal(got, want) {
			t.Fatalf("DownloadMixed extra %s mismatch: err=%v len=%d", rel, gerr, len(got))
		}
	}

	// 3. Zero-disk StreamMixed on remote:... target embeds cover.jpg + OST/01.flac directly inside output .tar.enc.
	outRemoteDir := filepath.Join(tmp, "out-remote")
	send := archive.MixedStreamOptions{
		StreamOptions: transfer.StreamOptions{
			RemoteDir:   ":local:" + outRemoteDir,
			Flat:        true,
			Password:    pass,
			RcloneBin:   rcloneBin,
			Threads:     2,
			ChunkSizeMB: 1,
			RAMBufferMB: 8,
		},
		SourcePassword: pass,
		IncludeCovers:  true,
		IncludeOST:     true,
		Catalog:        cat,
	}
	// What is told of it before has the song, and leaves the cover alone.
	before := asked.Load()
	if p, err := archive.PreviewUpload(context.Background(), client, rawTargets, send); err != nil || p.There != nil || p.All.Files != 2 ||
		p.All.Bytes != int64(len(epData)+len(ngnlTrack)) || p.Name != "No_Game_No_Life.tar.enc" || asked.Load() != before {
		t.Errorf("told %+v, %v, with the cover asked for %d times", p, err, asked.Load()-before)
	}
	stRes, err := archive.StreamMixed(context.Background(), client, rawTargets, send)
	if err != nil {
		t.Fatalf("StreamMixed remote extras failed: %v", err)
	}
	if p, err := archive.PreviewUpload(context.Background(), client, rawTargets, send); err != nil || p.There == nil || p.Lacks.Files != 0 || p.Present != 2 || p.Lost != 0 {
		t.Errorf("once it is there, told %+v, %v", p, err)
	}
	verifyOut := filepath.Join(tmp, "verify-stream")
	if _, err := archive.Restore(context.Background(), stRes.RemoteTarget, archive.RestoreOptions{
		DestDir:   verifyOut,
		Password:  pass,
		RcloneBin: rcloneBin,
	}); err != nil {
		t.Fatalf("verify restore failed: %v", err)
	}
	for rel, want := range map[string][]byte{
		"No Game No Life/ep01.mkv":    epData,
		"No Game No Life/cover.jpg":   ngnlCover,
		"No Game No Life/OST/01.flac": ngnlTrack,
	} {
		got, gerr := os.ReadFile(filepath.Join(verifyOut, filepath.FromSlash(rel)))
		if gerr != nil || !bytes.Equal(got, want) {
			t.Fatalf("StreamMixed extra %s mismatch: err=%v len=%d", rel, gerr, len(got))
		}
	}
}

func TestMultiSeasonRemoteArchiveRestoreAndStreamWithPerSeasonOST(t *testing.T) {
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	rcloneBin, err := exec.LookPath("rclone")
	if err != nil {
		t.Skip("rclone not installed")
	}

	coverBytes := []byte("rezero-cover-jpg")
	s1Track := []byte("rezero-s1-flac")
	s2Track := []byte("rezero-s2-flac")
	ep1 := bytes.Repeat([]byte("rz-ep1-"), 512)
	ep2 := bytes.Repeat([]byte("rz-ep2-"), 512)

	dirs := map[string][]anitsu.FileInfo{
		"":                          {{Name: "OSTs", IsDirectory: true}},
		"OSTs":                      {{Name: "Re-Zero Season 1 OST", IsDirectory: true}, {Name: "Re-Zero Season 2 OST", IsDirectory: true}},
		"OSTs/Re-Zero Season 1 OST": {{Name: "s1.flac", Size: int64(len(s1Track))}},
		"OSTs/Re-Zero Season 2 OST": {{Name: "s2.flac", Size: int64(len(s2Track))}},
	}
	downloads := map[string][]byte{
		"OSTs/Re-Zero Season 1 OST/s1.flac": s1Track,
		"OSTs/Re-Zero Season 2 OST/s2.flac": s2Track,
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/cover.jpg":
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write(coverBytes)
		case "/api/files":
			p := strings.Trim(r.URL.Query().Get("path"), "/")
			if fs, ok := dirs[p]; ok {
				_ = json.NewEncoder(w).Encode(anitsu.DirectoryListing{Path: p, Files: fs})
				return
			}
			w.WriteHeader(http.StatusNotFound)
		case "/api/search":
			_ = json.NewEncoder(w).Encode(anitsu.SearchResponse{})
		case "/api/download":
			p := r.URL.Query().Get("path")
			if data, ok := downloads[p]; ok {
				w.Header().Set("Content-Length", strconv.Itoa(len(data)))
				_, _ = w.Write(data)
				return
			}
			w.WriteHeader(http.StatusNotFound)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client, err := anitsu.NewClientWithCookie(srv.URL, "sb-auth-auth-token.0=test")
	if err != nil {
		t.Fatal(err)
	}
	cat := []catalog.Entry{
		{ID: 202, Name: "Re-Zero", Path: "Animes/Letra R", Title: "Re-Zero", Image: srv.URL + "/cover.jpg"},
	}

	tmp := t.TempDir()
	const pass = "multi-season-ost-pass"
	srcArch := filepath.Join(tmp, "SRC", "Re-Zero.tar.enc")
	buildTestArchiveFile(t, srcArch, pass, map[string][]byte{
		"Re-Zero/Season 1/ep01.mkv": ep1,
		"Re-Zero/Season 2/ep02.mkv": ep2,
	}, []string{"Re-Zero/Season 1/ep01.mkv", "Re-Zero/Season 2/ep02.mkv"})

	// 1. Restore places Season 1/OST/s1.flac and Season 2/OST/s2.flac under each season dir!
	restOut := filepath.Join(tmp, "restored")
	if _, err := archive.Restore(context.Background(), ":local:"+srcArch, archive.RestoreOptions{
		DestDir:       restOut,
		Password:      pass,
		RcloneBin:     rcloneBin,
		IncludeCovers: true,
		IncludeOST:    true,
		Client:        client,
		Catalog:       cat,
	}); err != nil {
		t.Fatalf("Restore multi-season failed: %v", err)
	}
	for rel, want := range map[string][]byte{
		"Re-Zero/cover.jpg":            coverBytes,
		"Re-Zero/Season 1/OST/s1.flac": s1Track,
		"Re-Zero/Season 2/OST/s2.flac": s2Track,
	} {
		got, gerr := os.ReadFile(filepath.Join(restOut, filepath.FromSlash(rel)))
		if gerr != nil || !bytes.Equal(got, want) {
			t.Fatalf("Restore multi-season %s mismatch: err=%v got=%q", rel, gerr, got)
		}
	}

	// 2. Zero-disk StreamMixed packs Season 1/OST and Season 2/OST directly inside .tar.enc container!
	outRemoteDir := filepath.Join(tmp, "out-remote")
	stRes, err := archive.StreamMixed(context.Background(), client, []string{paths.FormatRemotePartialTarget(":local:"+srcArch, "")}, archive.MixedStreamOptions{
		StreamOptions: transfer.StreamOptions{
			RemoteDir:   ":local:" + outRemoteDir,
			Flat:        true,
			Password:    pass,
			RcloneBin:   rcloneBin,
			Threads:     2,
			ChunkSizeMB: 1,
			RAMBufferMB: 8,
		},
		SourcePassword: pass,
		IncludeCovers:  true,
		IncludeOST:     true,
		Catalog:        cat,
	})
	if err != nil {
		t.Fatalf("StreamMixed multi-season failed: %v", err)
	}
	verifyOut := filepath.Join(tmp, "verified")
	if _, err := archive.Restore(context.Background(), stRes.RemoteTarget, archive.RestoreOptions{
		DestDir:   verifyOut,
		Password:  pass,
		RcloneBin: rcloneBin,
	}); err != nil {
		t.Fatalf("verify restore failed: %v", err)
	}
	for rel, want := range map[string][]byte{
		"Re-Zero/cover.jpg":            coverBytes,
		"Re-Zero/Season 1/ep01.mkv":    ep1,
		"Re-Zero/Season 1/OST/s1.flac": s1Track,
		"Re-Zero/Season 2/ep02.mkv":    ep2,
		"Re-Zero/Season 2/OST/s2.flac": s2Track,
	} {
		got, gerr := os.ReadFile(filepath.Join(verifyOut, filepath.FromSlash(rel)))
		if gerr != nil || !bytes.Equal(got, want) {
			t.Fatalf("StreamMixed multi-season %s mismatch: err=%v got=%q", rel, gerr, got)
		}
	}
}

// Regression: a pre-peeked index (the TUI keeps one per container path in an
// in-memory cache, and mixed restores take their size from it) must not be
// trusted after the container is re-uploaded under the same name. Containers
// carry no MAC, so a stale key or offset table used to "decrypt" the new file
// into garbage and report success.
func TestRestoreRejectsStaleCachedIndexAfterReupload(t *testing.T) {
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	ctx := context.Background()
	archPath := filepath.Join(t.TempDir(), "Show.tar.enc")
	order := []string{"Show/ep01.mkv", "Show/ep02.mkv"}

	v1 := map[string][]byte{
		"Show/ep01.mkv": makePattern(300*1024+5, 1),
		"Show/ep02.mkv": makePattern(200*1024+9, 2),
	}
	buildTestArchiveFile(t, archPath, "old-pass", v1, order)
	stale, err := archive.Peek(ctx, archPath, archive.PeekOptions{Password: "old-pass"})
	if err != nil {
		t.Fatalf("Peek v1: %v", err)
	}

	// Re-upload under the same name: identical layout and sizes (so even the
	// ciphertext size matches), new content and a new password.
	v2 := map[string][]byte{
		"Show/ep01.mkv": makePattern(300*1024+5, 7),
		"Show/ep02.mkv": makePattern(200*1024+9, 8),
	}
	buildTestArchiveFile(t, archPath, "new-pass", v2, order)
	if info, err := os.Stat(archPath); err != nil || info.Size() != stale.CipherSize {
		t.Fatalf("test setup: re-upload should keep the ciphertext size (%d), got %v / %v", stale.CipherSize, info, err)
	}

	for _, tc := range []struct {
		name string
		sel  []string
	}{
		{"partial", []string{"Show/ep02.mkv"}},
		{"full", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dest := t.TempDir()
			_, err := archive.Restore(ctx, archPath, archive.RestoreOptions{
				DestDir:     dest,
				Password:    "new-pass",
				SelectPaths: tc.sel,
				Index:       stale,
				KnownSize:   stale.CipherSize, // what mixed restores pass
			})
			if err != nil {
				t.Fatalf("Restore with stale index: %v", err)
			}
			got, _ := os.ReadFile(filepath.Join(dest, "Show", "ep02.mkv"))
			if !bytes.Equal(got, v2["Show/ep02.mkv"]) {
				t.Fatalf("restored ep02 does not match the re-uploaded container: the stale cached key/offsets were used")
			}
		})
	}
}

// Regression: a restore whose selection is only empty files (a run with no
// bytes to fetch) ignored the custom layout mapping and wrote to the original
// path, while every non-empty file honoured it.
func TestPartialRestoreOfOnlyEmptyFilesHonoursLayoutMapping(t *testing.T) {
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	archPath := filepath.Join(t.TempDir(), "Show.tar.enc")
	order := []string{"Show/ep01.mkv", "Show/notes.nfo"}
	buildTestArchiveFile(t, archPath, "pass", map[string][]byte{
		"Show/ep01.mkv":  makePattern(64*1024, 3),
		"Show/notes.nfo": {},
	}, order)

	dest := t.TempDir()
	res, err := archive.Restore(context.Background(), archPath, archive.RestoreOptions{
		DestDir:     dest,
		Password:    "pass",
		SelectPaths: []string{"Show/notes.nfo"},
		MapRelPath: func(rel string) string {
			return "Renamed/" + strings.TrimPrefix(rel, "Show/")
		},
	})
	if err != nil {
		t.Fatalf("Restore: %v", err)
	}
	if res.Files != 1 {
		t.Fatalf("expected 1 restored file, got %+v", res)
	}
	if _, err := os.Stat(filepath.Join(dest, "Renamed", "notes.nfo")); err != nil {
		t.Fatalf("empty file should follow the layout mapping: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dest, "Show", "notes.nfo")); !os.IsNotExist(err) {
		t.Fatalf("empty file must not be written to its unmapped path (stat err=%v)", err)
	}
}

// Regression: the zero-disk repack (StreamMixed from a remote .tar.enc) took
// the key and offsets straight from the caller's index cache, so a container
// re-uploaded under the same name was "decrypted" with the stale key and the
// garbage was packed into the new backup.
func TestStreamMixedZeroDiskRejectsStaleCachedIndex(t *testing.T) {
	rcloneBin, err := exec.LookPath("rclone")
	if err != nil {
		t.Skip("rclone not installed")
	}
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	ctx := context.Background()
	tmp := t.TempDir()
	const pass = "zero-disk-stale-pass"
	srcArch := filepath.Join(tmp, "SRC", "Show.tar.enc")
	order := []string{"Show/ep01.mkv", "Show/ep02.mkv"}
	buildTestArchiveFile(t, srcArch, pass, map[string][]byte{
		"Show/ep01.mkv": makePattern(300*1024+5, 1),
		"Show/ep02.mkv": makePattern(200*1024+9, 2),
	}, order)

	target := paths.FormatRemotePartialTarget(":local:"+srcArch, "Show")
	archKey := paths.ParseTarget(target).RemoteArchive
	stale, err := archive.Peek(ctx, archKey, archive.PeekOptions{Password: pass})
	if err != nil {
		t.Fatalf("Peek: %v", err)
	}

	// Re-upload under the same name: same sizes, new bytes, fresh salt.
	v2 := map[string][]byte{
		"Show/ep01.mkv": makePattern(300*1024+5, 7),
		"Show/ep02.mkv": makePattern(200*1024+9, 8),
	}
	buildTestArchiveFile(t, srcArch, pass, v2, order)

	outRemoteDir := filepath.Join(tmp, "out-remote")
	if err := os.MkdirAll(outRemoteDir, 0o755); err != nil {
		t.Fatal(err)
	}
	res, err := archive.StreamMixed(ctx, nil, []string{target}, archive.MixedStreamOptions{
		StreamOptions: transfer.StreamOptions{
			RemoteDir:   ":local:" + outRemoteDir,
			Flat:        true,
			Password:    pass,
			RcloneBin:   rcloneBin,
			Threads:     2,
			ChunkSizeMB: 1,
			RAMBufferMB: 8,
		},
		SourcePassword: pass,
		IndexCache:     map[string]*archive.ArchiveIndex{archKey: stale},
	})
	if err != nil {
		t.Fatalf("StreamMixed with a stale cached index: %v", err)
	}

	verifyOut := t.TempDir()
	if _, err := archive.Restore(ctx, res.RemoteTarget, archive.RestoreOptions{
		DestDir:   verifyOut,
		Password:  pass,
		RcloneBin: rcloneBin,
		Threads:   2,
	}); err != nil {
		t.Fatalf("Restore repacked output: %v", err)
	}
	for _, rel := range order {
		got, err := os.ReadFile(filepath.Join(verifyOut, filepath.FromSlash(rel)))
		if err != nil || !bytes.Equal(got, v2[rel]) {
			t.Fatalf("%s in the repacked backup does not match the re-uploaded source (err=%v): the stale key/offsets were used", rel, err)
		}
	}
}

// Regression: inspecting with an index cached before a re-upload used its
// stale size and offsets. The fresh index must also be returned so the
// caller's cache heals itself.
func TestInspectRemoteEntryRejectsStaleCachedIndex(t *testing.T) {
	rcloneBin, err := exec.LookPath("rclone")
	if err != nil {
		t.Skip("rclone not installed")
	}
	ffmpegBin, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not installed")
	}
	ffprobeBin, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("ffprobe not installed")
	}
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	tmp := t.TempDir()
	makeVideo := func(name, size string) []byte {
		out := filepath.Join(tmp, name)
		cmd := exec.Command(ffmpegBin, "-y", "-hide_banner", "-loglevel", "error",
			"-f", "lavfi", "-i", "color=c=black:s="+size+":d=0.4",
			"-c:v", "libx264", "-preset", "ultrafast", out)
		if b, cerr := cmd.CombinedOutput(); cerr != nil {
			t.Skipf("ffmpeg sample generation failed: %v (%s)", cerr, b)
		}
		data, rerr := os.ReadFile(out)
		if rerr != nil {
			t.Fatal(rerr)
		}
		return data
	}

	const pass = "inspect-stale-pass"
	archPath := filepath.Join(tmp, "Show.tar.enc")
	order := []string{"Extras/readme.txt", "Extras/NCOP.mkv"}
	buildTestArchiveFile(t, archPath, pass, map[string][]byte{
		"Extras/readme.txt": []byte("notes"),
		"Extras/NCOP.mkv":   makeVideo("v1.mkv", "640x360"),
	}, order)
	opts := archive.RemoteInspectOptions{Password: pass, FFprobeBin: ffprobeBin, RcloneBin: rcloneBin}
	info, stale, err := archive.InspectRemoteEntry(context.Background(), ":local:"+archPath, "Extras", opts)
	if err != nil || len(info.Video) == 0 || info.Video[0].Height != 360 {
		t.Fatalf("first inspect: info=%+v err=%v", info, err)
	}

	buildTestArchiveFile(t, archPath, pass, map[string][]byte{
		"Extras/readme.txt": []byte("notes, re-uploaded"),
		"Extras/NCOP.mkv":   makeVideo("v2.mkv", "320x180"),
	}, order)
	opts.Index = stale
	info, fresh, err := archive.InspectRemoteEntry(context.Background(), ":local:"+archPath, "Extras", opts)
	if err != nil {
		t.Fatalf("inspect with a stale cached index: %v", err)
	}
	if len(info.Video) == 0 || info.Video[0].Height != 180 {
		t.Fatalf("expected the re-uploaded 180p video, got %+v", info)
	}
	if fresh == nil || fresh == stale || bytes.Equal(fresh.KeyMat.Salt, stale.KeyMat.Salt) {
		t.Fatalf("expected a refreshed index for the caller's cache, got the stale one back")
	}

	// A video added later is in a file of its own, and the index at hand
	// does not know of it.
	buildTestArchiveFile(t, filepath.Join(tmp, "Show.part2.tar.enc"), pass, map[string][]byte{
		"Extras/NCED.mkv": makeVideo("v3.mkv", "426x240"),
	}, []string{"Extras/NCED.mkv"})
	opts.Index = fresh
	info, inParts, err := archive.InspectRemoteEntry(context.Background(), ":local:"+archPath, "Extras/NCED.mkv", opts)
	if err != nil || len(info.Video) == 0 || info.Video[0].Height != 240 {
		t.Fatalf("inspect of a video in a part: info=%+v err=%v", info, err)
	}
	opts.Index = inParts
	if info, again, err := archive.InspectRemoteEntry(context.Background(), ":local:"+archPath, "Extras/NCED.mkv", opts); err != nil || again != inParts || info.Video[0].Height != 240 {
		t.Fatalf("inspect with the index of both files: info=%+v err=%v, index kept: %v", info, err, again == inParts)
	}
}

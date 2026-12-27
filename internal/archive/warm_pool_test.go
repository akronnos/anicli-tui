package archive

import (
	"archive/tar"
	"bytes"
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"anicli-tui/internal/crypto"
	"anicli-tui/internal/inspect"
)

func TestWarmServeRcloneHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_RCLONE_HELPER") != "1" {
		return
	}

	args := os.Args
	idx := -1
	for i, a := range args {
		if a == "--" {
			idx = i + 1
			break
		}
	}
	if idx < 0 || idx >= len(args) {
		os.Exit(2)
	}
	rcloneArgs := args[idx:]
	archivePath := os.Getenv("RCLONE_TEST_ARCHIVE")
	spawnLog := os.Getenv("RCLONE_TEST_SPAWN_LOG")
	reqLog := os.Getenv("RCLONE_TEST_REQ_LOG")
	pidFile := os.Getenv("RCLONE_TEST_PID")

	if len(rcloneArgs) == 0 {
		os.Exit(2)
	}

	switch rcloneArgs[0] {
	case "size":
		info, err := os.Stat(archivePath)
		if err != nil {
			os.Exit(1)
		}
		fmt.Printf(`{"count":1,"bytes":%d}`+"\n", info.Size())
		os.Exit(0)

	case "lsjson":
		info, err := os.Stat(archivePath)
		if err != nil {
			os.Exit(1)
		}
		name := filepath.Base(archivePath)
		fmt.Printf(`[{"Path":%q,"Name":%q,"Size":%d,"IsDir":false}]`+"\n", name, name, info.Size())
		os.Exit(0)

	case "serve":
		if spawnLog != "" {
			f, err := os.OpenFile(spawnLog, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
			if err == nil {
				_, _ = fmt.Fprintln(f, strings.Join(rcloneArgs, " "))
				_ = f.Close()
			}
		}
		if pidFile != "" {
			_ = os.WriteFile(pidFile, []byte(strconv.Itoa(os.Getpid())), 0o600)
		}

		data, err := os.ReadFile(archivePath)
		if err != nil {
			os.Exit(1)
		}
		archiveName := filepath.Base(archivePath)

		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			os.Exit(1)
		}
		addr := fmt.Sprintf("http://%s/", ln.Addr().String())
		fmt.Fprintf(os.Stderr, "2026/12/06 10:00:00 NOTICE: Serving HTTP on %s\n", addr)
		fmt.Fprintf(os.Stdout, "NOTICE: Serving HTTP on %s\n", addr)

		srv := &http.Server{
			Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if reqLog != "" {
					if f, err := os.OpenFile(reqLog, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err == nil {
						_, _ = fmt.Fprintf(f, "%s %s range=%s\n", r.Method, r.URL.Path, r.Header.Get("Range"))
						_ = f.Close()
					}
				}
				cleanPath := strings.TrimPrefix(r.URL.Path, "/")
				if cleanPath == "" || cleanPath == archiveName || strings.HasSuffix(cleanPath, "/"+archiveName) {
					http.ServeContent(w, r, archiveName, time.Time{}, bytes.NewReader(data))
					return
				}
				http.NotFound(w, r)
			}),
		}
		_ = srv.Serve(ln)
		os.Exit(0)

	default:
		os.Exit(1)
	}
}

func buildEmbeddedIndexEncryptedMKVArchive(t *testing.T, outEncPath, mkvEntryPath string, mkvData []byte, password string) []byte {
	t.Helper()

	hdrSize := int64(512)
	relMeta := []crypto.TarEntryMeta{{
		Path:       mkvEntryPath,
		Size:       int64(len(mkvData)),
		ModTime:    time.Unix(1700000000, 0).UTC(),
		IsDir:      false,
		DataOffset: hdrSize,
	}}
	paxHdr, _, err := crypto.NewArchiveIndexPAXHeader(relMeta)
	if err != nil {
		t.Fatalf("NewArchiveIndexPAXHeader: %v", err)
	}

	var plainBuf bytes.Buffer
	tw := tar.NewWriter(&plainBuf)
	if err := tw.WriteHeader(paxHdr); err != nil {
		t.Fatalf("write PAX header: %v", err)
	}
	if err := tw.WriteHeader(&tar.Header{
		Name:    mkvEntryPath,
		Mode:    0o644,
		Size:    int64(len(mkvData)),
		ModTime: relMeta[0].ModTime,
	}); err != nil {
		t.Fatalf("write MKV tar header: %v", err)
	}
	if _, err := tw.Write(mkvData); err != nil {
		t.Fatalf("write MKV tar body: %v", err)
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("close tar writer: %v", err)
	}

	var cipherBuf bytes.Buffer
	ew, err := crypto.NewEncryptWriter(&cipherBuf, password)
	if err != nil {
		t.Fatalf("NewEncryptWriter: %v", err)
	}
	if _, err := ew.Write(plainBuf.Bytes()); err != nil {
		t.Fatalf("encrypt tar payload: %v", err)
	}
	if err := ew.Close(); err != nil {
		t.Fatalf("close encrypt writer: %v", err)
	}

	cipherBytes := cipherBuf.Bytes()
	if err := os.WriteFile(outEncPath, cipherBytes, 0o600); err != nil {
		t.Fatalf("write archive: %v", err)
	}
	return cipherBytes
}

// Peek and Inspect each get a pooled daemon tuned for their reads (64 KiB
// and 1 MiB chunks): Inspect borrowing Peek's daemon made every 1 MiB probe
// block cost 17 sequential chunk requests. Each daemon is reused by later
// calls of its kind.
func TestWarmServePoolKeepsOneDaemonPerModeAcrossPeekAndInspect(t *testing.T) {
	ffmpegBin, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg isn't installed")
	}
	ffprobeBin, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("ffprobe isn't installed")
	}
	if _, ok := ParseServeBaseURL("2026/12/06 10:00:00 NOTICE: Serving HTTP on http://127.0.0.1:12345/"); !ok {
		t.Fatalf("ParseServeBaseURL failed on helper log format")
	}

	dir := t.TempDir()
	fontPath := filepath.Join(dir, "font.ttf")
	if err := os.WriteFile(fontPath, bytes.Repeat([]byte("OVERLORDFONT0123"), 4096), 0o600); err != nil {
		t.Fatal(err)
	}
	mkvPath := filepath.Join(dir, "ep01.mkv")
	cmd := exec.Command(ffmpegBin,
		"-y",
		"-f", "lavfi", "-i", "testsrc=size=1280x720:rate=24:d=1",
		"-f", "lavfi", "-i", "sine=frequency=480:duration=1",
		"-attach", fontPath,
		"-metadata:s:t", "mimetype=application/x-truetype-font",
		"-c:v", "libx264", "-preset", "ultrafast", "-crf", "28",
		"-c:a", "aac",
		"-metadata:s:a:0", "language=jpn",
		mkvPath,
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg generate test mkv: %v\n%s", err, string(out))
	}
	mkvData, err := os.ReadFile(mkvPath)
	if err != nil {
		t.Fatal(err)
	}

	const password = "overlord-test-password"
	archivePath := filepath.Join(dir, "Overlord.tar.enc")
	const entryPath = "Overlord/[Anitsu] Overlord - 01.mkv"
	cipherData := buildEmbeddedIndexEncryptedMKVArchive(t, archivePath, entryPath, mkvData, password)
	cipherSize := int64(len(cipherData))

	spawnLog := filepath.Join(dir, "spawns.log")
	reqLog := filepath.Join(dir, "requests.log")
	pidFile := filepath.Join(dir, "serve.pid")

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	wrapperPath := filepath.Join(dir, "fake-rclone.sh")
	wrapper := fmt.Sprintf(`#!/bin/sh
export GO_WANT_RCLONE_HELPER=1
export RCLONE_TEST_ARCHIVE=%q
export RCLONE_TEST_SPAWN_LOG=%q
export RCLONE_TEST_REQ_LOG=%q
export RCLONE_TEST_PID=%q
exec %q -test.run=^TestWarmServeRcloneHelperProcess$ -- "$@"
`, archivePath, spawnLog, reqLog, pidFile, exe)
	if err := os.WriteFile(wrapperPath, []byte(wrapper), 0o755); err != nil {
		t.Fatal(err)
	}

	CloseWarmServes()
	EnableWarmServePool(true)
	defer func() {
		CloseWarmServes()
		EnableWarmServePool(false)
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	target := "gdrive:Animes/Letra O/Overlord/Overlord.tar.enc"

	// Peek populates index using the warm pooled rclone serve instance.
	idx, err := Peek(ctx, target, PeekOptions{
		Password:  password,
		RcloneBin: wrapperPath,
		KnownSize: cipherSize,
	})
	if err != nil {
		t.Fatalf("Peek failed: %v", err)
	}
	if !idx.EmbeddedIndex {
		t.Fatalf("expected EmbeddedIndex=true from PAX archive")
	}
	if len(idx.Entries) != 1 || idx.Entries[0].Path != entryPath {
		t.Fatalf("unexpected Peek entries: %+v", idx.Entries)
	}

	// Snapshot HTTP requests made during Peek so we can isolate InspectRemoteEntry requests.
	reqAfterPeekBytes, err := os.ReadFile(reqLog)
	if err != nil {
		t.Fatal(err)
	}

	// InspectRemoteEntry reuses idx.KeyMat (no tail read); its daemon, once
	// started, serves the next inspect too.
	var (
		info   inspect.VideoInfo
		gotIdx *ArchiveIndex
	)
	for i := 0; i < 2; i++ {
		info, gotIdx, err = InspectRemoteEntry(ctx, target, entryPath, RemoteInspectOptions{
			Password:   password,
			Index:      idx,
			KnownSize:  cipherSize,
			FFprobeBin: ffprobeBin,
			RcloneBin:  wrapperPath,
		})
		if err != nil {
			t.Fatalf("InspectRemoteEntry #%d failed: %v", i+1, err)
		}
	}
	if gotIdx == nil || len(gotIdx.Entries) != 1 {
		t.Fatalf("expected non-nil index returned")
	}
	if info.Engine != "ffprobe" {
		t.Fatalf("expected ffprobe engine, got %q", info.Engine)
	}
	if len(info.Video) != 1 || info.Video[0].Width != 1280 || info.Video[0].Height != 720 {
		t.Fatalf("unexpected inspected video stream: %+v", info.Video)
	}
	if info.FontCount < 1 {
		t.Fatalf("expected embedded font count >= 1, got %d", info.FontCount)
	}

	// One daemon for Peek, one for both inspects.
	spawnData, err := os.ReadFile(spawnLog)
	if err != nil {
		t.Fatal(err)
	}
	spawns := strings.Split(strings.TrimSpace(string(spawnData)), "\n")
	if len(spawns) != 2 {
		t.Fatalf("expected one rclone serve for Peek and one for Inspect, got %d:\n%s", len(spawns), string(spawnData))
	}
	if !strings.Contains(spawns[0], "--vfs-read-chunk-size 64K") || !strings.Contains(spawns[1], "--vfs-read-chunk-size 1M") {
		t.Fatalf("expected a 64K-chunk Peek daemon, then a 1M-chunk Inspect daemon, got:\n%s", string(spawnData))
	}
	for _, spawn := range spawns {
		if !strings.Contains(spawn, "--no-modtime") || !strings.Contains(spawn, "--no-checksum") || !strings.Contains(spawn, "--poll-interval 0") {
			t.Fatalf("expected rclone serve metadata-bypass flags, got %q", spawn)
		}
	}

	// Verify InspectRemoteEntry did NOT re-read the archive tail (cipherSize-32..cipherSize-1).
	allReqsBytes, err := os.ReadFile(reqLog)
	if err != nil {
		t.Fatal(err)
	}
	inspectReqs := string(allReqsBytes[len(reqAfterPeekBytes):])
	tailNeedle := fmt.Sprintf("range=bytes=%d-%d", cipherSize-32, cipherSize-1)
	if strings.Contains(inspectReqs, tailNeedle) {
		t.Fatalf("expected InspectRemoteEntry with cached Index to skip tail key read %q, got requests:\n%s", tailNeedle, inspectReqs)
	}

	// Read PID and confirm CloseWarmServes shuts the pooled daemon down cleanly.
	pidBytes, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(pidBytes)))
	if err != nil {
		t.Fatalf("parse pid %q: %v", string(pidBytes), err)
	}

	CloseWarmServes()

	proc, err := os.FindProcess(pid)
	if err == nil {
		deadline := time.Now().Add(2 * time.Second)
		stillAlive := true
		for time.Now().Before(deadline) {
			if err := proc.Signal(syscall.Signal(0)); err != nil {
				stillAlive = false
				break
			}
			// Check /proc/<pid>/stat on Linux to treat zombies as exited if not yet reaped.
			if stat, serr := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid)); serr != nil || strings.Contains(string(stat), ") Z ") {
				stillAlive = false
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		if stillAlive {
			t.Fatalf("expected CloseWarmServes to terminate pooled rclone serve process %d", pid)
		}
	}
}

// A failed probe on a shared warm daemon must drop the caller's reference
// exactly once. When the retry could not start a fresh daemon, the entry used
// to be released a second time, taking another job's reference with it and
// killing the `rclone serve` that job was still reading from.
func TestFailedProbeRetryReleasesSharedWarmServeOnce(t *testing.T) {
	CloseWarmServes()
	EnableWarmServePool(true)
	defer EnableWarmServePool(false)

	// The shared daemon answers the probe with 404 (file not yet in its dir-cache).
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()

	// A real process stands in for that daemon, so killing it is observable.
	daemon := exec.Command("sleep", "60")
	if err := daemon.Start(); err != nil {
		t.Skipf("cannot start stand-in daemon: %v", err)
	}
	waitDone := make(chan struct{})
	go func() {
		_ = daemon.Wait()
		close(waitDone)
	}()
	defer func() {
		_ = daemon.Process.Kill()
		<-waitDone
	}()

	// Starting a fresh daemon for the retry fails: the binary does not exist.
	bin := filepath.Join(t.TempDir(), "rclone-missing")
	target := "gdrive:Animes/Letra O/Overlord/Overlord.tar.enc"
	parent, _ := SplitRemoteParent(target)
	ready := make(chan struct{})
	close(ready)
	key := servePoolKey(parent, bin, nil, openModePeek)
	shared := &warmServeEntry{
		pool:      warmPool,
		key:       key,
		mode:      openModePeek,
		serveProc: &serveProc{cmd: daemon, done: waitDone, baseURL: srv.URL, httpCli: srv.Client()},
		ready:     ready,
		refCount:  1, // held by another job
	}
	warmPool.mu.Lock()
	warmPool.entries[key] = shared
	warmPool.mu.Unlock()

	src := &RemoteSource{target: target, size: 4096, rcloneBin: bin, mode: openModePeek}
	src.tryStartLoopbackServe(context.Background(), openModePeek, serveProbeBytes)

	if src.serveURL != "" || src.warmEntry != nil {
		t.Fatalf("expected no serve session after the failed probe, got url=%q entry=%v", src.serveURL, src.warmEntry != nil)
	}
	warmPool.mu.Lock()
	refs := shared.refCount
	warmPool.mu.Unlock()
	if refs != 1 {
		t.Errorf("shared entry refCount = %d after the failed probe, want 1 (the other job's reference)", refs)
	}
	select {
	case <-waitDone:
		t.Fatal("the shared rclone serve daemon was killed while another job still held it")
	default:
	}
}

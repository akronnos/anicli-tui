package cli

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/config"
	"anicli-tui/internal/transfer"
)

// The numbers of a warning change all the time: only the first is printed, over
// the progress.
func TestCautionIsPrintedOnce(t *testing.T) {
	for _, tty := range []bool{false, true} {
		var out strings.Builder
		p := NewProgressRenderer(&out)
		p.isTTY = tty
		snap := transfer.Snapshot{Label: "Show", Stage: transfer.StageTranscoding, TotalBytes: 100}
		p.Update(snap)
		drawn := out.Len()
		for _, free := range []string{"3.0 GiB", "2.0 GiB", ""} {
			if snap.Caution = "talvez não caiba: há " + free; free == "" {
				snap.Caution, snap.Stage = "", transfer.StageDone
			}
			p.Update(snap)
		}
		p.Finish(snap)
		got := out.String()[drawn:]
		if strings.Count(got, "Aviso: ") != 1 || !strings.Contains(got, "Aviso: talvez não caiba: há 3.0 GiB\n") {
			t.Errorf("terminal %t: printed %q", tty, got)
		}
		if clears := strings.Contains(got[:strings.Index(got, "Aviso: ")], "A\x1b[J"); clears != tty {
			t.Errorf("terminal %t: printed %q", tty, got)
		}
	}
}

// Merging takes hours: whether the remote has room is told before, by
// --dry-run too.
func TestMuxStreamLooksAtTheRemote(t *testing.T) {
	r := newRemoteTest(t)
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg indisponível")
	}
	rclone, err := exec.LookPath("rclone")
	if err != nil {
		t.Skip("rclone indisponível")
	}
	dir := t.TempDir()
	for _, n := range []string{"01", "02"} {
		video, subs := filepath.Join(dir, "Show", "Show - "+n+".mkv"), filepath.Join(dir, "Leg", "Show - "+n+".por.srt")
		if err := errors.Join(os.MkdirAll(filepath.Dir(video), 0o755), os.MkdirAll(filepath.Dir(subs), 0o755), os.WriteFile(subs, []byte("1\n00:00:00,100 --> 00:00:00,900\num\n\n"), 0o644)); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command("ffmpeg", "-nostdin", "-v", "error", "-f", "lavfi", "-i", "testsrc2=s=64x36:r=5:d=1", "-c:v", "libx264", "-preset", "ultrafast", video).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	free := func(n int) {
		t.Helper()
		bin := filepath.Join(t.TempDir(), "rclone")
		script := fmt.Sprintf("#!/bin/sh\ncase \"$*\" in about*) echo '{\"free\": %d, \"total\": 9000000, \"used\": 5}'; exit;; esac\nexec %s \"$@\"\n", n, rclone)
		if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		r.save(config.Settings{RcloneBin: bin, TempDir: t.TempDir()}, "conta:Animes")
	}
	t.Setenv("ANICLI_PASSWORD", "senha")
	archive.SetBackupRemotes([]string{"conta:Animes"}) // as Execute does
	run := func(args ...string) error {
		t.Helper()
		root := NewRootCmd(nil)
		root.SetArgs(append([]string{"mux", "stream", "--video", "local:" + filepath.Join(dir, "Show"), "--subs", "local:" + filepath.Join(dir, "Leg")}, args...))
		root.SetOut(&r.out)
		root.SetErr(&r.out)
		return root.ExecuteContext(t.Context())
	}
	sent := func() bool {
		_, err := os.Stat(filepath.Join(r.root, "conta", "Animes", "Letra S", "Show.tar.enc"))
		return err == nil
	}

	free(100)
	for args, after := range map[string]string{"--dry-run": "", "--no-covers": " (nada foi enviado)"} {
		err := run(args)
		if err == nil || !strings.HasPrefix(err.Error(), "não cabe em conta:Animes: o envio fica com cerca de ") || !strings.HasSuffix(err.Error(), " e há 100 B livres; abra espaço nele ou envie para outro remoto"+after) {
			t.Errorf("%s: %v", args, err)
		}
	}
	// To another remote, that one counts.
	if err := run("--dry-run", "-r", "conta2:"); err == nil || !strings.HasPrefix(err.Error(), "não cabe em conta2: o envio ") {
		t.Errorf("to another remote: %v", err)
	}
	free(1 << 20)
	if err := run("--dry-run"); err != nil || sent() {
		t.Errorf("with room: %v, sent: %t", err, sent())
	}
	if err := run("--no-covers"); err != nil || !sent() {
		t.Errorf("with room: %v, sent: %t", err, sent())
	}
}

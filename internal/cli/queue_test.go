package cli

import (
	"archive/tar"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"anicli-tui/internal/config"
	"anicli-tui/internal/crypto"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/queue"
	"anicli-tui/internal/tally"
	"anicli-tui/internal/transfer"
)

func TestQueueCommands(t *testing.T) {
	t.Setenv("ANICLI_CONFIG_DIR", t.TempDir())
	t.Setenv("ANICLI_DATA_DIR", t.TempDir())
	t.Setenv("ANICLI_PASSWORD", "")
	src := filepath.Join(t.TempDir(), "Show")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "ep01.mkv"), []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}
	dest := t.TempDir()
	file := filepath.Join(config.DataDir(), "queue.json")
	tui, err := queue.New(file)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = tui.Add(queue.Job{Kind: queue.Download, Label: "↓ Show", Targets: []string{paths.FormatLocalTarget(src)}, DestDir: dest})
	_, _ = tui.Add(queue.Job{Kind: queue.Download, Label: "↓ Gone", Targets: []string{paths.FormatLocalTarget(filepath.Join(src, "nothing"))}, DestDir: dest})
	_, _ = tui.Add(queue.Job{Kind: queue.Download, Label: "↓ Other", Targets: []string{paths.FormatLocalTarget(filepath.Join(src, "other"))}, DestDir: dest})

	run := func(wantErr bool, want string, args ...string) {
		t.Helper()
		var out strings.Builder
		root := NewRootCmd(nil)
		root.SetArgs(args)
		root.SetOut(&out)
		root.SetErr(&out)
		if err := root.Execute(); (err != nil) != wantErr || !strings.Contains(out.String(), want) {
			t.Errorf("anicli %q: %v, %q, want %q", args, err, out.String(), want)
		}
	}
	run(false, "Running in another open aniCLI", "queue")
	run(false, "Nothing to run", "queue", "run")
	run(true, "", "queue", "rm", "3")
	tui.Close()

	run(false, " 2. ↓ Gone\n    Left unfinished", "queue")
	run(true, "✓ ↓ Show", "queue", "run")
	if b, err := os.ReadFile(filepath.Join(dest, "Show", "ep01.mkv")); err != nil || string(b) != "video" {
		t.Errorf("downloaded %q, %v", b, err)
	}
	run(false, " 1. ↓ Gone\n    Failed: ", "queue")
	run(false, "Taken off: ↓ Gone", "queue", "rm", "1")
	run(false, "Taken off: ↓ Other", "queue", "rm", "all")
	run(false, "No transfer in the queue.", "queue")
}

// smallDisk makes dir a disk of size bytes.
func smallDisk(t *testing.T, dir string, size int64) {
	t.Helper()
	old := transfer.RoomAt
	t.Cleanup(func() { transfer.RoomAt = old })
	transfer.RoomAt = func(string) transfer.Room {
		for {
			left, renamed := size, false
			_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
				if err == nil && !d.IsDir() {
					left -= transfer.OnDisk(p)
					_, err = os.Lstat(p)
					renamed = renamed || err != nil // and not counted: a disk still has it
				}
				return nil
			})
			if !renamed {
				return transfer.Room{Bytes: max(0, left)}
			}
		}
	}
}

// What doesn't fit isn't begun, and every command tells what to do about it.
func TestCommandsWhenNotEverythingFits(t *testing.T) {
	t.Setenv("ANICLI_CONFIG_DIR", t.TempDir())
	t.Setenv("ANICLI_DATA_DIR", t.TempDir())
	t.Setenv("ANICLI_PASSWORD", "password")
	src := filepath.Join(t.TempDir(), "Show")
	box := filepath.Join(t.TempDir(), "Show.tar.enc")
	f, err := os.Create(box)
	if err != nil {
		t.Fatal(err)
	}
	ew, err := crypto.NewEncryptWriter(f, "password")
	if err != nil {
		t.Fatal(err)
	}
	tw := tar.NewWriter(ew)
	ep := make([]byte, 8<<10)
	for _, n := range []string{"ep01.mkv", "ep02.mkv", "ep03.mkv"} {
		err = errors.Join(err, os.MkdirAll(src, 0o755), os.WriteFile(filepath.Join(src, n), ep, 0o644),
			tw.WriteHeader(&tar.Header{Name: "Show/" + n, Mode: 0o644, Size: int64(len(ep))}))
		_, werr := tw.Write(ep)
		err = errors.Join(err, werr)
	}
	if err := errors.Join(err, tw.Close(), ew.Close(), f.Close()); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) (string, error) {
		t.Helper()
		var out strings.Builder
		root := NewRootCmd(nil)
		root.SetArgs(args)
		root.SetOut(&out)
		root.SetErr(&out)
		err := root.Execute()
		return out.String(), err
	}
	for _, args := range [][]string{
		{"download", paths.FormatLocalTarget(src), "--no-covers", "--no-ost"},
		{"remote", "restore", box, "--no-covers", "--no-ost"},
		{"decrypt", box},
	} {
		dest := t.TempDir()
		args = append(args, "-o", dest)
		count := func() int {
			left, _ := os.ReadDir(filepath.Join(dest, "Show"))
			return len(left)
		}
		smallDisk(t, dest, 5<<10)
		if _, err := run(append(args, "--what-fits")...); err == nil || !strings.HasSuffix(err.Error(), "it takes 24.0 KiB, and there are 5.0 KiB free") || count() != 0 {
			t.Errorf("%q when nothing fits: %v with %d files", args, err, count())
		}
		smallDisk(t, dest, 20<<10)
		if _, err := run(args...); err == nil || !strings.Contains(err.Error(), "it takes 24.0 KiB, and there are 20.0 KiB free. With --what-fits, what fits comes") || count() != 0 {
			t.Errorf("%q: %v with %d files", args, err, count())
		}
		if _, err := run(append(args, "--what-fits")...); err == nil || !strings.Contains(err.Error(), "it doesn't fit in "+dest+" any more: 8.0 KiB are missing") || count() != 2 {
			t.Errorf("%q with what fits: %v with %d files", args, err, count())
		}
		smallDisk(t, dest, 24<<10)
		if _, err := run(append(args, "--what-fits")...); err != nil || count() != 3 {
			t.Errorf("%q with more room: %v with %d files", args, err, count())
		}
		if _, err := run(args...); args[0] == "decrypt" && (err == nil || count() != 3) || args[0] != "decrypt" && err != nil {
			t.Errorf("%q again: %v", args, err)
		}
	}

	dest := t.TempDir()
	smallDisk(t, dest, 20<<10)
	q, err := queue.New(filepath.Join(config.DataDir(), "queue.json"))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = q.Add(queue.Job{Kind: queue.Download, Label: "↓ Show", Targets: []string{paths.FormatLocalTarget(src)}, DestDir: dest})
	q.Close()
	for _, step := range []struct {
		args []string
		want string
		fail bool
	}{
		{[]string{"queue", "run"}, "(it stays in the queue; --what-fits brings what fits)", true},
		{[]string{"queue"}, "(anicli queue run --what-fits brings what fits)", false},
		{[]string{"queue", "run", "--what-fits"}, "What is complete already stays (it stays in the queue)", true},
	} {
		if out, err := run(step.args...); (err != nil) != step.fail || !strings.Contains(out, step.want) {
			t.Errorf("anicli %q: %v, %q", step.args, err, out)
		}
	}
	smallDisk(t, dest, 24<<10)
	if out, err := run("queue", "run"); err != nil || !strings.Contains(out, "✓ ↓ Show") {
		t.Errorf("with more room: %v, %q", err, out)
	}
}

// Commands that transfer something end with a sound, also when they fail.
func TestTransfersEndWithASound(t *testing.T) {
	t.Setenv("ANICLI_CONFIG_DIR", t.TempDir())
	t.Setenv("ANICLI_DATA_DIR", t.TempDir())
	shown.Store(nil) // what another test transferred
	var told []string
	was, args := sound, os.Args
	t.Cleanup(func() { sound, os.Args = was, args })
	sound = func(title, text string) { told = append(told, title+" | "+text) }

	src := filepath.Join(t.TempDir(), "Show")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "ep01.mkv"), []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}
	show, gone := paths.FormatLocalTarget(src), paths.FormatLocalTarget(filepath.Join(src, "nothing"))
	check := func(code int, want []string, args ...string) {
		t.Helper()
		told = nil
		os.Args = append([]string{"anicli"}, args...)
		if got := Execute(nil); got != code {
			t.Errorf("anicli %q ended with %d", args, got)
		}
		same := len(told) == len(want)
		for i := 0; same && i < len(want); i++ {
			same = strings.HasPrefix(told[i], want[i])
		}
		if !same {
			t.Errorf("anicli %q told %q, want %q", args, told, want)
		}
	}
	counted := func(done, failed int64) {
		t.Helper()
		l, err := tally.Open().Read()
		if d := l.Total(nil); err != nil || d.Done != done || d.Failed != failed {
			t.Errorf("counted %+v (%v), not %d done and %d failed", d, err, done, failed)
		}
	}
	const ok, bad = "Transfer done | ", "Transfer failed | "
	check(0, nil, "config", "show")
	check(0, []string{ok}, "download", show, "--out", t.TempDir())
	check(1, []string{bad}, "download", gone, "--out", t.TempDir())
	counted(1, 1)

	q, err := queue.New(filepath.Join(config.DataDir(), "queue.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, j := range []queue.Job{{Label: "one", Targets: []string{show}}, {Label: "two", Targets: []string{gone}}, {Label: "three", Targets: []string{show}}} {
		j.Kind, j.DestDir = queue.Download, t.TempDir()
		if _, err := q.Add(j); err != nil {
			t.Fatal(err)
		}
	}
	q.Close()
	check(1, []string{ok + "one · 1 file(s), 5 B", bad + "two: ", ok + "three · "}, "queue", "run")
	counted(3, 2)

	ctx, stop := context.WithCancel(t.Context())
	stop()
	told = nil
	NewProgressRenderer(nil).Update(transfer.Snapshot{Label: "Download", Stage: transfer.StageRunning})
	ring(ctx, errors.New("rclone: signal: interrupt"))
	NewProgressRenderer(nil)
	ring(t.Context(), errors.New("no password"))
	if len(told) != 0 {
		t.Errorf("stopped by hand, or before it began: %q", told)
	}
	counted(3, 2)

	// What goes on for long is counted as it does.
	pr := NewProgressRenderer(io.Discard)
	came := func(n int64) transfer.Snapshot {
		return transfer.Snapshot{Stage: transfer.StageRunning, Work: tally.Day{Received: tally.Flow{Bytes: n}}}
	}
	total := func(want int64) {
		t.Helper()
		if l, _ := tally.Open().Read(); l.Total(nil).Received.Bytes != want {
			t.Errorf("counted %d bytes, not %d", l.Total(nil).Received.Bytes, want)
		}
	}
	pr.Update(came(100))
	total(0)
	pr.noted = pr.noted.Add(-noteEvery)
	pr.Update(came(200))
	pr.Update(came(300))
	total(200)
	pr.Finish(came(350))
	pr.Finish(came(350))
	total(350)
	shown.Store(nil)
}

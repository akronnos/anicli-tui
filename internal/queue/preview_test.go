package queue

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/config"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/transfer"
)

// Several uploads are told of together, and one that can't be made leaves the
// others as they are.
func TestPreviewUploads(t *testing.T) {
	if _, err := exec.LookPath("rclone"); err != nil {
		t.Skip("rclone isn't available")
	}
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	remote, disk := ":local:"+t.TempDir(), t.TempDir()
	show := func(name string, files ...string) string {
		dir := filepath.Join(disk, name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		for _, f := range files {
			if err := os.WriteFile(filepath.Join(dir, f), []byte(name+f), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		return paths.FormatLocalTarget(dir)
	}
	env := Env{Settings: config.Settings{RcloneBin: "rclone"}, Password: "x"}
	job := func(target string) Job { return Job{Kind: Stream, Targets: []string{target}, RemoteDir: remote} }

	first := job(show("One", "ep1.mkv"))
	if err := Run(t.Context(), first, env, transfer.NewTracker("t", nil)); err != nil {
		t.Fatal(err)
	}
	show("One", "ep2.mkv")
	jobs := []Job{first, job(show("Two", "ep1.mkv")), job(paths.FormatLocalTarget(filepath.Join(disk, "Gone")))}
	p, err := PreviewUploads(t.Context(), jobs, env)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Uploads) != 2 || len(p.Failed) != 1 {
		t.Fatalf("%d told, and %v", len(p.Uploads), p.Failed)
	}
	if u := p.Uploads[0]; u.Name != "One.tar.enc" || u.There == nil || u.Lacks.Files != 1 || u.Present != 1 {
		t.Errorf("the one that is there: %+v", u)
	}
	if u := p.Uploads[1]; u.Name != "Two.tar.enc" || u.There != nil || u.All.Files != 1 {
		t.Errorf("the new one: %+v", u)
	}
	for _, answer := range []archive.IfExists{archive.IfExistsAdd, archive.IfExistsReplace, archive.IfExistsSkip} {
		if why, told := p.NoRoom[answer]; why != "" || !told {
			t.Errorf("%s: told %v that it doesn't fit: %q", answer, told, why)
		}
	}
	if p, err := PreviewUploads(t.Context(), jobs[2:], env); err != nil || len(p.Uploads) != 0 || len(p.Failed) != 1 {
		t.Errorf("only one that can't be made: %+v, %v", p, err)
	}

	gone, cancel := context.WithCancel(t.Context())
	cancel()
	if p, err := PreviewUploads(gone, jobs, env); !errors.Is(err, context.Canceled) {
		t.Errorf("given up: %+v, %v", p, err)
	}
}

// Two uploads of one batch that go to one container: the second doesn't take the
// place of the first.
func TestJobsOfOneBatch(t *testing.T) {
	if _, err := exec.LookPath("rclone"); err != nil {
		t.Skip("rclone isn't available")
	}
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	env := Env{Settings: config.Settings{RcloneBin: "rclone"}, Password: "x"}
	for batch, want := range map[string]int{"one": 2, "": 1} {
		remote := t.TempDir()
		for _, f := range []string{"ep1.mkv", "ep2.mkv"} {
			dir := filepath.Join(t.TempDir(), "Show")
			if err := errors.Join(os.Mkdir(dir, 0o755), os.WriteFile(filepath.Join(dir, f), []byte(f), 0o644)); err != nil {
				t.Fatal(err)
			}
			job := Job{Kind: Stream, Targets: []string{paths.FormatLocalTarget(dir)}, RemoteDir: remote, IfExists: archive.IfExistsReplace, Batch: batch}
			if err := Run(t.Context(), job, env, transfer.NewTracker("t", nil)); err != nil {
				t.Fatal(err)
			}
		}
		idx, err := archive.Peek(t.Context(), remote+"/Letra S/Show.tar.enc", archive.PeekOptions{Password: "x"})
		if err != nil {
			t.Fatal(err)
		}
		if idx.TotalFiles != want {
			t.Errorf("batch %q: %d files, want %d", batch, idx.TotalFiles, want)
		}
	}
}

package queue

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/archive"
	"anicli-tui/internal/config"
	"anicli-tui/internal/crypto"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/transfer"
)

func ids(jobs []Job) (out []string) {
	for _, j := range jobs {
		out = append(out, j.ID)
	}
	return out
}

// Each aniCLI keeps its jobs; the ones of an aniCLI that closed are left
// for the next to take, and only one takes them.
func TestJobsLeftAndTaken(t *testing.T) {
	f := filepath.Join(t.TempDir(), "queue.json")
	tui, err := New(f)
	if err != nil {
		t.Fatal(err)
	}
	a, _ := tui.Add(Job{Kind: Download, Label: "↓ A", Targets: []string{"Animes/A"}})
	b, _ := tui.Add(Job{Kind: Stream, Label: "↑ B", Targets: []string{"Animes/B"}, IfExists: archive.IfExistsAdd})
	if a.ID == "" || a.ID == b.ID || !tui.Mine(a) {
		t.Fatalf("added %+v and %+v", a, b)
	}

	cli, _ := New(f)
	defer cli.Close()
	if left, _ := cli.Left(); len(left) != 0 || !cli.Busy(a) {
		t.Fatalf("left while the TUI runs: %v", ids(left))
	}
	if got, _ := cli.Claim(a.ID); len(got) != 0 {
		t.Fatal("took a job of a running aniCLI")
	}
	tui.Close()

	left, _ := cli.Left()
	if fmt.Sprint(ids(left)) != fmt.Sprint([]string{a.ID, b.ID}) || left[1].IfExists != archive.IfExistsAdd {
		t.Fatalf("left %+v", left)
	}
	other, _ := New(f)
	defer other.Close()
	got, _ := cli.Claim(b.ID, a.ID)
	if fmt.Sprint(ids(got)) != fmt.Sprint([]string{a.ID, b.ID}) {
		t.Fatalf("claimed %v", ids(got))
	}
	if left, _ := other.Left(); len(left) != 0 {
		t.Fatalf("still left after the claim: %v", ids(left))
	}
	if got, _ := other.Claim(a.ID); len(got) != 0 {
		t.Fatal("claimed twice")
	}

	_ = cli.Update(a.ID, func(j *Job) { Failure(j, errors.New("rclone: HTTP 503")) })
	_ = cli.Remove(b.ID)
	jobs, _ := other.Jobs()
	if len(jobs) != 1 || jobs[0].Attempts != 1 || !jobs[0].Retry || !jobs[0].Failed() {
		t.Fatalf("after update and remove: %+v", jobs)
	}
	if d, ok := RetryIn(jobs[0]); !ok || d != time.Minute {
		t.Errorf("retry in %v %v", d, ok)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(f), "queue-owners", tui.self+".lock")); !os.IsNotExist(err) {
		t.Errorf("the closed aniCLI's mark is still there: %v", err)
	}
}

// What dies with the process frees its jobs too: its mark is a lock.
func TestJobsOfAnAniCLIThatDied(t *testing.T) {
	f := filepath.Join(t.TempDir(), "queue.json")
	gone, _ := New(f)
	j, _ := gone.Add(Job{Kind: Covers, Label: "Capas"})
	gone.mine.Release() // as the kernel does when a process dies
	s, _ := New(f)
	defer s.Close()
	if left, _ := s.Left(); len(left) != 1 || left[0].ID != j.ID {
		t.Fatalf("left %+v", left)
	}
}

func TestRetries(t *testing.T) {
	for _, c := range []struct {
		err  error
		want bool
	}{
		{context.Canceled, false},
		{fmt.Errorf("transmitir ep01: %w", context.DeadlineExceeded), true},
		{&net.OpError{Op: "read", Err: syscall.ECONNRESET}, true},
		{&net.DNSError{Err: "no such host", Name: "x", IsTemporary: true}, true},
		{&anitsu.StatusError{Status: 502}, true},
		{&anitsu.StatusError{Status: 404}, false},
		{fmt.Errorf("restaurar: %w", crypto.ErrInvalidPadding), false},
		{fmt.Errorf("gravar: %w", syscall.ENOSPC), false},
		{errors.New("rclone rcat falhou: exit status 1 (googleapi: Error 503: Backend Error, backendError)"), true},
		{errors.New("rclone rcat falhou: exit status 1 (googleapi: Error 403: The user's Drive storage quota has been exceeded., storageQuotaExceeded)"), false},
		{errors.New("não cabe em g:A: o envio tem 3 GiB e há 1 GiB livres"), false},
		{&archive.PartialError{}, true},
		{errors.New("nenhum arquivo encontrado"), false},
	} {
		if got := Retryable(c.err); got != c.want {
			t.Errorf("Retryable(%v) = %v", c.err, got)
		}
	}
	j := Job{}
	for i, want := range []time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute} {
		Failure(&j, errors.New("i/o timeout"))
		if d, ok := RetryIn(j); !ok || d != want {
			t.Errorf("after %d failures: %v %v", i+1, d, ok)
		}
	}
	Failure(&j, errors.New("i/o timeout"))
	if _, ok := RetryIn(j); ok {
		t.Error("a 4th try by itself")
	}
	Failure(&j, errors.New("senha incorreta"))
	if _, ok := RetryIn(j); ok {
		t.Error("tried again after a wrong password")
	}
}

// A job runs from what is kept of it, and running it again skips what it
// already did.
func TestRunAgain(t *testing.T) {
	src := filepath.Join(t.TempDir(), "Show")
	if err := os.MkdirAll(filepath.Join(src, "S1"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"S1/ep01.mkv", "S1/ep02.mkv"} {
		if err := os.WriteFile(filepath.Join(src, n), []byte("video "+n), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	dest := t.TempDir()
	j := Job{Kind: Download, Label: "↓ Show", Targets: []string{paths.FormatLocalTarget(src)}, DestDir: dest}
	for i := range 2 {
		tr := transfer.NewTracker(j.Label, nil)
		if err := Run(context.Background(), j, Env{Settings: config.Settings{Threads: 1, Concurrency: 1}}, tr); err != nil {
			t.Fatalf("run %d: %v", i+1, err)
		}
		if b, err := os.ReadFile(filepath.Join(dest, "Show", "S1", "ep02.mkv")); err != nil || string(b) != "video S1/ep02.mkv" {
			t.Fatalf("run %d: %q %v", i+1, b, err)
		}
	}
	tr := transfer.NewTracker("?", nil)
	if err := Run(context.Background(), Job{Kind: "mux"}, Env{}, tr); err == nil || tr.Snapshot().Stage != transfer.StageError {
		t.Errorf("an unknown kind ran: %v", err)
	}
}

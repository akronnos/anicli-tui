package tui

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/config"
	"anicli-tui/internal/notify"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/queue"
	"anicli-tui/internal/tally"
	"anicli-tui/internal/transfer"
)

// queueModel is a model whose queue is kept in file.
func queueModel(t *testing.T, file string) *Model {
	t.Helper()
	m := muxTestModel(t, 42, 40)
	m.queue.Close()
	q, err := queue.New(file)
	if err != nil {
		t.Fatal(err)
	}
	m.queue = q
	return m
}

func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if cond() {
			return
		}
	}
	where := make([]byte, 1<<20)
	t.Fatalf("timed out waiting for %s, while:\n%s", what, where[:runtime.Stack(where, true)])
}

func kept(t *testing.T, file string) []queue.Job {
	t.Helper()
	q, err := queue.New(file)
	if err != nil {
		t.Fatal(err)
	}
	defer q.Close()
	jobs, err := q.Jobs()
	if err != nil {
		t.Fatal(err)
	}
	return jobs
}

func TestTransfersLeftWhenClosingAreOffered(t *testing.T) {
	file := filepath.Join(t.TempDir(), "queue.json")
	src := filepath.Join(t.TempDir(), "Show")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"ep01.mkv", "ep02.mkv"} {
		if err := os.WriteFile(filepath.Join(src, n), []byte("video "+n), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	dest := t.TempDir()

	a := queueModel(t, file)
	a.enqueueJob("mux", "↓ Mux Show", func(ctx context.Context, _ *TransferJob) { <-ctx.Done() }) // keeps the queue busy
	a.startDownloadJobWithOpts([]string{paths.FormatLocalTarget(src)}, dest, "secret", false, false, transfer.ReencodeOptions{}, false)
	if saved, lost := a.quitting(); saved != 1 || lost != 1 {
		t.Fatalf("quitting stops %d kept and %d lost", saved, lost)
	}
	a.quitCmd()
	if v := screen(a); !strings.Contains(v, "go on the") || !strings.Contains(v, "(mux) will") {
		t.Errorf("quit dialog:\n%s", v)
	}
	a.cancelAllJobs()
	a.shutdown(5 * time.Second)

	jobs := kept(t, file)
	if len(jobs) != 1 || jobs[0].Kind != queue.Download || !jobs[0].Password || !jobs[0].Typed || jobs[0].DestDir != dest {
		t.Fatalf("kept %+v", jobs)
	}
	if b, _ := os.ReadFile(file); strings.Contains(string(b), "secret") {
		t.Fatal("the password went to the queue file")
	}

	b := queueModel(t, file)
	b.queueTick(time.Now())
	if v := screen(b); b.modal != ModalConfirm || !strings.Contains(v, "Resume transfers?") || !strings.Contains(v, "↓ Show") {
		t.Fatalf("no offer:\n%s", v)
	}
	keys(b, "enter")
	if b.modal != ModalQueuePass || !strings.Contains(screen(b), "Password to resume") {
		t.Fatalf("the typed password was not asked for:\n%s", screen(b))
	}
	keys(b, "secret", "enter")
	waitUntil(t, "the resumed download", func() bool { return len(kept(t, file)) == 0 })
	if got, err := os.ReadFile(filepath.Join(dest, "Show", "ep02.mkv")); err != nil || string(got) != "video ep02.mkv" {
		t.Errorf("downloaded %q, %v", got, err)
	}
	b.queueTick(time.Now())
	if b.modal != ModalNone {
		t.Error("offered twice")
	}
}

func TestFailedTransfersAreTriedAgain(t *testing.T) {
	file := filepath.Join(t.TempDir(), "queue.json")
	m := queueModel(t, file)
	runs := 0
	m.runSaved = func(_ context.Context, j queue.Job, _ queue.Env, tr *transfer.Tracker) error {
		runs++
		err := &anitsu.StatusError{Status: 503}
		tr.SetError(err)
		return err
	}
	m.tab = TabTransfers
	m.startDownloadJobWithOpts([]string{"Animes/Letra S/Show"}, t.TempDir(), "", false, false, transfer.ReencodeOptions{}, false)

	waiting := func(attempts int) func() bool {
		return func() bool {
			m.jobsMu.Lock()
			defer m.jobsMu.Unlock()
			j := m.jobs[0]
			return !j.Running && !j.Done && !j.retryAt.IsZero() && j.saved.Attempts == attempts
		}
	}
	waitUntil(t, "the first failure", waiting(1))
	if jobs := kept(t, file); len(jobs) != 1 || jobs[0].Attempts != 1 || !jobs[0].Retry || !strings.Contains(jobs[0].Error, "503") {
		t.Fatalf("kept %+v", jobs)
	}
	if v := screen(m); !strings.Contains(v, "Next try in") || !strings.Contains(v, "(1 of 3)") {
		t.Errorf("no retry note:\n%s", v)
	}
	if saved, _ := m.quitting(); saved != 0 || m.hasActiveJob() {
		t.Error("a job waiting to be tried again counts as running")
	}

	m.queueTick(time.Now().Add(61 * time.Second))
	waitUntil(t, "the second failure", waiting(2))
	m.jobsMu.Lock()
	in := time.Until(m.jobs[0].retryAt)
	n := len(m.jobs)
	m.jobsMu.Unlock()
	if in < 4*time.Minute || in > 5*time.Minute || n != 1 {
		t.Errorf("next try in %v, %d jobs listed", in, n)
	}

	keys(m, "r")
	waitUntil(t, "the try by hand", waiting(1))
	keys(m, "x")
	if jobs := kept(t, file); len(jobs) != 0 || runs != 3 {
		t.Errorf("x kept %+v, after %d runs", jobs, runs)
	}
	m.jobsMu.Lock()
	done := m.jobs[0].Done
	m.jobsMu.Unlock()
	if !done {
		t.Error("x left it waiting")
	}
}

// A transfer stopped by quitting is left as it was, not as cancelled by hand
// or failed.
func TestRunningTransferIsKeptWhenQuitting(t *testing.T) {
	file := filepath.Join(t.TempDir(), "queue.json")
	m := queueModel(t, file)
	started := make(chan struct{})
	m.runSaved = func(ctx context.Context, _ queue.Job, _ queue.Env, tr *transfer.Tracker) error {
		close(started)
		<-ctx.Done()
		tr.SetError(ctx.Err())
		return ctx.Err()
	}
	m.startDownloadJobWithOpts([]string{"Animes/Letra S/Show"}, t.TempDir(), "", false, false, transfer.ReencodeOptions{}, false)
	<-started
	if saved, lost := m.quitting(); saved != 1 || lost != 0 {
		t.Fatalf("quitting stops %d kept, %d lost", saved, lost)
	}
	m.cancelAllJobs()
	m.shutdown(5 * time.Second)
	jobs := kept(t, file)
	if len(jobs) != 1 || jobs[0].Failed() || jobs[0].Attempts != 0 {
		t.Fatalf("kept %+v", jobs)
	}
	q, _ := queue.New(file)
	defer q.Close()
	if left, _ := q.Left(); len(left) != 1 {
		t.Errorf("not left for the next aniCLI: %+v", left)
	}
}

// Transfers end with a sound, once they won't be tried again. Those stopped by
// hand don't. The statistics count them the same way, and all that they moved.
func TestTransfersEndWithASound(t *testing.T) {
	m := queueModel(t, filepath.Join(t.TempDir(), "queue.json"))
	m.tally = tally.New(filepath.Join(t.TempDir(), "stats.json"))
	counted := func(done, failed, bytes int64) {
		t.Helper()
		l, err := m.tally.Read()
		if d := l.Total(nil); err != nil || d.Done != done || d.Failed != failed || d.Received.Bytes != bytes {
			t.Errorf("counted %+v (%v), not %d done, %d failed, %d bytes", d, err, done, failed, bytes)
		}
	}
	var mu sync.Mutex
	var told []string
	m.sound = func(title, text string) {
		mu.Lock()
		defer mu.Unlock()
		told = append(told, title+" | "+text)
	}
	since := func() []string {
		mu.Lock()
		defer mu.Unlock()
		got := told
		told = nil
		return got
	}
	results := make(chan error, 1)
	m.runSaved = func(ctx context.Context, _ queue.Job, _ queue.Env, tr *transfer.Tracker) error {
		var err error
		select {
		case err = <-results:
		case <-ctx.Done():
			tr.SetStage(transfer.StageCancelled, "")
			return errors.New("signal: killed") // as a helper that was stopped says
		}
		if err != nil {
			tr.AddBytes(10)
			tr.SetError(err)
			return err
		}
		tr.InitFiles([]string{"a", "b"}, []int64{1024, 1024})
		tr.AddBytes(2048)
		tr.IncDoneFiles()
		tr.IncDoneFiles()
		tr.SetStage(transfer.StageDone, "ready")
		return nil
	}
	m.tab = TabTransfers
	newest := func() *TransferJob { // a new try is another one
		m.jobsMu.Lock()
		defer m.jobsMu.Unlock()
		return m.jobs[0]
	}
	run := func(result error) *TransferJob {
		t.Helper()
		m.startDownloadJobWithOpts([]string{"Animes/Letra S/Show"}, t.TempDir(), "", false, false, transfer.ReencodeOptions{}, false)
		if result != context.Canceled {
			results <- result
		}
		return newest()
	}
	settled := func(j *TransferJob, done bool) func() bool {
		return func() bool {
			m.jobsMu.Lock()
			defer m.jobsMu.Unlock()
			return !j.Running && j.Done == done && (done || !j.retryAt.IsZero())
		}
	}

	waitUntil(t, "the end", settled(run(nil), true))
	waitUntil(t, "the queue", func() bool { return !m.hasActiveJob() })
	if got := since(); len(got) != 1 || !strings.HasPrefix(got[0], "Transfer done | ") || !strings.HasSuffix(got[0], " · 2 file(s), 2.0 KiB") {
		t.Errorf("finished: %q", got)
	}
	counted(1, 0, 2048)

	j := run(&anitsu.StatusError{Status: 503})
	waitUntil(t, "the failure", settled(j, false))
	if got := since(); len(got) != 0 {
		t.Errorf("to be tried again: %q", got)
	}
	counted(1, 0, 2058)
	for range queue.Delays {
		waitUntil(t, "the failure", func() bool { return settled(newest(), false)() }) // one that still ends isn't tried again
		results <- &anitsu.StatusError{Status: 503}
		m.queueTick(time.Now().Add(24 * time.Hour))
		waitUntil(t, "the try", func() bool { return len(results) == 0 })
	}
	waitUntil(t, "the last failure", func() bool { return settled(newest(), true)() })
	time.Sleep(50 * time.Millisecond)
	if got := since(); len(got) != 1 || !strings.HasPrefix(got[0], "Transfer failed | ") || !strings.Contains(got[0], "503") {
		t.Errorf("failed for good: %q", got)
	}
	tries := int64(1 + len(queue.Delays))
	counted(1, 1, 2048+10*tries)

	j = run(context.Canceled)
	waitUntil(t, "the start", func() bool {
		m.jobsMu.Lock()
		defer m.jobsMu.Unlock()
		return j.Running
	})
	j.Tracker.AddBytes(100) // it goes on for long
	now := time.Now()
	m.tallyTick(now.Add(time.Hour))
	waitUntil(t, "the count of what goes on", func() bool {
		l, _ := m.tally.Read()
		return l.Total(nil).Received.Bytes == 2048+10*tries+100
	})
	j.Tracker.AddBytes(1000)
	m.tallyTick(now.Add(time.Hour + time.Minute)) // too soon
	time.Sleep(20 * time.Millisecond)
	counted(1, 1, 2048+10*tries+100)
	keys(m, "x", "y")
	waitUntil(t, "the stop", settled(j, true))
	time.Sleep(50 * time.Millisecond)
	if got := since(); len(got) != 0 {
		t.Errorf("stopped by hand: %q", got)
	}
	counted(1, 1, 2048+10*tries+1100)
}

func TestTheSoundCanBeTurnedOff(t *testing.T) {
	t.Setenv("ANICLI_CONFIG_DIR", t.TempDir())
	t.Setenv("TMUX", "")
	t.Setenv("SSH_CONNECTION", "10.0.0.2 50000 10.0.0.1 22") // under WSL, nothing else sounds
	t.Cleanup(func() { notify.SetOff(false) })
	m := NewModel(t.Context())
	m.tab = TabSettings
	m.cfgCur = slices.IndexFunc(m.configRows(), func(r cfgRow) bool { return r.key == "sound" })
	for _, want := range []bool{true, false, true} {
		var out strings.Builder
		(&notify.Sound{Out: &out}).Play("", "")
		if s, err := config.Load(); err != nil || s.Sound != want || m.settings.Sound != want || (out.Len() > 0) != want {
			t.Errorf("saved %v, now %v, sounds %v, not %v (%v)", s.Sound, m.settings.Sound, out.Len() > 0, want, err)
		}
		m.handleSettingsKey("enter")
	}
}

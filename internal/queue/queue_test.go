package queue

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/archive"
	"anicli-tui/internal/config"
	"anicli-tui/internal/crypto"
	"anicli-tui/internal/i18n"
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
	j, _ := gone.Add(Job{Kind: Covers, Label: "Covers"})
	gone.mine.Release() // as the kernel does when a process dies
	s, _ := New(f)
	defer s.Close()
	if left, _ := s.Left(); len(left) != 1 || left[0].ID != j.ID {
		t.Fatalf("left %+v", left)
	}
}

// A transfer is tried again or not by what its error says, whatever the
// language it says it in.
func TestRetriesInEveryLanguage(t *testing.T) {
	raw, err := os.ReadFile("../i18n/pt.json")
	if err != nil {
		t.Fatal(err)
	}
	var texts map[string]string
	if err := json.Unmarshal(raw, &texts); err != nil {
		t.Fatal(err)
	}
	retried := 0
	for text, other := range texts {
		if strings.Contains(text, "##judge") {
			continue
		}
		english := i18n.In(i18n.English, i18n.Text(text))
		got := Retryable(errors.New(english))
		if got != Retryable(errors.New(other)) {
			t.Errorf("tried again is %v for %q, but not for %q", got, english, other)
		}
		if got {
			retried++
		}
	}
	if retried < 5 {
		t.Errorf("only %d texts are of what passes", retried)
	}
}

func TestRetries(t *testing.T) {
	for _, c := range []struct {
		err  error
		want bool
	}{
		{context.Canceled, false},
		{fmt.Errorf("stream ep01: %w", context.DeadlineExceeded), true},
		{errors.New("read ep01.mkv: it took too long: nothing came for 3 min (swarm: 0 seeders · 2 peers)"), true},
		{&net.OpError{Op: "read", Err: syscall.ECONNRESET}, true},
		{&net.DNSError{Err: "no such host", Name: "x", IsTemporary: true}, true},
		{&anitsu.StatusError{Status: 502}, true},
		{&anitsu.StatusError{Status: 404}, false},
		{fmt.Errorf("restore: %w", crypto.ErrInvalidPadding), false},
		{fmt.Errorf("write: %w", syscall.ENOSPC), false},
		{errors.New("rclone rcat failed: exit status 1 (googleapi: Error 503: Backend Error, backendError)"), true},
		{errors.New("rclone rcat failed: exit status 1 (googleapi: Error 403: The user's Drive storage quota has been exceeded., storageQuotaExceeded)"), false},
		{errors.New("it doesn't fit on g:A: the upload has 3 GiB, and there are 1 GiB free"), false},
		{errors.New("Google only takes some 750 GiB of uploads a day in each account, and that of g:A got there: go on tomorrow (googleapi: Error 403: User rate limit exceeded., userRateLimitExceeded)"), false},
		{errors.New("copy ep.tar.enc to g:A: exit status 1 (googleapi: Error 500: Internal Error, internalError)"), true},
		{fmt.Errorf("can't move without seeing all the remotes of the backup: %w", &archive.PartialError{}), true},
		{&archive.PartialError{}, true},
		{errors.New("no file found"), false},
		{fmt.Errorf("stream: 01.flac: %w", anitsu.ErrChanged), true}, // it is listed anew
		{&archive.Trouble{Failed: []error{errors.New("A: permission denied"), errors.New("B: i/o timeout")}}, true},
		{&archive.Trouble{Failed: []error{errors.New("A: permission denied")}, Damaged: []string{"X (timeout)"}}, false},
		{&archive.Trouble{Stayed: []string{"X"}, NoRoom: []string{"Y"}}, false},
		{&archive.SecondGoneError{Root: "/mnt/d", Containers: 3}, false},
		{&transfer.NoRoomError{Dir: "/tmp/timeout"}, false},
		{fmt.Errorf("Show.tar.enc %w on the remote and couldn't be deleted (connection reset by peer)", transfer.ErrDamaged), false}, // it would count as sent
		{errors.New("Show.tar.enc arrived damaged on the remote and was deleted from there: try again"), true},
		{errors.New(`copy Show.tar.enc to g:A: exit status 1 (Failed to copyto: corrupted on transfer: md5 hashes differ src "00" vs dst "01")`), true},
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
	Failure(&j, errors.New("wrong password"))
	if _, ok := RetryIn(j); ok {
		t.Error("tried again after a wrong password")
	}
}

// What doesn't fit is told apart, for it to be tried with what fits.
func TestNoRoom(t *testing.T) {
	full := fmt.Errorf("download: %w", &transfer.NoRoomError{Dir: "/d", Need: 9})
	for kind, want := range map[string]bool{Download: true, Restore: true, Extras: true, Stream: false, Move: false, Join: false} {
		j := Job{Kind: kind}
		if Failure(&j, full); j.NoRoom != want || j.Retry {
			t.Errorf("%s: %+v", kind, j)
		}
		if Failure(&j, errors.New("i/o timeout")); j.NoRoom {
			t.Errorf("%s after another error: %+v", kind, j)
		}
	}

	src, dest := filepath.Join(t.TempDir(), "Show"), t.TempDir()
	for _, n := range []string{"ep01.mkv", "ep02.mkv"} {
		if err := errors.Join(os.MkdirAll(src, 0o755), os.WriteFile(filepath.Join(src, n), make([]byte, 8<<10), 0o644)); err != nil {
			t.Fatal(err)
		}
	}
	old := transfer.RoomAt
	t.Cleanup(func() { transfer.RoomAt = old })
	transfer.RoomAt = func(string) transfer.Room {
		if left, _ := os.ReadDir(filepath.Join(dest, "Show")); len(left) > 0 {
			return transfer.Room{}
		}
		return transfer.Room{Bytes: 10 << 10}
	}
	j := Job{Kind: Download, Targets: []string{paths.FormatLocalTarget(src)}, DestDir: dest}
	for _, tc := range []struct {
		whatFits bool
		there    int
	}{{false, 0}, {true, 1}} {
		j.WhatFits = tc.whatFits
		err := Run(t.Context(), j, Env{Settings: config.Settings{Threads: 1, Concurrency: 1}}, transfer.NewTracker("t", nil))
		var e *transfer.NoRoomError
		if left, _ := os.ReadDir(filepath.Join(dest, "Show")); !errors.As(err, &e) || len(left) != tc.there {
			t.Errorf("what fits %t: %v with %d files", tc.whatFits, err, len(left))
		}
	}
}

// Copies to the second place and checks stop to let others go first, and go on
// from there.
func TestRunLong(t *testing.T) {
	if _, err := exec.LookPath("rclone"); err != nil {
		t.Skip("rclone isn't available")
	}
	t.Setenv("RCLONE_CONFIG", filepath.Join(t.TempDir(), "rclone.conf")) // never the user's remotes
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	t.Setenv("ANICLI_DATA_DIR", t.TempDir())
	one, to := t.TempDir(), filepath.Join(t.TempDir(), "Second")
	archive.SetBackupRemotes([]string{":local:" + one})
	t.Cleanup(func() { archive.SetBackupRemotes(nil) })
	for _, name := range []string{"Show", "Other"} {
		src := filepath.Join(t.TempDir(), name)
		if err := errors.Join(os.Mkdir(src, 0o755), os.WriteFile(filepath.Join(src, "ep1.mkv"), []byte(name), 0o644)); err != nil {
			t.Fatal(err)
		}
		plan, err := transfer.BuildLocalPlan([]string{src})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := archive.Upload(t.Context(), nil, plan, transfer.StreamOptions{RemoteDir: ":local:" + one, Password: "secret"}, archive.IfExistsAdd); err != nil {
			t.Fatal(err)
		}
	}
	run := func(j Job, want ...string) {
		t.Helper()
		env := Env{Settings: config.Settings{SecondCopy: to}, Password: "secret", Aside: func() bool { return true }}
		for i, w := range want {
			tr := transfer.NewTracker(j.Label, nil)
			err := Run(t.Context(), j, env, tr)
			if snap := tr.Snapshot(); errors.Is(err, archive.ErrAside) != (w == "") || snap.Stage == transfer.StageError || w != "" && (err != nil || snap.Message != w) {
				t.Errorf("%s, run %d: %v, %+v, want %q", j.Kind, i+1, err, snap, w)
			}
		}
	}
	run(Job{Kind: Copy, Targets: []string{":local:" + one}, RemoteDir: to}, "", "1 container(s) copied to "+to+" (3.0 KiB); 1 already there", "2 already there")
	run(Job{Kind: Check, Targets: []string{to}, Added: time.Now()}, "2 checked before")
	again := Job{Kind: Check, Targets: []string{to}, Again: true, Added: time.Now()}
	run(again, "", "1 whole file(s); 1 checked before", "2 checked before")
	again.Added = time.Now()
	run(again, "")

	// What it found damaged is told at the end, but not read again.
	box := filepath.Join(to, "Letra S", "Show.tar.enc")
	if raw, err := os.ReadFile(box); err != nil || os.WriteFile(box, raw[:len(raw)-16], 0o644) != nil {
		t.Fatal(err)
	}
	j := Job{Kind: Check, Targets: []string{to}, Added: time.Now()}
	for i, read := range []int{1, 0, 0, 1, 0} {
		if i == 3 { // the user says so: another cable, say
			Failure(&j, errors.New("damaged"))
			j.ByHand()
		}
		tr := transfer.NewTracker("", nil)
		var trouble *archive.Trouble
		if err := Run(t.Context(), j, Env{Password: "secret"}, tr); !errors.As(err, &trouble) || len(trouble.Damaged) != 1 || trouble.Did != "1 checked before" {
			t.Errorf("run %d ended with %v", i+1, err)
		}
		if n := tr.Snapshot().TotalFiles; n != read {
			t.Errorf("run %d read %d files, want %d", i+1, n, read)
		}
	}

	if err := os.RemoveAll(to); err != nil {
		t.Fatal(err)
	}
	j = Job{Kind: Copy, Targets: []string{":local:" + one}, RemoteDir: to}
	err := Run(t.Context(), j, Env{Password: "secret"}, transfer.NewTracker("", nil))
	if Failure(&j, err); !j.Gone || j.Retry {
		t.Errorf("with the disk away: %v, %+v", err, j)
	}
	j.Anew = true
	err = Run(t.Context(), j, Env{Password: "secret", Aside: func() bool { return true }}, transfer.NewTracker("", nil))
	if !errors.Is(err, archive.ErrAside) {
		t.Errorf("after it was emptied: %v", err)
	}
	if err := Run(t.Context(), j, Env{Password: "secret"}, transfer.NewTracker("", nil)); err != nil {
		t.Errorf("the rest: %v", err)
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

// A join runs with the user's settings and the password of the containers.
func TestRunJoin(t *testing.T) {
	if _, err := exec.LookPath("rclone"); err != nil {
		t.Skip("rclone isn't available")
	}
	t.Setenv("RCLONE_CONFIG", filepath.Join(t.TempDir(), "rclone.conf")) // never the user's remotes
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	one, two := t.TempDir(), t.TempDir()
	archive.SetBackupRemotes([]string{":local:" + one, ":local:" + two})
	t.Cleanup(func() { archive.SetBackupRemotes(nil) })
	for _, name := range []string{"ep1.mkv", "ep2.mkv"} {
		src := filepath.Join(t.TempDir(), "Show")
		if err := errors.Join(os.Mkdir(src, 0o755), os.WriteFile(filepath.Join(src, name), []byte(name), 0o644)); err != nil {
			t.Fatal(err)
		}
		plan, err := transfer.BuildLocalPlan([]string{src})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := archive.Upload(t.Context(), nil, plan, transfer.StreamOptions{RemoteDir: ":local:" + one, Password: "secret"}, archive.IfExistsAdd); err != nil {
			t.Fatal(err)
		}
	}
	log := filepath.Join(t.TempDir(), "log")
	bin := filepath.Join(filepath.Dir(log), "rclone")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\necho \"$*\" >> '"+log+"'\nexec rclone \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	env := Env{Settings: config.Settings{RcloneBin: bin, DriveChunkSize: "32M"}}
	j := Job{Kind: Join, Label: "Join Show", Targets: []string{":local:" + one + "/Letra S/Show.tar.enc"}, RemoteDir: ":local:" + two, Forever: true}
	if err := Run(t.Context(), j, env, transfer.NewTracker("", nil)); !errors.Is(err, crypto.ErrEmptyPassword) {
		t.Errorf("without the password: %v", err)
	}
	env.Password = "secret"
	for i, want := range []string{"is now a single file", "is a single file already"} {
		tr := transfer.NewTracker(j.Label, nil)
		if err := Run(t.Context(), j, env, tr); err != nil || !strings.Contains(tr.Snapshot().Message, want) {
			t.Fatalf("run %d: %v, %s", i+1, err, tr.Snapshot().Message)
		}
	}
	idx, err := archive.Peek(t.Context(), ":local:"+two+"/Letra S/Show.tar.enc", archive.PeekOptions{Password: "secret"})
	if err != nil || idx.TotalFiles != 2 || len(idx.Parts) != 0 {
		t.Errorf("there is %+v, %v", idx, err)
	}
	if left, _ := filepath.Glob(filepath.Join(one, "Letra S", "*")); len(left) != 0 {
		t.Errorf("still there: %q", left)
	}
	if did, _ := os.ReadFile(log); !strings.Contains(string(did), "--drive-use-trash=false") || !strings.Contains(string(did), "--drive-chunk-size 32M") {
		t.Errorf("not with the settings: %s", did)
	}
	j.Targets = nil
	if err := Run(t.Context(), j, env, transfer.NewTracker("", nil)); err == nil {
		t.Error("joined nothing")
	}
}

// A move runs with the user's settings, and again when it was already done.
func TestRunMove(t *testing.T) {
	if _, err := exec.LookPath("rclone"); err != nil {
		t.Skip("rclone isn't available")
	}
	t.Setenv("RCLONE_CONFIG", filepath.Join(t.TempDir(), "rclone.conf")) // never the user's remotes
	one, two := t.TempDir(), t.TempDir()
	archive.SetBackupRemotes([]string{":local:" + one, ":local:" + two})
	t.Cleanup(func() { archive.SetBackupRemotes(nil) })
	for _, rel := range []string{"Letra S/Show.tar.enc", "tmp/x.tar.enc"} {
		p := filepath.Join(one, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("content"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	log := filepath.Join(t.TempDir(), "log")
	bin := filepath.Join(filepath.Dir(log), "rclone")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n[ $1 = moveto ] && echo \"$*\" >> '"+log+"'\nexec rclone \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	env := Env{Settings: config.Settings{TempRemote: ":local:" + one + "/tmp", RcloneBin: bin}}
	j := Job{Kind: Move, Label: "Move Show", Targets: []string{":local:" + one + "/Letra S/Show.tar.enc"}, RemoteDir: ":local:" + two, Forever: true}
	for i, want := range []string{"1 file(s) moved", "is already on"} {
		tr := transfer.NewTracker(j.Label, nil)
		if err := Run(t.Context(), j, env, tr); err != nil || !strings.Contains(tr.Snapshot().Message, want) {
			t.Fatalf("run %d: %v, %s", i+1, err, tr.Snapshot().Message)
		}
	}
	if b, err := os.ReadFile(filepath.Join(two, "Letra S", "Show.tar.enc")); err != nil || string(b) != "content" {
		t.Errorf("moved %q, %v", b, err)
	}
	if _, err := os.Stat(filepath.Join(one, "Letra S", "Show.tar.enc")); !os.IsNotExist(err) {
		t.Errorf("still there: %v", err)
	}
	if did, _ := os.ReadFile(log); !strings.Contains(string(did), "--drive-use-trash=false") {
		t.Errorf("not for good: %s", did)
	}
	// The user's temporary folder isn't to be moved.
	j.Targets = []string{":local:" + one + "/tmp"}
	if err := Run(t.Context(), j, env, transfer.NewTracker("", nil)); err == nil {
		t.Error("moved the temporary folder")
	}
	j.Targets = nil
	if err := Run(t.Context(), j, env, transfer.NewTracker("", nil)); err == nil {
		t.Error("moved nothing")
	}
}

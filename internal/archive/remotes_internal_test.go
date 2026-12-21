package archive

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

func TestBackupRemoteOf(t *testing.T) {
	SetBackupRemotes([]string{"gdrive:Animes", "g2:", ":local:/mnt/hd/", "/mnt/hd2"})
	t.Cleanup(func() { SetBackupRemotes(nil) })
	for p, want := range map[string][2]string{
		"gdrive:Animes":               {"gdrive:Animes", ""},
		"gdrive:Animes/":              {"gdrive:Animes", ""},
		"gdrive:Animes/Letra A/x":     {"gdrive:Animes", "Letra A/x"},
		"gdrive:Animes 2/x":           {},
		"gdrive:":                     {},
		"g2:":                         {"g2:", ""},
		"g2:Letra A":                  {"g2:", "Letra A"},
		":local:/mnt/hd/Letra A/Re:Z": {":local:/mnt/hd/", "Letra A/Re:Z"},
		":local:/mnt/hd":              {":local:/mnt/hd/", ""},
		"/mnt/hd2/x":                  {"/mnt/hd2", "x"},
		"":                            {},
	} {
		remote, rel, ok := BackupRemoteOf(p)
		if remote != want[0] || rel != want[1] || ok != (want[0] != "") {
			t.Errorf("%q = %q, %q, %v", p, remote, rel, ok)
		}
	}
	if got := onEachRemote("g2:Letra A"); len(got) != 4 || got[0] != "gdrive:Animes/Letra A" || got[1] != "g2:Letra A" || got[2] != ":local:/mnt/hd/Letra A" || got[3] != "/mnt/hd2/Letra A" {
		t.Errorf("on each: %q", got)
	}
}

func TestSlowRemotesAreNotWaitedForWhileBrowsing(t *testing.T) {
	SetBackupRemotes([]string{"a:", "b:"})
	oldWait, oldAgain := slowRemoteWait, slowRemoteAgain
	slowRemoteWait, slowRemoteAgain = 300*time.Millisecond, 10*time.Millisecond
	t.Cleanup(func() {
		SetBackupRemotes(nil)
		slowRemoteWait, slowRemoteAgain = oldWait, oldAgain
		slowRemotes.Clear()
	})
	var delay atomic.Int64 // read by listings that are no longer waited for
	delay.Store(int64(5 * time.Second))
	list := func(ctx context.Context, dir string) ([]rcloneLSJSONItem, error) {
		if dir == "b:x" {
			select {
			case <-time.After(time.Duration(delay.Load())):
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return []rcloneLSJSONItem{{Path: dir}}, nil
	}
	run := func(patient bool) (time.Duration, [][]rcloneLSJSONItem, error) {
		start := time.Now()
		out, err := listTogether(context.Background(), []string{"a:x", "b:x"}, patient, list)
		return time.Since(start), out, err
	}
	var partial *PartialError
	took, out, err := run(false)
	if !errors.As(err, &partial) || partial.Remotes[0] != "b:" || !errors.Is(err, errSlowRemote) || len(out[0]) != 1 || took < 250*time.Millisecond || took > 3*time.Second {
		t.Fatalf("after %v: %v, %v", took, out, err)
	}
	if took, _, err = run(false); !errors.As(err, &partial) || took > 200*time.Millisecond {
		t.Errorf("the second time, after %v: %v", took, err)
	}
	delay.Store(int64(400 * time.Millisecond))
	if took, out, err = run(true); err != nil || len(out[1]) != 1 {
		t.Errorf("patient, after %v: %v, %v", took, out, err)
	}
	delay.Store(int64(100 * time.Millisecond)) // it is back: waited for again
	if took, out, err = run(false); err != nil || len(out[1]) != 1 {
		t.Errorf("back, after %v: %v, %v", took, out, err)
	}
}

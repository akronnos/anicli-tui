package anitsu_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/anitsu/anitsutest"
)

// albums are n folders with one song each, and a folder of pictures in each.
func albums(n int) map[string][]byte {
	files := make(map[string][]byte)
	for i := range n {
		files[fmt.Sprintf("OSTs/Show/Album %02d/01.mp3", i)] = []byte("a")
		files[fmt.Sprintf("OSTs/Show/Album %02d/Scans/01.jpg", i)] = []byte("b")
	}
	return files
}

// The cloud lists sixty folders a minute, and an OST may have more.
func TestAFolderLargerThanTheCloudListsAtOnce(t *testing.T) {
	cloud := anitsutest.Serve(t, albums(12))
	cloud.Limit(10, 2*time.Second)
	var mu sync.Mutex
	var told []time.Duration
	ctx := anitsu.OnWait(t.Context(), func(left time.Duration) {
		mu.Lock()
		defer mu.Unlock()
		told = append(told, left)
		if left > 0 && cloud.Client.Paused() == 0 {
			t.Error("it waits, but isn't paused")
		}
	})
	files, err := cloud.Client.ResolveTargets(ctx, []string{"OSTs/Show"}, nil)
	if err != nil || len(files) != 24 {
		t.Fatalf("%d files, %v", len(files), err)
	}
	listed := cloud.Listed()
	if slices.Sort(listed); len(listed) != 25 || len(slices.Compact(listed)) != 25 {
		t.Errorf("%d folders were listed, want each of 25 once", len(listed))
	}
	// All that ask at once may be refused, but then everyone waits.
	if n := cloud.Refused(); n == 0 || n > 2*6 {
		t.Errorf("refused %d times", n)
	}
	if len(told) < 2 || told[0] <= 0 || told[0] > 2*time.Second || told[len(told)-1] != 0 {
		t.Errorf("told to wait %v", told)
	}
	if left := cloud.Client.Paused(); left != 0 {
		t.Errorf("still paused for %v", left)
	}
}

// It is asked again some times, though it doesn't always say when.
func TestRefusals(t *testing.T) {
	for _, c := range []struct {
		retryAfter     string
		refusals, asks int
		fails          bool
		least          time.Duration
	}{
		{"1", 4, 4, false, 3 * time.Second},
		{"1", 1 << 20, 6, true, 4 * time.Second},
		{"", 3, 3, false, 3 * time.Second}, // half a second, one and two
	} {
		t.Run(fmt.Sprintf("%d of %q", c.refusals, c.retryAfter), func(t *testing.T) {
			t.Parallel()
			cloud := anitsutest.Serve(t, albums(1))
			left := c.refusals
			cloud.Refuse(func(string) (string, bool) { left--; return c.retryAfter, left >= 0 })
			start := time.Now()
			_, err := cloud.Client.List(t.Context(), "OSTs/Show")
			if (err != nil) != c.fails || c.fails && !refused(err) {
				t.Errorf("%v", err)
			}
			if n, took := cloud.Refused(), time.Since(start); n != c.asks || took < c.least {
				t.Errorf("refused %d times in %v", n, took)
			}
		})
	}
}

func refused(err error) bool {
	status := (*anitsu.StatusError)(nil)
	return errors.As(err, &status) && status.Status == http.StatusTooManyRequests
}

// What takes too long isn't waited for, and what can't be in time neither.
func TestWaitsThatAreTooLong(t *testing.T) {
	for _, c := range []struct {
		retryAfter string
		time       time.Duration
	}{{"3600", 2 * time.Hour}, {"30", 5 * time.Second}} {
		cloud := anitsutest.Serve(t, albums(1))
		cloud.Refuse(func(string) (string, bool) { return c.retryAfter, true })
		ctx, stop := context.WithTimeout(t.Context(), c.time)
		time.AfterFunc(3*time.Second, stop)
		start := time.Now()
		_, err := cloud.Client.List(ctx, "OSTs/Show")
		stop()
		if took := time.Since(start); !refused(err) || took > 2*time.Second || cloud.Refused() != 1 {
			t.Errorf("Retry-After %s: %v after %v and %d refusals", c.retryAfter, err, took, cloud.Refused())
		}
	}
	// Who gives up doesn't wait either.
	cloud := anitsutest.Serve(t, albums(1))
	cloud.Refuse(func(string) (string, bool) { return "60", true })
	ctx, stop := context.WithCancel(t.Context())
	time.AfterFunc(300*time.Millisecond, stop)
	if _, err := cloud.Client.List(ctx, "OSTs/Show"); !errors.Is(err, context.Canceled) {
		t.Errorf("stopped: %v", err)
	}
}

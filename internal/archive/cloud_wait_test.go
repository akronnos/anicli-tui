package archive_test

import (
	"strings"
	"sync"
	"testing"

	"anicli-tui/internal/anitsu/anitsutest"
	"anicli-tui/internal/archive"
	"anicli-tui/internal/transfer"
)

// A transfer that maps the folders of the cloud says when it has to wait.
func TestTransfersTellThatTheyWait(t *testing.T) {
	const wait = "The cloud asks to wait: "
	cloud := anitsutest.Serve(t, map[string][]byte{"Animes/Letra S/Show/01.mkv": []byte("a video")})
	left := 1
	cloud.Refuse(func(string) (string, bool) { left--; return "2", left >= 0 })
	var mu sync.Mutex
	told, over := false, false
	tracker := transfer.NewTracker("t", func(s transfer.Snapshot) {
		mu.Lock()
		defer mu.Unlock()
		if s.Stage == transfer.StageScanning {
			told = told || strings.HasPrefix(s.Activity, wait)
			over = told && s.Activity == ""
		}
	})
	err := archive.DownloadMixed(t.Context(), cloud.Client, []string{"Animes/Letra S/Show"}, archive.MixedDownloadOptions{DestDir: t.TempDir(), Tracker: tracker})
	snap := tracker.Snapshot()
	mu.Lock()
	defer mu.Unlock()
	if err != nil || !told || !over || snap.DoneFiles != 1 {
		t.Errorf("%v, told %v and that it is over %v, ended with %+v", err, told, over, snap)
	}
}

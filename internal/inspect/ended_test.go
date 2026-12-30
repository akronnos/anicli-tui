package inspect

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"anicli-tui/internal/childproc"
)

// What ends ffprobe is told apart: whoever waits for it, the system, or itself.
func TestWhyFFprobeEnded(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a shell script")
	}
	probe := func(ctx context.Context, does string) error {
		t.Helper()
		bin := filepath.Join(t.TempDir(), "ffprobe")
		if err := os.WriteFile(bin, []byte("#!/bin/sh\n"+does+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		_, err := InspectURLWithFFprobe(ctx, "http://127.0.0.1:1/x.mkv", bin, "x.mkv", 1)
		return err
	}
	why := errors.New("nothing came")
	ctx, stop := context.WithTimeoutCause(t.Context(), 50*time.Millisecond, why)
	defer stop()
	if err := probe(ctx, "exec sleep 20"); err != why {
		t.Errorf("too late: %v", err)
	}
	if err := probe(t.Context(), "kill -9 $$"); !childproc.Killed(err) || err.Error() != "the system ended ffprobe (signal: killed), maybe for lack of memory" {
		t.Errorf("killed: %v", err)
	}
	if err := probe(t.Context(), "exit 1"); childproc.Killed(err) || err.Error() != "ffprobe: exit status 1" {
		t.Errorf("failed: %v", err)
	}
	if err := probe(t.Context(), "echo no such thing >&2; exit 1"); !strings.HasSuffix(err.Error(), "(no such thing)") {
		t.Errorf("failed: %v", err)
	}
}

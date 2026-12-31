package backup

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/transfer"
)

func upload(t *testing.T, remote, password, show string, files ...string) {
	t.Helper()
	src := filepath.Join(t.TempDir(), show)
	for _, rel := range files {
		p := filepath.Join(src, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(rel), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	plan, err := transfer.BuildLocalPlan([]string{src})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := archive.Upload(context.Background(), nil, plan, transfer.StreamOptions{RemoteDir: remote, Password: password, DriveChunkSize: "8M"}, archive.IfExistsAdd); err != nil {
		t.Fatal(err)
	}
}

// children are the rclone processes this one leaves running: those that were
// told to end take a moment.
func children(t *testing.T) int {
	t.Helper()
	for from := time.Now(); ; time.Sleep(20 * time.Millisecond) {
		out, _ := exec.Command("pgrep", "-c", "-P", strconv.Itoa(os.Getpid()), "rclone").Output()
		if n, _ := strconv.Atoi(strings.TrimSpace(string(out))); n == 0 || time.Since(from) > 3*time.Second {
			return n
		}
	}
}

// What was renamed in a container is read with the path that it had, which is kept.
func TestScanKnowsFormerNames(t *testing.T) {
	if _, err := exec.LookPath("rclone"); err != nil {
		t.Skip("rclone isn't available")
	}
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	t.Setenv("RCLONE_CONFIG_BKONE_TYPE", "alias")
	t.Setenv("RCLONE_CONFIG_BKONE_REMOTE", t.TempDir())
	upload(t, "bkone:Animes", "right", "Alpha", "S1/01.mkv", "S1/02.mkv")
	const target = "bkone:Animes/Letra A/Alpha.tar.enc"
	idx, err := archive.Peek(t.Context(), target, archive.PeekOptions{Password: "right"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := archive.EditContainer(t.Context(), idx, archive.Edit{Move: []archive.MoveTo{{From: "Alpha/S1/01.mkv", To: "Alpha/S1/One.mkv"}}}, archive.EditOptions{Password: "right"}); err != nil {
		t.Fatal(err)
	}
	for _, refresh := range []bool{true, false} {
		cs, _, err := Scan(t.Context(), Options{Remote: "bkone:Animes", Password: "right", Refresh: refresh})
		if err != nil || len(cs) != 1 || len(cs[0].Files) != 2 {
			t.Fatalf("%+v, %v", cs, err)
		}
		for _, f := range cs[0].Files {
			if want := map[string]string{"Alpha/S1/One.mkv": "Alpha/S1/01.mkv", "Alpha/S1/02.mkv": ""}[f.Path]; f.Was != want {
				t.Errorf("%s was %q, not %q", f.Path, f.Was, want)
			}
		}
	}
}

func TestScan(t *testing.T) {
	if _, err := exec.LookPath("rclone"); err != nil {
		t.Skip("rclone isn't available")
	}
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	t.Setenv("RCLONE_CONFIG_BKONE_TYPE", "alias")
	t.Setenv("RCLONE_CONFIG_BKONE_REMOTE", t.TempDir())
	t.Setenv("RCLONE_CONFIG_BKTWO_TYPE", "alias")
	t.Setenv("RCLONE_CONFIG_BKTWO_REMOTE", t.TempDir())
	archive.SetBackupRemotes([]string{"bkone:Animes", "bktwo:"})
	archive.EnableWarmServePool(true)
	t.Cleanup(func() {
		archive.EnableWarmServePool(false)
		archive.SetBackupRemotes(nil)
	})
	upload(t, "bkone:Animes", "right", "Alpha", "S1/01.mkv", "S1/02.mkv", "S1/capa.jpg")
	upload(t, "bktwo:", "right", "Beta", "01.mkv")
	upload(t, "bkone:Animes", "another", "Gamma", "01.mkv")

	scan := func(refresh bool) (cs map[string]Container, reads int, warning string) {
		t.Helper()
		last := -1
		list, warning, err := Scan(t.Context(), Options{Remote: "bkone:Animes", Password: "right", Refresh: refresh, OnRead: func(done, total int, sofar []Container) {
			if done != last+1 {
				t.Errorf("%d read after %d", done, last)
			}
			last, reads = done, total
		}})
		if err != nil {
			t.Fatal(err)
		}
		if last != reads {
			t.Errorf("%d of %d read", last, reads)
		}
		cs = make(map[string]Container)
		for _, c := range list {
			cs[c.Name] = c
		}
		return cs, reads, warning
	}
	cs, reads, warning := scan(false)
	if len(cs) != 3 || reads != 3 || warning != "" {
		t.Fatalf("%d containers, %d read, %q", len(cs), reads, warning)
	}
	if a := cs["Alpha.tar.enc"]; !a.Read || len(a.Files) != 2 || a.Files[0].Path != "Alpha/S1/01.mkv" || a.Files[0].Size != 9 || a.Size == 0 {
		t.Errorf("Alpha: %+v", a)
	}
	if g := cs["Gamma.tar.enc"]; g.Read || !strings.Contains(g.Err, "another password") {
		t.Errorf("Gamma: %+v", g)
	}
	if out, _ := exec.Command("pgrep", "-a", "-P", strconv.Itoa(os.Getpid()), "rclone").Output(); strings.Count(string(out), "\n") != 1 || !strings.Contains(string(out), " rcd ") {
		t.Errorf("not just the shared rclone was left running:\n%s", out)
	}

	// Only what is new or couldn't be read is read again.
	upload(t, "bkone:Animes", "right", "Alpha", "S1/01.mkv", "S1/03.mkv")
	cs, reads, _ = scan(false)
	if a := cs["Alpha.tar.enc"]; reads != 2 || len(a.Files) != 3 {
		t.Errorf("%d read, Alpha %+v", reads, a)
	}
	if known := Known(); len(known) != 2 || len(known[0].Files) != 3 {
		t.Errorf("known: %+v", known)
	}
	if _, reads, _ = scan(true); reads != 3 {
		t.Errorf("%d read again", reads)
	}

	// A remote that doesn't answer doesn't take its containers away.
	t.Setenv("RCLONE_CONFIG_BKTWO_TYPE", "not on the remote")
	cs, _, warning = scan(false)
	if b := cs["Beta.tar.enc"]; !b.Away || !b.Read || !strings.Contains(warning, "bktwo:") {
		t.Errorf("Beta %+v, warning %q", b, warning)
	}
	if len(Known()) != 2 {
		t.Error("forgot the remote that didn't answer")
	}
	t.Setenv("RCLONE_CONFIG_BKTWO_TYPE", "alias")

	// One that was deleted is gone.
	if err := os.Remove(filepath.Join(os.Getenv("RCLONE_CONFIG_BKTWO_REMOTE"), "Letra B", "Beta.tar.enc")); err != nil {
		t.Fatal(err)
	}
	if cs, _, _ = scan(false); len(cs) != 2 || len(Known()) != 1 {
		t.Errorf("%d containers, %d known", len(cs), len(Known()))
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, _, err := Scan(ctx, Options{Remote: "bkone:Animes", Password: "right", Refresh: true}); err == nil {
		t.Error("cancelled without an error")
	}
	if len(Known()) != 1 {
		t.Error("a cancelled scan forgot what was known")
	}
}

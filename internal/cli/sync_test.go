package cli

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"anicli-tui/internal/appsync"
	"anicli-tui/internal/config"
	"anicli-tui/internal/watch"
)

// syncing are devices that sync through a folder.
type syncing struct {
	t      *testing.T
	folder string
}

func (d *syncing) on(dev string) {
	d.t.Helper()
	d.t.Setenv("ANICLI_CONFIG_DIR", filepath.Join(dev, "config"))
	d.t.Setenv("ANICLI_DATA_DIR", filepath.Join(dev, "data"))
	d.t.Setenv("ANICLI_PASSWORD", "")
}

func (d *syncing) add() string {
	d.t.Helper()
	dev := d.t.TempDir()
	d.on(dev)
	s := config.DefaultSettings()
	s.SyncRemote, s.DefaultPassword = d.folder, "senha"
	if err := config.Save(s); err != nil {
		d.t.Fatal(err)
	}
	if out := d.printed(func() { d.run("sync") }); !strings.Contains(out, "Daqui em diante ele acontece sozinho") {
		d.t.Errorf("the first sync says %q", out)
	}
	return dev
}

func (d *syncing) run(args ...string) string {
	d.t.Helper()
	var out strings.Builder
	cmd := NewRootCmd(nil)
	cmd.SetArgs(args)
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	if err := cmd.ExecuteContext(d.t.Context()); err != nil {
		d.t.Fatalf("%q: %v", args, err)
	}
	return out.String()
}

// printed gives what do writes to the terminal.
func (d *syncing) printed(do func()) string {
	d.t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		d.t.Fatal(err)
	}
	out, errOut := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = w, w
	defer func() { os.Stdout, os.Stderr = out, errOut }()
	do()
	w.Close()
	b, _ := io.ReadAll(r)
	return string(b)
}

// saw watches episode 1 of anime on the device that is on.
func (d *syncing) saw(anime string) {
	d.t.Helper()
	st := watch.Open()
	st.Put(watch.Episode{Anime: anime, Rel: "ep1.mkv", Number: "1", Dir: "/x/" + anime, Target: "/x/" + anime + "/ep1.mkv", Watched: true, At: time.Now()})
	if err := st.Flush(); err != nil {
		d.t.Fatal(err)
	}
}

// sent tells whether the remote knows that anime was watched.
func (d *syncing) sent(anime string) bool {
	d.t.Helper()
	raw, err := os.ReadFile(filepath.Join(d.folder, appsync.SyncArchiveFilename))
	if err != nil {
		d.t.Fatal(err)
	}
	b, err := appsync.DecodeBundle(raw, "senha")
	if err != nil {
		d.t.Fatal(err)
	}
	return strings.Contains(string(b.Sums[appsync.KindWatched]), anime)
}

// ago has the last sync of the device that is on be so long ago.
func (d *syncing) ago(since time.Duration) {
	d.t.Helper()
	var st map[string]any
	raw, err := os.ReadFile(config.SyncStatePath())
	if err != nil || json.Unmarshal(raw, &st) != nil {
		d.t.Fatalf("%s, %v", raw, err)
	}
	st["last_sync_at"] = time.Now().Add(-since)
	if raw, err = json.Marshal(st); err != nil {
		d.t.Fatal(err)
	}
	if err := os.WriteFile(config.SyncStatePath(), raw, 0o600); err != nil {
		d.t.Fatal(err)
	}
}

// Who begins anew on a device doesn't reset the others with that.
func TestConfigResetStaysHere(t *testing.T) {
	d := &syncing{t: t, folder: t.TempDir()}
	d.add()
	d.printed(func() {
		d.run("config", "reset")
		if !appsync.Due(0) {
			t.Error("only how fast it goes was reset")
		}
		d.run("config", "reset", "--all")
		d.run("config", "set", "default_password", "senha")
		d.run("config", "set", "sync_remote", d.folder)
	})
	s, err := config.Load()
	if _, why := appsync.AutomaticStatus(s); err != nil || why != "começa depois do primeiro sync feito à mão" {
		t.Errorf("syncs by itself: %q, %v", why, err)
	}
}

func TestContinuarSyncsByItself(t *testing.T) {
	d := &syncing{t: t, folder: t.TempDir()}
	pc, phone := d.add(), d.add()
	d.saw("Frieren")
	d.on(pc)
	if out := d.run("continuar"); !strings.HasPrefix(out, "Nada ainda") || d.sent("Frieren") {
		t.Fatalf("says %q", out)
	}
	d.on(phone)
	if out := d.run("continuar"); !strings.Contains(out, "Frieren") || !d.sent("Frieren") {
		t.Errorf("what was noted before is to be sent as it ends: %q", out)
	}
	d.on(pc)
	if out := d.run("continuar"); !strings.HasPrefix(out, "Nada ainda") {
		t.Errorf("synced again right after a sync: %q", out)
	}
	d.ago(11 * time.Minute)
	if out := d.run("continuar"); !strings.Contains(out, "Frieren") {
		t.Errorf("doesn't know what the phone watched: %q", out)
	}

	if out := d.printed(func() { d.run("sync", "status") }); !strings.Contains(out, "Sync automático: sim") {
		t.Errorf("the state is %q", out)
	}
	d.run("config", "set", "auto_sync", "false")
	if out := d.printed(func() { d.run("sync", "status"); d.run("config", "show") }); !strings.Contains(out, "Sync automático: não, desligado") || !strings.Contains(out, "auto_sync         = false") {
		t.Errorf("turned off, the state is %q", out)
	}
	d.saw("Akira")
	d.ago(time.Hour)
	if out := d.printed(func() { d.run("continuar") }); out != "" || d.sent("Akira") {
		t.Errorf("turned off, it says %q", out)
	}

	// Without the remote it still tells what is known here, and why.
	d.run("config", "set", "auto_sync", "true")
	if err := os.WriteFile(filepath.Join(d.folder, appsync.SyncArchiveFilename), []byte("something else"), 0o600); err != nil {
		t.Fatal(err)
	}
	var list string
	out := d.printed(func() { list = d.run("continuar") })
	if !strings.Contains(list, "Akira") || strings.Count(out, "não deu para sincronizar") != 1 || !strings.Contains(out, "fica para a próxima vez") {
		t.Errorf("the list is %q, and it says %q", list, out)
	}
}

// A command that Ctrl+C ends syncs what was watched; one that lost its
// terminal doesn't.
func TestSyncAsACommandEnds(t *testing.T) {
	d := &syncing{t: t, folder: t.TempDir()}
	d.add()
	end := func(why string) context.Context {
		ctx, cancel := context.WithCancelCause(t.Context())
		if why != "" {
			cancel(errors.New(why + " signal received"))
		}
		t.Cleanup(func() { cancel(nil) })
		return ctx
	}
	if out := d.printed(func() { syncAfter(end("")) }); out != "" {
		t.Errorf("nothing was changed, but it says %q", out)
	}
	for i, c := range []struct {
		why  string
		sent bool
	}{{"", true}, {"interrupt", true}, {"terminated", false}, {"hangup", false}} {
		anime := string(rune('A'+i)) + "nime"
		d.saw(anime)
		out := d.printed(func() { syncAfter(end(c.why)) })
		if d.sent(anime) != c.sent || strings.Contains(out, "Sincronizando") != c.sent || strings.Contains(out, "Não deu") {
			t.Errorf("ended by %q: sent %v, says %q", c.why, d.sent(anime), out)
		}
	}
}

// A library that is on keeps syncing.
func TestLibraryKeepsSyncing(t *testing.T) {
	d := &syncing{t: t, folder: t.TempDir()}
	pc, phone := d.add(), d.add()
	synctest.Test(t, func(t *testing.T) {
		time.Sleep(time.Until(time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)))
		d.t = t
		d.on(phone)
		d.ago(0)
		store := watch.Open()
		say := make(chan string, 9)
		ctx, cancel := context.WithCancel(t.Context())
		ended := make(chan struct{})
		go func() { keepSynced(ctx, store, say); close(ended) }()
		synctest.Wait()
		store.Put(watch.Episode{Anime: "Frieren", Rel: "ep1.mkv", Number: "1", Dir: "/x", Target: "/x/ep1.mkv", Watched: true, At: time.Now()})
		time.Sleep(90 * time.Second)
		if d.sent("Frieren") {
			t.Error("sent at once: more may follow")
		}
		time.Sleep(time.Minute)
		if !d.sent("Frieren") {
			t.Error("what was watched wasn't sent")
		}

		d.on(pc)
		d.saw("Akira")
		if _, err := appsync.Automatic(t.Context(), appsync.Never); err != nil {
			t.Fatal(err)
		}
		d.on(phone)
		time.Sleep(20 * time.Minute)
		if len(say) != 0 {
			t.Errorf("says %q", <-say)
		}
		time.Sleep(10 * time.Minute)
		if len(say) != 1 || <-say != "Veio de outro aparelho: o que você assistiu" || len(store.Continuing()) != 2 {
			t.Errorf("%d anime are being watched", len(store.Continuing()))
		}

		if err := os.WriteFile(filepath.Join(d.folder, appsync.SyncArchiveFilename), []byte("something else"), 0o600); err != nil {
			t.Fatal(err)
		}
		time.Sleep(5 * time.Hour)
		if n := len(say); n != 1 {
			t.Errorf("trouble is told %d times", n)
		} else if text := <-say; !strings.HasPrefix(text, "Aviso: sync automático: ") {
			t.Errorf("says %q", text)
		}
		cancel()
		<-ended
	})
}

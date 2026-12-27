package appsync_test

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"anicli-tui/internal/appsync"
	"anicli-tui/internal/config"
	"anicli-tui/internal/lists"
	"anicli-tui/internal/watch"
)

const watchPass = "watched-pass"

// synced are devices that sync through a folder.
type synced struct {
	t      *testing.T
	folder string
	at     time.Time // when something was watched last
}

// on switches to dev, and gives what was watched there.
func (s *synced) on(dev string) *watch.Store {
	s.t.Helper()
	useDeviceDirs(s.t, dev)
	return watch.Open()
}

func (s *synced) device() string {
	s.t.Helper()
	dev := s.t.TempDir()
	s.on(dev)
	set := config.DefaultSettings()
	set.SyncRemote, set.DownloadDir = s.folder, filepath.Join(dev, "Downloads")
	if err := config.Save(set); err != nil {
		s.t.Fatal(err)
	}
	return dev
}

// saw has dev play an episode up to a minute of its 24.
func (s *synced) saw(dev string, ep, minute int) {
	s.t.Helper()
	s.at = s.at.Add(time.Hour)
	st := s.on(dev)
	st.Put(watch.Episode{Anime: "Frieren", Rel: fmt.Sprintf("ep%d.mkv", ep), Number: strconv.Itoa(ep), Duration: 1440, Position: float64(minute * 60), Watched: minute == 24, At: s.at})
	if err := st.Flush(); err != nil {
		s.t.Fatal(err)
	}
}

func (s *synced) run(dev string, mode appsync.Mode, change ...func(*appsync.Options)) (appsync.Report, error) {
	s.t.Helper()
	s.on(dev)
	opts := appsync.DefaultOptions()
	opts.Mode, opts.Password, opts.DryRun = mode, watchPass, mode == appsync.ModeStatus
	for _, f := range change {
		f(&opts)
	}
	return appsync.Run(context.Background(), opts)
}

// sync syncs dev and compares what is said of what was watched: "" = it
// isn't in the report.
func (s *synced) sync(dev string, mode appsync.Mode, want string, change ...func(*appsync.Options)) appsync.Report {
	s.t.Helper()
	rep, err := s.run(dev, mode, change...)
	if err != nil {
		s.t.Fatalf("%s: %v", mode, err)
	}
	got := ""
	for _, it := range rep.Items {
		if it.Kind == appsync.KindWatched {
			got = strings.TrimSpace(string(it.Action) + " " + it.Detail)
		}
	}
	if got != want {
		s.t.Errorf("%s says %q, want %q", mode, got, want)
	}
	return rep
}

// told lists episodes as "1 2@12": watched, or up to which minute.
func told(st *watch.Store) string {
	var out []string
	for _, e := range st.Episodes() {
		s := e.Number
		if !e.Watched {
			s += fmt.Sprintf("@%.0f", e.Position/60)
		}
		out = append(out, s)
	}
	slices.Sort(out)
	return strings.Join(out, " ")
}

func (s *synced) want(dev, want string) {
	s.t.Helper()
	if got := told(s.on(dev)); got != want {
		s.t.Errorf("the device knows of %q, want %q", got, want)
	}
}

func (s *synced) bundlePath() string { return filepath.Join(s.folder, "anicli-sync.tar.enc") }

func (s *synced) bundle() appsync.Bundle {
	s.t.Helper()
	raw, err := os.ReadFile(s.bundlePath())
	if err != nil {
		s.t.Fatal(err)
	}
	b, err := appsync.DecodeBundle(raw, watchPass)
	if err != nil {
		s.t.Fatal(err)
	}
	if bytes.Contains(raw, []byte("Frieren")) {
		s.t.Error("what was watched can be read in the remote")
	}
	return b
}

// change has another version of aniCLI write the bundle.
func (s *synced) change(f func(*appsync.Bundle)) {
	s.t.Helper()
	b := s.bundle()
	f(&b)
	raw, err := appsync.EncodeBundle(b, watchPass)
	if err != nil {
		s.t.Fatal(err)
	}
	if err := os.WriteFile(s.bundlePath(), raw, 0o600); err != nil {
		s.t.Fatal(err)
	}
}

func (s *synced) wantRemote(want string) {
	s.t.Helper()
	st := watch.New(filepath.Join(s.t.TempDir(), "watch.json"), nil)
	if err := st.Import(s.bundle().Sums[appsync.KindWatched]); err != nil {
		s.t.Fatal(err)
	}
	if got := told(st); got != want {
		s.t.Errorf("the remote knows of %q, want %q", got, want)
	}
}

func force(o *appsync.Options)     { o.Force = true }
func noWatched(o *appsync.Options) { o.IncludeWatched = false }

func TestWatchedIsAddedUp(t *testing.T) {
	s := &synced{t: t, folder: t.TempDir(), at: time.Date(2026, 12, 20, 20, 0, 0, 0, time.UTC)}
	pc, phone := s.device(), s.device()

	// Nothing was watched: nothing is said of it.
	s.sync(pc, appsync.ModeMerge, "")

	s.saw(pc, 1, 24)
	s.saw(pc, 2, 12)
	if rep := s.sync(pc, appsync.ModeStatus, "push episodes: 2 from this one"); rep.Pushed || len(s.bundle().Sums[appsync.KindWatched]) != 0 {
		t.Error("a look at it sent something")
	}
	if rep := s.sync(pc, appsync.ModeMerge, "push episodes: 2 from this one"); !rep.Pushed || rep.Pulled {
		t.Errorf("sent %v, received %v", rep.Pushed, rep.Pulled)
	}
	s.wantRemote("1 2@12")

	// The phone went on, and only takes what it doesn't have.
	s.saw(phone, 2, 20)
	s.saw(phone, 3, 5)
	if rep := s.sync(phone, appsync.ModePull, "pull episodes: 1 from other devices"); rep.Pushed || !rep.Pulled {
		t.Errorf("sent %v, received %v", rep.Pushed, rep.Pulled)
	}
	s.want(phone, "1 2@20 3@5")
	s.wantRemote("1 2@12")
	s.sync(phone, appsync.ModePull, "same", force)
	s.want(phone, "1 2@20 3@5")

	// Only sent, even by force: what the others know stays there, and this
	// one isn't told.
	s.sync(phone, appsync.ModePush, "push episodes: 2 from this one")
	s.wantRemote("1 2@20 3@5")
	s.saw(pc, 4, 24)
	if rep := s.sync(pc, appsync.ModePush, "push episodes: 1 from this one", force); rep.Pulled {
		t.Error("a push changed this device")
	}
	s.want(pc, "1 2@12 4")
	s.wantRemote("1 2@20 3@5 4")

	s.sync(pc, appsync.ModeMerge, "pull episodes: 2 from other devices")
	s.want(pc, "1 2@20 3@5 4")
	s.saw(phone, 5, 24)
	if rep := s.sync(phone, appsync.ModeMerge, "merge episodes: 1 from other devices, 1 from this one"); !rep.Pushed || !rep.Pulled {
		t.Errorf("sent %v, received %v", rep.Pushed, rep.Pulled)
	}
	s.sync(pc, appsync.ModeMerge, "pull episodes: 1 from other devices")
	for _, dev := range []string{pc, phone} {
		s.want(dev, "1 2@20 3@5 4 5")
		if rep := s.sync(dev, appsync.ModeMerge, "same"); rep.Pushed || rep.Pulled {
			t.Errorf("with nothing new, sent %v, received %v", rep.Pushed, rep.Pulled)
		}
	}
	s.wantRemote("1 2@20 3@5 4 5")

	// Taken out of the list: there is no episode to count.
	st := s.on(pc)
	st.Hide("Frieren")
	if err := st.Flush(); err != nil {
		t.Fatal(err)
	}
	s.sync(pc, appsync.ModeMerge, "push")
	s.sync(phone, appsync.ModeMerge, "pull")
	if c := s.on(phone).Continuing(); len(c) != 0 {
		t.Errorf("still in the list: %+v", c)
	}
}

func TestWatchedLeftOutOfTheSync(t *testing.T) {
	s := &synced{t: t, folder: t.TempDir(), at: time.Date(2026, 12, 20, 20, 0, 0, 0, time.UTC)}
	pc := s.device()
	s.saw(pc, 1, 24)
	s.sync(pc, appsync.ModeMerge, "push episodes: 1 from this one")

	// Left out, the remote keeps what it has.
	s.saw(pc, 2, 24)
	list := func(name string) {
		t.Helper()
		if _, err := lists.Save(name, []string{"Animes/Letra F/Frieren"}); err != nil {
			t.Fatal(err)
		}
	}
	list("see")
	if rep := s.sync(pc, appsync.ModeMerge, "", noWatched); !rep.Pushed || len(s.bundle().Lists) != 1 {
		t.Error("the list wasn't sent")
	}
	s.wantRemote("1")
	s.sync(pc, appsync.ModePush, "", noWatched, force)
	s.wantRemote("1")

	// Nor does it reach another device, whatever else does.
	phone := s.device()
	s.saw(phone, 3, 24)
	if rep := s.sync(phone, appsync.ModeMerge, "", noWatched); !rep.Pulled {
		t.Error("the list wasn't received")
	}
	s.want(phone, "3")
	s.wantRemote("1")

	// Alone, it touches nothing else.
	list("after")
	only := func(o *appsync.Options) { o.IncludeLists, o.IncludeSettings, o.IncludeSessions = false, false, false }
	if rep := s.sync(pc, appsync.ModeMerge, "push episodes: 1 from this one", only); len(rep.Items) != 1 || len(s.bundle().Lists) != 1 || s.bundle().Settings == nil {
		t.Errorf("synced %+v", rep.Items)
	}
	s.wantRemote("1 2")

	// A version that doesn't know of it drops it: it is sent again.
	s.change(func(b *appsync.Bundle) { delete(b.Sums, appsync.KindWatched) })
	s.sync(pc, appsync.ModePull, "same", force)
	s.want(pc, "1 2")
	s.sync(pc, appsync.ModeMerge, "push episodes: 2 from this one")
	s.wantRemote("1 2")

	// What can't be read stops the sync before it changes anything, and is
	// replaced by force.
	s.change(func(b *appsync.Bundle) { b.Sums[appsync.KindWatched] = []byte("{") })
	for _, mode := range []appsync.Mode{appsync.ModeMerge, appsync.ModePush, appsync.ModePull} {
		if _, err := s.run(pc, mode); err == nil || !strings.Contains(err.Error(), "can't be read") || !strings.Contains(err.Error(), "--no-watched") {
			t.Errorf("%s: %v", mode, err)
		}
	}
	if _, err := s.run(pc, appsync.ModePull, force); err == nil {
		t.Error("a pull took what can't be read")
	}
	s.want(pc, "1 2")
	if string(s.bundle().Sums[appsync.KindWatched]) != "{\n" && string(s.bundle().Sums[appsync.KindWatched]) != "{" {
		t.Errorf("the remote has %q", s.bundle().Sums[appsync.KindWatched])
	}
	s.sync(pc, appsync.ModeMerge, "", noWatched)
	s.sync(pc, appsync.ModePush, "push episodes: 2 from this one", force)
	s.wantRemote("1 2")
}

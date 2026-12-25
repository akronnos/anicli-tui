package appsync_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"anicli-tui/internal/appsync"
	"anicli-tui/internal/config"
)

// ready is a device that syncs by itself: with a password of its own, and
// synced by hand once.
func (s *synced) ready() string {
	s.t.Helper()
	dev := s.device()
	s.set(func(c *config.Settings) { c.DefaultPassword = watchPass })
	s.byHand(dev)
	return dev
}

func (s *synced) byHand(dev string, change ...func(*appsync.Options)) {
	s.t.Helper()
	if _, err := s.run(dev, appsync.ModeMerge, change...); err != nil {
		s.t.Fatal(err)
	}
}

// set changes the settings of the device that is on.
func (s *synced) set(f func(*config.Settings)) {
	s.t.Helper()
	c, err := config.Load()
	if err != nil {
		s.t.Fatal(err)
	}
	f(&c)
	if err := config.Save(c); err != nil {
		s.t.Fatal(err)
	}
}

func (s *synced) write(p, text string) {
	s.t.Helper()
	if err := config.WriteFileSecure(p, []byte(text)); err != nil {
		s.t.Fatal(err)
	}
}

func list(name string) string { return filepath.Join(config.ListsDir(), name+".txt") }

func (s *synced) wantFile(p, want string) {
	s.t.Helper()
	got, err := os.ReadFile(p)
	if err != nil && !errors.Is(err, os.ErrNotExist) || string(got) != want {
		s.t.Errorf("%s has %q, %v, want %q", filepath.Base(p), got, err, want)
	}
}

// auto syncs dev by itself, and tells whether it did.
func (s *synced) auto(dev string, maxAge time.Duration) bool {
	s.t.Helper()
	s.on(dev)
	due := appsync.Due(maxAge)
	rep, err := appsync.Automatic(s.t.Context(), maxAge)
	if err != nil {
		s.t.Fatal(err)
	}
	if due != (rep != nil) {
		s.t.Errorf("due %v, but synced %v", due, rep != nil)
	}
	if rep != nil && appsync.Due(appsync.Never) {
		s.t.Error("something is still to be synced right after a sync")
	}
	return rep != nil
}

// Nothing is synced by itself before it was by hand, to the same place, and
// not without a password or once it was turned off.
func TestAutomaticSyncWaitsForOneByHand(t *testing.T) {
	s := &synced{t: t, folder: t.TempDir(), at: time.Now()}
	dev := s.device()
	s.write(list("a"), "x\n")
	check := func(what string, want bool) {
		t.Helper()
		if got := s.auto(dev, 0); got != want {
			t.Errorf("%s: synced %v", what, got)
		}
		c, _ := config.Load()
		if _, why := appsync.AutomaticStatus(c); (why == "") != want {
			t.Errorf("%s: says %q", what, why)
		}
	}
	check("never synced", false)
	if files, _ := os.ReadDir(s.folder); len(files) != 0 {
		t.Errorf("wrote %v", files)
	}
	s.byHand(dev)
	check("without a password", false)
	s.set(func(c *config.Settings) { c.DefaultPassword = watchPass })
	check("ready", true)
	s.set(func(c *config.Settings) { c.AutoSync = false })
	check("turned off", false)
	s.set(func(c *config.Settings) { c.AutoSync, c.DefaultPassword = true, "" })
	t.Setenv(config.EnvPasswordVar, watchPass)
	check("password in the environment", true)
	other := t.TempDir()
	s.set(func(c *config.Settings) { c.SyncRemote = other })
	check("another place", false)
	if files, _ := os.ReadDir(other); len(files) != 0 {
		t.Errorf("wrote %v", files)
	}
}

// A device whose settings begin anew doesn't take the defaults to the others,
// as nobody asked for that. The next sync by hand brings theirs back.
func TestSettingsThatBeginAnew(t *testing.T) {
	s := &synced{t: t, folder: t.TempDir(), at: time.Now()}
	a, b := s.ready(), s.ready()
	s.on(a)
	s.set(func(c *config.Settings) { c.Threads = 7 })
	s.write(list("fila"), "x\n")
	s.auto(a, 0)
	threads := func(dev string) {
		t.Helper()
		s.on(dev)
		if c, err := config.Load(); err != nil || c.Threads != 7 {
			t.Errorf("%d threads, %v", c.Threads, err)
		}
	}
	s.auto(b, 0)
	threads(b)
	if err := os.Remove(config.SettingsPath()); err != nil {
		t.Fatal(err)
	}
	s.set(func(c *config.Settings) { c.DefaultPassword, c.SyncRemote = watchPass, s.folder })
	if s.auto(b, 0) {
		t.Error("synced by itself")
	}
	s.auto(a, 0)
	threads(a)
	s.byHand(b)
	threads(b)
	s.wantFile(list("fila"), "x\n")
	s.auto(a, 0)
	threads(a)
}

// It carries what the last sync by hand did, but never the sessions.
func TestWhatAnAutomaticSyncCarries(t *testing.T) {
	s := &synced{t: t, folder: t.TempDir(), at: time.Now()}
	pc, phone := s.ready(), s.ready()
	change := func(n string) { // on the PC
		s.saw(pc, len(n), 24)
		s.write(list("a"), n+"\n")
		s.write(config.SessionPath(), `{"access_token":"`+n+`"}`)
		s.set(func(c *config.Settings) { c.MuxTag = n })
	}
	tag := func(want string) {
		t.Helper()
		if c, _ := config.Load(); c.MuxTag != want {
			t.Errorf("the tag is %q, want %q", c.MuxTag, want)
		}
	}
	change("x")
	if !s.auto(pc, appsync.Never) || !s.auto(phone, 0) {
		t.Fatal("no sync")
	}
	s.want(phone, "1")
	s.wantFile(list("a"), "x\n")
	s.wantFile(config.SessionPath(), "")
	tag("x")
	if n := len(s.bundle().Sessions); n != 0 {
		t.Errorf("sent %d session(s)", n)
	}

	// The phone's user leaves some out.
	s.byHand(phone, func(o *appsync.Options) { o.IncludeSettings, o.IncludeLists = false, false })
	if left := appsync.Left(); len(left) != 2 || left[0] != appsync.KindSettings || left[1] != appsync.KindList {
		t.Errorf("left out %v", left)
	}
	change("xx")
	s.auto(pc, appsync.Never)
	s.auto(phone, 0)
	s.want(phone, "1 2")
	s.wantFile(list("a"), "x\n")
	tag("x")
	s.write(list("a"), "phone\n")
	if s.auto(phone, appsync.Never) {
		t.Error("a list that is left out had the phone sync")
	}
	if left := appsync.Left(); len(left) != 2 {
		t.Errorf("after one by itself, left out %v", left)
	}
	s.byHand(phone, noWatched)
	change("xxx")
	s.auto(pc, appsync.Never)
	s.auto(phone, 0)
	s.want(phone, "1 2")
	tag("xxx")
	s.byHand(phone)
	s.want(phone, "1 2 3")

	// Something that was watched is reason enough.
	s.saw(phone, 4, 24)
	if !s.auto(phone, appsync.Never) || !s.auto(pc, 0) {
		t.Error("what was watched isn't synced alone")
	}
	s.want(pc, "1 2 3 4")
}

func TestWhatCameFromOtherDevices(t *testing.T) {
	item := func(k appsync.ItemKind, a appsync.ActionKind) appsync.PlanItem {
		return appsync.PlanItem{Kind: k, Action: a}
	}
	for want, items := range map[string][]appsync.PlanItem{
		"":                    {item(appsync.KindList, appsync.ActionPush), item(appsync.KindSettings, appsync.ActionSame), item(appsync.KindList, appsync.ActionDeleteRemote)},
		"o que você assistiu": {item(appsync.KindWatched, appsync.ActionMerge), item(appsync.KindStats, appsync.ActionMerge)}, // the numbers aren't told
		"2 lista(s) e configurações": {item(appsync.KindSettings, appsync.ActionPull), item(appsync.KindList, appsync.ActionPull),
			item(appsync.KindList, appsync.ActionDeleteLocal), item(appsync.KindSession, appsync.ActionPull)},
		"o que você assistiu, 1 lista(s) e configurações": {item(appsync.KindSettings, appsync.ActionMerge), item(appsync.KindList, appsync.ActionMerge), item(appsync.KindWatched, appsync.ActionPull)},
	} {
		if got := (appsync.Report{Pulled: true, Items: items}).Brought(); got != want {
			t.Errorf("says %q, want %q", got, want)
		}
		if got := (appsync.Report{Items: items}).Brought(); got != "" {
			t.Errorf("nothing changed here, but it says %q", got)
		}
	}
}

// Changes wait until they are left alone for a minute, or for 15 minutes.
func TestWhenAnOpenAniCLISyncs(t *testing.T) {
	s := &synced{t: t, folder: t.TempDir(), at: time.Now()}
	pc, phone := s.ready(), s.ready()
	synctest.Test(t, func(t *testing.T) {
		s.t = t
		time.Sleep(time.Until(time.Now().Truncate(time.Second).Add(time.Hour))) // the bubble's clock starts in 2000
		for _, dev := range []string{pc, phone} {
			s.byHand(dev)
		}
		var on appsync.Auto
		look := func(back bool) bool {
			t.Helper()
			s.on(phone)
			rep, err := on.Look(t.Context(), back)
			if err != nil {
				t.Fatal(err)
			}
			return rep != nil
		}
		time.Sleep(20 * time.Second)
		if look(false) {
			t.Error("synced as it opened, right after a sync")
		}
		s.write(list("a"), "x\n")
		time.Sleep(time.Minute)
		if look(false) {
			t.Error("synced a change at the first look")
		}
		time.Sleep(time.Minute)
		if !look(false) || look(false) {
			t.Error("a change that was left alone is to be synced once")
		}
		s.auto(pc, 0)
		s.wantFile(list("a"), "x\n")

		s.write(list("a"), "from the PC\n")
		s.auto(pc, appsync.Never)
		time.Sleep(9 * time.Minute)
		if look(false) || look(true) {
			t.Error("asked for what others changed too soon")
		}
		time.Sleep(2 * time.Minute)
		if look(false) || !look(true) {
			t.Error("someone is back after a while: others may have changed something")
		}
		s.wantFile(list("a"), "from the PC\n")

		n := 0
		for text := "y"; ; text += "y" { // it never stops changing
			s.on(phone)
			s.write(list("a"), text+"\n")
			if look(false) {
				break
			}
			if n++; n > 30 {
				t.Fatal("what keeps changing is never synced")
			}
			time.Sleep(time.Minute)
		}
		if n != 15 {
			t.Errorf("what keeps changing was synced after %d minutes", n)
		}
	})
}

// As aniCLI opens, it syncs even if nothing was changed here.
func TestOpeningSyncs(t *testing.T) {
	s := &synced{t: t, folder: t.TempDir(), at: time.Now()}
	pc, phone := s.ready(), s.ready()
	s.on(pc)
	s.write(list("a"), "x\n")
	s.auto(pc, appsync.Never)
	s.on(phone)
	old := func(d time.Duration) { // the last sync was d ago
		raw, err := os.ReadFile(config.SyncStatePath())
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for l := range strings.Lines(string(raw)) {
			if strings.Contains(l, `"last_sync_at"`) {
				l = `  "last_sync_at": "` + time.Now().Add(-d).UTC().Format(time.RFC3339) + "\",\n"
			}
			out = append(out, l)
		}
		s.write(config.SyncStatePath(), strings.Join(out, ""))
	}
	old(2 * time.Minute)
	if rep, err := new(appsync.Auto).Look(t.Context(), false); err != nil || rep == nil || rep.Brought() != "1 lista(s)" {
		t.Errorf("synced %+v, %v", rep, err)
	}
	s.wantFile(list("a"), "x\n")
}

// After a failure it waits longer each time, and says so.
func TestAutomaticSyncThatFails(t *testing.T) {
	s := &synced{t: t, folder: t.TempDir(), at: time.Now()}
	dev := s.ready()
	good, err := os.ReadFile(s.bundlePath())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.bundlePath(), []byte("Salted__ not a bundle at all"), 0o600); err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		s.t = t
		s.on(dev)
		s.set(func(c *config.Settings) { c.MuxTag = "x" })
		var on appsync.Auto
		var tries []int
		start := time.Now()
		for range 100 {
			if _, err := on.Look(t.Context(), true); err != nil {
				tries = append(tries, int(time.Since(start).Minutes()))
				if !on.Failing() {
					t.Error("it doesn't say that it failed")
				}
			}
			time.Sleep(time.Minute)
		}
		if len(tries) != 5 || tries[1] != 5 || tries[2] != 15 || tries[3] != 35 || tries[4] != 75 {
			t.Errorf("tried after %v minutes", tries)
		}
		if on.Failing() {
			t.Error("a failure 25 minutes ago still counts")
		}
		if err := os.WriteFile(s.bundlePath(), good, 0o600); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Hour)
		if rep, err := on.Look(t.Context(), false); err != nil || rep == nil || !rep.Pushed || on.Failing() {
			t.Errorf("it doesn't recover: %+v, %v", rep, err)
		}
	})
}

// remote counts what is asked of it, and may be meddled with.
type remote struct {
	appsync.RemoteBackend
	read, written int
	afterRead     func()
	stat          func(appsync.RemoteStat) appsync.RemoteStat
}

func (r *remote) Stat(ctx context.Context, target string) (appsync.RemoteStat, error) {
	st, err := r.RemoteBackend.Stat(ctx, target)
	if r.stat != nil && err == nil {
		st = r.stat(st)
	}
	return st, err
}

func (r *remote) Download(ctx context.Context, target string) ([]byte, error) {
	r.read++
	raw, err := r.RemoteBackend.Download(ctx, target)
	if r.afterRead != nil {
		r.afterRead()
	}
	return raw, err
}

func (r *remote) Upload(ctx context.Context, target string, data []byte) error {
	r.written++
	return r.RemoteBackend.Upload(ctx, target, data)
}

// counted has a sync go through r.
func counted(r *remote) func(*appsync.Options) {
	r.RemoteBackend = appsync.NewRcloneBackend(config.DefaultSettings(), "", nil, "")
	return func(o *appsync.Options) { o.Backend = r }
}

// What the remote has is read once, until someone writes there. It is kept
// encrypted.
func TestTheRemoteIsReadOnce(t *testing.T) {
	s := &synced{t: t, folder: t.TempDir(), at: time.Now()}
	pc, phone := s.ready(), s.ready()
	r := &remote{}
	want := func(what string, read, written int) {
		t.Helper()
		if r.read != read || r.written != written {
			t.Errorf("%s: read %d times and wrote %d, want %d and %d", what, r.read, r.written, read, written)
		}
		r.read, r.written = 0, 0
	}
	s.on(phone)
	s.write(list("other"), "x\n")
	s.byHand(phone)
	s.on(pc)
	s.write(list("secret"), "x\n")
	s.byHand(pc, counted(r))
	want("the phone wrote", 1, 1)
	s.on(pc)
	s.write(list("secret"), "y\n")
	s.byHand(pc, counted(r))
	want("nobody else wrote", 0, 1)
	s.byHand(pc, counted(r))
	want("nothing changed", 0, 0)
	s.byHand(phone, counted(r))
	want("the PC wrote", 1, 0)
	s.wantFile(list("secret"), "y\n")
	s.byHand(phone, counted(r))
	want("nothing changed since", 0, 0)
	if raw, err := os.ReadFile(config.SyncBundlePath()); err != nil || strings.Contains(string(raw), "secret") {
		t.Errorf("kept %d bytes, %v", len(raw), err)
	}
	r.stat = func(st appsync.RemoteStat) appsync.RemoteStat { st.MD5 = ""; return st }
	s.byHand(phone, counted(r))
	want("a remote without MD5", 1, 0)
}

// Two devices that sync at the same time lose nothing.
func TestTwoDevicesSyncAtOnce(t *testing.T) {
	s := &synced{t: t, folder: t.TempDir(), at: time.Now()}
	pc, phone := s.ready(), s.ready()
	for _, dev := range []string{pc, phone} {
		s.byHand(dev)
	}
	s.on(phone)
	s.write(list("a"), "from the phone\n")
	s.on(pc)
	s.write(list("b"), "from the PC\n")
	if err := os.Remove(config.SyncBundlePath()); err != nil {
		t.Fatal(err)
	}
	r := &remote{}
	r.afterRead = func() { // the phone's sync comes in between
		r.afterRead = nil
		raw, err := os.ReadFile(s.bundlePath())
		if err != nil {
			t.Fatal(err)
		}
		b, err := appsync.DecodeBundle(raw, watchPass)
		if err != nil {
			t.Fatal(err)
		}
		b.Lists["lists/a.txt"] = []byte("from the phone\n")
		if raw, err = appsync.EncodeBundle(b, watchPass); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(s.bundlePath(), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	s.byHand(pc, counted(r))
	if r.read != 2 || r.written != 1 {
		t.Errorf("read %d times and wrote %d", r.read, r.written)
	}
	s.wantFile(list("a"), "from the phone\n")
	s.wantFile(list("b"), "from the PC\n")
	got := s.bundle().Lists
	if string(got["lists/a.txt"]) != "from the phone\n" || string(got["lists/b.txt"]) != "from the PC\n" {
		t.Errorf("the remote has %q", got)
	}

	// A remote that gives another date each time doesn't keep it from syncing.
	s.write(list("b"), "again\n")
	if err := os.Remove(config.SyncBundlePath()); err != nil {
		t.Fatal(err)
	}
	n := 0
	r = &remote{stat: func(st appsync.RemoteStat) appsync.RemoteStat {
		n++
		return appsync.RemoteStat{Size: st.Size, ModTime: st.ModTime.Add(time.Duration(n) * time.Second)}
	}}
	s.byHand(pc, counted(r))
	if got := s.bundle().Lists; string(got["lists/b.txt"]) != "again\n" {
		t.Errorf("the remote has %q", got)
	}
}

// What is changed here while the remote answers isn't lost.
func TestChangesDuringASync(t *testing.T) {
	s := &synced{t: t, folder: t.TempDir(), at: time.Now()}
	pc, phone := s.ready(), s.ready()
	s.on(phone)
	s.set(func(c *config.Settings) { c.NyaaFilter = "2" })
	s.byHand(phone)
	r := &remote{afterRead: func() { s.set(func(c *config.Settings) { c.MuxTag, c.PlayerPort = "meanwhile", 4321 }) }}
	s.byHand(pc, counted(r))
	if c, _ := config.Load(); c.MuxTag != "meanwhile" || c.PlayerPort != 4321 || c.NyaaFilter != "2" {
		t.Errorf("the PC has tag %q, port %d and filter %q", c.MuxTag, c.PlayerPort, c.NyaaFilter)
	}
	s.byHand(phone)
	if c, _ := config.Load(); c.MuxTag != "meanwhile" {
		t.Errorf("the phone has tag %q", c.MuxTag)
	}
}

// Nor is what is changed while the remote is asked again before writing there.
func TestChangesRightBeforeASyncWrites(t *testing.T) {
	s := &synced{t: t, folder: t.TempDir(), at: time.Now()}
	pc, phone := s.ready(), s.ready()
	for _, dev := range []string{pc, phone} {
		s.byHand(dev)
	}
	s.on(phone)
	s.write(list("a"), "from the phone\n")
	s.set(func(c *config.Settings) { c.NyaaFilter = "2" })
	s.byHand(phone)
	s.on(pc)
	s.write(list("b"), "from the PC\n")
	asked := 0
	r := &remote{stat: func(st appsync.RemoteStat) appsync.RemoteStat {
		if asked++; asked == 2 {
			s.write(list("a"), "meanwhile\n")
			s.set(func(c *config.Settings) { c.MuxTag, c.PlayerPort = "meanwhile", 4321 })
		}
		return st
	}}
	s.byHand(pc, counted(r))
	if raw, _ := os.ReadFile(list("a")); asked < 2 || !strings.Contains(string(raw), "meanwhile") || !strings.Contains(string(raw), "from the phone") {
		t.Errorf("asked %d times; the list has %q", asked, raw)
	}
	if c, _ := config.Load(); c.MuxTag != "meanwhile" || c.PlayerPort != 4321 || c.NyaaFilter != "2" {
		t.Errorf("the PC has tag %q, port %d and filter %q", c.MuxTag, c.PlayerPort, c.NyaaFilter)
	}
	s.byHand(phone)
	if raw, _ := os.ReadFile(list("a")); !strings.Contains(string(raw), "meanwhile") {
		t.Errorf("the phone's list has %q", raw)
	}
}

// What can't be read isn't taken for deleted: that would delete it on every
// device.
func TestUnreadableIsNotDeleted(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads everything")
	}
	s := &synced{t: t, folder: t.TempDir(), at: time.Now()}
	dev := s.ready()
	s.write(list("a"), "x\n")
	s.write(config.SessionPath(), `{"access_token":"x"}`)
	s.byHand(dev)
	for _, p := range []string{config.ListsDir(), list("a"), config.SessionPath()} {
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, 0); err != nil {
			t.Fatal(err)
		}
		if _, err := s.run(dev, appsync.ModeMerge); err == nil {
			t.Errorf("%s: synced without it", filepath.Base(p))
		}
		if err := os.Chmod(p, fi.Mode()); err != nil {
			t.Fatal(err)
		}
		if b := s.bundle(); len(b.Lists) != 1 || len(b.Sessions) != 1 {
			t.Errorf("%s: %d list(s) and %d session(s) are left", filepath.Base(p), len(b.Lists), len(b.Sessions))
		}
	}
}

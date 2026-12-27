package archive_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/traffic"
	"anicli-tui/internal/transfer"
)

// move moves target to remote i.
func (s spread) move(ctx context.Context, target string, i int, change func(*archive.MoveOptions)) error {
	opts := archive.MoveOptions{DeleteOptions: archive.DeleteOptions{RcloneBin: s.opts.RcloneBin}, To: s.remotes[i]}
	if change != nil {
		change(&opts)
	}
	return archive.Move(ctx, target, opts)
}

func (s spread) mustMove(target string, i int) {
	s.t.Helper()
	if err := s.move(s.t.Context(), target, i, nil); err != nil {
		s.t.Fatal(err)
	}
}

func TestMoveContainer(t *testing.T) {
	s := newAccounts(t, 3)
	s.upload(map[string]string{"ep1.mkv": "one"}, archive.IfExistsAdd)
	s.on(1).upload(map[string]string{"ep2.mkv": "two"}, archive.IfExistsAdd)
	s.on(2).upload(map[string]string{"ep3.mkv": "three"}, archive.IfExistsAdd)
	s.put(0, "Letra S/Showa.tar.enc", "other")
	found, size := s.find(s.at(0, "Letra S/Show.tar.enc"))[0], int64(0)
	for _, f := range found.Files()[:2] {
		size += f.Size
	}
	if g, err := found.To(s.remotes[2]); err != nil || g.Files != 2 || g.Bytes != size || g.Room != size || !slices.Equal(g.From, s.remotes[:2]) {
		t.Fatalf("goes: %+v, %v", g, err)
	}

	log, tr := s.calls(""), transfer.NewTracker("", nil)
	// As the browser would ask for it, or by a path kept from before.
	err := s.move(t.Context(), s.at(1, "Letra S/Show.tar.enc"), 2, func(o *archive.MoveOptions) {
		o.Tracker, o.RcloneFlags = tr, []string{"--drive-use-trash=false", "--drive-chunk-size", "16M"}
	})
	if err != nil {
		t.Fatal(err)
	}
	s.want("1:Letra S/Showa.tar.enc", "3:Letra S/Show.part2.tar.enc", "3:Letra S/Show.part3.tar.enc", "3:Letra S/Show.tar.enc")
	if w := tr.Snapshot().Work; w.Moved.Bytes != size || w.Sent.Bytes+w.Received.Bytes != 0 {
		t.Errorf("counted as %+v, not as %d bytes moved", w, size)
	}
	all := map[string]string{"ep1.mkv": "one", "ep2.mkv": "two", "ep3.mkv": "three"}
	if got := s.restored(s.at(2, "Letra S/Show.tar.enc")); !sameTree(got, all) {
		t.Errorf("restored %q", got)
	}

	// One file at a time, and the original after its copy, to the trash.
	var did []string
	for _, c := range log() {
		did = append(did, strings.Fields(c)[0])
		switch {
		case strings.HasPrefix(c, "deletefile") && !strings.HasSuffix(c, "--drive-use-trash=true"):
			t.Errorf("not to the trash: %s", c)
		case strings.HasPrefix(c, "copyto") && (!strings.Contains(c, "--immutable") || strings.Contains(c, "64M --drive-chunk-size") || !strings.HasSuffix(c, "--server-side-across-configs=false")):
			t.Errorf("copied with %s", c)
		}
	}
	if !slices.Equal(did, []string{"copyto", "deletefile", "copyto", "deletefile"}) {
		t.Errorf("did %q", did)
	}
	snap := tr.Snapshot()
	if snap.Stage != transfer.StageDone || snap.DoneFiles != 2 || snap.TotalFiles != 2 || snap.DoneBytes != size || snap.TotalBytes != snap.DoneBytes || !strings.Contains(snap.Message, s.remotes[2]) {
		t.Errorf("told %+v", snap)
	}

	// There is nothing left to do.
	if err := s.move(t.Context(), s.at(0, "Letra S/Show.tar.enc"), 2, func(o *archive.MoveOptions) { o.Tracker = tr }); err != nil || !strings.Contains(tr.Snapshot().Message, "is already on") {
		t.Errorf("again: %v, %s", err, tr.Snapshot().Message)
	}

	s.calls("")
	log = s.calls("")
	if err := s.move(t.Context(), s.at(0, "Letra S/Showa.tar.enc"), 1, func(o *archive.MoveOptions) { o.Forever = true }); err != nil {
		t.Fatal(err)
	}
	if c := log(); len(c) != 2 || !strings.HasSuffix(c[1], "--drive-use-trash=false") {
		t.Errorf("not for good: %q", c)
	}
}

// Wherever a move stops, all of the container is there and opens, and the
// next one goes on.
func TestMoveThatStops(t *testing.T) {
	made := newAccounts(t, 1)
	all := map[string]string{"ep1.mkv": "one", "ep2.mkv": "two"}
	made.upload(map[string]string{"ep1.mkv": "one"}, archive.IfExistsAdd)
	made.upload(all, archive.IfExistsAdd)
	for at := range 4 { // two files, copied and deleted
		s := newAccounts(t, 2)
		if err := os.CopyFS(s.dirs[0], os.DirFS(made.dirs[0])); err != nil {
			t.Fatal(err)
		}
		count := filepath.Join(t.TempDir(), "n")
		fails := fakeRclone(t, fmt.Sprintf(`case "$1" in copyto|deletefile)
n=$(cat '%[1]s' 2>/dev/null || echo 0); echo $((n+1)) > '%[1]s'
[ $n = %[2]d ] || exec rclone "$@"
[ $1 = copyto ] && echo '{"level":"error","msg":"Attempt 1/1 failed"}
{"level":"notice","msg":"Failed to copyto: the network dropped"}' >&2 || echo '2026/12/22 09:10:11 NOTICE: Failed to deletefile: the network dropped' >&2
exit 1;;
esac`, count, at))
		old, tr := s.at(0, "Letra S/Show.tar.enc"), transfer.NewTracker("", nil)
		err := s.move(t.Context(), old, 1, func(o *archive.MoveOptions) { o.RcloneBin, o.Tracker = fails, tr })
		if err == nil || !strings.Contains(err.Error(), "the network dropped") || strings.Contains(err.Error(), "Failed") || tr.Snapshot().Stage != transfer.StageError {
			t.Errorf("stop %d: %v, %s", at, err, tr.Snapshot().Stage)
		}
		if got := s.restored(old); !sameTree(got, all) {
			t.Errorf("stop %d: restored %q", at, got)
		}
		s.mustMove(old, 1)
		s.want("2:Letra S/Show.part2.tar.enc", "2:Letra S/Show.tar.enc")
		if got := s.restored(old); !sameTree(got, all) {
			t.Errorf("stop %d, then moved: restored %q", at, got)
		}
	}
}

func TestMoveFolder(t *testing.T) {
	s := newAccounts(t, 2)
	s.upload(map[string]string{"ep1.mkv": "one"}, archive.IfExistsAdd)
	s.put(1, "Letra S/Other.tar.enc", "x")
	s.put(0, "Letra S/Loose/video.mkv", "v")
	s.put(0, "Letra S/note.txt", "n")
	s.put(0, "Letra T/T.tar.enc", "t")
	if err := os.MkdirAll(filepath.Join(s.dirs[0], "Letra S", "empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	s.mustMove(s.at(0, "Letra S"), 1)
	s.want("1:Letra T/T.tar.enc", "2:Letra S/Loose/video.mkv", "2:Letra S/Other.tar.enc", "2:Letra S/Show.tar.enc", "2:Letra S/note.txt")
	if _, err := os.Stat(filepath.Join(s.dirs[0], "Letra S")); !os.IsNotExist(err) {
		t.Errorf("the empty folder is still there: %v", err)
	}

	// What aniCLI keeps for itself isn't of the backup.
	s.put(1, "Letra S/.anicli-tmp/x", "x")
	s.mustMove(s.at(1, "Letra S"), 0)
	s.want("1:Letra S/Loose/video.mkv", "1:Letra S/Other.tar.enc", "1:Letra S/Show.tar.enc", "1:Letra S/note.txt", "1:Letra T/T.tar.enc", "2:Letra S/.anicli-tmp/x")
}

// On the same remote of rclone a file only changes its folder.
func TestMoveInPlace(t *testing.T) {
	s := newSpread(t, 2)
	s.upload(map[string]string{"ep1.mkv": "one"}, archive.IfExistsAdd)
	log := s.calls(`[ "$1" = about ] && { echo '{"free": 0}'; exit; }`) // it takes no room
	s.mustMove(s.at(0, "Letra S/Show.tar.enc"), 1)
	s.want("2:Letra S/Show.tar.enc")
	if c := log(); len(c) != 1 || !strings.HasPrefix(c[0], "moveto") {
		t.Errorf("did %q", c)
	}
}

func TestMoveRefuses(t *testing.T) {
	s := newAccounts(t, 3)
	s.upload(map[string]string{"ep1.mkv": "one"}, archive.IfExistsAdd)
	s.put(1, "Letra S/Two.tar.enc", "a")
	s.put(2, "Letra S/Two.tar.enc", "bb")
	show, two := s.at(0, "Letra S/Show.tar.enc"), s.at(1, "Letra S/Two.tar.enc")
	was := []string{"1:Letra S/Show.tar.enc", "2:Letra S/Two.tar.enc", "3:Letra S/Two.tar.enc"}
	about := func(json string) string { return `[ "$1" = about ] && { echo '` + json + `'; exit; }` }
	for name, c := range map[string]struct {
		target, script, want string
		to                   int
		change               func(*archive.MoveOptions)
	}{
		"another file there":     {two, "", "there are two files Two.tar.enc", 2, nil},
		"two for one place":      {two, "", "there are two files Two.tar.enc", 0, nil},
		"in a folder too":        {s.at(0, "Letra S"), "", "there are two files Two.tar.enc", 2, nil},
		"nowhere":                {s.at(0, "Letra S/Nothing.tar.enc"), "", "isn't there any more", 1, nil},
		"the backup's folder":    {s.remotes[0], "", "it is the folder of the backup", 1, nil},
		"what the program needs": {s.at(0, "Letra S"), "", "it is the folder of the backup", 1, func(o *archive.MoveOptions) { o.Keep = []string{s.at(0, "Letra S/sync")} }},
		"outside the backup":     {"account1:outside/X.tar.enc", "", "isn't on any", 1, nil},
		"to another remote":      {show, "", "isn't one of the backup's remotes", 1, func(o *archive.MoveOptions) { o.To = "account9:" }},
		"no room":                {show, about(`{"free": 10, "total": 1000}`), "it doesn't fit on account2:", 1, nil},
		"over its limit":         {show, about(`{"free": -10, "total": 1000, "used": 1010}`), "over its limit", 1, nil},
		"a remote is out":        {show, `case "$all" in lsjson*account3*) echo "token expired" >&2; exit 1;; esac`, "without seeing all the remotes", 1, nil},
	} {
		s.opts.RcloneBin = ""
		if c.script != "" {
			s.opts.RcloneBin = fakeRclone(t, c.script)
		}
		if err := s.move(t.Context(), c.target, c.to, c.change); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
		s.want(was...)
	}
}

// The original only goes if its copy is there and it is what was copied.
func TestMoveChecksTheCopy(t *testing.T) {
	s := newAccounts(t, 2)
	s.upload(map[string]string{"ep1.mkv": "one"}, archive.IfExistsAdd)
	show, file := s.at(0, "Letra S/Show.tar.enc"), filepath.Join(s.dirs[0], "Letra S", "Show.tar.enc")
	for name, c := range map[string]struct{ script, want string }{
		"never got there": {`[ "$1" = copyto ] && exit 0`, "couldn't check the copy"},
		"got there short": {`[ "$1" = copyto ] && { mkdir -p "` + s.dirs[1] + `/Letra S"; echo x > "` + s.dirs[1] + `/Letra S/Show.tar.enc"; exit 0; }`, "so the original stayed"},
		"replaced":        {`[ "$1" = copyto ] && { rclone "$@"; echo more >> "` + file + `"; exit 0; }`, "changed while it was being copied"},
	} {
		s.opts.RcloneBin = fakeRclone(t, c.script)
		if err := s.move(t.Context(), show, 1, nil); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
		if name == "got there short" {
			s.want("1:Letra S/Show.tar.enc", "2:Letra S/Show.tar.enc")
			_ = os.Remove(filepath.Join(s.dirs[1], "Letra S", "Show.tar.enc"))
		}
		s.want("1:Letra S/Show.tar.enc") // an old copy would be read instead of what replaced it
	}
}

// A copy is told from another file with its name by the date or, where that
// isn't kept, by what is in it.
func TestMoveKnowsItsCopies(t *testing.T) {
	s := newAccounts(t, 3)
	s.upload(map[string]string{"ep1.mkv": "one"}, archive.IfExistsAdd)
	const rel = "Letra S/Show.tar.enc"
	show := s.at(0, rel)
	raw, err := os.ReadFile(filepath.Join(s.dirs[0], rel))
	if err != nil {
		t.Fatal(err)
	}
	put := func(i int, data []byte, days int) {
		t.Helper()
		s.put(i, rel, string(data))
		at := time.Now().AddDate(0, 0, -days)
		if err := os.Chtimes(filepath.Join(s.dirs[i], rel), at, at); err != nil {
			t.Fatal(err)
		}
	}
	for _, at := range []int{9, len(raw) - 1} { // in the salt, and at the end
		other := slices.Clone(raw)
		other[at] ^= 1
		put(1, other, 2)
		if err := s.move(t.Context(), show, 1, nil); err == nil || !strings.Contains(err.Error(), "there are two files Show.tar.enc") {
			t.Errorf("another of its size, byte %d: %v", at, err)
		}
		s.want("1:"+rel, "2:"+rel)
	}

	put(1, raw, 2)
	if g, err := s.find(show)[0].To(s.remotes[1]); err != nil || g.Files != 1 || g.Bytes != 0 || g.Room != 0 || len(g.From) != 1 {
		t.Errorf("goes: %+v, %v", g, err)
	}
	log := s.calls("")
	s.mustMove(show, 1)
	s.want("2:" + rel)
	if c := log(); len(c) != 1 || !strings.HasPrefix(c[0], "deletefile account1:") {
		t.Errorf("did %q", c)
	}

	// The same on two remotes, to a third one.
	put(0, raw, 5)
	s.mustMove(show, 2)
	s.want("3:" + rel)
	if got := s.restored(show); !sameTree(got, map[string]string{"ep1.mkv": "one"}) {
		t.Errorf("restored %q", got)
	}
}

// While it goes, nobody else can rename it. From elsewhere, it is told.
func TestMoveOfWhatIsRenamed(t *testing.T) {
	s := newAccounts(t, 2)
	s.put(0, "Letra S/Show.tar.enc", "one")
	show, now := s.at(0, "Letra S/Show.tar.enc"), s.at(0, "Letra S/New.tar.enc")
	unlock, _ := archive.TryLockContainer(show)
	if err := archive.RenameRemote(t.Context(), show, now, "", nil); err == nil || !strings.Contains(err.Error(), "Show.tar.enc is being sent or moved now") {
		t.Errorf("renamed: %v", err)
	}
	s.want("1:Letra S/Show.tar.enc")
	unlock()

	s.opts.RcloneBin = fakeRclone(t, `[ "$1" = copyto ] && { rclone "$@"; mv '`+s.dirs[0]+`/Letra S/Show.tar.enc' '`+s.dirs[0]+`/Letra S/New.tar.enc'; exit 0; }`)
	tr := transfer.NewTracker("", nil)
	if err := s.move(t.Context(), show, 1, func(o *archive.MoveOptions) { o.Tracker = tr }); err != nil {
		t.Fatal(err)
	}
	s.want("1:Letra S/New.tar.enc", "2:Letra S/Show.tar.enc")
	if w := tr.Snapshot().Warnings; len(w) != 1 || !strings.Contains(w[0], "left account1:account1 while it was being copied") {
		t.Errorf("told %q", w)
	}
	if err := archive.RenameRemote(t.Context(), s.at(1, "Letra S/Show.tar.enc"), s.at(1, "Letra S/Other.tar.enc"), "", nil); err != nil {
		t.Errorf("still locked: %v", err)
	}
}

// Of the accounts the parts are on, the other may see only one.
func TestMoveByGoogleFromTwo(t *testing.T) {
	s := newAccounts(t, 3)
	s.put(0, "Letra S/Show.tar.enc", "one")
	s.put(1, "Letra S/Show.part2.tar.enc", "two")
	s.put(0, "Letra S/Show.part3.tar.enc", "three")
	s.rename("", "gd5", "gd6", "gd7")
	log := s.calls(`case "$all" in
config*) echo 'type = drive'; exit;;
copyto*) sleep 0.2;; # so that each is told
esac
case "$all" in
copyto*gd5:*--server-side-across-configs) echo '{"level":"notice","msg":"Failed to copyto: googleapi: Error 404: File not found: abc., notFound"}' >&2; exit 1;;
esac`)
	var (
		mu   sync.Mutex
		said []string
	)
	tr := transfer.NewTracker("", func(s transfer.Snapshot) {
		mu.Lock()
		defer mu.Unlock()
		if n := len(said); s.Activity != "" && (n == 0 || said[n-1] != s.Activity) {
			said = append(said, s.Activity)
		}
	})
	if err := s.move(t.Context(), "gd5:Letra S/Show.tar.enc", 2, func(o *archive.MoveOptions) { o.Tracker = tr }); err != nil {
		t.Fatal(err)
	}
	s.want("3:Letra S/Show.part2.tar.enc", "3:Letra S/Show.part3.tar.enc", "3:Letra S/Show.tar.enc")
	var how []string
	for _, c := range log() {
		if w := strings.Fields(c); w[0] == "copyto" {
			how = append(how, w[1][:3]+strings.TrimPrefix(w[len(w)-1], "--server-side-across-configs"))
		}
	}
	slices.Sort(how)
	if want := []string{"gd5", "gd5=false", "gd5=false", "gd6"}; !slices.Equal(how, want) {
		t.Errorf("copied %q, want %q", how, want)
	}
	mu.Lock()
	defer mu.Unlock()
	const direct, through = "Google is copying from one account to the other, without passing through here", "Passing through here: gd7 can't see the backup folder of gd5"
	if !slices.Equal(said, []string{direct, through, direct, through}) {
		t.Errorf("told %q", said)
	}
}

// What rclone says is told while it waits, and why Google didn't copy by
// itself until the end.
func TestMoveTellsWhatRcloneSays(t *testing.T) {
	s := newAccounts(t, 2)
	s.put(0, "Letra S/Show.tar.enc", "0123456789")
	s.rename("", "gd3", "gd4") // what kind the others are is known by now
	stop := t.TempDir()
	step := func(n int) string { // says it is there, and waits to go on
		return fmt.Sprintf("touch '%[1]s/at%[2]d'; while [ ! -e '%[1]s/go%[2]d' ]; do sleep 0.05; done\n", stop, n)
	}
	s.opts.RcloneBin = fakeRclone(t, `case "$all" in
config*) echo 'type = drive'; exit;;
copyto*--server-side-across-configs) sleep 0.2; echo '{"level":"notice","msg":"Failed to copyto: googleapi: Error 403: Cannot copy., cannotCopyFile"}' >&2; exit 1;;
copyto*) echo '{"level":"notice","msg":"Too many requests. Trying again in 300 seconds."}' >&2
`+step(1)+`echo '{"level":"notice","stats":{"bytes":4}}' >&2
`+step(2)+`echo '{"level":"notice","stats":{"bytes":10}}
{"level":"notice","msg":"Almost there."}' >&2;;
lsjson*gd4*) [ -e '`+stop+`/at2' ] && {
`+step(3)+`};;
esac`)
	var (
		mu   sync.Mutex
		said []string
	)
	tr, done := transfer.NewTracker("", func(s transfer.Snapshot) {
		mu.Lock()
		defer mu.Unlock()
		said = append(said, s.Activity)
	}), make(chan error, 1)
	go func() {
		done <- s.move(t.Context(), "gd3:Letra S/Show.tar.enc", 1, func(o *archive.MoveOptions) { o.Tracker = tr })
	}()
	const why = "Passing through here: Google didn't copy it directly (googleapi: Error 403: Cannot copy., cannotCopyFile)"
	for i, want := range []string{
		"rclone: Too many requests. Trying again in 300 seconds.",
		why, // goes on
		why, // is looked at
	} {
		waitFor(t, func() bool {
			_, err := os.Stat(filepath.Join(stop, fmt.Sprintf("at%d", i+1)))
			return err == nil && tr.Snapshot().Activity == want
		})
		if err := os.WriteFile(filepath.Join(stop, fmt.Sprintf("go%d", i+1)), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	s.want("2:Letra S/Show.tar.enc")
	if snap := tr.Snapshot(); snap.Activity != "" || len(snap.Warnings) != 0 {
		t.Errorf("in the end %+v", snap)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, a := range said {
		if strings.HasPrefix(a, "rclone: googleapi") { // it only tried
			t.Errorf("told as a failure: %q", a)
		}
	}
}

func TestMoveWaitsForAnUpload(t *testing.T) {
	s := newAccounts(t, 2)
	s.upload(map[string]string{"ep1.mkv": "one"}, archive.IfExistsAdd)
	show, tr := s.at(0, "Letra S/Show.tar.enc"), transfer.NewTracker("", nil)
	unlock, _ := archive.TryLockContainer(show)
	done := make(chan error, 1)
	go func() {
		done <- s.move(t.Context(), show, 1, func(o *archive.MoveOptions) { o.Tracker = tr })
	}()
	waitFor(t, func() bool { return strings.HasPrefix(tr.Snapshot().Message, "Waiting for another transfer of Show") })
	s.want("1:Letra S/Show.tar.enc")
	s.put(0, "Letra S/Show.part2.tar.enc", "that the upload put") // it goes too
	unlock()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	s.want("2:Letra S/Show.part2.tar.enc", "2:Letra S/Show.tar.enc")
	if unlock, free := archive.TryLockContainer(show); !free {
		t.Error("still locked")
	} else {
		unlock()
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); !cond(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("waited too long")
		}
	}
}

func TestMovePausesAndCancels(t *testing.T) {
	s := newAccounts(t, 2)
	const size = 24 << 20
	s.put(0, "Letra S/Show.tar.enc", strings.Repeat("x", size))
	show := s.at(0, "Letra S/Show.tar.enc")
	start := func() (*transfer.Tracker, context.CancelFunc, chan error) {
		ctx, cancel := context.WithCancel(t.Context())
		tr, done := transfer.NewTracker("", nil), make(chan error, 1)
		go func() {
			done <- s.move(ctx, show, 1, func(o *archive.MoveOptions) { o.Tracker, o.RcloneFlags = tr, []string{"--bwlimit", "8M"} })
		}()
		waitFor(t, func() bool { return tr.Snapshot().DoneBytes > 0 })
		return tr, cancel, done
	}

	// Cancelled while paused: rclone has to go on to stop.
	tr, cancel, done := start()
	tr.Pause()
	if unlock, free := archive.TryLockContainer(show); free {
		unlock()
		t.Error("an upload could start in the middle of it")
	}
	time.Sleep(1300 * time.Millisecond) // what it said just before, too
	at := tr.Snapshot().DoneBytes
	time.Sleep(1300 * time.Millisecond)
	if now := tr.Snapshot(); now.DoneBytes != at || at >= size || now.Stage != transfer.StagePaused {
		t.Errorf("paused at %d, then %d (%s)", at, now.DoneBytes, now.Stage)
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) || tr.Snapshot().Stage != transfer.StageCancelled {
			t.Errorf("cancelled: %v, %s", err, tr.Snapshot().Stage)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("doesn't stop")
	}
	s.want("1:Letra S/Show.tar.enc") // nothing half done is left there

	tr, _, done = start()
	tr.Pause()
	time.Sleep(500 * time.Millisecond)
	tr.Resume()
	if st := tr.Snapshot().Stage; st != transfer.StageMoving {
		t.Errorf("goes on as %q", st)
	}
	if err := <-done; err != nil || tr.Snapshot().DoneBytes != size {
		t.Errorf("resumed: %v, %d bytes", err, tr.Snapshot().DoneBytes)
	}
	s.want("2:Letra S/Show.tar.enc")
}

// A move stops for players that need the network, and says nothing of a pause.
func TestMoveStandsBack(t *testing.T) {
	s := newAccounts(t, 2)
	const size = 8 << 20
	s.put(0, "Letra S/Show.tar.enc", strings.Repeat("x", size))
	tr, done := transfer.NewTracker("", nil), make(chan error, 1)
	goOn := traffic.Force(true)
	go func() {
		done <- s.move(traffic.Transfer(t.Context()), s.at(0, "Letra S/Show.tar.enc"), 1, func(o *archive.MoveOptions) { o.Tracker, o.RcloneFlags = tr, []string{"--bwlimit", "8M"} })
	}()
	waitFor(t, func() bool { return tr.Snapshot().Stage == transfer.StageMoving })
	select {
	case err := <-done:
		t.Errorf("it ended while it was to stand back: %v", err)
	case <-time.After(3 * time.Second):
	}
	if now := tr.Snapshot(); now.DoneBytes > size/2 || now.Stage != transfer.StageMoving {
		t.Errorf("%d bytes were moved meanwhile (%s)", now.DoneBytes, now.Stage)
	}
	goOn()
	if err := <-done; err != nil {
		t.Error(err)
	}
	s.want("2:Letra S/Show.tar.enc")
}

// Between two accounts of Google Drive, Google may copy by itself, if one
// sees the files of the other.
func TestMoveByGoogle(t *testing.T) {
	for _, sees := range []bool{true, false} {
		s := newAccounts(t, 2)
		s.put(0, "Letra S/Show.tar.enc", "one")
		s.put(0, "Letra S/Show.part2.tar.enc", "two")
		// They are of Google Drive only when their configuration is asked for.
		drive := filepath.Join(t.TempDir(), "drive.conf")
		if err := os.WriteFile(drive, []byte("[gd1]\ntype = drive\n[gd2]\ntype = drive\n[vault]\ntype = crypt\nremote = gd2:x\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		s.rename("[vault]\ntype = alias\nremote = "+s.dirs[1]+"\n", "gd1", "gd2")
		says, script := "Google is copying from one account to the other, without passing through here", ""
		if !sees {
			says = "Passing through here: gd2 can't see the backup folder of gd1"
			script = `case "$all" in copyto*--server-side-across-configs) echo '{"level":"notice","msg":"Failed to copyto: googleapi: Error 404: File not found: abc., notFound"}' >&2; exit 1;; esac` + "\n"
		}
		stop := t.TempDir() // the first copy that works waits there, to be looked at
		script += fmt.Sprintf("[ $1 = copyto ] && { touch '%[1]s/at'; while [ ! -e '%[1]s/go' ]; do sleep 0.05; done; }\n", stop)
		log := s.calls(script + `[ "$1" = config ] && export RCLONE_CONFIG='` + drive + `'`)
		tr, done := transfer.NewTracker("", nil), make(chan error, 1)
		go func() {
			done <- s.move(t.Context(), "gd1:Letra S/Show.tar.enc", 1, func(o *archive.MoveOptions) { o.Tracker = tr })
		}()
		waitFor(t, func() bool { _, err := os.Stat(filepath.Join(stop, "at")); return err == nil })
		if snap := tr.Snapshot(); snap.Activity != says || snap.Stage != transfer.StageMoving {
			t.Errorf("sees %v: meanwhile %s, %q", sees, snap.Stage, snap.Activity)
		}
		if err := os.WriteFile(filepath.Join(stop, "go"), nil, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		s.want("2:Letra S/Show.part2.tar.enc", "2:Letra S/Show.tar.enc")
		var direct, through int
		for _, c := range log() {
			switch {
			case strings.HasSuffix(c, "--server-side-across-configs"):
				direct++
			case strings.HasSuffix(c, "--server-side-across-configs=false"):
				through++
			}
		}
		if want := map[bool][2]int{true: {2, 0}, false: {1, 2}}[sees]; [2]int{direct, through} != want { // refused once, it isn't asked again
			t.Errorf("sees %v: %d by Google and %d through here", sees, direct, through)
		}
		snap := tr.Snapshot()
		if snap.DoneBytes != 6 || snap.Activity != "" || !strings.Contains(snap.Message, "the originals are in the trash of gd1:") {
			t.Errorf("sees %v: told %+v", sees, snap)
		}

		// Under encryption, only through here: the passwords may differ.
		s.put(0, "Letra S/Other.tar.enc", "other")
		archive.SetBackupRemotes([]string{"gd1:", "vault:"})
		s.remotes[1] = "vault:"
		if err := s.move(t.Context(), "gd1:Letra S/Other.tar.enc", 1, nil); err != nil {
			t.Fatal(err)
		}
		if c := log(); strings.HasSuffix(c[len(c)-2], "--server-side-across-configs") || !strings.HasPrefix(c[len(c)-2], "copyto") {
			t.Errorf("copied with %s", c[len(c)-2])
		}
	}
}

func TestMoveSaysWhy(t *testing.T) {
	s := newAccounts(t, 2)
	s.put(0, "Letra S/Show.tar.enc", "one")
	for msg, want := range map[string]string{
		"googleapi: Error 403: User rate limit exceeded., userRateLimitExceeded":                           "750 GiB",
		"googleapi: Error 403: The user's Drive storage quota has been exceeded., storageQuotaExceeded":    "it doesn't fit on account2:",
		"googleapi: Error 403: The download quota for this file has been exceeded., downloadQuotaExceeded": "copy Show.tar.enc to account2:",
		"immutable file modified": "there already is another Show.tar.enc on account2:",
	} {
		s.opts.RcloneBin = fakeRclone(t, `[ "$1" = copyto ] && { cat >&2 <<'X'
{"level":"error","msg":"Attempt 1/1 failed with 1 errors and: `+msg+`"}
{"level":"notice","msg":"\nTransferred: 0 B\n","stats":{"bytes":1}}
{"level":"notice","msg":"Failed to copyto: `+msg+`"}
X
exit 1; }`)
		tr := transfer.NewTracker("", nil)
		err := s.move(t.Context(), s.at(0, "Letra S/Show.tar.enc"), 1, func(o *archive.MoveOptions) { o.Tracker = tr })
		if err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "Attempt") || strings.Contains(err.Error(), "Failed") {
			t.Errorf("%s:\n%v", msg, err)
		}
		if snap := tr.Snapshot(); snap.DoneBytes != 0 || snap.Files[0].Status != "error" {
			t.Errorf("%s: told %+v", msg, snap)
		}
	}
	s.want("1:Letra S/Show.tar.enc")
}

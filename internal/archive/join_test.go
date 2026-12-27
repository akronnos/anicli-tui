package archive_test

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/crypto"
	"anicli-tui/internal/transfer"
)

func (s spread) join(ctx context.Context, target string, change func(*archive.JoinOptions)) (*transfer.Tracker, error) {
	opts := archive.JoinOptions{
		DeleteOptions:  archive.DeleteOptions{RcloneBin: s.opts.RcloneBin},
		Password:       partsPass,
		DriveChunkSize: "8M",
		Tracker:        transfer.NewTracker("", nil),
	}
	if change != nil {
		change(&opts)
	}
	return opts.Tracker, archive.Join(ctx, target, opts)
}

func (s spread) mustJoin(target string, change func(*archive.JoinOptions)) *transfer.Tracker {
	s.t.Helper()
	tr, err := s.join(s.t.Context(), target, change)
	if err != nil {
		s.t.Fatal(err)
	}
	return tr
}

func (s spread) joins(target string) (archive.Going, error) {
	s.t.Helper()
	return archive.FindJoins(s.t.Context(), []string{target}, archive.DeleteOptions{RcloneBin: s.opts.RcloneBin})[0].Joined()
}

func (s spread) peek(target string) *archive.ArchiveIndex {
	s.t.Helper()
	idx, err := archive.Peek(s.t.Context(), target, archive.PeekOptions{Password: partsPass, RcloneBin: s.opts.RcloneBin})
	if err != nil {
		s.t.Fatal(err)
	}
	return idx
}

func (s spread) onDisk(i int, rel string) string {
	return filepath.Join(s.dirs[i], filepath.FromSlash(rel))
}

func (s spread) sizeOf(i int, rel string) int64 {
	s.t.Helper()
	st, err := os.Stat(s.onDisk(i, rel))
	if err != nil {
		s.t.Fatal(err)
	}
	return st.Size()
}

const showRel = "Letra S/Show.tar.enc"

// The newest copy of each file goes into the new one, with its date, and the
// folders too. The old files go once it took their place.
func TestJoin(t *testing.T) {
	s := newAccounts(t, 2)
	show, replaced := s.at(0, showRel), string(makePattern(3<<20, 1))
	writeContainer(t, s.onDisk(0, showRel), "S1/ep10.mkv", "ten", "S1/ep2.mkv", replaced, "S1/empty.txt", "", "Empty/", "")
	s.upload(map[string]string{"S1/ep2.mkv": replaced[1:], "S1/ep3.mkv": "three"}, archive.IfExistsAdd)
	s.on(1).upload(map[string]string{"S1/ep2.mkv": "two, at last", "OST/1.mp3": "music"}, archive.IfExistsAdd)
	s.want("1:Letra S/Show.part2.tar.enc", "1:"+showRel, "2:Letra S/Show.part3.tar.enc")
	total := s.sizeOf(0, showRel) + s.sizeOf(0, "Letra S/Show.part2.tar.enc") + s.sizeOf(1, "Letra S/Show.part3.tar.enc")
	if g, err := s.joins(show); err != nil || g.Files != 3 || g.Bytes != total || g.Room != total || !slices.Equal(g.From, s.remotes) {
		t.Errorf("takes %+v, %v", g, err)
	}

	log := s.calls("")
	// By a path from before, and the flags of the user don't change what goes to the trash.
	tr := s.mustJoin(s.at(1, showRel), func(o *archive.JoinOptions) { o.RcloneFlags = []string{"--drive-use-trash=false"} })
	s.want("1:" + showRel)
	if w := tr.Snapshot().Work; w.Moved.Bytes != s.sizeOf(0, showRel) || w.Sent.Bytes+w.Received.Bytes != 0 {
		t.Errorf("counted as %+v, not as %d bytes moved", w, s.sizeOf(0, showRel))
	}
	want := map[string]string{"S1/ep10.mkv": "ten", "S1/ep2.mkv": "two, at last", "S1/ep3.mkv": "three", "S1/empty.txt": "", "OST/1.mp3": "music"}
	if got := s.restored(show); !sameTree(got, want) {
		t.Errorf("restored %q", got)
	}
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir()) // read from the file itself
	idx := s.peek(show)
	var listed []string
	for _, e := range idx.Entries {
		listed = append(listed, strings.TrimPrefix(e.Path, "Show/"))
		if old := slices.Contains([]string{"Show/S1/ep10.mkv", "Show/S1/empty.txt", "Show/Empty"}, e.Path); old != e.ModTime.Equal(time.Unix(1700000000, 0)) {
			t.Errorf("%s is of %s", e.Path, e.ModTime)
		}
	}
	if want := []string{"Empty", "OST/1.mp3", "S1/empty.txt", "S1/ep2.mkv", "S1/ep3.mkv", "S1/ep10.mkv"}; !slices.Equal(listed, want) || !idx.EmbeddedIndex {
		t.Errorf("has %q, an index of its own: %v", listed, idx.EmbeddedIndex)
	}
	if n := s.sizeOf(0, showRel); n > 1<<20 {
		t.Errorf("takes %d bytes: the copies that were replaced are still in it", n)
	}

	did := log()
	short := func(c string) string { // without the folders
		f := strings.Split(strings.ReplaceAll(c, "Letra S/", ""), " ")
		for i := range f {
			f[i] = f[i][strings.LastIndex(f[i], "/")+1:]
		}
		return strings.Join(f, " ")
	}
	for i := range did {
		did[i] = short(did[i])
	}
	if len(did) == 5 {
		slices.Sort(did[1:3]) // at the same time
	}
	if want := []string{
		"moveto Show.tar.enc.juntando Show.part4.tar.enc --drive-use-trash=false --immutable",
		"deletefile Show.part2.tar.enc --drive-use-trash=false --drive-use-trash=true",
		"deletefile Show.part3.tar.enc --drive-use-trash=false --drive-use-trash=true",
		"deletefile Show.tar.enc --drive-use-trash=false --drive-use-trash=true",
		"moveto Show.part4.tar.enc Show.tar.enc --drive-use-trash=false --immutable",
	}; !slices.Equal(did, want) {
		t.Errorf("did %q", did)
	}
	snap := tr.Snapshot()
	if size := s.sizeOf(0, showRel); snap.Stage != transfer.StageDone || snap.DoneBytes != size || snap.TotalBytes != size || snap.DoneFiles != 6 || snap.Activity != "" || len(snap.Warnings) != 0 ||
		snap.Message != fmt.Sprintf("Show.tar.enc is now a single file, of %s, on %s", transfer.FormatBytes(size), s.remotes[0]) {
		t.Errorf("told %+v", snap)
	}

	// There is nothing left to do.
	log = s.calls("")
	if g, err := s.joins(show); err != nil || g.Files != 0 {
		t.Errorf("takes %+v, %v", g, err)
	}
	if tr := s.mustJoin(show, nil); tr.Snapshot().Message != "Show.tar.enc is a single file already" || tr.Snapshot().Stage != transfer.StageDone {
		t.Errorf("again: %+v", tr.Snapshot())
	}
	if did := log(); did[0] != "" {
		t.Errorf("did %q", did)
	}
}

// Wherever a join stops, all of the container is there, and the next one goes
// on from what was sent.
func TestJoinThatStops(t *testing.T) {
	archive.JoinsRetryAtOnce(t)
	made := newAccounts(t, 1)
	all := map[string]string{"ep1.mkv": "one", "ep2.mkv": "two", "ep3.mkv": "three"}
	made.upload(map[string]string{"ep1.mkv": "x", "ep2.mkv": "two"}, archive.IfExistsAdd)
	made.upload(map[string]string{"ep1.mkv": "other one"}, archive.IfExistsAdd)
	made.upload(all, archive.IfExistsAdd)
	const part = "Letra S/Show.part%d.tar.enc"
	was := []string{"1:" + fmt.Sprintf(part, 2), "1:" + fmt.Sprintf(part, 3), "1:" + showRel}
	made.want(was...)
	sent := "1:" + fmt.Sprintf(part, 4)
	for _, c := range []struct {
		at, says string
		left     []string
		sends    int // when it is tried again
	}{
		{`rcat*`, "the network dropped", was, 1},
		{`lsjson*--hash*`, "stayed as it was", was, 1},
		{`moveto*.juntando*`, "the network dropped", was, 1},
		{`deletefile*part2*`, "Show.part2.tar.enc wasn't deleted", []string{was[0], sent, was[2]}, 0},
		{`deletefile*part3*`, "Show.part3.tar.enc wasn't deleted", []string{was[1], sent, was[2]}, 0},
		{`deletefile*"/Show.tar.enc "*`, "Show.tar.enc wasn't deleted", []string{sent, was[2]}, 0},
		{`moveto*"/Show.part4.tar.enc "*"/Show.tar.enc "*`, "is in Show.part4.tar.enc", []string{sent}, 0},
	} {
		s := newAccounts(t, 1)
		if err := os.CopyFS(s.dirs[0], os.DirFS(made.dirs[0])); err != nil {
			t.Fatal(err)
		}
		show := s.at(0, showRel)
		tr, err := s.join(t.Context(), show, func(o *archive.JoinOptions) {
			o.RcloneBin = fakeRclone(t, `case "$all" in `+c.at+`) cat >/dev/null; echo "the network dropped" >&2; exit 1;; esac`)
		})
		if err == nil || !strings.Contains(err.Error(), c.says) || !strings.Contains(err.Error(), "the network dropped") || tr.Snapshot().Stage != transfer.StageError {
			t.Errorf("%s: %v, %s", c.at, err, tr.Snapshot().Stage)
		}
		s.want(c.left...)
		now := show
		if len(c.left) == 1 { // it only lacks its name
			now = s.at(0, fmt.Sprintf(part, 4))
			if g, err := s.joins(now); err != nil || g.Files != 1 || g.Bytes != 0 || g.Room != 0 || len(g.From) != 0 {
				t.Errorf("%s: takes %+v, %v", c.at, g, err)
			}
		}
		if got := s.restored(now); !sameTree(got, all) {
			t.Errorf("%s: restored %q", c.at, got)
		}

		sends := filepath.Join(t.TempDir(), "sends")
		s.opts.RcloneBin = fakeRclone(t, `[ "$1" = rcat ] && echo x >> '`+sends+`'`)
		s.mustJoin(show, nil) // by its own name, whatever is there
		if raw, _ := os.ReadFile(sends); strings.Count(string(raw), "x") != c.sends {
			t.Errorf("%s: sent %d times when tried again", c.at, strings.Count(string(raw), "x"))
		}
		s.want("1:" + showRel)
		if got := s.restored(show); !sameTree(got, all) {
			t.Errorf("%s: restored %q in the end", c.at, got)
		}
	}
}

// What one that was killed left behind goes, wherever it is.
func TestJoinDeletesWhatWasLeft(t *testing.T) {
	s := newAccounts(t, 2)
	s.upload(map[string]string{"ep1.mkv": "one"}, archive.IfExistsAdd)
	s.upload(map[string]string{"ep2.mkv": "two"}, archive.IfExistsAdd)
	const left, others = showRel + ".juntando", "Letra S/Showa.tar.enc.juntando"
	s.put(1, others, "of another")
	log := filepath.Join(t.TempDir(), "log")
	s.opts.RcloneBin = fakeRclone(t, `case "$all" in deletefile*) echo "$all" >> '`+log+`';; esac`)
	for range 2 { // it is a single file the second time
		s.put(0, left, "half")
		s.put(1, left, "half")
		s.mustJoin(s.at(0, showRel), nil)
		s.want("1:"+showRel, "2:"+others)
	}
	if did, _ := os.ReadFile(log); strings.Count(string(did), ".juntando --drive-use-trash=false") != 2*2 {
		t.Errorf("it goes to the trash: %s", did)
	}
	s.upload(map[string]string{"ep3.mkv": "three"}, archive.IfExistsAdd)
	s.put(1, left, "half")
	if _, err := s.join(t.Context(), s.at(0, showRel), func(o *archive.JoinOptions) {
		o.RcloneBin = fakeRclone(t, `case "$all" in deletefile*) echo "the network dropped" >&2; exit 1;; esac`)
	}); err == nil || !strings.Contains(err.Error(), "the network dropped") {
		t.Errorf("goes on: %v", err)
	}
	s.want("1:Letra S/Show.part2.tar.enc", "1:"+showRel, "2:"+left, "2:"+others)
}

// The new file got its name, but the answer to that didn't come.
func TestJoinWithoutAnAnswer(t *testing.T) {
	archive.JoinsRetryAtOnce(t)
	s := newAccounts(t, 1)
	s.upload(map[string]string{"ep1.mkv": "one"}, archive.IfExistsAdd)
	s.upload(map[string]string{"ep2.mkv": "two"}, archive.IfExistsAdd)
	s.opts.RcloneBin = fakeRclone(t, `[ "$1" = moveto ] && { rclone "$@"; echo "the network dropped" >&2; exit 1; }`)
	s.mustJoin(s.at(0, showRel), nil)
	s.want("1:" + showRel)
}

// What was sent only counts if it is what was meant.
func TestJoinChecksWhatItSent(t *testing.T) {
	archive.JoinsRetryAtOnce(t)
	s := newAccounts(t, 1)
	s.upload(map[string]string{"ep7.mkv": "one", "ep8.mkv": "two"}, archive.IfExistsAdd)
	s.upload(map[string]string{"ep9.mkv": "three"}, archive.IfExistsAdd)
	s.mustJoin(s.at(0, showRel), nil)
	other := filepath.Join(t.TempDir(), "other.tar.enc") // of the same size
	if err := os.Rename(s.onDisk(0, showRel), other); err != nil {
		t.Fatal(err)
	}
	s.upload(map[string]string{"ep1.mkv": "one", "ep2.mkv": "two"}, archive.IfExistsAdd)
	s.upload(map[string]string{"ep3.mkv": "three"}, archive.IfExistsAdd)
	show, temp := s.at(0, showRel), s.onDisk(0, showRel)+".juntando"
	was := []string{"1:Letra S/Show.part2.tar.enc", "1:" + showRel}
	for name, c := range map[string]struct {
		script, says string
		left         []string
	}{
		"never got there":   {`[ "$1" = rcat ] && { cat >/dev/null; exit 0; }`, "didn't arrive as it should, so Show.tar.enc stayed as it was", was},
		"got there short":   {`[ "$1" = rcat ] && { head -c 100 > '` + temp + `'; cat >/dev/null; exit 0; }`, "it has 100 B and not", was},
		"another MD5":       {`case "$all" in lsjson*--hash*juntando*) rclone "$@" | sed 's/"md5": "[0-9a-f]*"/"md5": "00"/'; exit;; esac`, "its content is another (MD5)", was},
		"another content":   {`case "$all" in lsjson*--hash*juntando*) rclone "$@" | sed 's/"md5": "[0-9a-f]*"//'; exit;; rcat*) rclone "$@"; n=$(stat -c %s '` + temp + `'); head -c $n /dev/zero > '` + temp + `'; exit 0;; esac`, "didn't arrive as it should", was},
		"another container": {`case "$all" in lsjson*--hash*juntando*) rclone "$@" | sed 's/"md5": "[0-9a-f]*"//'; exit;; rcat*) cat > /dev/null; cp '` + other + `' '` + temp + `'; exit 0;; esac`, "its list of files is another", was},
		"it changed": {`[ "$1" = rcat ] && { rclone "$@"; cp '` + s.onDisk(0, "Letra S/Show.part2.tar.enc") + `' '` + s.onDisk(0, "Letra S/Show.part3.tar.enc") + `'; exit 0; }`,
			"changed while it was being joined", []string{was[0], "1:Letra S/Show.part3.tar.enc", was[1]}},
	} {
		tr, err := s.join(t.Context(), show, func(o *archive.JoinOptions) { o.RcloneBin = fakeRclone(t, c.script) })
		if err == nil || !strings.Contains(err.Error(), c.says) || tr.Snapshot().Stage != transfer.StageError || tr.Snapshot().Activity != "" {
			t.Errorf("%s: %v (%+v)", name, err, tr.Snapshot())
		}
		s.want(c.left...)
		_ = os.Remove(s.onDisk(0, "Letra S/Show.part3.tar.enc"))
	}
}

// Under encryption there is no MD5 to compare.
func TestJoinUnderEncryption(t *testing.T) {
	s := newSpread(t, 1)
	pass, err := exec.Command("rclone", "obscure", "secret").Output()
	if err != nil {
		t.Skip("rclone isn't available")
	}
	useConfig(t, "[vault]\ntype = crypt\nremote = "+s.dirs[0]+"\npassword = "+string(pass)+"\n")
	s.remotes[0] = "vault:"
	archive.SetBackupRemotes(s.remotes)
	s.opts.RemoteDir = "vault:"
	s.upload(map[string]string{"ep1.mkv": "one"}, archive.IfExistsAdd)
	s.upload(map[string]string{"ep2.mkv": "two"}, archive.IfExistsAdd)
	show := "vault:" + showRel
	s.mustJoin(show, nil)
	if l := s.list("Letra S"); len(l) != 1 || len(l[0].Parts) != 0 || l[0].RemotePath != show {
		t.Errorf("has %+v", l)
	}
	if got := s.restored(show); !sameTree(got, map[string]string{"ep1.mkv": "one", "ep2.mkv": "two"}) {
		t.Errorf("restored %q", got)
	}
}

func TestJoinRefuses(t *testing.T) {
	s := newAccounts(t, 2)
	s.upload(map[string]string{"ep1.mkv": "one"}, archive.IfExistsAdd)
	s.on(1).upload(map[string]string{"ep2.mkv": "two"}, archive.IfExistsAdd)
	s.put(0, "Letra S/note.txt", "n")
	show := s.at(0, showRel)
	was := []string{"1:" + showRel, "1:Letra S/note.txt", "2:Letra S/Show.part2.tar.enc"}
	about := func(json string) string { return `[ "$1" = about ] && { echo '` + json + `'; exit; }` }
	for name, c := range map[string]struct {
		target, script, want string
		change               func(*archive.JoinOptions)
	}{
		"without the password":  {show, "exit 9", "empty encryption password", func(o *archive.JoinOptions) { o.Password = "" }},
		"with another password": {show, "", "wrong password", func(o *archive.JoinOptions) { o.Password = "another" }},
		"nowhere":               {s.at(0, "Letra S/Nothing.tar.enc"), "", "isn't there any more", nil},
		"a folder":              {s.at(0, "Letra S"), "", "isn't a .tar.enc container", nil},
		"another kind of file":  {s.at(0, "Letra S/note.txt"), "", "isn't a .tar.enc container", nil},
		"to another remote":     {show, "", "isn't one of the backup's remotes", func(o *archive.JoinOptions) { o.To = "account9:" }},
		"no room":               {show, about(`{"free": 10, "total": 1000}`), "it doesn't fit on account1:", nil},
		"no room there":         {show, about(`{"free": 10, "total": 1000}`), "it doesn't fit on account2:", func(o *archive.JoinOptions) { o.To = s.remotes[1] }},
		"over its limit":        {show, about(`{"free": -10, "total": 1000, "used": 1010}`), "over its limit", nil},
		"a remote is out":       {show, `case "$all" in lsjson*account2*) echo "token expired" >&2; exit 1;; esac`, "can't join without seeing all the remotes", nil},
		"two files with a name": {show, `case "$all" in lsjson*account2*) rclone "$@" | sed '1!{/^{/{s/,$//;p;s/^/,/}}'; exit;; esac`, "there are two files called Show.part2.tar.enc", nil},
	} {
		s.opts.RcloneBin = ""
		if c.script != "" {
			s.opts.RcloneBin = fakeRclone(t, c.script)
		}
		if tr, err := s.join(t.Context(), c.target, c.change); err == nil || !strings.Contains(err.Error(), c.want) || tr.Snapshot().Stage != transfer.StageError {
			t.Errorf("%s: %v, %s", name, err, tr.Snapshot().Stage)
		}
		s.want(was...)
	}

	// It isn't there whole, which shows before anything is sent.
	s.opts.RcloneBin = ""
	s.upload(map[string]string{"ep1.mkv": "one", "ep3.mkv": string(makePattern(1<<20, 3))}, archive.IfExistsReplace)
	s.on(1).upload(map[string]string{"ep2.mkv": "two"}, archive.IfExistsAdd)
	cutShort(t, s.onDisk(0, showRel))
	s.opts.RcloneBin = fakeRclone(t, `[ "$1" = rcat ] && { cat >/dev/null; echo sent >&2; exit 1; }`)
	if _, err := s.join(t.Context(), show, nil); err == nil || !strings.Contains(err.Error(), "Show.tar.enc is incomplete: the end of Show/ep3.mkv is missing") {
		t.Errorf("cut short: %v", err)
	}
	s.want(was...)
}

// cutShort leaves half of the container at path. Its last bytes are a valid
// end, as those of one in 256 that are cut anywhere happen to be.
func cutShort(t *testing.T, path string) {
	t.Helper()
	enc, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	r, err := crypto.NewDecryptReader(bytes.NewReader(enc), partsPass)
	if err != nil {
		t.Fatal(err)
	}
	plain, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	var half bytes.Buffer
	w, err := crypto.NewEncryptWriter(&half, partsPass)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(second(w.Write(plain[:len(plain)/2])), w.Close(), os.WriteFile(path, half.Bytes(), 0o644)); err != nil {
		t.Fatal(err)
	}
}

// A part that was cut short or has another password stays, and the others are
// joined without it.
func TestJoinLeavesWhatItCantOpen(t *testing.T) {
	s := newAccounts(t, 2)
	s.upload(map[string]string{"ep1.mkv": "one"}, archive.IfExistsAdd)
	buildTestArchiveFile(t, s.onDisk(0, "Letra S/Show.part2.tar.enc"), "another", map[string][]byte{"Show/ep9.mkv": []byte("nine")}, []string{"Show/ep9.mkv"})
	show := s.at(0, showRel)
	if _, err := s.join(t.Context(), show, nil); err == nil || !strings.Contains(err.Error(), "there is nothing to join") {
		t.Errorf("only one opens: %v", err)
	}
	s.want("1:Letra S/Show.part2.tar.enc", "1:"+showRel)

	s.upload(map[string]string{"ep1.mkv": "one", "ep2.mkv": "two"}, archive.IfExistsAdd)
	s.want("1:Letra S/Show.part2.tar.enc", "1:Letra S/Show.part3.tar.enc", "1:"+showRel)
	tr := s.mustJoin(show, nil)
	s.want("1:Letra S/Show.part2.tar.enc", "1:"+showRel)
	if w := tr.Snapshot().Warnings; len(w) != 1 || !strings.Contains(w[0], "Show.part2.tar.enc stays as it is") {
		t.Errorf("told %q", w)
	}
	if got := s.restored(show); !sameTree(got, map[string]string{"ep1.mkv": "one", "ep2.mkv": "two"}) {
		t.Errorf("restored %q", got)
	}

	// Not where one that stays has the name of the container.
	if err := os.Rename(s.onDisk(0, "Letra S/Show.part2.tar.enc"), s.onDisk(0, "Letra S/x")); err != nil {
		t.Fatal(err)
	}
	s.upload(map[string]string{"ep3.mkv": "three"}, archive.IfExistsAdd)
	buildTestArchiveFile(t, s.onDisk(1, showRel), "another", map[string][]byte{"Show/ep9.mkv": []byte("nine")}, []string{"Show/ep9.mkv"})
	was := []string{"1:Letra S/Show.part2.tar.enc", "1:" + showRel, "1:Letra S/x", "2:" + showRel}
	if _, err := s.join(t.Context(), show, func(o *archive.JoinOptions) { o.To = s.remotes[1] }); err == nil || !strings.Contains(err.Error(), "there already is a Show.tar.enc that can't be opened with this password") {
		t.Errorf("over another: %v", err)
	}
	s.want(was...)
}

func TestJoinOnAnotherRemote(t *testing.T) {
	s := newAccounts(t, 3)
	s.upload(map[string]string{"ep1.mkv": "one"}, archive.IfExistsAdd)
	s.on(1).upload(map[string]string{"ep2.mkv": "two"}, archive.IfExistsAdd)
	show := s.at(0, showRel)
	tr := s.mustJoin(show, func(o *archive.JoinOptions) { o.To = s.remotes[2] + "/" })
	s.want("3:" + showRel)
	all := map[string]string{"ep1.mkv": "one", "ep2.mkv": "two"}
	if got := s.restored(show); !sameTree(got, all) { // by the old path
		t.Errorf("restored %q", got)
	}
	if msg := tr.Snapshot().Message; !strings.HasSuffix(msg, ", on "+s.remotes[2]) {
		t.Errorf("told %q", msg)
	}

	// The same name on two remotes.
	s.put(0, showRel, "")
	writeContainer(t, s.onDisk(0, showRel), "ep3.mkv", "three")
	s.mustJoin(show, nil)
	s.want("1:" + showRel)
	all["ep3.mkv"] = "three"
	if got := s.restored(show); !sameTree(got, all) {
		t.Errorf("restored %q", got)
	}
}

// Nothing is sent if one of the files has the newest copy of everything.
func TestJoinWithoutSending(t *testing.T) {
	s := newAccounts(t, 2)
	show := s.at(0, showRel)
	join := func(change func(*archive.JoinOptions)) (sent int) {
		t.Helper()
		sends := filepath.Join(t.TempDir(), "sends")
		s.opts.RcloneBin = fakeRclone(t, `[ "$1" = rcat ] && echo x >> '`+sends+`'`)
		s.mustJoin(show, change)
		s.opts.RcloneBin = ""
		raw, _ := os.ReadFile(sends)
		return strings.Count(string(raw), "x")
	}
	writeContainer(t, s.onDisk(0, showRel), "ep1.mkv", "x")
	writeContainer(t, s.onDisk(0, "Letra S/Show.part3.tar.enc"), "S1/ep2.mkv", "two", "ep1.mkv", "one")
	if n := join(nil); n != 0 {
		t.Errorf("sent %d times", n)
	}
	s.want("1:" + showRel)
	if got := s.restored(show); !sameTree(got, map[string]string{"ep1.mkv": "one", "S1/ep2.mkv": "two"}) {
		t.Errorf("restored %q", got)
	}

	// It doesn't have a folder that is empty.
	writeContainer(t, s.onDisk(0, showRel), "ep1.mkv", "x", "Empty/", "")
	writeContainer(t, s.onDisk(0, "Letra S/Show.part2.tar.enc"), "ep1.mkv", "one")
	if n := join(nil); n != 1 {
		t.Errorf("sent %d times", n)
	}
	if idx := s.peek(show); len(idx.Entries) != 2 || !idx.Entries[0].IsDir && !idx.Entries[1].IsDir {
		t.Errorf("has %+v", idx.Entries)
	}
	// It does, but isn't where it is to be.
	writeContainer(t, s.onDisk(0, showRel), "ep1.mkv", "x", "Empty/", "")
	writeContainer(t, s.onDisk(0, "Letra S/Show.part2.tar.enc"), "ep1.mkv", "one", "Empty/", "")
	if n := join(func(o *archive.JoinOptions) { o.To = s.remotes[1] }); n != 1 {
		t.Errorf("sent %d times", n)
	}
	s.want("2:" + showRel)
}

// Without the container itself, its parts are what there is to join.
func TestJoinPartsThatAreLeft(t *testing.T) {
	s := newAccounts(t, 2)
	writeContainer(t, s.onDisk(0, "Letra S/Show.part2.tar.enc"), "ep1.mkv", "x", "ep2.mkv", "two")
	writeContainer(t, s.onDisk(1, "Letra S/Show.part10.tar.enc"), "ep1.mkv", "one")
	s.put(0, "Letra S/Showa.part2.tar.enc", "other")
	if g, err := s.joins(s.at(1, "Letra S/Show.part10.tar.enc")); err != nil || g.Files != 2 {
		t.Errorf("takes %+v, %v", g, err)
	}
	s.mustJoin(s.at(1, "Letra S/Show.part10.tar.enc"), nil)
	s.want("1:"+showRel, "1:Letra S/Showa.part2.tar.enc")
	if got := s.restored(s.at(0, showRel)); !sameTree(got, map[string]string{"ep1.mkv": "one", "ep2.mkv": "two"}) {
		t.Errorf("restored %q", got)
	}
}

func TestJoinWaitsForAnUpload(t *testing.T) {
	s := newAccounts(t, 2)
	s.upload(map[string]string{"ep1.mkv": "one"}, archive.IfExistsAdd)
	s.upload(map[string]string{"ep2.mkv": "two"}, archive.IfExistsAdd)
	show, tr := s.at(0, showRel), transfer.NewTracker("", nil)
	unlock, _ := archive.TryLockContainer(s.at(1, showRel))
	done := make(chan error, 1)
	go func() {
		_, err := s.join(t.Context(), show, func(o *archive.JoinOptions) { o.Tracker = tr })
		done <- err
	}()
	waitFor(t, func() bool { return strings.HasPrefix(tr.Snapshot().Message, "Waiting for another transfer of Show") })
	writeContainer(t, s.onDisk(1, "Letra S/Show.part3.tar.enc"), "ep3.mkv", "three") // it goes too
	unlock()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	s.want("1:" + showRel)
	if got := s.restored(show); !sameTree(got, map[string]string{"ep1.mkv": "one", "ep2.mkv": "two", "ep3.mkv": "three"}) {
		t.Errorf("restored %q", got)
	}
	if unlock, free := archive.TryLockContainer(show); !free {
		t.Error("still locked")
	} else {
		unlock()
	}
}

func TestJoinCancelled(t *testing.T) {
	s := newAccounts(t, 1)
	writeContainer(t, s.onDisk(0, showRel), "ep1.mkv", string(makePattern(12<<20, 1)))
	writeContainer(t, s.onDisk(0, "Letra S/Show.part2.tar.enc"), "ep2.mkv", string(makePattern(12<<20, 2)))
	show := s.at(0, showRel)
	start := func(change func(*archive.JoinOptions)) (*transfer.Tracker, context.CancelFunc, chan error) {
		ctx, cancel := context.WithCancel(t.Context())
		tr, done := transfer.NewTracker("", nil), make(chan error, 1)
		go func() {
			_, err := s.join(ctx, show, func(o *archive.JoinOptions) {
				o.Tracker = tr
				change(o)
			})
			done <- err
		}()
		return tr, cancel, done
	}
	tr, cancel, done := start(func(o *archive.JoinOptions) { o.RcloneFlags = []string{"--bwlimit", "8M"} })
	waitFor(t, func() bool { return tr.Snapshot().DoneBytes > 0 })
	if unlock, free := archive.TryLockContainer(show); free {
		unlock()
		t.Error("an upload could start in the middle of it")
	}
	if snap := tr.Snapshot(); snap.Stage != transfer.StageStreaming || snap.Message != "Joining 2 files of Show.tar.enc" {
		t.Errorf("meanwhile %s, %q", snap.Stage, snap.Message)
	}
	cancel()
	select {
	case err := <-done:
		if snap := tr.Snapshot(); !errors.Is(err, context.Canceled) || snap.Stage != transfer.StageCancelled || !strings.Contains(snap.Message, "stayed as it was") {
			t.Errorf("cancelled: %v, %s, %q", err, snap.Stage, snap.Message)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("doesn't stop")
	}
	s.want("1:Letra S/Show.part2.tar.enc", "1:"+showRel)

	// Too late: the new file is taking their place, or the part that has it all.
	for _, c := range []struct {
		at    string
		newer []string
		fails string
	}{
		{"moveto*.juntando*", []string{"ep2.mkv", "two"}, ""},
		{"deletefile*", []string{"ep2.mkv", "two"}, ""},
		{"deletefile*", []string{"ep1.mkv", "one", "ep2.mkv", "two"}, ""},
		{"deletefile*", []string{"ep1.mkv", "one", "ep2.mkv", "two"}, "exit 1"},
	} {
		writeContainer(t, s.onDisk(0, showRel), "ep1.mkv", "one")
		writeContainer(t, s.onDisk(0, "Letra S/Show.part2.tar.enc"), c.newer...)
		stop := t.TempDir()
		tr, cancel, done = start(func(o *archive.JoinOptions) {
			o.RcloneBin = fakeRclone(t, fmt.Sprintf(`case "$all" in %[2]s) touch '%[1]s/at'; while [ ! -e '%[1]s/go' ]; do sleep 0.05; done; %[3]s;; esac`, stop, c.at, cmp.Or(c.fails, ":")))
		})
		waitFor(t, func() bool { _, err := os.Stat(filepath.Join(stop, "at")); return err == nil })
		cancel()
		time.Sleep(100 * time.Millisecond) // long enough for rclone to be killed
		if err := os.WriteFile(filepath.Join(stop, "go"), nil, 0o644); err != nil {
			t.Fatal(err)
		}
		err := <-done
		if c.fails != "" { // it isn't as it was
			if snap := tr.Snapshot(); err == nil || snap.Stage != transfer.StageError || !strings.Contains(snap.Message, "wasn't deleted: try again") {
				t.Errorf("and it fails: %v, %s, %q", err, snap.Stage, snap.Message)
			}
			continue
		}
		if err != nil || tr.Snapshot().Stage != transfer.StageDone {
			t.Errorf("too late, at %s: %v, %s", c.at, err, tr.Snapshot().Stage)
		}
		s.want("1:" + showRel)
	}
}

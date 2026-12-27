package archive_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/transfer"
)

const (
	kib = 1 << 10
	gib = 1 << 30
)

// asked is what the remotes answer that are asked for their room.
type asked struct {
	mu     sync.Mutex
	spaces map[string]archive.Space
	of     []string
}

func (a *asked) space(_ context.Context, remote string) (archive.Space, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.of = append(a.of, remote)
	s, ok := a.spaces[remote]
	if !ok {
		return archive.Space{Free: -1, Total: -1, Used: -1, Trashed: -1}, errors.New("about: not supported")
	}
	return s, nil
}

func (a *asked) asked() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	of := a.of
	a.of = nil
	slices.Sort(of)
	return of
}

func TestWhyAnUploadDoesNotFit(t *testing.T) {
	space := func(free, trashed float64) archive.Space {
		return archive.Space{Free: int64(free * gib), Total: 15 * gib, Used: 15*gib - int64(free*gib) - int64(trashed*gib), Trashed: int64(trashed * gib)}
	}
	over := archive.Space{Free: 0, Total: 15 * gib, Used: 16 * gib, Trashed: 4 * gib}
	sent := transfer.Load{AsIs: 5 * gib}
	made := transfer.Load{Made: 4 * gib, AsIs: gib}
	for name, tc := range map[string]struct {
		spaces   map[string]archive.Space
		backup   []string // account1: alone, if none
		temp     string
		replaces int64
		load     transfer.Load
		want     string
	}{
		"it fits":             {spaces: map[string]archive.Space{"account1:": space(5, 0)}, load: sent},
		"it doesn't tell":     {load: sent},
		"nothing else":        {spaces: map[string]archive.Space{"account1:": space(3, 1)}, load: sent, want: "on account1: the upload has 5.0 GiB, and there are 3.0 GiB free; make room on it, or send to another remote"},
		"its trash is enough": {spaces: map[string]archive.Space{"account1:": space(3, 2)}, load: sent, want: "on account1: the upload has 5.0 GiB, and there are 3.0 GiB free; emptying its trash (2.0 GiB) is enough"},
		"what it replaces":    {spaces: map[string]archive.Space{"account1:": space(3, 0)}, replaces: 2 * gib, load: sent},
		"replacing isn't enough": {spaces: map[string]archive.Space{"account1:": space(3, 0)}, replaces: gib, load: sent,
			want: "on account1: the upload has 5.0 GiB, and there are 3.0 GiB free; make room on it, or send to another remote"},
		"over its limit": {spaces: map[string]archive.Space{"account1:": over}, load: sent,
			want: "on account1: it is over its limit (16.0 GiB in use of 15.0 GiB) and takes no uploads; make room on it, or send to another remote"},
		"over its limit by its trash": {spaces: map[string]archive.Space{"account1:": over}, load: transfer.Load{AsIs: 3 * gib},
			want: "on account1: it is over its limit (16.0 GiB in use of 15.0 GiB) and takes no uploads; emptying its trash (4.0 GiB) is enough"},
		"full, before anything is known": {spaces: map[string]archive.Space{"account1:": space(0, 0)}, load: transfer.Load{More: true},
			want: "on account1: there is no free space; make room on it, or send to another remote"},
		"others besides what is made": {spaces: map[string]archive.Space{"account1:": space(1, 0)}, load: transfer.Load{AsIs: 2 * gib, More: true},
			want: "on account1: the upload has at least 2.0 GiB, and there are 1.0 GiB free; make room on it, or send to another remote"},
		"what is made": {spaces: map[string]archive.Space{"account1:": space(3, 0)}, load: made,
			want: "on account1: the upload comes to about 5.0 GiB, and there are 3.0 GiB free; make room on it, or send to another remote"},
		"others have room": {spaces: map[string]archive.Space{"account1:": space(3, 2), "account2:B": space(9, 0), "account3:": space(4, 0), "account4:": space(6, 0)},
			backup: []string{"account1:", "account2:B", "account3:", "account4:", "account5:"}, load: sent,
			want: "on account1: the upload has 5.0 GiB, and there are 3.0 GiB free; emptying its trash (2.0 GiB) is enough, or choose another remote for this upload: account2:B (9.0 GiB free), account4: (6.0 GiB free)"},
		"others have none": {spaces: map[string]archive.Space{"account1:": space(3, 0), "account2:": space(4, 0)}, backup: []string{"account1:", "account2:"}, load: sent,
			want: "on account1: the upload has 5.0 GiB, and there are 3.0 GiB free; none of the other remotes has room"},
		"another folder of it": {spaces: map[string]archive.Space{"account1:": space(3, 0), "account1:Another": space(9, 0)}, backup: []string{"account1:", "account1:Another"}, load: sent,
			want: "on account1: the upload has 5.0 GiB, and there are 3.0 GiB free; none of the other remotes has room"},

		"temp_remote elsewhere": {spaces: map[string]archive.Space{"account1:": space(5, 0), "account2:": space(4, 0)}, temp: "account2:tmp", load: made},
		"temp_remote without room": {spaces: map[string]archive.Space{"account1:": space(9, 0), "account2:": space(3, 0)}, temp: "account2:tmp", load: made,
			want: "on account2, the temp_remote: about 4.0 GiB are missing, and there are 3.0 GiB free"},
		"temp_remote over its limit": {spaces: map[string]archive.Space{"account1:": space(9, 0), "account2:": over}, temp: "account2:tmp", load: made,
			want: "on account2, the temp_remote: it is over its limit (16.0 GiB in use of 15.0 GiB) and takes no uploads"},
		"temp_remote has some of it": {spaces: map[string]archive.Space{"account1:": space(9, 0), "account2:": space(3, 0)}, temp: "account2:tmp", load: transfer.Load{Made: 4 * gib, Staged: gib, AsIs: gib}},
		"both on one account":        {spaces: map[string]archive.Space{"account1:": space(9, 0)}, temp: "account1:tmp", load: made},
		"both on one account, no room": {spaces: map[string]archive.Space{"account1:": space(8, 0)}, temp: "account1:tmp", load: made,
			want: "on account1: the upload comes to about 5.0 GiB, and goes through temp_remote first, on the same account, and there are 8.0 GiB free; a temp_remote on another account is enough"},
		"both on one account, nor without it": {spaces: map[string]archive.Space{"account1:": space(4, 5)}, temp: "account1:tmp", load: made,
			want: "on account1: the upload comes to about 5.0 GiB, and goes through temp_remote first, on the same account, and there are 4.0 GiB free; emptying its trash (5.0 GiB) is enough"},
		"two names of one account": {spaces: map[string]archive.Space{"account1:": space(8, 1), "account2:": space(8, 1)}, temp: "account2:tmp", load: made,
			want: "on account1: the upload comes to about 5.0 GiB, and goes through temp_remote first, on the same account, and there are 8.0 GiB free; emptying its trash (1.0 GiB) is enough, or a temp_remote on another account is enough"},
	} {
		backup := tc.backup
		if backup == nil {
			backup = []string{"account1:"}
		}
		archive.SetBackupRemotes(backup)
		a := &asked{spaces: tc.spaces}
		r := archive.AskUploadRoom(t.Context(), "account1:Letra S/Show.tar.enc", tc.replaces, tc.temp, a.space)
		if got := r.Short(tc.load); got != tc.want {
			t.Errorf("%s: says\n%s, want\n%s", name, got, tc.want)
		}
		r.Short(tc.load)
		of := a.asked()
		if len(slices.Compact(slices.Clone(of))) != len(of) || tc.want == "" && len(of) > 2 || !slices.Contains(of, "account1:") {
			t.Errorf("%s: asked %q", name, of)
		}
		remote, free := r.Free()
		if s, ok := tc.spaces["account1:"]; remote != "account1" || ok && free != s.Free || !ok && free != -1 {
			t.Errorf("%s: %q has %d", name, remote, free)
		}
	}
	archive.SetBackupRemotes(nil)

	// Of a remote outside the backup, no other is named.
	a := &asked{spaces: map[string]archive.Space{"outside:": space(1, 0)}}
	if got := archive.AskUploadRoom(t.Context(), "outside:x/Show.tar.enc", 0, "", a.space).Short(sent); got != "on outside: the upload has 5.0 GiB, and there are 1.0 GiB free; make room on it, or send to another remote" {
		t.Errorf("says %q", got)
	}
	if of := a.asked(); !slices.Equal(of, []string{"outside:"}) {
		t.Errorf("asked %q", of)
	}
	// Of a folder of this device, the disk is asked by one that is there.
	dir := t.TempDir()
	for _, spec := range []string{"", ":local:"} {
		a = &asked{spaces: map[string]archive.Space{spec + dir: space(1, 0)}}
		if got := archive.AskUploadRoom(t.Context(), spec+dir+"/Letra S/Show.tar.enc", 0, "", a.space).Short(sent); !strings.HasPrefix(got, "on "+spec+dir+": the upload has 5.0 GiB") {
			t.Errorf("says %q, asked %q", got, a.asked())
		}
	}
}

// The remotes may fill while videos are re-encoded, for hours. What an upload
// has put on temp_remote isn't asked room for once more.
func TestTheRoomOfRemotesIsAskedForAgain(t *testing.T) {
	s := newAccounts(t, 2)
	left := filepath.Join(t.TempDir(), "free")
	free := func(n int) {
		t.Helper()
		if err := os.WriteFile(left, fmt.Appendf(nil, `{"total": 1000000, "used": 1, "free": %d}`, n), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	s.opts.RcloneBin = fakeRclone(t, `case "$all" in about*) cat '`+left+`'; exit;; esac`)
	free(1000)
	fits := archive.FitsRemotes(t.Context(), s.remotes[0]+"/Letra S/Show.tar.enc", 0, "account2:tmp", s.opts)
	load := transfer.Load{Made: 900}
	if why := fits(load); why != "" { // two accounts that say the same are taken for one
		if !strings.Contains(why, "on the same account") {
			t.Errorf("says %q", why)
		}
	}
	free(10)
	if why := fits(transfer.Load{Made: 100}); why != "" {
		t.Errorf("asked again at once: %q", why)
	}
	archive.RemotesFill(t)
	if why := fits(transfer.Load{Made: 100}); !strings.Contains(why, "there are 10 B free") {
		t.Errorf("says %q", why)
	}
	free(150)
	if why := fits(transfer.Load{Made: 100, Staged: 60}); why != "" { // 100 to send, 40 to wait
		t.Errorf("with 60 of 100 there, says %q", why)
	}
}

func TestWhereAnUploadGoes(t *testing.T) {
	s := newAccounts(t, 2)
	files := map[string]string{"ep1.mkv": "one"}
	s.upload(files, archive.IfExistsAdd)
	entries, err := archive.ListRemote(t.Context(), archive.ListOptions{RemoteDir: s.remotes[0] + "/Letra S"})
	if err != nil || len(entries) != 1 {
		t.Fatal(entries, err)
	}
	there := &entries[0]
	for _, tc := range []struct {
		container *archive.RemoteEntry
		ifExists  archive.IfExists
		to        int
		want      string
		replaces  int64
	}{
		{nil, archive.IfExistsAdd, 0, "/Letra S/Show.tar.enc", 0},
		{nil, archive.IfExistsReplace, 1, "/Letra S/Show.tar.enc", 0},
		{there, archive.IfExistsAdd, 0, "/Letra S/Show.part2.tar.enc", 0},
		{there, archive.IfExistsAdd, 1, "/Letra S/Show.part2.tar.enc", 0},
		{there, archive.IfExistsReplace, 0, "/Letra S/Show.tar.enc", there.Size},
		{there, archive.IfExistsReplace, 1, "/Letra S/Show.tar.enc", 0}, // the one that is there goes after
	} {
		target, replaces := archive.UploadTarget(planOf(t, files), tc.container, tc.ifExists, s.on(tc.to).opts)
		if target != s.remotes[tc.to]+tc.want || replaces != tc.replaces {
			t.Errorf("%v to %d: %q, %d", tc.ifExists, tc.to, target, replaces)
		}
	}
}

// One remote is reason enough to look: the upload would end with an error of
// its own, hours later. What it replaces makes room for it.
func TestUploadThatDoesNotFitTheOnlyRemote(t *testing.T) {
	s := newSpread(t, 1)
	ep1 := strings.Repeat("x", 3000)
	s.upload(map[string]string{"ep1.mkv": ep1}, archive.IfExistsAdd)
	s.opts.RcloneBin = fakeRclone(t, `case "$all" in about*) echo '{"free": 1000, "total": 20000, "used": 19000}'; exit;; esac`)
	before := readTree(t, s.dirs[0])
	for _, tc := range []struct {
		what   string
		policy archive.IfExists
		ep2    int
		size   string // that doesn't fit
	}{
		{"added to it", archive.IfExistsAdd, 2000, "2.0 KiB"},
		{"in its place, but much larger", archive.IfExistsReplace, 30000, "32.2 KiB"},
		{"in its place", archive.IfExistsReplace, 2000, ""},
	} {
		tracker := transfer.NewTracker("t", nil)
		s.opts.Tracker = tracker
		_, err := s.try(map[string]string{"ep1.mkv": ep1, "ep2.mkv": strings.Repeat("y", tc.ep2)}, tc.policy)
		if tc.size == "" {
			if got := s.restored(s.remotes[0] + "/Letra S/Show.tar.enc"); err != nil || len(got) != 2 {
				t.Errorf("%s: %v, and then it has %q", tc.what, err, names(got))
			}
			continue
		}
		if want := fmt.Sprintf("it doesn't fit on %s: the upload has %s, and there are 1000 B free; make room on it, or send to another remote", s.remotes[0], tc.size); err == nil || err.Error() != want || tracker.Snapshot().Stage != transfer.StageError {
			t.Errorf("%s: got %v at stage %v, want %s", tc.what, err, tracker.Snapshot().Stage, want)
		}
		if !maps.Equal(readTree(t, s.dirs[0]), before) {
			t.Errorf("%s: the remote changed", tc.what)
		}
	}
}

// encoder is a made-up ffmpeg, with its ffprobe. It takes any file for a video
// of 100 s in H.264, and makes one of size bytes of it, 10 s at a time.
func encoder(t *testing.T, size int64) string {
	t.Helper()
	dir := t.TempDir()
	ffmpeg := fmt.Sprintf(`#!/bin/sh
for out; do :; done
i=0
while [ $i -lt 10 ]; do
	i=$((i+1))
	head -c %[1]d /dev/zero >> "$out"
	printf 'out_time_us=%%d\ntotal_size=%%d\nprogress=continue\n' $((i*10000000)) $((i*%[1]d))
	sleep 0.02
done
echo progress=end
`, size/10)
	probe := `#!/bin/sh
echo '{"format": {"duration": "100", "size": "102400"}, "streams": [{"codec_type": "video", "codec_name": "h264"}]}'
`
	for name, script := range map[string]string{"ffmpeg": ffmpeg, "ffprobe": probe} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return filepath.Join(dir, "ffmpeg")
}

// How large an upload gets is known once its first video is re-encoded: the
// others needn't be, then.
func TestReencodedUploadThatDoesNotFitItsRemote(t *testing.T) {
	video := strings.Repeat("v", 100*kib)
	files := map[string]string{"ep1.mkv": video, "ep2.mkv": video, "ep3.mkv": video, "ep4.mkv": video, "subs.ass": strings.Repeat("l", 10*kib)}
	for name, tc := range map[string]struct {
		free       int
		tempRemote bool
		done       int64 // episodes re-encoded until then
		want       string
	}{
		"full":                             {free: 0, want: "it doesn't fit on account1:account1: there is no free space; "},
		"not even for the rest":            {free: 9 * kib, want: "it doesn't fit on account1:account1: the upload has at least 10.0 KiB, and there are 9.0 KiB free; "},
		"it shows":                         {free: 80 * kib, done: 1, want: "it doesn't fit on account1:account1: the upload comes to about 170.0 KiB, and there are 80.0 KiB free; "},
		"it fits":                          {free: 190 * kib, done: 4},
		"it fits, but not twice":           {free: 190 * kib, done: 1, tempRemote: true, want: "it doesn't fit on account1:account1: the upload comes to about 170.0 KiB, and goes through temp_remote first, on the same account, and there are 190.0 KiB free; a temp_remote on another account is enough"},
		"it fits, and what waits for that": {free: 400 * kib, done: 4, tempRemote: true},
	} {
		t.Run(name, func(t *testing.T) {
			s := newAccounts(t, 1)
			s.opts.RcloneBin = fakeRclone(t, fmt.Sprintf(`case "$all" in about*) echo '{"free": %d, "total": 9000000, "used": 5}'; exit;; esac`, tc.free))
			temp := t.TempDir()
			tracker := transfer.NewTracker("t", nil)
			s.opts.Tracker = tracker
			s.opts.Reencode = transfer.ReencodeOptions{Enabled: true, Bin: encoder(t, 40*kib), TempDir: temp}
			if tc.tempRemote {
				s.opts.Reencode.TempRemote = s.remotes[0] + "/tmp"
			}
			_, err := s.try(files, archive.IfExistsAdd)
			if got := tracker.Snapshot().DoneFiles; tc.want != "" && int64(got) > tc.done {
				t.Errorf("only after %d", got)
			}
			if tc.want == "" {
				if err != nil {
					t.Fatal(err)
				}
				s.want("1:Letra S/Show.tar.enc")
				return
			}
			if err == nil || !strings.HasPrefix(err.Error(), tc.want) || tc.done > 0 && !errors.Is(err, syscall.ENOSPC) {
				t.Errorf("got %v, want %s", err, tc.want)
			}
			s.want()
			if left, _ := os.ReadDir(temp); len(left) != 0 {
				t.Errorf("left %v", left)
			}
		})
	}
}

// With WhatFits, a smaller episode still comes after one that doesn't fit.
func TestRestoreOfReencodedVideosGoesOnToSmallerOnes(t *testing.T) {
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	file := filepath.Join(t.TempDir(), "Show.tar.enc")
	writeContainer(t, file, "ep1.mkv", strings.Repeat("v", 100*kib), "ep2.mkv", strings.Repeat("v", 400*kib), "ep3.mkv", strings.Repeat("v", 100*kib))
	for _, whatFits := range []bool{false, true} {
		dest := t.TempDir()
		smallDisk(t, dest, 90*kib)
		_, err := archive.Restore(t.Context(), file, archive.RestoreOptions{
			DestDir: dest, Password: partsPass, WhatFits: whatFits, Tracker: transfer.NewTracker("t", nil),
			Reencode: transfer.ReencodeOptions{Enabled: true, Bin: encoder(t, 40*kib), HTTPInput: true},
		})
		want := []string{"Show/ep1.mkv"}
		if whatFits {
			want = append(want, "Show/ep3.mkv")
		}
		var full *transfer.NoRoomError
		if got := slices.Sorted(maps.Keys(readTree(t, dest))); !errors.As(err, &full) || !slices.Equal(got, want) {
			t.Errorf("what fits %t: has %q, %v", whatFits, got, err)
		}
	}
}

// A restore that re-encodes brings what fits, and doesn't start an episode
// that has no chance.
func TestRestoreOfReencodedVideosThatDoNotFit(t *testing.T) {
	video := strings.Repeat("v", 100*kib)
	file := filepath.Join(t.TempDir(), "Show.tar.enc")
	writeContainer(t, file, "ep1.mkv", video, "ep2.mkv", video, "ep3.mkv", video, "ep4.mkv", video)
	for name, tc := range map[string]struct {
		httpInput, whatFits bool
		there               int // from an earlier restore
		free                int64
		want                int
		says                string
	}{
		"straight from the container": {httpInput: true, free: 90 * kib, want: 2, says: "not everything fits: the re-encode still takes about "},
		"what fits":                   {httpInput: true, whatFits: true, free: 90 * kib, want: 2, says: "not everything fits: the re-encode still takes about "},
		"one that is there tells":     {httpInput: true, there: 1, free: 50 * kib, want: 2, says: "not everything fits: the re-encode still takes about "},
		"no chance":                   {httpInput: true, there: 1, free: 15 * kib, want: 1},
		"it may fit":                  {httpInput: true, there: 1, free: 125 * kib, want: 4, says: "maybe not everything fits: the re-encode still takes about "},
		"with room":                   {httpInput: true, free: 170 * kib, want: 4},
		"unpacked first":              {there: 3, free: 150 * kib, want: 4},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
			dest := t.TempDir()
			for i := range tc.there {
				p := filepath.Join(dest, "Show", fmt.Sprintf("ep%d.mkv", i+1))
				if err := errors.Join(os.MkdirAll(filepath.Dir(p), 0o755), os.WriteFile(p, make([]byte, 40*kib), 0o644)); err != nil {
					t.Fatal(err)
				}
			}
			smallDisk(t, dest, tc.free+int64(tc.there)*40*kib)
			var mu sync.Mutex
			var said []string
			tracker := transfer.NewTracker("t", func(s transfer.Snapshot) {
				mu.Lock()
				defer mu.Unlock()
				if s.Caution != "" {
					said = append(said, s.Caution)
				}
			})
			_, err := archive.Restore(t.Context(), file, archive.RestoreOptions{
				DestDir: dest, Password: partsPass, WhatFits: tc.whatFits, Tracker: tracker,
				Reencode: transfer.ReencodeOptions{Enabled: true, Bin: encoder(t, 40*kib), HTTPInput: tc.httpInput},
			})
			var full *transfer.NoRoomError
			if fails := tc.want < 4; errors.As(err, &full) != fails || (err != nil) != fails {
				t.Fatalf("got %v", err)
			}
			if full != nil && (full.Begun != (tc.want > 0) || full.Need < int64(4-tc.want)*39*kib || full.Need > int64(4-tc.want)*41*kib) {
				t.Errorf("got %v", full)
			}
			got := readTree(t, dest)
			if len(got) != tc.want {
				t.Errorf("has %q", names(got))
			}
			for f, data := range got {
				if len(data) != 40*kib {
					t.Errorf("%s was left cut short", f)
				}
			}
			mu.Lock()
			defer mu.Unlock()
			if tc.says == "" && len(said) > 0 || tc.says != "" && !slices.ContainsFunc(said, func(s string) bool { return strings.HasPrefix(s, tc.says) }) {
				t.Errorf("said %q", said)
			}
		})
	}
}

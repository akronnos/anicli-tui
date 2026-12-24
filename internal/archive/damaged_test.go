package archive_test

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/archive/drivetest"
	"anicli-tui/internal/transfer"
)

// before176 is an rclone that doesn't compare what it sends.
const before176 = `case $1 in version) echo rclone v1.75.2; exit;; rcat) shift; set -- rcat --ignore-checksum "$@";; esac`

// A container that arrives damaged is sent again before anything counts on it:
// it would be taken for one that has it all, as its list of files opens.
func TestUploadThatArrivesDamaged(t *testing.T) {
	first := map[string]string{"ep1.mkv": strings.Repeat("um ", 1000)}
	both := map[string]string{"ep1.mkv": first["ep1.mkv"], "ep2.mkv": strings.Repeat("dois ", 1000)}
	const again = "chegou com defeito ao remoto, então precisou ser enviado de novo"
	for age, script := range map[string]string{"new": "", "old": before176} {
		t.Run(age, func(t *testing.T) {
			d, flags := drivetest.Serve(t)
			opts := transfer.StreamOptions{RemoteDir: "apelido:Animes", Password: partsPass, RcloneBin: fakeRclone(t, script), RcloneFlags: flags}
			restored := func() map[string]string {
				t.Helper()
				dest := t.TempDir()
				if _, err := archive.Restore(t.Context(), "gd:Animes/Letra S/Show.tar.enc", archive.RestoreOptions{DestDir: dest, Password: partsPass, RcloneFlags: flags}); err != nil {
					t.Fatal(err)
				}
				return readTree(t, dest)
			}
			for _, c := range []struct {
				name  string
				files map[string]string
				how   archive.IfExists
				says  string
				there []string
			}{
				{"a new one", first, archive.IfExistsAdd, "Upload criptografado concluído, MD5 conferido: apelido:Animes/Letra S/Show.tar.enc", []string{"Animes/Letra S/Show.tar.enc"}},
				{"a part", both, archive.IfExistsAdd, "1 arquivo(s) adicionado(s) a Show.tar.enc; 1 já estava(m) lá; MD5 conferido", []string{"Animes/Letra S/Show.part2.tar.enc", "Animes/Letra S/Show.tar.enc"}},
				{"a replacement", both, archive.IfExistsReplace, "Upload criptografado concluído, MD5 conferido: apelido:Animes/Letra S/Show.tar.enc", []string{"Animes/Letra S/Show.tar.enc"}},
			} {
				d.Damage(1)
				opts.Tracker = transfer.NewTracker("", nil)
				res, err := archive.Upload(t.Context(), nil, planOf(t, c.files), opts, c.how)
				if err != nil || res.Skipped || !res.SameMD5 {
					t.Fatalf("%s: %+v, %v", c.name, res, err)
				}
				snap := opts.Tracker.Snapshot()
				if snap.DoneBytes != snap.TotalBytes || snap.DoneFiles != res.FilesCount {
					t.Errorf("%s: %d of %d bytes and %d files", c.name, snap.DoneBytes, snap.TotalBytes, snap.DoneFiles)
				}
				if snap.Message != c.says || len(snap.Warnings) != 1 || !strings.HasSuffix(snap.Warnings[0], again) {
					t.Errorf("%s: says %q, warns %q", c.name, snap.Message, snap.Warnings)
				}
				if got := d.Paths(false); !slices.Equal(got, c.there) {
					t.Errorf("%s: there is %q", c.name, got)
				}
				if age == "old" || c.name == "a part" {
					if got := restored(); !sameTree(got, c.files) {
						t.Errorf("%s: restored %d files", c.name, len(got))
					}
				}
				if age == "old" { // the rest is the same
					return
				}
			}

			// Twice in a row, nothing of it stays, and the next try starts over.
			d.Damage(2)
			opts.ContainerName, opts.Tracker = "Outro", transfer.NewTracker("", nil)
			_, err := archive.Upload(t.Context(), nil, planOf(t, first), opts, archive.IfExistsAdd)
			if !errors.Is(err, transfer.ErrDamaged) || opts.Tracker.Snapshot().Stage != transfer.StageError || slices.Contains(d.Paths(false), "Animes/Letra S/Outro.tar.enc") {
				t.Errorf("twice: %v, and there is %q", err, d.Paths(false))
			}
			opts.Tracker = nil
			if res, err := archive.Upload(t.Context(), nil, planOf(t, first), opts, archive.IfExistsAdd); err != nil || res.FilesCount != 1 {
				t.Errorf("then: %+v, %v", res, err)
			}
		})
	}
}

// A torrent that is sent as it comes isn't there any more.
func TestTorrentThatArrivesDamaged(t *testing.T) {
	d, flags := drivetest.Serve(t)
	d.Damage(1)
	opts := transfer.StreamOptions{RemoteDir: "gd:", Password: partsPass, RcloneFlags: flags}
	plan := planOf(t, map[string]string{"ep1.mkv": "um", "ep2.mkv": "dois"})
	plan.Items[1].Once = true
	if _, err := archive.Upload(t.Context(), nil, plan, opts, archive.IfExistsAdd); err == nil || !strings.Contains(err.Error(), "foi apagado de lá") || len(d.Did()) != 2 || len(d.Paths(false)) > 0 {
		t.Errorf("%v; Google was asked to %q, and has %q", err, d.Did(), d.Paths(false))
	}
}

// What replaces a container may arrive damaged, and both are gone then. The
// parts of the old one must not hide the files that are sent next.
func TestPartsThatAreLeft(t *testing.T) {
	const main, second, third = showRel, "Letra S/Show.part2.tar.enc", "Letra S/Show.part3.tar.enc"
	const other = "Letra S/Outro_Show.part2.tar.enc"
	s := newAccounts(t, 2)
	for i := range 3 {
		s.upload(map[string]string{fmt.Sprintf("ep%d.mkv", i+1): []string{"um", "dois", "tres"}[i]}, archive.IfExistsAdd)
	}
	left := make(map[string]string)
	for _, rel := range []string{second, third} {
		data, err := os.ReadFile(s.onDisk(0, rel))
		if err != nil {
			t.Fatal(err)
		}
		left[rel] = string(data)
	}

	for name, c := range map[string]struct {
		how         archive.IfExists
		send        map[string]string
		sent, there int
		files       []string
		want        map[string]string
	}{
		"replaced": {archive.IfExistsReplace, map[string]string{"ep1.mkv": "UM", "ep2.mkv": "DOIS"}, 2, 0,
			[]string{"1:" + other, "1:" + main}, map[string]string{"ep1.mkv": "UM", "ep2.mkv": "DOIS"}},
		"added to": {archive.IfExistsAdd, map[string]string{"ep1.mkv": "UM", "ep2.mkv": "outro dois", "ep3.mkv": "tres"}, 2, 1,
			[]string{"1:" + other, "1:" + main, "2:" + third, "2:Letra S/Show.part4.tar.enc"}, map[string]string{"ep1.mkv": "UM", "ep2.mkv": "outro dois", "ep3.mkv": "tres"}},
		"nothing is missing": {archive.IfExistsAdd, map[string]string{"ep2.mkv": "dois"}, 0, 1,
			[]string{"1:" + other, "1:" + main, "2:" + third}, map[string]string{"ep2.mkv": "dois", "ep3.mkv": "tres"}},
	} {
		s := newAccounts(t, 2)
		s.put(0, other, left[second])
		s.put(0, second, left[second])
		s.put(1, third, left[third])
		s.opts.Tracker = transfer.NewTracker("", nil)
		if res := s.upload(c.send, c.how); res.FilesCount != c.sent || res.FilesPresent != c.there {
			t.Errorf("%s: sent %d, and %d were there", name, res.FilesCount, res.FilesPresent)
		}
		if w := s.opts.Tracker.Snapshot().Warnings; len(w) != 1 || w[0] != "Show.tar.enc não estava mais lá: Show.part2.tar.enc ficou no lugar dele" {
			t.Errorf("%s: warned %q", name, w)
		}
		s.want(c.files...)
		if got := s.restored(s.at(0, main)); !sameTree(got, c.want) {
			t.Errorf("%s: restored %q", name, got)
		}
	}
}

// Only of Google Drive is it known that it tells the MD5.
func TestUploadSaysWhatWasCompared(t *testing.T) {
	s := newAccounts(t, 1)
	s.opts.Tracker = transfer.NewTracker("", nil)
	if res := s.upload(map[string]string{"ep1.mkv": "um"}, archive.IfExistsAdd); res.SameMD5 || strings.Contains(s.opts.Tracker.Snapshot().Message, "MD5") {
		t.Errorf("a folder: %+v, %q", res, s.opts.Tracker.Snapshot().Message)
	}

	pass, err := exec.Command("rclone", "obscure", "segredo").Output()
	if err != nil {
		t.Fatal(err)
	}
	_, flags := drivetest.Serve(t)
	raw, err := os.ReadFile(flags[1])
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(flags[1], append(raw, "[cofre43]\ntype = crypt\nremote = gd:\npassword = "+string(pass)+"\n"...), 0o600); err != nil {
		t.Fatal(err)
	}
	for remote, want := range map[string]bool{"gd:": true, "cofre43:": false} { // which tells that of what it encrypts to nobody
		opts := transfer.StreamOptions{RemoteDir: remote, Password: partsPass, RcloneFlags: flags}
		if res, err := archive.Upload(t.Context(), nil, planOf(t, map[string]string{"ep1.mkv": "um"}), opts, archive.IfExistsAdd); err != nil || res.SameMD5 != want {
			t.Errorf("%s %+v, %v", remote, res, err)
		}
	}
}

// What a move left there before may have been damaged on the way, and has the
// size, the date and the ends of the original all the same.
func TestMoveComparesWhatWasThere(t *testing.T) {
	s := newAccounts(t, 2)
	s.upload(map[string]string{"ep1.mkv": strings.Repeat("um ", 100_000)}, archive.IfExistsAdd)
	const rel = "Letra S/Show.tar.enc"
	show, file := s.at(0, rel), filepath.Join(s.dirs[0], rel)
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().AddDate(0, 0, -3).Truncate(time.Second)
	if err := os.Chtimes(file, at, at); err != nil {
		t.Fatal(err)
	}
	damaged := slices.Clone(raw)
	damaged[len(raw)/2] ^= 1
	put := func(data []byte, at time.Time) {
		t.Helper()
		s.put(1, rel, string(data))
		if err := os.Chtimes(filepath.Join(s.dirs[1], rel), at, at); err != nil {
			t.Fatal(err)
		}
	}
	for name, when := range map[string]time.Time{"with its date": at, "with another date": at.Add(time.Hour)} {
		put(damaged, when)
		if err := s.move(t.Context(), show, 1, nil); err == nil || !strings.Contains(err.Error(), "conteúdos diferentes (MD5)") {
			t.Errorf("%s: %v", name, err)
		}
		s.want("1:"+rel, "2:"+rel)

		put(raw, when)
		s.mustMove(show, 1)
		s.want("2:" + rel)
		s.put(0, rel, string(raw))
		if err := os.Chtimes(file, at, at); err != nil {
			t.Fatal(err)
		}
	}

	// Where nobody tells the MD5, they are taken for copies as before.
	put(damaged, at)
	s.opts.RcloneBin = fakeRclone(t, `[ $1 = lsjson ] && { rclone "$@" | sed 's/"md5": *"[0-9a-f]*"//'; exit; }`)
	s.mustMove(show, 1)
	s.want("2:" + rel)
}

// The new file of a join is compared once more before the old ones go, with
// what was sent the last time and not with all that was sent.
func TestJoinThatArrivesDamaged(t *testing.T) {
	s := newSpread(t, 1)
	s.upload(map[string]string{"ep1.mkv": "um"}, archive.IfExistsAdd)
	s.upload(map[string]string{"ep2.mkv": "dois"}, archive.IfExistsAdd)
	once := filepath.Join(t.TempDir(), "once")
	tr := s.mustJoin(s.at(0, showRel), func(o *archive.JoinOptions) {
		o.RcloneBin = fakeRclone(t, `[ $1 = rcat ] && [ ! -e '`+once+`' ] && { touch '`+once+`'; cat > /dev/null; echo 'Failed to rcat: corrupted on transfer: md5 hashes differ' >&2; exit 1; }`)
	})
	if w := tr.Snapshot().Warnings; len(w) != 1 || !strings.Contains(w[0], "precisou ser enviado de novo") {
		t.Errorf("warned %q", w)
	}
	s.want("1:" + showRel)
	if got := s.restored(s.at(0, showRel)); !sameTree(got, map[string]string{"ep1.mkv": "um", "ep2.mkv": "dois"}) {
		t.Errorf("restored %q", got)
	}
}

// What is cut short in a folder would be in the way of the next try.
func TestUploadThatIsCutShort(t *testing.T) {
	asked := filepath.Join(t.TempDir(), "asked")
	bin := fakeRclone(t, `case "$all" in cat*--count\ 16*) : > '`+asked+`';; esac`)
	s := newAccounts(t, 1)
	_, flags := drivetest.Serve(t)
	files := map[string]string{"ep1.mkv": strings.Repeat("0123456789abcdef", 1<<20)}
	for name, opts := range map[string]transfer.StreamOptions{
		"a folder":     {RemoteDir: s.remotes[0], RcloneFlags: s.opts.RcloneFlags},
		"Google Drive": {RemoteDir: "gd:Animes", RcloneFlags: flags},
	} {
		opts.Password, opts.RcloneBin = partsPass, bin
		plan := planOf(t, files)
		if err := os.Truncate(plan.Items[0].LocalPath, 10<<20); err != nil {
			t.Fatal(err)
		}
		if _, err := archive.Upload(t.Context(), nil, plan, opts, archive.IfExistsAdd); err == nil || !strings.Contains(err.Error(), "tamanho incorreto") {
			t.Errorf("%s: %v", name, err)
		}
		if _, err := os.Stat(asked); (err == nil) != (name == "a folder") {
			t.Errorf("%s was asked what is there: %v", name, err == nil)
		}
		_ = os.Remove(asked)
		if res, err := archive.Upload(t.Context(), nil, planOf(t, files), opts, archive.IfExistsAdd); err != nil || res.FilesCount != 1 {
			t.Errorf("%s, then: %+v, %v", name, res, err)
		}
	}
}

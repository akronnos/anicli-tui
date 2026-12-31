package cli

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/config"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/queue"
	"anicli-tui/internal/seasons"
	"anicli-tui/internal/seasons/seasonstest"
	"anicli-tui/internal/transfer"
	"anicli-tui/internal/transfer/mkvtest"
)

func TestSecondCopyCommands(t *testing.T) {
	if _, err := exec.LookPath("rclone"); err != nil {
		t.Skip("rclone isn't available")
	}
	t.Setenv("RCLONE_CONFIG", filepath.Join(t.TempDir(), "rclone.conf")) // never the user's remotes
	t.Setenv("ANICLI_CONFIG_DIR", t.TempDir())
	t.Setenv("ANICLI_DATA_DIR", t.TempDir())
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	t.Setenv("ANICLI_PASSWORD", "right")
	seasonstest.Serve(t, &seasons.APIURL)
	t.Cleanup(func() { archive.SetBackupRemotes(nil) })
	dir := t.TempDir()
	remote, to := ":local:"+dir, filepath.Join(t.TempDir(), "Second")

	says := func(fails bool, want []string, args ...string) (stdout string) {
		t.Helper()
		var out, warn strings.Builder
		root := NewRootCmd(nil)
		root.SetArgs(args)
		root.SetOut(&out)
		root.SetErr(&warn)
		err := root.Execute()
		if (err != nil) != fails {
			t.Errorf("anicli %q: %v", args, err)
		}
		all := warn.String() + out.String()
		if err != nil {
			all += err.Error()
		}
		for _, w := range want {
			if !strings.Contains(all, w) {
				t.Errorf("anicli %q doesn't say %q:\n%s", args, w, all)
			}
		}
		return out.String()
	}

	says(true, []string{"no remote is set"}, "backup", "copy")
	says(true, []string{"no remote is set"}, "backup", "check")
	says(false, nil, "config", "set", "default_remote", remote)
	says(true, []string{"where the second copy goes is missing"}, "backup", "copy")
	says(true, []string{"where the second copy goes is missing"}, "backup", "check", "--second")
	says(true, []string{"is the backup's already"}, "config", "set", "second_copy", dir+"/Second")
	says(true, []string{"is the backup's already"}, "backup", "copy", "--to", dir)
	says(false, []string{"is on the same disk as the system"}, "config", "set", "second_copy", to+"/")
	if s, err := config.Load(); err != nil || s.SecondCopy != to {
		t.Fatalf("saved %q, %v", s.SecondCopy, err)
	}

	uploadTo(t, remote, "right", "Eighty", numbered("86 Eighty-Six/86 - %02d.mkv", 3))
	uploadTo(t, remote, "right", "Show", numbered("Show/Show - %02d.mkv", 2))
	uploadTo(t, remote, "another", "Old", []string{"Old/01.mkv"})
	if err := catalog.SaveCache(backupTestCatalog()); err != nil {
		t.Fatal(err)
	}

	says(false, []string{"Second copy in " + to + ": nothing yet\nWithout a second copy: 3, with ", "\n  " + remote + "/Letra S/Show.tar.enc · ", "`anicli backup copy` copies them all"}, "backup")
	says(false, []string{"✓ 1 container(s) copied to " + to}, "backup", "copy", "Show.tar.enc")
	kept := func(rel string) (same bool) {
		a, _ := os.ReadFile(filepath.Join(dir, rel))
		b, err := os.ReadFile(filepath.Join(to, rel))
		return err == nil && slices.Equal(a, b)
	}
	if !kept("Letra S/Show.tar.enc") || kept("Letra E/Eighty.tar.enc") {
		t.Fatal("not only the one that was named was copied")
	}
	// All of it: the one with another password goes too, but nobody looks into it.
	says(false, []string{"✓ 2 container(s) copied to " + to, "; 1 already there; 1 file(s) not looked into"}, "backup", "copy")
	if !kept("Letra E/Eighty.tar.enc") {
		t.Error("not all were copied")
	}
	var got struct {
		Damaged []damagedJSON
		Second  struct {
			Place      string
			Containers int
			Lacks      []struct{ Container string }
		} `json:"second_copy"`
	}
	if err := json.Unmarshal([]byte(says(false, nil, "backup", "--json")), &got); err != nil || got.Second.Place != to || got.Second.Containers != 3 || len(got.Second.Lacks) != 0 || got.Damaged == nil {
		t.Errorf("%v: %+v", err, got)
	}

	// The disk changed something: only reading it again tells.
	there := filepath.Join(to, "Letra S", "Show.tar.enc")
	raw, err := os.ReadFile(there)
	st, serr := os.Stat(there)
	if err != nil || serr != nil {
		t.Fatal(err, serr)
	}
	if os.WriteFile(there, raw[:len(raw)-1100], 0o644) != nil || os.Chtimes(there, st.ModTime(), st.ModTime()) != nil {
		t.Fatal("can't cut it")
	}
	says(true, []string{"Damaged:\n  Show.tar.enc (it is cut", "not everything worked: see above"}, "backup", "check", "--second", "Letra S/Show.tar.enc")
	says(true, []string{"Damaged:\n  Show.tar.enc (it is cut"}, "backup", "check", "--second", "--again")
	says(false, []string{"\nDamaged: 1\n  " + remote + "/Letra S/Show.tar.enc, in the second copy: it is cut", "\nWithout a second copy: 1, with "}, "backup")
	says(false, []string{"✓ 1 container(s) copied to " + to}, "backup", "copy", "Show.tar.enc")
	if !kept("Letra S/Show.tar.enc") {
		t.Error("the damaged one stayed")
	}
	says(false, []string{"1 checked before"}, "backup", "check", "Show.tar.enc")
	says(false, []string{"1 whole file(s)"}, "backup", "check", "--again", "Show.tar.enc")

	// An episode that was damaged before it was sent: the container is whole.
	bad := filepath.Join(t.TempDir(), "Merged", "Merged - 02.mkv")
	if err := errors.Join(os.MkdirAll(filepath.Dir(bad), 0o755), os.WriteFile(bad, mkvtest.Episode(20, 8), 0o644)); err != nil {
		t.Fatal(err)
	}
	const wrong = "Merged - 02.mkv: damaged at 00:08: audio jpn"
	says(true, []string{"Damaged episodes, to be merged or downloaded again:\n  " + wrong + "\n"}, "backup", "check", filepath.Dir(bad))
	says(true, []string{"Damaged episodes, to be merged or downloaded again:\n  " + wrong + "\n"}, "backup", "check", bad)
	t.Chdir(filepath.Dir(filepath.Dir(bad)))
	says(true, []string{"Merged was looked for in the backup. For the folder of this device: anicli backup check ./Merged\n"}, "backup", "check", "Merged")
	says(true, []string{wrong}, "backup", "check", "./Merged")
	plan, err := transfer.BuildLocalPlan([]string{filepath.Dir(bad)})
	if err == nil {
		_, err = archive.Upload(t.Context(), nil, plan, transfer.StreamOptions{RemoteDir: remote, ContainerName: "Merged", Password: "right", DriveChunkSize: "8M"}, archive.IfExistsAdd)
	}
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		says(true, []string{"Damaged episodes, to be merged or downloaded again:\n  Merged.tar.enc · " + wrong + "\n", "not everything worked: see above"}, "backup", "check", "Merged.tar.enc")
	}
	says(false, []string{"\nDamaged episodes, to be merged or downloaded again: 1\n  Merged.tar.enc · " + wrong + "\n"}, "backup")
	var videos struct {
		Damaged       []any
		DamagedVideos []struct {
			Container, Path, Wrong string
			Size                   int64
		} `json:"damaged_videos"`
	}
	if err := json.Unmarshal([]byte(says(false, nil, "backup", "--json")), &videos); err != nil || len(videos.Damaged) != 0 || len(videos.DamagedVideos) != 1 || videos.DamagedVideos[0].Container != remote+"/Letra M/Merged.tar.enc" || videos.DamagedVideos[0].Path != "Merged/Merged - 02.mkv" {
		t.Errorf("%v: %+v", err, videos)
	}
	says(false, []string{"✓ 1 container(s) copied to " + to}, "backup", "copy", "Merged.tar.enc")

	// A disk that isn't there, which isn't taken for an empty one.
	if err := os.Rename(to, to+" outside"); err != nil {
		t.Fatal(err)
	}
	says(true, []string{"is the disk connected?", "use --anew"}, "backup", "copy", "Show.tar.enc")
	says(true, []string{"is the disk connected?"}, "backup", "check", "--second")
	says(false, []string{"✓ 1 container(s) copied"}, "backup", "copy", "--anew", "Show.tar.enc")
	says(false, []string{"✓ 1 container(s) copied to " + to + " another"}, "backup", "copy", "--to", to+" another", "Show.tar.enc")
	if s, err := config.Load(); err != nil || s.SecondCopy != to {
		t.Errorf("--to was kept: %q, %v", s.SecondCopy, err)
	}
	if archive.KnownSecond(to) == nil || archive.KnownSecond(to+" another") == nil {
		t.Error("what is at one of the places was forgotten")
	}
}

// A copy that is running gives way to what else is in the queue.
func TestTheQueueLetsOthersGoFirst(t *testing.T) {
	if _, err := exec.LookPath("rclone"); err != nil {
		t.Skip("rclone isn't available")
	}
	t.Setenv("RCLONE_CONFIG", filepath.Join(t.TempDir(), "rclone.conf"))
	t.Setenv("ANICLI_CONFIG_DIR", t.TempDir())
	t.Setenv("ANICLI_DATA_DIR", t.TempDir())
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	t.Setenv("ANICLI_PASSWORD", "right")
	t.Cleanup(func() { archive.SetBackupRemotes(nil) })
	remote, to, dest := ":local:"+t.TempDir(), filepath.Join(t.TempDir(), "Second"), t.TempDir()
	if err := config.Save(config.Settings{DefaultRemote: remote, SecondCopy: to}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"One", "Two", "Four"} {
		uploadTo(t, remote, "right", name, []string{name + "/ep1.mkv"})
	}
	src := filepath.Join(t.TempDir(), "Show")
	if os.Mkdir(src, 0o755) != nil || os.WriteFile(filepath.Join(src, "ep01.mkv"), []byte("video"), 0o644) != nil {
		t.Fatal("can't write")
	}
	q, err := queue.Open()
	if err != nil {
		t.Fatal(err)
	}
	for _, j := range []queue.Job{
		{Kind: queue.Copy, Label: "Copy", Targets: []string{remote}, RemoteDir: to},
		{Kind: queue.Download, Label: "↓ Show", Targets: []string{paths.FormatLocalTarget(src)}, DestDir: dest},
	} {
		if _, err := q.Add(j); err != nil {
			t.Fatal(err)
		}
	}
	q.Close()
	var out strings.Builder
	root := NewRootCmd(nil)
	root.SetArgs([]string{"queue", "run"})
	root.SetOut(&out)
	root.SetErr(&out)
	if err := root.Execute(); err != nil {
		t.Fatal(err, out.String())
	}
	at := func(s string) int { return strings.Index(out.String(), s) }
	if a, b, c := at("… Copy: let the other transfers go first, and goes on later\n"), at("✓ ↓ Show\n"), at("✓ Copy\n"); a < 0 || b < a || c < b {
		t.Errorf("printed:\n%s", out.String())
	}
	if all, _ := filepath.Glob(filepath.Join(to, "*", "*.tar.enc")); len(all) != 3 {
		t.Errorf("copied %q", all)
	}
}

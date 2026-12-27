package archive_test

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/anitsu/anitsutest"
	"anicli-tui/internal/archive"
	"anicli-tui/internal/once"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/transfer"
)

// folder puts files in a folder called name, on disk, and returns it as a target.
func folder(t *testing.T, name string, files map[string]string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), name)
	for rel, data := range files {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return paths.FormatLocalTarget(dir)
}

// everywhere is what the remotes of s have, by path.
func (s spread) everywhere() map[string]string {
	all := make(map[string]string)
	for i, dir := range s.dirs {
		for p, data := range readTree(s.t, dir) {
			all[fmt.Sprintf("%d/%s", i, p)] = data
		}
	}
	return all
}

// putBack leaves the remotes of s with what was there.
func (s spread) putBack(was map[string]string) {
	s.t.Helper()
	for i, dir := range s.dirs {
		for p := range readTree(s.t, dir) {
			if _, there := was[fmt.Sprintf("%d/%s", i, p)]; !there {
				if err := os.Remove(filepath.Join(dir, p)); err != nil {
					s.t.Fatal(err)
				}
			}
		}
		for p, data := range was {
			if rel, ok := strings.CutPrefix(p, fmt.Sprintf("%d/", i)); ok {
				if err := os.WriteFile(filepath.Join(dir, rel), []byte(data), 0o644); err != nil {
					s.t.Fatal(err)
				}
			}
		}
	}
}

// told is what a preview says of one answer, or what an upload did.
type told struct {
	files  int
	target string
	why    string // it isn't sent
}

func (s spread) ahead(client *anitsu.Client, targets []string, opts archive.MixedStreamOptions) (*archive.UploadPreview, error) {
	s.t.Helper()
	was := s.everywhere()
	p, err := archive.PreviewUpload(s.t.Context(), client, targets, opts)
	if !maps.Equal(s.everywhere(), was) {
		s.t.Error("looking changed the remotes")
	}
	return p, err
}

// asTold checks with each answer that an upload of targets does what is told
// of it beforehand, and returns that.
func (s spread) asTold(client *anitsu.Client, targets []string, opts archive.MixedStreamOptions) *archive.UploadPreview {
	s.t.Helper()
	p, err := s.ahead(client, targets, opts)
	if err != nil {
		s.t.Fatal(err)
	}
	was := s.everywhere()
	for _, answer := range []archive.IfExists{archive.IfExistsAdd, archive.IfExistsReplace, archive.IfExistsSkip} {
		sends := p.Sends(answer)
		says := told{files: sends.Files + sends.Folders, target: sends.Target}
		if says.files == 0 {
			says.target = ""
		}
		if says.why = archive.NoRoomFor(s.t.Context(), []*archive.UploadPreview{p}, answer, opts.StreamOptions); says.why != "" {
			says = told{why: "it doesn't fit " + says.why}
		} else if p.Unread != nil && answer == archive.IfExistsAdd {
			says = told{why: p.Unread.Error()}
		}

		opts.IfExists = answer
		opts.Tracker = transfer.NewTracker("t", nil)
		res, err := archive.StreamMixed(s.t.Context(), client, targets, opts)
		did := told{files: res.FilesCount, target: res.RemoteTarget}
		if err != nil {
			did = told{why: err.Error()}
		} else if res.Skipped {
			did = told{}
		}
		if says != did {
			s.t.Errorf("%s: told %+v, did %+v", answer, says, did)
		}
		if answer == archive.IfExistsAdd && err == nil && res.FilesPresent != p.Present {
			s.t.Errorf("%d were there, told %d", res.FilesPresent, p.Present)
		}
		s.putBack(was)
	}
	return p
}

func TestPreviewIsWhatAnUploadDoes(t *testing.T) {
	s := newSpread(t, 1)
	opts := archive.MixedStreamOptions{StreamOptions: s.opts}
	three := folder(t, "Show", map[string]string{"S1/ep1.mkv": "one", "S1/ep2.mkv": "two", "S1/ep3.mkv": "three!"})
	place := s.remotes[0] + "/Letra S/Show.tar.enc"

	p := s.asTold(nil, []string{three}, opts)
	if p.There != nil || p.Place != place || p.Name != "Show.tar.enc" || p.All.Files != 3 || p.All.Bytes != 12 {
		t.Errorf("a new one: %+v", p)
	}

	s.upload(map[string]string{"S1/ep1.mkv": "one", "S1/ep2.mkv": "two, but another", "S1/ep9.mkv": "nine", "cover.jpg": "cover"}, archive.IfExistsAdd)
	p = s.asTold(nil, []string{three}, opts)
	if p.There == nil || p.Place != place || p.Lacks.Files != 2 || p.Lacks.Bytes != int64(len("two"+"three!")) || p.Changed != 1 || p.Present != 1 || p.Lost != 2 {
		t.Errorf("added to one: %+v", p)
	}
	opts.IncludeCovers = true
	if p, err := s.ahead(nil, []string{three}, opts); err != nil || p.Lost != 1 || p.Lacks.Files != 2 {
		t.Errorf("its cover comes again with the upload: %+v, %v", p, err)
	}
	opts.IncludeCovers = false

	one := folder(t, "Show", map[string]string{"S1/ep1.mkv": "one"})
	if p := s.asTold(nil, []string{one}, opts); p.Lacks.Files != 0 || p.Present != 1 || p.Lost != 3 {
		t.Errorf("nothing new: %+v", p)
	}

}

// Its name decides what an upload finds, and the password what can be told.
func TestPreviewUnderOtherNamesAndPasswords(t *testing.T) {
	s := newSpread(t, 1)
	opts := archive.MixedStreamOptions{StreamOptions: s.opts}
	three := folder(t, "Show", map[string]string{"S1/ep1.mkv": "one", "S1/ep2.mkv": "two", "S1/ep3.mkv": "three!"})
	s.upload(map[string]string{"S1/ep1.mkv": "one"}, archive.IfExistsAdd)

	named := opts
	named.ContainerName = "Shwo" // a slip
	if p := s.asTold(nil, []string{three}, named); p.There != nil || p.Place != s.remotes[0]+"/Letra S/Shwo.tar.enc" {
		t.Errorf("under a name that isn't there: %+v", p)
	}
	apart := s.asTold(nil, []string{three, folder(t, "Other", map[string]string{"x.mkv": "x"})}, opts)
	if apart.There != nil || apart.Name == "Show.tar.enc" || apart.All.Files != 4 { // of the folder that both are in
		t.Errorf("two folders together: %+v", apart)
	}

	locked := opts
	locked.Password = "another"
	p := s.asTold(nil, []string{three}, locked)
	if p.Unread == nil || !strings.Contains(p.Unread.Error(), "can't be opened with this password") || p.Sends(archive.IfExistsAdd).Files != 0 || p.Sends(archive.IfExistsReplace).Files != 3 {
		t.Errorf("with another password: %+v", p)
	}
	// As one after the other is typed in a window.
	ctx := once.With(t.Context(), &once.Memory{})
	for _, o := range []archive.MixedStreamOptions{locked, opts, locked} {
		p, err := archive.PreviewUpload(ctx, nil, []string{three}, o)
		if err != nil || (p.Unread != nil) != (o.Password == "another") {
			t.Errorf("with %q: %+v, %v", o.Password, p, err)
		}
	}
}

// Empty folders go too, and a re-encoded video counts by its name.
func TestPreviewOfFoldersAndReencodedVideos(t *testing.T) {
	s := newSpread(t, 1)
	opts := archive.MixedStreamOptions{StreamOptions: s.opts}
	s.upload(map[string]string{"ep1.mkv": "one"}, archive.IfExistsAdd)
	show := folder(t, "Show", map[string]string{"ep1.mkv": "one"})
	if p := s.asTold(nil, []string{show, paths.FormatDirTarget("Show/Extras")}, opts); p.All.Folders != 1 || p.Lacks.Folders != 1 || p.Lacks.Files != 0 {
		t.Errorf("an empty folder: %+v", p)
	}

	opts.Reencode.Enabled = true
	larger := folder(t, "Show", map[string]string{"ep1.mp4": "one, larger", "ep2.mp4": "two"})
	if p, err := s.ahead(nil, []string{larger}, opts); err != nil || p.Lacks.Files != 1 || p.Present != 1 || p.Changed != 0 || p.Lacks.Bytes != 3 {
		t.Errorf("re-encoded: %+v, %v", p, err)
	}
}

// Each remote is looked at, and what is added goes where the upload has it go.
func TestPreviewOverSeveralRemotes(t *testing.T) {
	s := newSpread(t, 2)
	s.opts.RemoteDir, s.opts.RemoteChosen = s.remotes[1], true
	s.upload(map[string]string{"ep1.mkv": "one"}, archive.IfExistsAdd)
	files := []string{folder(t, "Show", map[string]string{"ep1.mkv": "one", "ep2.mkv": "two"})}

	s.opts.RemoteDir, s.opts.RemoteChosen = s.remotes[0], false
	p := s.asTold(nil, files, archive.MixedStreamOptions{StreamOptions: s.opts})
	if want := s.remotes[1] + "/Letra S/Show.part2.tar.enc"; p.Lacks.Target != want || !strings.HasPrefix(p.Place, s.remotes[1]) {
		t.Errorf("it goes to %s and is in %s, want %s", p.Lacks.Target, p.Place, want)
	}
	s.opts.RemoteChosen = true
	p = s.asTold(nil, files, archive.MixedStreamOptions{StreamOptions: s.opts})
	if want := s.remotes[0] + "/Letra S/Show.part2.tar.enc"; p.Lacks.Target != want || p.All.Target != s.remotes[0]+"/Letra S/Show.tar.enc" {
		t.Errorf("to the remote that was chosen: %s and %s, want %s", p.Lacks.Target, p.All.Target, want)
	}

	s.opts.RemoteDir = "nosuch:Animes"
	if p, err := s.ahead(nil, files, archive.MixedStreamOptions{StreamOptions: s.opts}); err == nil {
		t.Errorf("a remote that can't be read has %+v", p)
	}
}

// Files of another container are chosen by their paths in it, renamed ones too.
func TestPreviewOfFilesOfAContainer(t *testing.T) {
	s := newSpread(t, 1)
	s.upload(map[string]string{"S1/ep1.mkv": "one", "S1/ep2.mkv": "second", "S2/ep1.mkv": "three"}, archive.IfExistsAdd)
	from := s.remotes[0] + "/Letra S/Show.tar.enc"
	opts := archive.MixedStreamOptions{StreamOptions: s.opts}
	opts.ContainerName = "Copy"
	if p := s.asTold(nil, []string{paths.FormatRemotePartialTarget(from, "Show/S1")}, opts); p.There != nil || p.All.Files != 2 || p.All.Bytes != 9 {
		t.Errorf("a folder of it: %+v", p)
	}
	renamed := paths.FormatRemotePartialTarget(from, "Show/S1/ep1.mkv") + " => Show/S1/ep2.mkv"
	opts.ContainerName = "Show"
	if p := s.asTold(nil, []string{renamed}, opts); p.There == nil || p.Lacks.Files != 1 || p.Changed != 1 {
		t.Errorf("one that takes another's name: %+v", p)
	}
	if _, err := s.ahead(nil, []string{paths.FormatRemotePartialTarget(from, "Show/S9")}, opts); err == nil {
		t.Error("nothing was taken for something")
	}
}

// A remote that is full is told in the words with which the upload is refused.
func TestPreviewOfWhatDoesNotFit(t *testing.T) {
	s := newSpread(t, 1)
	s.upload(map[string]string{"ep1.mkv": strings.Repeat("x", 3000)}, archive.IfExistsAdd)
	s.opts.RcloneBin = fakeRclone(t, `case "$all" in about*) echo '{"free": 1000, "total": 20000, "used": 19000}'; exit;; esac`)
	opts := archive.MixedStreamOptions{StreamOptions: s.opts}
	files := folder(t, "Show", map[string]string{"ep1.mkv": strings.Repeat("x", 3000), "ep2.mkv": strings.Repeat("y", 2000)})
	p := s.asTold(nil, []string{files}, opts)
	if why := archive.NoRoomFor(t.Context(), []*archive.UploadPreview{p}, archive.IfExistsAdd, s.opts); !strings.Contains(why, "the upload has 2.0 KiB, and there are 1000 B free") {
		t.Errorf("added: %q", why)
	}

	// Each fits alone.
	var two []*archive.UploadPreview
	for _, name := range []string{"One", "Two"} {
		p, err := s.ahead(nil, []string{folder(t, name, map[string]string{"a.mkv": strings.Repeat("z", 600)})}, opts)
		if err != nil {
			t.Fatal(err)
		}
		if why := archive.NoRoomFor(t.Context(), []*archive.UploadPreview{p}, archive.IfExistsAdd, s.opts); why != "" {
			t.Errorf("%s: %s", name, why)
		}
		two = append(two, p)
	}
	if why := archive.NoRoomFor(t.Context(), two, archive.IfExistsAdd, s.opts); !strings.Contains(why, "the upload has 1.2 KiB") {
		t.Errorf("both: %q", why)
	}
}

// A window asks for the size of what was chosen, for what an upload would do,
// and again with every choice. The cloud and the remotes are asked once.
func TestPreviewAsksOnce(t *testing.T) {
	s := newSpread(t, 1)
	calls := filepath.Join(t.TempDir(), "calls")
	s.opts.RcloneBin = fakeRclone(t, `echo "$all" >> '`+calls+`'`)
	cloud := anitsutest.Serve(t, map[string][]byte{
		"Animes/Letra S/Show/S1/ep1.mkv": []byte("one"),
		"Animes/Letra S/Show/S1/ep2.mkv": []byte("two"),
		"Animes/Letra S/Show/S2/ep1.mkv": []byte("three"),
	})
	s.upload(map[string]string{"S1/ep1.mkv": "one"}, archive.IfExistsAdd)
	opts := archive.MixedStreamOptions{StreamOptions: s.opts}
	targets := []string{"Animes/Letra S/Show"}
	if p := s.asTold(cloud.Client, targets, opts); p.Lacks.Files != 2 || p.Present != 1 {
		t.Fatalf("of the cloud: %+v", p)
	}
	episode := s.asTold(cloud.Client, []string{"Animes/Letra S/Show/S1/ep2.mkv"}, opts)
	if episode.There == nil || episode.Lacks.Files != 1 || episode.All.Files != 1 {
		t.Fatalf("an episode: %+v", episode)
	}

	asked := func() (folders, rclone int) {
		data, _ := os.ReadFile(calls)
		return len(cloud.Listed()), strings.Count(string(data), "\n")
	}
	ctx := once.With(context.Background(), &once.Memory{})
	look := func(opts archive.MixedStreamOptions) *archive.UploadPreview {
		t.Helper()
		p, err := archive.PreviewUpload(ctx, cloud.Client, targets, opts)
		if err != nil {
			t.Fatal(err)
		}
		archive.NoRoomFor(ctx, []*archive.UploadPreview{p}, archive.IfExistsAdd, opts.StreamOptions)
		return p
	}
	was, _ := asked()
	if _, err := archive.ComputeMixedSize(ctx, cloud.Client, targets, nil, "", nil, ""); err != nil {
		t.Fatal(err)
	}
	size, before := asked()
	if n := size - was; n != 3 { // Show, S1 and S2
		t.Errorf("its size takes %d questions: %q", n, cloud.Listed()[was:])
	}
	look(opts)
	folders, first := asked()
	if folders != size || first == before {
		t.Errorf("then the cloud was asked %d times more, and rclone %d", folders-size, first-before)
	}
	other := opts
	other.ContainerName = "Sole One" // of the same letter
	if p := look(other); p.There != nil {
		t.Errorf("%+v", p)
	}
	if p := look(opts); p.Lacks.Files != 2 {
		t.Errorf("%+v", p)
	}
	if again, rclone := asked(); again != folders || rclone != first {
		data, _ := os.ReadFile(calls)
		t.Errorf("asked again: %d folders, and rclone:\n%s", again-folders, strings.Join(strings.Split(string(data), "\n")[first:], "\n"))
	}
	if slices.Contains(cloud.Listed(), "Animes/Letra S") {
		t.Error("the folder it is in was listed")
	}
}

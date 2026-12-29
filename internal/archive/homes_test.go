package archive_test

import (
	"slices"
	"strings"
	"testing"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/transfer"
)

// An upload that would make a new container is told which ones have the anime, and
// going there is what it is told: checked with an upload.
func TestHomesOfAnUpload(t *testing.T) {
	s := newSpread(t, 2)
	send := func(name string, opts transfer.StreamOptions) string {
		t.Helper()
		opts.ContainerName = name
		res, err := archive.StreamMixed(t.Context(), nil, []string{folder(t, "Show", map[string]string{"ep1.mkv": "one"})}, archive.MixedStreamOptions{StreamOptions: opts})
		if err != nil {
			t.Fatal(err)
		}
		return res.RemoteTarget
	}
	second, flat := s.opts, s.opts
	second.RemoteDir, second.RemoteChosen = s.remotes[1], true
	flat.RemoteDir, flat.Flat = s.remotes[0]+"/Elsewhere", true
	near, far, apart := send("Abbr", s.opts), send("Other[note]", second), send("Abbr", flat)
	gone := s.remotes[0] + "/Letra S/Gone.tar.enc"

	var asked []string
	opts := archive.MixedStreamOptions{StreamOptions: s.opts}
	opts.Homes = func(name string, files []string) []string {
		asked = append(asked, name, strings.Join(files, "|"))
		return []string{gone, near, far, near, apart}
	}
	show := []string{folder(t, "Show", map[string]string{"ep1.mkv": "one", "ep2.mkv": "two", "cover.jpg": "x"})}
	p, err := s.ahead(nil, show, opts)
	if err != nil || p.There != nil {
		t.Fatalf("%+v, %v", p, err)
	}
	if want := []string{"Show.tar.enc", "Show/ep1.mkv|Show/ep2.mkv"}; !slices.Equal(asked, want) && !slices.Equal(asked, []string{want[0], "Show/cover.jpg|" + want[1]}) {
		t.Errorf("asked for %q", asked)
	}
	type to struct{ target, container, dir string }
	var got []to
	for _, h := range p.Homes {
		got = append(got, to{h.RemotePath, h.Container, h.RemoteDir})
	}
	// The one on the other remote is found by its name alone.
	want := []to{{near, "Abbr", ""}, {far, "Other[note]", ""}, {apart, "Abbr", s.remotes[0] + "/Elsewhere"}}
	if !slices.Equal(got, want) {
		t.Fatalf("homes %+v, want %+v", got, want)
	}
	for _, h := range p.Homes {
		there := opts
		h.Send(&there.StreamOptions)
		seen := s.asTold(nil, show, there)
		if seen.There == nil || seen.There.RemotePath != h.RemotePath || seen.Present != 1 || len(seen.Homes) > 0 {
			t.Errorf("sent to %s: %+v", h.RemotePath, seen)
		}
	}

	// What is taken from a container isn't sent back to it.
	from := []string{paths.FormatRemotePartialTarget(near, "")}
	named := opts
	named.ContainerName = "New"
	if p, err := s.ahead(nil, from, named); err != nil || len(p.Homes) != 2 || p.Homes[0].RemotePath != far {
		t.Errorf("from one of them: %+v, %v", p, err)
	}
	opts.Homes = nil
	if p, err := s.ahead(nil, show, opts); err != nil || len(p.Homes) > 0 {
		t.Errorf("nobody knows: %+v, %v", p, err)
	}
}

// An upload tells of it once a new container is to be made, and only then.
func TestUploadTellsOfNewContainers(t *testing.T) {
	s := newSpread(t, 1)
	show := folder(t, "Show", map[string]string{"ep1.mkv": "one"})
	var told []string
	s.opts.OnNew = func(plan paths.Plan, opts transfer.StreamOptions) {
		if len(s.everywhere()) > 0 {
			t.Error("told after it was made")
		}
		_, target := transfer.ResolveRemoteTarget(opts, plan)
		told = append(told, target)
	}
	for range 2 {
		if _, err := archive.StreamMixed(t.Context(), nil, []string{show}, archive.MixedStreamOptions{StreamOptions: s.opts}); err != nil {
			t.Fatal(err)
		}
	}
	if want := []string{s.remotes[0] + "/Letra S/Show.tar.enc"}; !slices.Equal(told, want) {
		t.Errorf("told of %q, want %q", told, want)
	}
}

package appsync_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"anicli-tui/internal/appsync"
	"anicli-tui/internal/releases"
)

// waits lists what dev waits for: "A B(got)", with * after what it has seen
// something of.
func (s *synced) waits(dev string) string {
	s.t.Helper()
	s.on(dev)
	list, err := releases.Open().List()
	if err != nil {
		s.t.Fatal(err)
	}
	var out []string
	for _, w := range list {
		name := w.Name()
		if w.State == releases.Got {
			name += "(got)"
		}
		if w.Words != "" {
			name += "(" + w.Words + ")"
		}
		if len(w.Seen) > 0 {
			name += "*"
		}
		out = append(out, name)
	}
	slices.Sort(out)
	return strings.Join(out, " ")
}

func (s *synced) waitFor(dev, name string, id int64) string {
	s.t.Helper()
	s.on(dev)
	w, added, err := releases.Open().Add(releases.Wait{Anime: releases.Anime{AniList: id, Names: []string{name}}, Found: []releases.Release{{Key: "k", Title: "[A] " + name + " (BD)", Fit: releases.All}}})
	if err != nil || !added {
		s.t.Fatal(added, err)
	}
	return w.ID
}

// What one device waits for, the others do, and what one doesn't any more
// neither do they. What the sites said stays where it was asked.
func TestReleasesAreAddedUp(t *testing.T) {
	s := &synced{t: t, folder: t.TempDir(), at: time.Now()}
	pc, phone := s.device(), s.device()
	of := func(rep appsync.Report) string {
		for _, it := range rep.Items {
			if it.Kind == appsync.KindReleases {
				return strings.TrimSpace(string(it.Action) + " " + it.Detail)
			}
		}
		return ""
	}
	sync := func(dev, want string, change ...func(*appsync.Options)) appsync.Report {
		t.Helper()
		rep, err := s.run(dev, appsync.ModeMerge, change...)
		if err != nil {
			t.Fatal(err)
		}
		if got := of(rep); got != want {
			t.Errorf("says %q, want %q", got, want)
		}
		return rep
	}
	change := func(dev, id string, f func(*releases.Wait)) {
		t.Helper()
		s.on(dev)
		if err := releases.Open().Change(id, f); err != nil {
			t.Fatal(err)
		}
	}
	both := func(want string) {
		t.Helper()
		for _, dev := range []string{pc, phone} {
			if got := s.waits(dev); got != want {
				t.Errorf("one waits for %q, want %q", got, want)
			}
		}
	}

	sync(pc, "") // nothing to tell
	madoka := s.waitFor(pc, "Madoka", 1)
	sync(pc, "push anime: 1 from this one")
	mushoku := s.waitFor(phone, "Mushoku", 2)
	if rep := sync(phone, "merge anime: 1 from other devices, 1 from this one"); rep.Brought() != "awaited releases" {
		t.Errorf("brought %q", rep.Brought())
	}
	sync(pc, "pull anime: 1 from other devices")
	both("Madoka Mushoku")
	list, err := releases.Open().List() // the phone's
	if err != nil || len(list) != 2 || len(list[0].Found)+len(list[1].Found) != 1 {
		t.Errorf("the sites' answers travelled: %+v, err %v", list, err)
	}

	change(pc, madoka, func(w *releases.Wait) { w.State = releases.Got })
	change(phone, mushoku, func(w *releases.Wait) { w.Words = "dual" })
	sync(pc, "push anime: 1 from this one")
	sync(phone, "merge anime: 1 from other devices, 1 from this one")
	sync(pc, "pull anime: 1 from other devices")
	both("Madoka(got) Mushoku(dual)")

	// Left out, it stays here; and the next one has it.
	change(pc, mushoku, func(w *releases.Wait) { w.State = releases.Gone })
	sync(pc, "", func(o *appsync.Options) { o.IncludeReleases = false })
	sync(phone, "same")
	sync(pc, "push anime: 1 from this one")
	sync(phone, "pull anime: 1 from other devices")
	both("Madoka(got)")
	for _, dev := range []string{pc, phone} {
		if rep := sync(dev, "same"); rep.Pushed || rep.Pulled {
			t.Errorf("with nothing new, sent %v, received %v", rep.Pushed, rep.Pulled)
		}
	}
}

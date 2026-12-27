package appsync_test

import (
	"strings"
	"testing"
	"time"

	"anicli-tui/internal/appsync"
	"anicli-tui/internal/config"
	"anicli-tui/internal/tally"
)

// Each device's numbers are added to the others', however often they sync. As
// they change all the time, they are no reason to sync by themselves, and
// nobody is told that they came.
func TestStatisticsAreAddedUp(t *testing.T) {
	s := &synced{t: t, folder: t.TempDir(), at: time.Now()}
	pc, phone := s.device(), s.device()
	did := func(dev string, n int64) {
		t.Helper()
		s.on(dev)
		if err := tally.Open().Add(tally.Day{Done: n, Received: tally.Flow{Bytes: 100 * n}}); err != nil {
			t.Fatal(err)
		}
	}
	sync := func(dev, want string, change ...func(*appsync.Options)) appsync.Report {
		t.Helper()
		rep, err := s.run(dev, appsync.ModeMerge, change...)
		if err != nil {
			t.Fatal(err)
		}
		got := ""
		for _, it := range rep.Items {
			if it.Kind == appsync.KindStats {
				got = strings.TrimSpace(string(it.Action) + " " + it.Detail)
			}
		}
		if got != want {
			t.Errorf("says %q, want %q", got, want)
		}
		return rep
	}
	total := func(dev string, want int64) {
		t.Helper()
		s.on(dev)
		l, err := tally.Open().Read()
		if d := l.Total(nil); err != nil || d.Done != want || d.Received.Bytes != 100*want {
			t.Errorf("knows of %+v (%v), not of %d transfers", d, err, want)
		}
	}

	sync(pc, "") // nothing to tell
	did(pc, 3)
	sync(pc, "push days: 1 from this one")
	did(phone, 2)
	if rep := sync(phone, "merge days: 1 from other devices, 1 from this one"); rep.Brought() != "" || !rep.Pulled {
		t.Errorf("brought %q, received %v", rep.Brought(), rep.Pulled)
	}
	did(pc, 1)
	sync(pc, "merge days: 1 from other devices, 1 from this one")
	sync(phone, "pull days: 1 from other devices")
	total(pc, 6)
	total(phone, 6)
	for _, dev := range []string{pc, phone, pc} {
		if rep := sync(dev, "same"); rep.Pushed || rep.Pulled {
			t.Errorf("with nothing new, sent %v, received %v", rep.Pushed, rep.Pulled)
		}
	}

	t.Setenv(config.EnvPasswordVar, watchPass)
	s.on(pc)
	if set, err := config.Load(); err != nil {
		t.Fatal(err)
	} else if _, why := appsync.AutomaticStatus(set); why != "" {
		t.Fatalf("no sync by itself: %s", why)
	}
	did(pc, 1)
	if appsync.Due(appsync.Never) {
		t.Error("a transfer is a reason to sync")
	}
	s.saw(pc, 1, 24)
	if !appsync.Due(appsync.Never) {
		t.Fatal("an episode watched is none")
	}
	if rep, err := appsync.Automatic(t.Context(), appsync.Never); err != nil || rep == nil || !rep.Pushed {
		t.Fatalf("synced by itself: %+v, %v", rep, err)
	}
	sync(phone, "pull days: 1 from other devices")
	total(phone, 7)

	did(pc, 1)
	sync(pc, "", func(o *appsync.Options) { o.IncludeStats = false })
	sync(phone, "same")
}

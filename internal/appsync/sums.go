package appsync

import (
	"bytes"
	"strings"

	"anicli-tui/internal/i18n"
	"anicli-tui/internal/releases"
	"anicli-tui/internal/tally"
	"anicli-tui/internal/watch"
)

// sum is something that syncs add up, whatever Mode and Conflict say: what
// one device knows is added to what the others do. Neither side loses
// anything, so there is no conflict.
type sum struct {
	kind  ItemKind
	file  string    // in the bundle
	news  i18n.Text // what is counted, in reports
	brief i18n.Text // what it is, for who didn't ask for the sync; "": they aren't told
	quiet bool      // it is no reason to sync by itself: it goes along with the rest

	export func() ([]byte, error)
	take   func(data []byte) error // adds to what this device has by then
	merge  func(ours, theirs []byte) ([]byte, error)
	count  func(before, after []byte) int
}

var sums = []sum{
	{
		kind: KindWatched, file: "watched/watch.json", news: "episodes", brief: "what you watched",
		export: func() ([]byte, error) { return watch.Open().Export() },
		take:   func(data []byte) error { return watch.Open().Import(data) },
		merge:  watch.Merge, count: watch.News,
	},
	{
		kind: KindReleases, file: "releases/releases.json", news: "anime##plural", brief: "awaited releases",
		export: func() ([]byte, error) { return releases.Open().Export() },
		take:   func(data []byte) error { return releases.Open().Import(data) },
		merge:  releases.Merge, count: releases.Learned,
	},
	{
		// Every transfer changes them, and who watches changes them all the time.
		kind: KindStats, file: "stats/stats.json", news: "days", quiet: true,
		export: func() ([]byte, error) { return tally.Open().Export() },
		take:   func(data []byte) error { return tally.Open().Import(data) },
		merge:  tally.Merge, count: tally.Learned,
	},
}

// plan adds up what both sides have: a push gives this device's to the
// others, a pull theirs to this one, and a merge does both.
func (s sum) plan(opts Options, ours, theirs []byte) (PlanItem, []byte, error) {
	item := PlanItem{Key: string(s.kind), Kind: s.kind, Action: ActionSame}
	both, err := s.merge(ours, theirs)
	if err != nil && opts.Mode == ModePush && opts.Force {
		both, err = s.merge(ours, nil) // theirs can't be read: replaced
	}
	if err != nil {
		return item, nil, i18n.Errorf("%w (`anicli sync push --force` replaces it, `--no-%s` leaves it out)", err, s.kind)
	}
	pull := opts.Mode != ModePush && !bytes.Equal(both, ours)
	push := opts.Mode != ModePull && !bytes.Equal(both, theirs)
	var news []string
	if n := s.count(ours, both); pull && n > 0 {
		news = append(news, i18n.F("%d from other devices", n))
	}
	if n := s.count(theirs, both); push && n > 0 {
		news = append(news, i18n.F("%d from this one", n))
	}
	switch {
	case pull && push:
		item.Action = ActionMerge
	case pull:
		item.Action = ActionPull
	case push:
		item.Action = ActionPush
	}
	if len(news) > 0 {
		item.Detail = i18n.T(s.news) + ": " + strings.Join(news, ", ")
	}
	return item, both, nil
}

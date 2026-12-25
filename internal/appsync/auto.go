package appsync

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"anicli-tui/internal/config"
)

// Syncs that nobody asks for go where the last one by hand went, and carry
// what that one did: lists, settings and all that is added up. They merge,
// which never asks anything.
//
// The sessions stay out. A login renews itself with a code that works once,
// so devices that keep handing theirs to each other end up all logged out.

// Never is the age that no sync reaches.
const Never = time.Duration(math.MaxInt64)

// errNotReady is why syncs don't happen by themselves here.
type errNotReady string

func (e errNotReady) Error() string { return string(e) }

// automatic gives the options of a sync that nobody asked for.
func automatic(s config.Settings, st SyncState) (Options, error) {
	if !s.AutoSync {
		return Options{}, errNotReady("desligado")
	}
	target, _, err := ResolveSyncTarget(s, "")
	if err != nil {
		return Options{}, errNotReady("falta o remoto do sync")
	}
	if st.LastSyncAt.IsZero() || st.RemoteTarget != target && st.RemoteTarget != hiddenSubdirFallback(target) {
		return Options{}, errNotReady("começa depois do primeiro sync feito à mão")
	}
	if effectivePassword(s) == "" {
		return Options{}, errNotReady("falta a senha padrão")
	}
	return Options{
		Mode:            ModeMerge,
		Conflict:        ConflictMerge,
		IncludeSettings: !slices.Contains(st.Without, KindSettings) && st.ItemHashes["settings"] != "",
		IncludeLists:    !slices.Contains(st.Without, KindList),
		IncludeWatched:  !slices.Contains(st.Without, KindWatched),
		IncludeReleases: !slices.Contains(st.Without, KindReleases),
		IncludeStats:    !slices.Contains(st.Without, KindStats),
		automatic:       true,
	}, nil
}

// changedHere tells, by a hash, what opts would send: "" if nothing was
// changed on this device since the last sync.
func changedHere(opts Options, s config.Settings, st SyncState) (string, error) {
	b, _, err := collectLocalBundle(s)
	if err != nil {
		return "", err
	}
	var news []string
	differs := func(key, was, is string) {
		if was != is {
			news = append(news, key+" "+is)
		}
	}
	if opts.IncludeSettings {
		differs("settings", st.ItemHashes["settings"], sha256Hex(b.SettingsRaw))
	}
	if opts.IncludeLists {
		for _, k := range collectAllKeys(st.ItemHashes, "lists/", b.Lists, nil) {
			data, ok := b.Lists[k]
			differs(k, st.ItemHashes[k], hashIfPresent(data, ok))
		}
	}
	for _, sum := range sums {
		if was, data := st.Sums[sum.kind], b.Sums[sum.kind]; !sum.quiet && opts.includes(sum.kind) && (was != "" || len(data) > 0) {
			differs(sum.file, was, sha256Hex(data))
		}
	}
	if news == nil {
		return "", nil
	}
	return sha256Hex([]byte(strings.Join(news, "\n"))), nil
}

// Automatic syncs what was changed here since the last sync, and also what was
// changed elsewhere if that sync is older than maxAge. It gives no report if
// there was no reason to sync, or it isn't to be done here.
func Automatic(ctx context.Context, maxAge time.Duration) (*Report, error) {
	s, err := config.Load()
	if err != nil {
		return nil, err
	}
	st := loadSyncState()
	opts, err := automatic(s, st)
	if err != nil {
		return nil, nil
	}
	if time.Since(st.LastSyncAt) < maxAge {
		if news, err := changedHere(opts, s, st); err != nil || news == "" {
			return nil, err
		}
	}
	rep, err := Run(ctx, opts)
	if err != nil {
		return nil, err
	}
	return &rep, nil
}

// Due tells whether Automatic would sync.
func Due(maxAge time.Duration) bool {
	news, last, err := unsynced()
	return err == nil && (news != "" || time.Since(last) >= maxAge)
}

// unsynced tells, by a hash, what was changed here since the last sync, and
// when that was.
func unsynced() (news string, last time.Time, err error) {
	s, err := config.Load()
	if err != nil {
		return "", last, err
	}
	st := loadSyncState()
	opts, err := automatic(s, st)
	if err != nil {
		return "", last, err
	}
	news, err = changedHere(opts, s, st)
	return news, st.LastSyncAt, err
}

// AWhile is the time after which other devices may have changed something.
const AWhile = 10 * time.Minute

const (
	recent = time.Minute      // a sync that recent needs no other when aniCLI opens
	atMost = 15 * time.Minute // that a change waits for others to follow it
	giveUp = 2 * time.Minute  // on a sync
)

// Auto syncs while aniCLI is open.
type Auto struct {
	opened bool
	news   string    // what was changed here, as of the last look
	since  time.Time // since when there is something
	failed int       // times in a row
	tried  time.Time // when it failed last
}

// Look is to be called about once a minute. It syncs as aniCLI opens, once
// what was changed here is left alone for a minute, and when back says that
// someone is here again after a while. It gives no report if it didn't sync.
func (a *Auto) Look(ctx context.Context, back bool) (*Report, error) {
	news, _, err := unsynced()
	if why := errNotReady(""); errors.As(err, &why) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if a.failed > 0 && time.Since(a.tried) < min(5*time.Minute<<(a.failed-1), time.Hour) {
		return nil, nil
	}
	maxAge := Never
	switch {
	case !a.opened:
		maxAge = recent
	case back:
		maxAge = AWhile
	case news == "":
		a.news, a.since = "", time.Time{}
		return nil, nil
	default:
		same := news == a.news
		if a.since.IsZero() {
			a.since = time.Now()
		}
		if a.news = news; !same && time.Since(a.since) < atMost {
			return nil, nil // more may follow
		}
	}
	ctx, cancel := context.WithTimeout(ctx, giveUp)
	defer cancel()
	rep, err := Automatic(ctx, maxAge)
	if err != nil {
		a.failed, a.tried = min(a.failed+1, 5), time.Now()
		return nil, err
	}
	*a = Auto{opened: true}
	return rep, nil
}

// Failing tells whether the last try failed, not long ago.
func (a *Auto) Failing() bool { return a.failed > 0 && time.Since(a.tried) < atMost }

// AutomaticStatus tells when this device was synced last, and why that isn't
// done by itself ("" if it is).
func AutomaticStatus(s config.Settings) (last time.Time, whyNot string) {
	st := loadSyncState()
	if _, err := automatic(s, st); err != nil {
		whyNot = err.Error()
	}
	return st.LastSyncAt, whyNot
}

// Left tells what the last sync by hand left out.
func Left() []ItemKind { return loadSyncState().Without }

// Brought says in a few words what came from other devices: "" if nothing did.
func (r Report) Brought() string {
	if !r.Pulled {
		return ""
	}
	lists, settings := 0, false
	var what []string
	for _, it := range r.Items {
		if it.Action != ActionPull && it.Action != ActionMerge && it.Action != ActionDeleteLocal {
			continue
		}
		switch it.Kind {
		case KindList:
			lists++
		case KindSettings:
			settings = true
		default:
			if i := slices.IndexFunc(sums, func(s sum) bool { return s.kind == it.Kind }); i >= 0 && sums[i].brief != "" {
				what = append(what, sums[i].brief)
			}
		}
	}
	if lists > 0 {
		what = append(what, fmt.Sprintf("%d lista(s)", lists))
	}
	if settings {
		what = append(what, "configurações")
	}
	if n := len(what); n > 1 {
		return strings.Join(what[:n-1], ", ") + " e " + what[n-1]
	}
	return strings.Join(what, "")
}

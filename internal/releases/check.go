package releases

import (
	"cmp"
	"context"
	"errors"
	"net"
	"net/http"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"anicli-tui/internal/filelock"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/nyaa"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/seadex"
	"anicli-tui/internal/seasons"
	"anicli-tui/internal/tosho"
)

const (
	checkEvery  = 6 * time.Hour
	futureEvery = 24 * time.Hour      // of what hasn't even premiered
	retryAfter  = 30 * time.Minute    // when no site answered
	idsEvery    = 3 * 24 * time.Hour  // for the tables to know a new anime
	animeEvery  = 14 * 24 * time.Hour // for AniList to learn how many episodes it has
	overlap     = 7 * 24 * time.Hour  // how far back of the last check releases are looked for

	defaultPause = 1500 * time.Millisecond // AnimeTosho refused a dozen requests made at once
	maxPages     = 4
)

// Options says how to ask the sites.
type Options struct {
	NyaaURL    string
	HTTPClient *http.Client
	Pause      time.Duration    // between requests to the same site
	Which      func(Wait) bool  // nil: all that is waited for
	OnStep     func(Step)       // before each is asked about
	now        func() time.Time // tests
}

// Step is how far a check has come.
type Step struct {
	Done, Total int
	Wait        Wait // the one asked about now
}

// News is what a check found that the list didn't have, of one wait: only
// what the user waits for, and hasn't been shown.
type News struct {
	Wait     Wait
	Releases []Release
	First    bool // it had never been checked, so it may be old
}

// ErrChecking is returned while another process checks.
var ErrChecking = i18n.Error("another aniCLI is already looking for releases")

// Due reports whether it is time to ask about w again.
func (w Wait) Due(now time.Time) bool {
	since := func(t time.Time) time.Duration {
		if t.After(now) { // the clock was set back
			return checkEvery * 100
		}
		return now.Sub(t)
	}
	if w.State != Waiting || since(w.Tried) < retryAfter {
		return false
	}
	if now.Before(w.Anime.begins()) {
		return since(w.Checked) >= futureEvery
	}
	return since(w.Checked) >= checkEvery
}

// begins is the first day of the month it came out in, or will.
func (a *Anime) begins() time.Time {
	if a.Year == 0 {
		return time.Time{}
	}
	return time.Date(a.Year, time.Month(max(1, a.Month)), 1, 0, 0, 0, 0, time.UTC)
}

// Check asks the sites about what is waited for, one after the other, and
// keeps what they say. It returns what is new; news found before an error
// come along with it.
func (s *Store) Check(ctx context.Context, opts Options) ([]News, error) {
	opts.Pause = cmp.Or(opts.Pause, defaultPause)
	if opts.now == nil {
		opts.now = s.now
	}
	list, err := s.List()
	if err != nil {
		return nil, err
	}
	which := slices.DeleteFunc(list, func(w Wait) bool { return w.State != Waiting || opts.Which != nil && !opts.Which(w) })
	if len(which) == 0 {
		return nil, nil
	}
	lock, held, err := filelock.Try(filepath.Join(filepath.Dir(s.path), "releases.check.lock"))
	if err == nil && !held {
		return nil, ErrChecking
	}
	defer lock.Release()
	// The one that waited for its turn the longest goes first: a round may be
	// cut short.
	slices.SortStableFunc(which, func(a, b Wait) int { return a.Checked.Compare(b.Checked) })

	c := &checker{opts: opts, nyaa: site{name: "Nyaa"}, tosho: site{name: "AnimeTosho"}}
	c.askSeaDex(ctx, which)
	var news []News
	for i, w := range which {
		if opts.OnStep != nil {
			opts.OnStep(Step{Done: i, Total: len(which), Wait: w})
		}
		first := w.Checked.IsZero()
		had := make(map[string]bool, len(w.Found))
		for _, r := range w.Found {
			had[r.Key] = r.Says == nil || !r.Says.Incomplete() // it may have been completed
		}
		c.check(ctx, &w)
		if err := ctx.Err(); err != nil {
			return news, err
		}
		kept, err := s.keep(w)
		if err != nil {
			return news, err
		}
		fresh := slices.DeleteFunc(kept.New(), func(r Release) bool { return had[r.Key] })
		if kept.State == Waiting && len(fresh) > 0 {
			news = append(news, News{Wait: kept, Releases: fresh, First: first})
		}
	}
	return news, nil
}

// keep writes what a check learned of w. The user may have changed their mind
// about it meanwhile.
func (s *Store) keep(w Wait) (kept Wait, err error) {
	err = s.update(func(l *stored) error {
		cur := l.find(w.ID)
		if cur == nil || cur.State != Waiting {
			return nil
		}
		cur.Found, cur.Trouble, cur.IDsAt = w.Found, w.Trouble, w.IDsAt
		if cur.Web == w.Web { // else the sites have to be asked again
			cur.Checked, cur.Tried = w.Checked, w.Tried
		}
		anidb, tvdb := w.Anime.AniDB, w.Anime.TVDB
		if w.AnimeAt.After(cur.AnimeAt) {
			cur.Anime, cur.AnimeAt, cur.Image = w.Anime, w.AnimeAt, cmp.Or(w.Image, cur.Image)
		}
		cur.Anime.AniDB, cur.Anime.TVDB = cmp.Or(anidb, cur.Anime.AniDB), cmp.Or(tvdb, cur.Anime.TVDB)
		cur.tidy()
		kept = *cur
		return nil
	})
	return kept, err
}

// checker asks the sites.
type checker struct {
	opts        Options
	nyaa, tosho site

	seaDex    map[int64]seadex.Entry // by AniList's numbers
	seaDexErr error
}

// askSeaDex asks at once about all that is waited for: a search by name misses
// some of what it has.
func (c *checker) askSeaDex(ctx context.Context, waits []Wait) {
	var ids []int64
	for _, w := range waits {
		if id := w.Anime.AniList; id != 0 && !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	c.seaDex, c.seaDexErr = seadex.Find(ctx, ids)
}

// picks are the releases that SeaDex has for w and anyone can get, nil if it
// wasn't told.
func (c *checker) picks(w *Wait) []Better {
	e, ok := c.seaDex[w.Anime.AniList]
	if !ok && c.seaDexErr != nil || w.Anime.AniList == 0 {
		return nil
	}
	out := []Better{}
	for _, r := range e.Releases {
		if b := pickOf(r); b.Target != "" && b.Hash != "" {
			out = append(out, b)
		}
	}
	return out
}

// pages reads those of the picks that weren't found, for their titles, their
// seeders and their dates.
func (c *checker) pages(ctx context.Context, w *Wait, picks []Better, found map[string]bool) map[string]nyaa.TorrentItem {
	out := make(map[string]nyaa.TorrentItem)
	for _, b := range picks {
		_, id, ok := strings.Cut(b.Target, "/view/")
		if !ok || found[keyOf(b.Hash)] || !w.Web && b.Source != BD && b.Source != Untold {
			continue
		}
		_ = c.nyaa.ask(ctx, c.opts.Pause, func() error { // without it, what SeaDex tells has to do
			it, err := nyaa.Page(ctx, id, nyaa.MetaOptions{BaseURL: c.opts.NyaaURL, HTTPClient: c.opts.HTTPClient})
			if err == nil {
				out[keyOf(b.Hash)] = it
			} else if errors.Is(err, nyaa.ErrNoPage) {
				return nil // the site did answer
			}
			return err
		})
	}
	return out
}

// check learns what there is of w by now.
func (c *checker) check(ctx context.Context, w *Wait) {
	c.refresh(ctx, w)
	c.numbers(ctx, w)

	since := w.Anime.begins()
	if back := w.Checked.Add(-overlap); back.After(since) {
		since = back
	}
	var (
		wg                sync.WaitGroup
		ny                []nyaa.TorrentItem
		to                []tosho.Item
		nyaaErr, toshoErr error
	)
	wg.Add(2)
	go func() { defer wg.Done(); ny, nyaaErr = c.askNyaa(ctx, w, since) }()
	go func() { defer wg.Done(); to, toshoErr = c.askTosho(ctx, w, since) }()
	wg.Wait()
	if ctx.Err() != nil {
		return
	}
	now := c.opts.now()
	w.Tried, w.Trouble = now, ""
	if nyaaErr == nil || toshoErr == nil {
		w.Checked = now
	}
	var trouble []string
	for _, f := range []struct {
		site string
		err  error
	}{{c.nyaa.name, nyaaErr}, {c.tosho.name, toshoErr}, {"SeaDex", c.seaDexErr}} {
		if f.err != nil {
			trouble = append(trouble, f.site+" "+brief(f.err))
		}
	}
	w.Trouble = strings.Join(trouble, "; ")

	picks := c.picks(w)
	found := make(map[string]bool)
	for _, r := range w.Found {
		found[r.Key] = !r.Date.IsZero() // else its page couldn't be read the last time
	}
	for _, it := range ny {
		found[keyOf(it.InfoHash)] = true
	}
	for _, it := range to {
		found[keyOf(it.InfoHash)] = true
	}
	w.sort(ny, to, picks, c.pages(ctx, w, picks, found), now)
}

// refresh asks AniList about the anime again now and then: how many episodes
// it has may not have been known, nor when it comes out.
func (c *checker) refresh(ctx context.Context, w *Wait) {
	var family []seasons.Anime
	var at time.Time
	if w.Anime.MAL != 0 {
		family, at, _ = seasons.Family(ctx, w.Anime.MAL) // kept for two weeks
	} else if c.opts.now().Sub(w.AnimeAt) > animeEvery {
		// MyAnimeList hadn't it, so its relatives aren't known.
		found, err := seasons.Search(ctx, w.Name())
		if err != nil {
			return
		}
		for _, a := range found {
			if a.AniList == w.Anime.AniList {
				family, at = []seasons.Anime{a}, c.opts.now()
			}
		}
	}
	if len(family) == 0 || !at.After(w.AnimeAt) {
		return
	}
	a := Of(family[0], family)
	a.AniDB, a.TVDB = w.Anime.AniDB, w.Anime.TVDB
	w.Anime, w.AnimeAt, w.Image = a, at, cmp.Or(family[0].Image, w.Image)
}

// numbers asks for those that the anime has elsewhere, until they are known.
func (c *checker) numbers(ctx context.Context, w *Wait) {
	if w.Anime.AniDB != 0 || c.opts.now().Sub(w.IDsAt) < idsEvery {
		return
	}
	known, err := lookupIDs(ctx, c.opts.HTTPClient, &w.Anime)
	if err != nil {
		return // the sites are searched by name meanwhile
	}
	w.Anime.AniDB, w.Anime.TVDB, w.IDsAt = known.AniDB, cmp.Or(known.Season, w.Anime.TVDB), c.opts.now()
}

func (c *checker) askNyaa(ctx context.Context, w *Wait, since time.Time) (out []nyaa.TorrentItem, err error) {
	query := w.byName()
	for page := 1; page <= maxPages; page++ {
		var res nyaa.SearchResult
		if err = c.nyaa.ask(ctx, c.opts.Pause, func() (err error) {
			res, err = nyaa.Search(ctx, nyaa.SearchOptions{Query: query, BaseURL: c.opts.NyaaURL, Sort: "id", Page: page, HTTPClient: c.opts.HTTPClient})
			return err
		}); err != nil {
			break
		}
		out = append(out, res.Items...)
		if n := len(res.Items); !res.HasNextPage || n == 0 || res.Items[n-1].Date.Before(since) {
			break
		}
	}
	if len(out) > 0 {
		err = nil // the newest ones came
	}
	return out, err
}

func (c *checker) askTosho(ctx context.Context, w *Wait, since time.Time) (out []tosho.Item, err error) {
	opts := tosho.SearchOptions{AniDBID: w.Anime.AniDB, HTTPClient: c.opts.HTTPClient, Refresh: true}
	switch {
	case opts.AniDBID == 0:
		opts.Query = w.byName()
	case w.Web:
		opts.Sort = "size-d" // whole seasons come before episodes
	default:
		opts.Query = "bd|bluray"
	}
	for opts.Page = 1; opts.Page <= maxPages; opts.Page++ {
		var res tosho.SearchResult
		if err = c.tosho.ask(ctx, c.opts.Pause, func() (err error) {
			res, err = tosho.Search(ctx, opts)
			return err
		}); err != nil {
			break
		}
		out = append(out, res.Items...)
		if n := len(res.Items); !res.HasNextPage || n == 0 || opts.Sort != "" || res.Items[n-1].Date.Before(since) {
			break
		}
	}
	if len(out) > 0 {
		err = nil
	}
	return out, err
}

// byName is what to search for without the anime's number.
func (w *Wait) byName() string {
	switch {
	case !w.Web:
		return w.Anime.query("bd", "bluray", "blu")
	case w.Anime.Film:
		return w.Anime.query()
	}
	return w.Anime.query("batch", "complete", "bd", "bluray", "blu")
}

// sort takes in what the sites answered, and leaves out what isn't of this
// anime. picks are SeaDex's, nil if it didn't answer, and pages what Nyaa has of
// some of them, by their keys.
func (w *Wait) sort(ny []nyaa.TorrentItem, to []tosho.Item, picks []Better, pages map[string]nyaa.TorrentItem, now time.Time) {
	at := make(map[string]int, len(w.Found))
	for i, r := range w.Found {
		if picks != nil && r.Says != nil { // it may not be there any more
			w.Found[i].SeaDex, w.Found[i].Says = false, nil
		}
		at[r.Key] = i
	}
	take := func(hash string, r Release) {
		r.Key = keyOf(cmp.Or(hash, r.Target))
		i, known := at[r.Key]
		if !known {
			r.First = now
			at[r.Key] = len(w.Found)
			w.Found = append(w.Found, r)
			return
		}
		w.Found[i].join(r)
	}
	for _, it := range to {
		r := Release{Target: paths.FormatToshoTarget(it.Source(), ""), Title: it.Title, Site: "AnimeTosho", Size: it.SizeBytes, Files: it.NumFiles, Seeders: it.Seeders, Date: it.Date, SeaDex: it.SeaDex,
			Sure: it.AniDBID != 0 && it.AniDBID == w.Anime.AniDB}
		if m := reRaws.FindStringSubmatch(it.Title); m != nil && !strings.EqualFold(m[1], "erai") {
			r.Subs = NoSubs
		}
		take(it.InfoHash, r)
	}
	for _, it := range ny {
		r := Release{Target: it.Target(), Title: it.Title, Site: "Nyaa", Size: it.SizeBytes, Seeders: it.Seeders, Date: it.Date}
		if !r.Facts().Portuguese {
			switch it.CategoryID {
			case "1_4":
				r.Subs = NoSubs
			case "1_3":
				r.Subs = OtherSub
			}
		}
		take(it.InfoHash, r)
	}

	regular := make(map[string]int) // how many episodes the picks have
	for _, b := range picks {
		key, says := keyOf(b.Hash), b.Says
		regular[key] = b.smaller.of
		i, known := at[key]
		if !known {
			take(b.Hash, Release{Target: b.Target, Site: "Nyaa", Size: b.Total, Title: b.Name(w.Name())})
			i = at[key]
		}
		r := &w.Found[i]
		if it, ok := pages[key]; ok {
			r.Title, r.Seeders, r.Date = it.Title, it.Seeders, it.Date
		}
		r.SeaDex, r.Sure, r.Says, r.Files = true, true, &says, len(b.Files)
		if r.Facts().Source == Untold && b.Source != Untold { // the files tell what the title doesn't
			r.Title = b.Name(w.Name())
		}
	}

	j := newJudge(&w.Anime)
	fit := func(r Release) Fit {
		f := j.judge(r.Facts(), r.Files, r.Size, r.Date, r.Sure)
		if n, picked := regular[r.Key]; picked && f == None { // people put it under this very anime, whatever its title says
			if f = All; n < w.Anime.Episodes {
				f = Some
			}
		}
		return f
	}
	w.Found = slices.DeleteFunc(w.Found, func(r Release) bool {
		t := r.Facts()
		return t.Source == Cam || t.Source != BD && !w.Web || fit(r) == None
	})
	for i := range w.Found {
		w.Found[i].Fit = fit(w.Found[i])
	}
	// Of what came from the web, the episodes that come out every week
	// aren't waited for.
	w.Found = slices.DeleteFunc(w.Found, func(r Release) bool { return r.Fit != All && r.Facts().Source != BD })
	w.tidy()
}

// reRaws finds groups that say they add no subtitles. Erai-raws does.
var reRaws = regexp.MustCompile(`(?i)\[([^\]]*?)[- ]raws?\]`)

// join takes in what a site says of a release that is known. Of one that both
// have, Nyaa's name and page count, as in the rest of anicli.
func (r *Release) join(in Release) {
	if in.Site == r.Site {
		r.Target, r.Title = in.Target, in.Title
	} else if in.Site == "Nyaa" {
		r.Also, r.Target, r.Title, r.Site = r.Target, in.Target, in.Title, in.Site
	} else {
		r.Also = in.Target
	}
	if in.Site == "Nyaa" {
		r.Subs = in.Subs
	}
	if in.Site != "Nyaa" || r.Size == 0 { // whose page rounds it
		r.Size = in.Size
	}
	r.Files, r.Seeders = cmp.Or(in.Files, r.Files), in.Seeders
	r.SeaDex, r.Sure = r.SeaDex || in.SeaDex, r.Sure || in.Sure
	if r.Date.IsZero() {
		r.Date = in.Date
	}
}

// site is asked for one thing at a time.
type site struct {
	name string
	last time.Time // when it answered last
	down int       // how many times in a row it didn't
	err  error
}

// ask has get ask the site, once enough time went by since the last request.
// A site that failed twice in a row isn't asked again: with many waits, its
// silence would take minutes.
func (s *site) ask(ctx context.Context, pause time.Duration, get func() error) error {
	if s.down >= 2 {
		return s.err
	}
	for try := 0; ; try++ {
		rest := time.Until(s.last.Add(pause))
		if try > 0 {
			rest = 8 * pause
		}
		if rest > 0 {
			select {
			case <-time.After(rest):
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		err := get()
		s.last = time.Now()
		if err == nil {
			s.down = 0
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var answer *tosho.HTTPError
		if try == 0 && errors.As(err, &answer) && answer.Code == http.StatusTooManyRequests {
			continue
		}
		s.down, s.err = s.down+1, err
		return err
	}
}

// brief says in a few words why a site didn't answer: the address it was
// asked at is long, and tells nothing.
func brief(err error) string {
	var answer *tosho.HTTPError
	var request net.Error // also when it isn't one of net/http's
	var other *seadex.HTTPError
	if errors.As(err, &other) {
		answer = &tosho.HTTPError{Code: other.Code}
		err = answer
	}
	switch {
	case errors.As(err, &answer) && answer.Code == http.StatusTooManyRequests:
		return i18n.T("refused, as it was asked too much")
	case errors.As(err, &answer) && answer.Code >= 500:
		return i18n.T("is down")
	case errors.As(err, &answer):
		return i18n.F("answered with error %d", answer.Code)
	case errors.Is(err, context.DeadlineExceeded):
		return i18n.T("didn't answer in time")
	case errors.As(err, &request):
		return i18n.T("couldn't be reached")
	}
	return i18n.T("answered something unreadable")
}

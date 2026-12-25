// Package stats works out the statistics: of the user's list on MyAnimeList,
// of what was watched and transferred on all of the user's devices, and of the
// backup. It draws them too (sections.go, draw.go), for the TUI and for
// `anicli stats`.
package stats

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"anicli-tui/internal/backup"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/mal"
	"anicli-tui/internal/tally"
	"anicli-tui/internal/watch"
)

// Sources is what the statistics go by. What isn't there is left out of them.
type Sources struct {
	List     []mal.UserAnimeItem
	Episodes []watch.Episode   // that were watched with aniCLI
	Log      tally.Log         // what was watched and transferred, day by day
	Backup   *backup.Inventory // as it was read last
	Report   *backup.Report    // of the backup against the list; nil when they weren't compared
	ReadAt   time.Time         // when the backup was read
	Now      time.Time
}

// Read gathers what there is to go by on this device. matched is the user's
// list against the catalog, whose entries tell what the backup has. Nobody is
// asked anything: the backup is as it was when it was last read.
func Read(ctx context.Context, seen *watch.Store, matched []mal.MatchedAnime, entries []catalog.Entry) (Sources, error) {
	s := Sources{ReadAt: backup.KnownAt(), Now: time.Now()}
	if seen != nil {
		s.Episodes = seen.Episodes()
	}
	for _, m := range matched {
		s.List = append(s.List, m.Item)
	}
	if cs := backup.Known(); len(cs) > 0 {
		s.Backup = backup.Identify(ctx, cs, entries, true)
		s.Report = s.Backup.Report(matched, func(status string) bool { return status == mal.StatusCompleted })
	}
	var err error
	s.Log, err = tally.Open().Read()
	return s, err
}

// Stats are the statistics. A part that has nothing to go by is nil.
type Stats struct {
	List      *List      `json:"list,omitempty"`
	Watched   *Watched   `json:"watched,omitempty"`
	Backup    *Backup    `json:"backup,omitempty"`
	Transfers *Transfers `json:"transfers,omitempty"`

	now time.Time
}

// Of works them out.
func Of(s Sources) *Stats {
	return &Stats{List: listOf(s.List), Watched: watchedOf(s), Backup: backupOf(s), Transfers: transfersOf(s), now: s.Now}
}

// Named is how much there is of something.
type Named struct {
	Name   string  `json:"name"`
	Count  int     `json:"count"`
	Hours  float64 `json:"hours,omitempty"`
	Scored int     `json:"scored,omitempty"`
	Score  float64 `json:"score,omitempty"` // the average that the user gave
	Bytes  int64   `json:"bytes,omitempty"`
}

// tallied counts things by their name.
type tallied map[string]*Named

func (t tallied) add(name string) *Named {
	if t[name] == nil {
		t[name] = &Named{Name: name}
	}
	t[name].Count++
	return t[name]
}

// sorted lists them by what by says, the most first, and then by name.
func (t tallied) sorted(by func(n Named) float64) []Named {
	out := make([]Named, 0, len(t))
	for _, n := range t {
		if n.Scored > 0 {
			n.Score /= float64(n.Scored)
		}
		out = append(out, *n)
	}
	slices.SortFunc(out, func(a, b Named) int {
		return cmp.Or(cmp.Compare(by(b), by(a)), strings.Compare(a.Name, b.Name))
	})
	return out
}

func byCount(n Named) float64 { return float64(n.Count) }
func byHours(n Named) float64 { return n.Hours }
func byBytes(n Named) float64 { return float64(n.Bytes) }

// List is what the user's list on MyAnimeList has.
type List struct {
	Anime    int     `json:"anime"`
	Statuses []Named `json:"statuses"`          // in MyAnimeList's order
	Episodes int     `json:"episodes"`          // watched
	Hours    float64 `json:"hours"`             // that took
	Untimed  int     `json:"untimed,omitempty"` // of the episodes, those of unknown length
	Left     Left    `json:"left"`

	Scored int       `json:"scored"`
	Score  float64   `json:"score"`  // the user's average
	Others float64   `json:"others"` // everybody's, for the same anime
	Scores [10]int   `json:"scores"` // how many anime got 1, 2… 10
	Above  []Opinion `json:"above"`  // what the user liked more than others did, the most first
	Below  []Opinion `json:"below"`  // and less

	// Of what the user began:
	Genres  []Named `json:"genres"`
	Studios []Named `json:"studios"`
	Types   []Named `json:"types"`
	Decades []Named `json:"decades"` // in order
	Year    Named   `json:"year"`    // of which there is the most
	Longest []Named `json:"longest"` // the anime that took the most hours
}

// Left is what there is still to watch of what the user watches or plans to.
type Left struct {
	Anime    int     `json:"anime"`
	Episodes int     `json:"episodes"`
	Hours    float64 `json:"hours"`
	Open     int     `json:"open,omitempty"` // anime that aren't counted, as nobody knows yet how long they are
}

// Opinion is a score of the user's that isn't everybody's.
type Opinion struct {
	Title  string  `json:"title"`
	Score  int     `json:"score"`
	Others float64 `json:"others"`
}

func (o Opinion) by() float64 { return float64(o.Score) - o.Others }

var statusOrder = []string{mal.StatusWatching, mal.StatusCompleted, mal.StatusOnHold, mal.StatusDropped, mal.StatusPlanToWatch}

const (
	mostOpinions = 5
	mostLongest  = 8
)

func listOf(items []mal.UserAnimeItem) *List {
	if len(items) == 0 {
		return nil
	}
	l := &List{Anime: len(items), Above: []Opinion{}, Below: []Opinion{}}
	statuses, genres, studios, types, decades, years := tallied{}, tallied{}, tallied{}, tallied{}, tallied{}, tallied{}
	var opinions []Opinion
	var score, others float64
	compared := 0
	for _, it := range items {
		n, st := it.Node, it.ListStatus
		statuses.add(st.Status)
		each := float64(n.EpisodeSeconds) / 3600
		seen := st.NumEpisodesWatched * (1 + st.TimesRewatched)
		hours := float64(seen) * each
		l.Episodes += seen
		l.Hours += hours
		if each == 0 {
			l.Untimed += seen
		}
		if st.Status == mal.StatusWatching || st.Status == mal.StatusOnHold || st.Status == mal.StatusPlanToWatch {
			if n.NumEpisodes == 0 || each == 0 {
				l.Left.Open++
			} else if left := n.NumEpisodes - st.NumEpisodesWatched; left > 0 {
				l.Left.Anime++
				l.Left.Episodes += left
				l.Left.Hours += float64(left) * each
			}
		}
		if s := st.Score; s >= 1 && s <= len(l.Scores) {
			l.Scored++
			l.Scores[s-1]++
			score += float64(s)
			if n.Mean > 0 {
				compared++
				others += n.Mean
				opinions = append(opinions, Opinion{Title: n.Title, Score: s, Others: n.Mean})
			}
		}
		if st.Status == mal.StatusPlanToWatch {
			continue // nothing of it was seen
		}
		in := func(t tallied, name string) {
			c := t.add(name)
			c.Hours += hours
			if st.Score > 0 {
				c.Scored++
				c.Score += float64(st.Score)
			}
		}
		for _, g := range n.Genres {
			in(genres, g.Name)
		}
		for _, s := range n.Studios {
			in(studios, s.Name)
		}
		in(types, typeName(n.MediaType))
		if y := n.StartSeason.Year; y > 0 {
			in(decades, strconv.Itoa(y/10*10))
			in(years, strconv.Itoa(y))
		}
		if hours > 0 {
			l.Longest = append(l.Longest, Named{Name: n.Title, Count: seen, Hours: hours})
		}
	}
	for _, s := range statusOrder {
		if n := statuses[s]; n != nil {
			l.Statuses = append(l.Statuses, *n)
		}
	}
	if l.Scored > 0 {
		l.Score = score / float64(l.Scored)
	}
	if compared > 0 {
		l.Others = others / float64(compared)
	}
	slices.SortStableFunc(opinions, func(a, b Opinion) int { return cmp.Or(cmp.Compare(b.by(), a.by()), strings.Compare(a.Title, b.Title)) })
	for _, o := range opinions {
		if o.by() >= 0.5 && len(l.Above) < mostOpinions {
			l.Above = append(l.Above, o)
		}
	}
	for _, o := range slices.Backward(opinions) {
		if o.by() <= -0.5 && len(l.Below) < mostOpinions {
			l.Below = append(l.Below, o)
		}
	}
	l.Genres, l.Studios, l.Types = genres.sorted(byCount), studios.sorted(byCount), types.sorted(byCount)
	l.Decades = decades.sorted(byCount)
	slices.SortFunc(l.Decades, func(a, b Named) int { return strings.Compare(a.Name, b.Name) })
	if ys := years.sorted(byCount); len(ys) > 0 {
		l.Year = ys[0]
	}
	slices.SortStableFunc(l.Longest, func(a, b Named) int { return cmp.Compare(b.Hours, a.Hours) })
	l.Longest = l.Longest[:min(len(l.Longest), mostLongest)]
	return l
}

// liked lists what the user gives the best scores to, of those with so many
// scores: two tens don't make a favourite.
func liked(of []Named, scored int) []Named {
	out := slices.DeleteFunc(slices.Clone(of), func(n Named) bool { return n.Scored < scored })
	slices.SortStableFunc(out, func(a, b Named) int { return cmp.Or(cmp.Compare(b.Score, a.Score), cmp.Compare(b.Scored, a.Scored)) })
	return out
}

// typeName is what the catalog calls a type of MyAnimeList.
func typeName(mediaType string) string {
	switch mediaType {
	case "tv":
		return "TV"
	case "movie":
		return "Movie"
	case "tv_special":
		return "TV Special"
	case "special":
		return "Special"
	case "ova", "ona", "cm", "pv":
		return strings.ToUpper(mediaType)
	case "music":
		return "Music"
	}
	return "?"
}

// Date is what was done on a day.
type Date struct {
	Date     string  `json:"date"`
	Episodes int     `json:"episodes"`
	Hours    float64 `json:"hours"`
}

// Watched is what was watched with aniCLI, on all devices.
type Watched struct {
	Since    string  `json:"since"`             // the first day that is known
	Episodes int     `json:"episodes"`          // that were watched to the end, each once
	ByHand   int     `json:"by_hand,omitempty"` // of them, those that were only marked as watched
	Hours    float64 `json:"hours"`
	Days     []Date  `json:"days"`   // on which something was, in order
	Month    Date    `json:"month"`  // the last 30 days
	Most     Date    `json:"most"`   // the day with the most hours
	Streak   int     `json:"streak"` // days in a row, up to today or yesterday
	Longest  int     `json:"longest_streak"`
	Anime    []Named `json:"anime"` // by the hours they took
}

// watchedOf goes by what is known of each episode, which has its last time
// only, and by what was counted each day, since that is done.
func watchedOf(s Sources) *Watched {
	w := &Watched{}
	anime := tallied{}
	days := make(map[string]Date)
	add := func(date string, episodes int, hours float64) {
		d := days[date]
		d.Date, d.Episodes, d.Hours = date, d.Episodes+episodes, d.Hours+hours
		days[date] = d
	}
	for _, e := range s.Episodes {
		hours := e.Seen / 3600
		if e.Watched {
			w.Episodes++
			if e.Seen == 0 {
				w.ByHand++
			}
		}
		if e.Seen == 0 {
			continue
		}
		c := anime.add(e.Anime)
		if c.Hours += hours; !e.Watched {
			c.Count--
		}
		on := e.At
		if e.Watched && !e.WatchedAt.IsZero() {
			on = e.WatchedAt
		}
		if on.IsZero() {
			continue
		}
		episodes := 0
		if e.Watched {
			episodes = 1
		}
		add(tally.DateOf(on), episodes, hours)
	}
	counting := make(map[string]bool) // devices
	for _, date := range s.Log.Dates() {
		d, on := days[date], s.Log.On(date)
		hours := on.Seen().Hours() // what was counted has the times before the last too
		for dev := range s.Log.Days[date] {
			if !counting[dev] {
				counting[dev] = true
				hours = max(hours, d.Hours) // but not what was watched before it began, that day
			}
		}
		if on.SeenMs == 0 && on.Episodes == 0 {
			continue
		}
		days[date] = Date{Date: date, Episodes: max(d.Episodes, int(on.Episodes)), Hours: hours}
	}
	if w.Episodes == 0 && len(days) == 0 {
		return nil
	}

	month := tally.DateOf(s.Now.AddDate(0, 0, -29))
	w.Month.Date = month
	run, last := 0, ""
	for _, date := range slices.Sorted(maps.Keys(days)) {
		d := days[date]
		w.Days = append(w.Days, d)
		w.Hours += d.Hours
		if date >= month {
			w.Month.Episodes += d.Episodes
			w.Month.Hours += d.Hours
		}
		if d.Hours > w.Most.Hours {
			w.Most = d
		}
		if run++; nextDay(last) != date {
			run = 1
		}
		last = date
		w.Longest = max(w.Longest, run)
	}
	if today := tally.DateOf(s.Now); last == today || nextDay(last) == today {
		w.Streak = run
	}
	if len(w.Days) > 0 {
		w.Since = w.Days[0].Date
	}
	w.Anime = anime.sorted(byHours)
	return w
}

// nextDay is the day after date, or "" when there is none.
func nextDay(date string) string {
	t, err := time.Parse(time.DateOnly, date)
	if err != nil {
		return ""
	}
	return t.AddDate(0, 0, 1).Format(time.DateOnly)
}

// Flow is how much went one way.
type Flow struct {
	Bytes   int64   `json:"bytes"`
	Speed   float64 `json:"average_speed,omitempty"` // bytes per second; 0 when unknown
	Fastest int64   `json:"fastest_speed,omitempty"` // of a transfer
}

// Work is what was transferred.
type Work struct {
	Received Flow `json:"received"`
	Sent     Flow `json:"sent"`
	Moved    Flow `json:"moved"`   // between places of the backup
	Checked  Flow `json:"checked"` // read to see whether it is whole
	Done     int  `json:"done"`    // transfers that ended well
	Failed   int  `json:"failed"`

	Encoded int   `json:"reencoded_files"`
	Before  int64 `json:"bytes_before,omitempty"` // that they had
	After   int64 `json:"bytes_after,omitempty"`
}

func workOf(d tally.Day) Work {
	flow := func(f tally.Flow) Flow { return Flow{f.Bytes, f.Speed(), f.Top} }
	return Work{
		Received: flow(d.Received), Sent: flow(d.Sent), Moved: flow(d.Moved), Checked: flow(d.Checked),
		Done: int(d.Done), Failed: int(d.Failed), Encoded: int(d.Encoded), Before: d.Before, After: d.After,
	}
}

// Transfers is what was transferred since that is counted, on all devices.
type Transfers struct {
	Since string `json:"since"`
	Work
	Here    *Work     `json:"here,omitempty"` // of that, on this device, if others did something too
	Fastest []Fastest `json:"fastest"`        // the download and the upload
	Days    []WorkDay `json:"days"`           // in order
}

type WorkDay struct {
	Date string `json:"date"`
	Work
}

// Fastest is the transfer with the greatest speed one way.
type Fastest struct {
	Date  string `json:"date"`
	Speed int64  `json:"speed"` // bytes per second
	Sent  bool   `json:"sent"`  // else it was received
}

func transfersOf(s Sources) *Transfers {
	t := &Transfers{}
	devices := make(map[string]tally.Day)
	var total tally.Day
	var down, up Fastest
	for _, date := range s.Log.Dates() {
		var on tally.Day
		for dev, d := range s.Log.Days[date] {
			if d.Episodes, d.SeenMs = 0, 0; !d.IsZero() {
				on, devices[dev] = on.Plus(d), devices[dev].Plus(d)
			}
		}
		if on.IsZero() {
			continue
		}
		total = total.Plus(on)
		t.Days = append(t.Days, WorkDay{date, workOf(on)})
		if v := on.Received.Top; v > down.Speed {
			down = Fastest{date, v, false}
		}
		if v := on.Sent.Top; v > up.Speed {
			up = Fastest{date, v, true}
		}
	}
	if len(t.Days) == 0 {
		return nil
	}
	t.Since, t.Work = t.Days[0].Date, workOf(total)
	if len(devices) > 1 {
		here := workOf(devices[s.Log.Device])
		t.Here = &here
	}
	for _, f := range []Fastest{down, up} {
		if f.Speed > 0 {
			t.Fastest = append(t.Fastest, f)
		}
	}
	return t
}

package stats

import (
	"cmp"
	"strconv"
	"strings"
	"time"

	"anicli-tui/internal/catalog"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/mal"
)

// Section is a page of the statistics.
type Section struct {
	Key   string // to ask for it by
	Name  string // short enough for a narrow terminal
	Title string

	blocks []block
}

// Draw lays the page out in w columns.
func (s Section) Draw(w int, ink Ink) []string {
	var out []string
	for _, b := range s.blocks {
		lines := b.draw(w, ink)
		if len(lines) > 0 && len(out) > 0 {
			out = append(out, "")
		}
		out = append(out, lines...)
	}
	return out
}

func (s *Section) add(b ...block) { s.blocks = append(s.blocks, b...) }

// Keys are what the pages are asked for by, in order.
var Keys = []string{"summary", "list", "tastes", "watched", "backup", "transfers"}

// Sections lays the statistics out in pages. One that has nothing to show says
// what it would take.
func (s *Stats) Sections() []Section {
	return []Section{
		{Keys[0], i18n.T("Summary"), i18n.T("Summary"), s.summary()},
		{Keys[1], i18n.T("List##stats"), i18n.T("MyAnimeList list"), s.List.page()},
		{Keys[2], i18n.T("Tastes"), i18n.T("Tastes"), s.List.tastes()},
		{Keys[3], i18n.T("Watched##stats"), i18n.T("Watched with aniCLI##title"), s.Watched.page(s.now)},
		{Keys[4], "Backup", "Backup", s.Backup.page(s.now)},
		{Keys[5], i18n.T("Transf."), i18n.T("Transfers"), s.Transfers.page(s.now)},
	}
}

const (
	noList      i18n.Text = "Your MyAnimeList list is missing: sign in to your account in the MAL tab, or with `anicli mal login`."
	noWatched   i18n.Text = "Nothing was watched with aniCLI yet. What you watch with the player (P, or `anicli play`) and through the library (B) counts, on any device that syncs."
	noBackup    i18n.Text = "The backup wasn't read yet. Open its window (D), or use `anicli backup`."
	notPlanned  i18n.Text = "Without what you only plan to watch."
	noTransfers i18n.Text = "Nothing was transferred since aniCLI began to count. What came before that isn't here."
)

func (s *Stats) summary() []block {
	var out []block
	if l := s.List; l == nil {
		out = append(out, tiles{title: i18n.T("Your list on MyAnimeList")}, note(i18n.T(noList)))
	} else {
		var said []string
		if l.Scored > 0 {
			said = append(said, i18n.F("Mean score %s.", decimal(l.Score)))
		}
		if len(l.Genres) > 0 {
			var top []string
			for _, g := range l.Genres[:min(3, len(l.Genres))] {
				top = append(top, catalog.GenreLabel(g.Name))
			}
			said = append(said, i18n.F("Most watched: %s.", among(top)))
		}
		out = append(out, tiles{i18n.T("Your list on MyAnimeList"), []tile{
			{whole(l.Anime), plural(l.Anime, "anime", i18n.T("anime##plural"))},
			{whole(l.Episodes), plural(l.Episodes, i18n.T("episode"), i18n.T("episodes"))},
			long(l.Hours),
		}}, note(strings.Join(said, " ")))
	}
	if w := s.Watched; w != nil {
		out = append(out, tiles{i18n.T("Watched with aniCLI"), []tile{
			{whole(w.Episodes), plural(w.Episodes, i18n.T("episode"), i18n.T("episodes"))},
			{hours(w.Hours), i18n.T("watching##time")},
			w.streak(),
		}})
	}
	if b := s.Backup; b != nil {
		out = append(out, tiles{"Backup", []tile{
			{whole(b.Containers), plural(b.Containers, i18n.T("container"), i18n.T("containers"))},
			{whole(b.Videos), plural(b.Videos, i18n.T("video##one"), i18n.T("videos"))},
			{size(b.Bytes), i18n.T("taken##stats")},
		}})
		if c := b.Completed; c != nil && c.Anime > 0 {
			out = append(out, note(i18n.F("Of the %s that you completed, %s.", count(c.Anime, "anime", i18n.T("anime##plural")), count(c.Whole, i18n.T("is whole in it"), i18n.T("are whole in it")))))
		}
	}
	if t := s.Transfers; t != nil {
		out = append(out, tiles{i18n.F("Transferred since %s", onDay(t.Since)), []tile{
			{size(t.Received.Bytes), i18n.T("downloaded##stats")},
			{size(t.Sent.Bytes), i18n.T("sent##stats")},
			{whole(t.Done), plural(t.Done, i18n.T("finished##one"), i18n.T("finished##many"))},
		}})
	}
	return out
}

// long tells how long so many hours are.
func long(h float64) tile {
	if h < 24 {
		return tile{hours(h), i18n.T("of video")}
	}
	return tile{hours(h), days(h)}
}

func plural(n int, one, more string) string {
	if n == 1 {
		return one
	}
	return more
}

// counted makes bars of how many there are, of the first most.
func counted(of []Named, most int, name func(string) string) []bar {
	var out []bar
	for _, n := range of[:min(len(of), most)] {
		out = append(out, bar{name(n.Name), float64(n.Count), whole(n.Count)})
	}
	return out
}

func itself(name string) string { return name }

func (l *List) page() []block {
	if l == nil {
		return []block{note(i18n.T(noList))}
	}
	var s Section
	top := tiles{of: []tile{
		{whole(l.Anime), plural(l.Anime, "anime", i18n.T("anime##plural"))},
		{whole(l.Episodes), plural(l.Episodes, i18n.T("episode"), i18n.T("episodes"))},
		{hours(l.Hours), i18n.T("watching##time")},
	}}
	if l.Hours >= 24 {
		top.of = append(top.of, tile{days(l.Hours), i18n.T("non-stop")})
	}
	if l.Scored > 0 {
		top.of = append(top.of, tile{decimal(l.Score), i18n.T("mean score")})
	}
	s.add(top)
	if l.Untimed > 0 {
		s.add(note(i18n.F("The hours leave out %s whose length MyAnimeList doesn't tell.", count(l.Untimed, i18n.T("episode"), i18n.T("episodes")))))
	}
	s.add(bars{title: i18n.T("Status"), of: counted(l.Statuses, len(l.Statuses), mal.StatusLabel)})
	if l.Scored > 0 {
		b := bars{title: i18n.T("Your scores"), numbers: true}
		for score := len(l.Scores); score > 0; score-- {
			n := l.Scores[score-1]
			b.of = append(b.of, bar{strconv.Itoa(score), float64(n), whole(n)})
		}
		if l.Others > 0 {
			b.note = i18n.F("Your mean is %s. Everybody's, for the same anime, is %s.", decimal(l.Score), decimal(l.Others))
		}
		s.add(b)
	}
	if n := l.Left; n.Anime > 0 {
		s.add(tiles{i18n.T("Left to watch"), []tile{
			{whole(n.Anime), plural(n.Anime, "anime", i18n.T("anime##plural"))},
			{whole(n.Episodes), plural(n.Episodes, i18n.T("episode"), i18n.T("episodes"))},
			long(n.Hours),
		}})
	}
	if n := l.Left.Open; n > 0 {
		s.add(note(i18n.F("%s left out of this: how many episodes there will be isn't known yet.", count(n, i18n.T("anime is"), i18n.T("anime are")))))
	}
	s.add(bars{title: i18n.T("Types"), of: counted(l.Types, len(l.Types), typeLabel), note: i18n.T(notPlanned)})
	decades := bars{title: i18n.T("When they are from"), of: counted(l.Decades, len(l.Decades), decade)}
	if y := l.Year; y.Count > 1 {
		decades.note = i18n.F("The year with the most anime is %s, with %s.", y.Name, whole(y.Count))
	}
	s.add(decades)
	longest := bars{title: i18n.T("What took the most time")}
	for _, n := range l.Longest {
		longest.of = append(longest.of, bar{n.Name, n.Hours, hours(n.Hours)})
	}
	s.add(longest)
	return s.blocks
}

func typeLabel(name string) string {
	if name == "?" {
		return i18n.T("Untold")
	}
	return catalog.TypeLabel(name)
}

// decade is what the years from first on are called.
func decade(first string) string {
	if strings.HasPrefix(first, "19") {
		first = first[2:]
	}
	return i18n.F("%ss##decade", first)
}

func (l *List) tastes() []block {
	if l == nil {
		return []block{note(i18n.T(noList))}
	}
	const mostSeen, best = 10, 8
	var s Section
	scores := func(title string, of []Named, least int, name func(string) string) rows {
		r := rows{title: title, note: i18n.F("With at least %s scores.", whole(least))}
		for _, n := range liked(of, least) {
			if len(r.of) < best {
				r.of = append(r.of, pair{name(n.Name), i18n.F("%s over %s scores", decimal(n.Score), whole(n.Scored))})
			}
		}
		return r
	}
	opinions := func(title string, of []Opinion) rows {
		r := rows{title: title}
		for _, o := range of {
			r.of = append(r.of, pair{o.Title, i18n.F("you %d, everybody %s", o.Score, decimal(o.Others))})
		}
		return r
	}
	s.add(
		bars{title: i18n.T("The genres you watch most"), of: counted(l.Genres, mostSeen, catalog.GenreLabel), note: i18n.F("%s An anime counts in each of its genres.", i18n.T(notPlanned))},
		scores(i18n.T("The genres you score highest"), l.Genres, 5, catalog.GenreLabel),
		bars{title: i18n.T("The studios you watch most"), of: counted(l.Studios, mostSeen, itself)},
		scores(i18n.T("The studios you score highest"), l.Studios, 3, itself),
		opinions(i18n.T("What you liked more than others did"), l.Above),
		opinions(i18n.T("What you liked less than others did"), l.Below),
	)
	if len(l.Genres) == 0 {
		return []block{note(i18n.T("The genres show once you start an anime of your list."))}
	}
	return s.blocks
}

// streak is how many days in a row something was watched.
func (w *Watched) streak() tile {
	if w.Streak > 1 {
		return tile{i18n.F("%s days", whole(w.Streak)), i18n.T("in a row")}
	}
	return tile{whole(len(w.Days)), plural(len(w.Days), i18n.T("day"), i18n.T("days"))}
}

func (w *Watched) page(now time.Time) []block {
	if w == nil {
		return []block{note(i18n.T(noWatched))}
	}
	var s Section
	top := tiles{of: []tile{
		{whole(w.Episodes), plural(w.Episodes, i18n.T("episode"), i18n.T("episodes"))},
		{hours(w.Hours), i18n.T("watching##time")},
		{whole(len(w.Days)), plural(len(w.Days), i18n.T("day"), i18n.T("days"))},
	}}
	if w.Streak > 1 {
		top.of = append(top.of, w.streak())
	}
	s.add(top)
	of := make(amounts)
	for _, d := range w.Days {
		of[d.Date] = d.Hours
	}
	said := func(d Date) string {
		if d.Episodes == 0 { // it wasn't watched to the end
			return hours(d.Hours)
		}
		return count(d.Episodes, i18n.T("episode"), i18n.T("episodes")) + ", " + hours(d.Hours)
	}
	if len(w.Days) > 0 {
		s.add(calendar{i18n.T("Hours a day"), of, now})
		s.add(unlessDaily{timeline{title: i18n.T("Hours"), of: of, until: now, write: hours}})
		table := rows{of: []pair{{i18n.T("Last 30 days"), said(w.Month)}, {i18n.T("Day with the most"), onDay(w.Most.Date) + ": " + said(w.Most)}}}
		if w.Longest > 1 {
			table.of = append(table.of, pair{i18n.T("Longest streak"), i18n.F("%s days in a row", whole(w.Longest))})
		}
		s.add(table)
	}
	anime := bars{title: i18n.T("Anime##plural title")}
	for _, n := range w.Anime[:min(len(w.Anime), 10)] {
		anime.of = append(anime.of, bar{n.Name, n.Hours, hours(n.Hours)})
	}
	s.add(anime)
	about := i18n.T("This is what you watched with aniCLI, on all the devices that sync.")
	if w.ByHand > 0 {
		about += i18n.F(" %s as watched, without a day or hours.", count(w.ByHand, i18n.T("episode was only marked"), i18n.T("episodes were only marked")))
	}
	s.add(note(about))
	return s.blocks
}

// unlessDaily is a timeline that would say no more than the calendar does while
// it has a column for each day.
type unlessDaily struct{ timeline }

func (u unlessDaily) draw(w int, ink Ink) []string {
	if _, per := u.columns(fit(w)); per == perDay {
		return nil
	}
	return u.timeline.draw(w, ink)
}

func orUntold(name string) string { return cmp.Or(name, i18n.T("not given")) }

func (b *Backup) page(now time.Time) []block {
	if b == nil {
		return []block{note(i18n.T(noBackup))}
	}
	var s Section
	top := tiles{of: []tile{
		{whole(b.Containers), plural(b.Containers, i18n.T("container"), i18n.T("containers"))},
		{whole(b.Videos), plural(b.Videos, i18n.T("video##one"), i18n.T("videos"))},
		{size(b.Bytes), i18n.T("taken##stats")},
	}}
	if b.Videos > 0 {
		sum := int64(0)
		for _, q := range b.Quality {
			sum += q.Bytes
		}
		top.of = append(top.of, tile{size(sum / int64(b.Videos)), i18n.T("per video")})
	}
	s.add(top)
	if c := b.Completed; c != nil && c.Anime > 0 {
		lacks := c.Anime - c.Whole - c.Part
		s.add(bars{title: i18n.T("Of what you completed"), of: []bar{
			{i18n.T("Whole in it"), float64(c.Whole), whole(c.Whole)},
			{i18n.T("In part"), float64(c.Part), whole(c.Part)},
			{i18n.T("Missing"), float64(lacks), whole(lacks)},
		}, note: i18n.T("Which they are, and where: the backup window (D), or `anicli backup`.")})
	}
	sized := func(title string, of []Named) bars {
		out := bars{title: title}
		for _, n := range of[:min(len(of), 10)] {
			out.of = append(out.of, bar{n.Name, float64(n.Bytes), size(n.Bytes)})
		}
		return out
	}
	s.add(sized(i18n.T("The largest"), b.Anime))
	if len(b.Remotes) > 1 {
		s.add(sized(i18n.T("Where they are"), b.Remotes))
	}
	s.add(
		bars{title: i18n.T("Quality"), of: counted(b.Quality, len(b.Quality), orUntold)},
		bars{title: "Codec", of: counted(b.Codecs, len(b.Codecs), orUntold)},
	)
	const mostGroups = 10
	groups := bars{title: i18n.T("Who released them"), of: counted(b.Groups, mostGroups, orUntold), note: i18n.T("In videos, and by what the names of the files and folders say.")}
	if n := len(b.Groups) - mostGroups; n > 0 {
		videos := 0
		for _, g := range b.Groups[mostGroups:] {
			videos += g.Count
		}
		groups.note = i18n.F("And %s more, with %s. What the names of the files and folders say is what counts.", count(n, i18n.T("group"), i18n.T("groups")), count(videos, i18n.T("video##one"), i18n.T("videos")))
	}
	s.add(groups)
	of := make(amounts)
	for _, d := range b.Sent {
		of[d.Date] = float64(d.Bytes)
	}
	s.add(timeline{title: i18n.T("What arrived in it"), of: of, until: now, write: func(f float64) string { return size(int64(f)) }})
	var said []string
	if !b.ReadAt.IsZero() {
		said = append(said, i18n.F("Read on %s.", b.ReadAt.Local().Format(i18n.T("2006-01-02, 15:04"))))
	}
	if b.Unread > 0 {
		said = append(said, i18n.F("%s don't count.", count(b.Unread, i18n.T("container couldn't be read: its videos"), i18n.T("containers couldn't be read: their videos"))))
	}
	if b.Twice > 0 {
		said = append(said, i18n.F("%s are of videos that are in more than one container.", size(b.Twice)))
	}
	s.add(note(strings.Join(said, " ")))
	return s.blocks
}

func (t *Transfers) page(now time.Time) []block {
	if t == nil {
		return []block{note(i18n.T(noTransfers))}
	}
	var s Section
	top := tiles{title: i18n.F("Since %s", onDay(t.Since)), of: []tile{
		{size(t.Received.Bytes), i18n.T("downloaded##stats")},
		{size(t.Sent.Bytes), i18n.T("sent##stats")},
		{whole(t.Done), plural(t.Done, i18n.T("finished##one"), i18n.T("finished##many"))},
	}}
	if t.Failed > 0 {
		top.of = append(top.of, tile{whole(t.Failed), plural(t.Failed, i18n.T("failed##one"), i18n.T("failed##many"))})
	}
	s.add(top)
	speeds := rows{title: i18n.T("Speed")}
	for _, way := range []struct {
		name string
		flow Flow
		sent bool
	}{{i18n.T("Downloading"), t.Received, false}, {i18n.T("Uploading"), t.Sent, true}} {
		var said []string
		if way.flow.Speed > 0 {
			said = append(said, i18n.F("%s on average", speed(way.flow.Speed)))
		}
		for _, f := range t.Fastest {
			if f.Sent == way.sent {
				said = append(said, i18n.F("the fastest at %s, on %s", speed(float64(f.Speed)), onDay(f.Date)))
			}
		}
		if len(said) > 0 {
			speeds.of = append(speeds.of, pair{way.name, strings.Join(said, "; ")})
		}
	}
	s.add(speeds)

	in, out := make(amounts), make(amounts)
	for _, d := range t.Days {
		in[d.Date], out[d.Date] = float64(d.Received.Bytes), float64(d.Sent.Bytes)
	}
	write := func(f float64) string { return size(int64(f)) }
	s.add(together{{i18n.T("Downloaded"), in, t.Since, now, write}, {i18n.T("Sent"), out, t.Since, now, write}})

	also := rows{title: i18n.T("Also")}
	if n := t.Moved.Bytes; n > 0 {
		also.of = append(also.of, pair{i18n.T("Moved within the backup"), size(n)})
	}
	if n := t.Checked.Bytes; n > 0 {
		also.of = append(also.of, pair{i18n.T("Checked"), size(n)})
	}
	if t.Encoded > 0 {
		said := i18n.F("%s, from %s to %s", count(t.Encoded, i18n.T("file"), i18n.T("files")), size(t.Before), size(t.After))
		if t.Before > 0 && t.After < t.Before {
			said += i18n.F(" (%d%% less)", (t.Before-t.After)*100/t.Before)
		}
		also.of = append(also.of, pair{i18n.T("Re-encoded"), said})
	}
	if h := t.Here; h != nil {
		also.of = append(also.of, pair{i18n.T("On this device"), i18n.F("%s downloaded, %s sent", size(h.Received.Bytes), size(h.Sent.Bytes))})
	}
	s.add(also, note(i18n.T("Downloaded is what came to stay. What only passes through the device on its way to the backup counts as sent, and what you watch straight from the internet doesn't count.")))
	return s.blocks
}

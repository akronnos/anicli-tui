package stats

import (
	"cmp"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/x/ansi"

	"anicli-tui/internal/i18n"
	"anicli-tui/internal/transfer"
)

// Ink paints the pieces of a drawing. One that is nil leaves them as they are.
type Ink struct {
	Title, Strong, Text, Muted, Bar func(string) string
}

func paint(f func(string) string, s string) string {
	if f == nil || s == "" {
		return s
	}
	return f(s)
}

// block is a piece of a page: a chart, a table, some figures. No line that it
// draws is wider than w, and nothing in it is cut.
type block interface {
	draw(w int, ink Ink) []string
}

// width is what s takes on the screen.
func width(s string) int { return ansi.StringWidth(s) }

func left(s string, w int) string  { return s + strings.Repeat(" ", max(0, w-width(s))) }
func right(s string, w int) string { return strings.Repeat(" ", max(0, w-width(s))) + s }

// wrap breaks s at its spaces, and words that are too long where they end.
func wrap(s string, w int) []string {
	lines := strings.Split(ansi.Wrap(s, max(1, w), " "), "\n")
	for i, l := range lines {
		lines[i] = strings.TrimRight(l, " ")
	}
	return lines
}

func wrapped(s string, w int, ink func(string) string) []string {
	if s == "" {
		return nil
	}
	lines := wrap(s, w)
	for i, l := range lines {
		lines[i] = paint(ink, l)
	}
	return lines
}

// readable is how wide rows are at most: beyond it the eye loses the way from
// a name to its number.
const readable = 72

// heading is the title of what comes under it.
func heading(title string, w int, ink Ink) []string { return wrapped(title, w, ink.Title) }

// note is a paragraph.
type note string

func (n note) draw(w int, ink Ink) []string { return wrapped(string(n), min(w, readable), ink.Muted) }

// tile is a number that stands alone.
type tile struct{ value, label string }

type tiles struct {
	title string
	of    []tile
}

func (t tiles) draw(w int, ink Ink) []string {
	out := heading(t.title, w, ink)
	cols, gap := t.columns(min(w, readable))
	if len(cols) == 0 {
		return out
	}
	for row := range slices.Chunk(t.of, len(cols)) {
		var values, labels strings.Builder
		for i, x := range row {
			room := cols[i] + gap
			if i == len(row)-1 {
				room = 0
			}
			values.WriteString(paint(ink.Strong, x.value) + strings.Repeat(" ", max(0, room-width(x.value))))
			labels.WriteString(paint(ink.Muted, x.label) + strings.Repeat(" ", max(0, room-width(x.label))))
		}
		out = append(out, values.String(), labels.String())
	}
	return out
}

// columns are how wide the columns are, as many as fit in w. They are as wide
// as each other, which lines them up with those of the next tiles, unless that
// makes for one less.
func (t tiles) columns(w int) (cols []int, gap int) {
	const least, most = 2, 6
	for n := len(t.of); n > 0; n-- {
		cols = make([]int, n)
		widest, sum := 0, 0
		for i, x := range t.of {
			cols[i%n] = max(cols[i%n], width(x.value), width(x.label))
			widest = max(widest, cols[i%n])
		}
		for _, c := range cols {
			sum += c
		}
		if even := widest * n; even+least*(n-1) <= w {
			sum = even
			for i := range cols {
				cols[i] = widest
			}
		}
		if sum+least*(n-1) <= w || n == 1 {
			return cols, min(most, (w-sum)/max(1, n-1))
		}
	}
	return nil, 0
}

// bar is one of several amounts to compare.
type bar struct {
	name  string
	value float64
	label string // the value as it is read
}

// bars draws them one under the other, each to the same scale.
type bars struct {
	title   string
	of      []bar
	note    string
	numbers bool // the names are numbers, which line up at their end
}

const leastBar = 8 // columns, for a bar beside its name

func (b bars) draw(w int, ink Ink) []string {
	if len(b.of) == 0 {
		return nil
	}
	out := heading(b.title, w, ink)
	names, labels, most := 0, 0, 0.0
	for _, r := range b.of {
		names, labels, most = max(names, width(r.name)), max(labels, width(r.label)), max(most, r.value)
	}
	rows := min(w, readable)
	beside := names+2+leastBar+1+labels <= rows
	room := rows - labels - 1
	if beside {
		room -= names + 2
	}
	for _, r := range b.of {
		line := paint(ink.Text, r.label)
		if s := stroke(r.value, most, room); s != "" {
			line = paint(ink.Bar, s) + " " + line
		}
		if beside {
			name := left(r.name, names)
			if b.numbers {
				name = right(r.name, names)
			}
			out = append(out, paint(ink.Muted, name)+"  "+line)
			continue
		}
		out = append(out, wrapped(r.name, rows, ink.Muted)...)
		out = append(out, line)
	}
	return append(out, wrapped(b.note, rows, ink.Muted)...)
}

// stroke is a line for value, of the w columns that most takes. What isn't
// nothing is seen.
func stroke(value, most float64, w int) string {
	if value <= 0 || most <= 0 {
		return ""
	}
	halves := max(1, int(math.Round(value/most*float64(w*2))))
	return strings.Repeat("━", halves/2) + strings.Repeat("╸", halves%2)
}

// pair is a name and what there is to say of it.
type pair struct{ name, value string }

// rows is a table of them.
type rows struct {
	title string
	of    []pair
	note  string
}

func (r rows) draw(w int, ink Ink) []string {
	if len(r.of) == 0 {
		return nil
	}
	out := heading(r.title, w, ink)
	names, values := 0, 0
	for _, p := range r.of {
		names, values = max(names, width(p.name)), max(values, width(p.value))
	}
	most := min(w, readable)
	beside := names+2+values <= most
	for _, p := range r.of {
		if beside {
			out = append(out, paint(ink.Muted, left(p.name, names))+"  "+paint(ink.Text, p.value))
			continue
		}
		out = append(out, wrapped(p.name, most, ink.Muted)...)
		for _, l := range wrap(p.value, most-2) {
			out = append(out, "  "+paint(ink.Text, l))
		}
	}
	return append(out, wrapped(r.note, most, ink.Muted)...)
}

// amounts are what there was of something on each day, by date.
type amounts map[string]float64

// timeline is columns of how much there was over time, up to until: for each
// day, week or month, whichever is the shortest that leaves room for all.
type timeline struct {
	title string // of what
	of    amounts
	since string // the first date, if it isn't that of the first amount
	until time.Time
	write func(float64) string
}

const (
	columnHeight = 5 // rows
	columnWidth  = 3 // with the gap after it
)

// period is what a column is of.
type period int

const (
	perDay period = iota
	perWeek
	perMonth
)

func (p period) String() string {
	return []string{i18n.T("by day"), i18n.T("by week"), i18n.T("by month")}[p]
}
func (p period) current() string {
	return []string{i18n.T("Today"), i18n.T("This week"), i18n.T("This month")}[p]
}

// start is the first day of the one that at is in.
func (p period) start(at time.Time) time.Time {
	day := at.Day()
	switch p {
	case perWeek:
		day -= int(at.Weekday())
	case perMonth:
		day = 1
	}
	return time.Date(at.Year(), at.Month(), day, 12, 0, 0, 0, at.Location()) // noon: no hour is skipped there
}

// before is the start of the one before the one that starts at start.
func (p period) before(start time.Time) time.Time { return p.start(start.AddDate(0, 0, -1)) }

type column struct {
	value float64
	short string // "24", "D"
	when  string // "on Dec 24", "in the week of Dec 20", "in December 2026"
	under string // the month that it is in, or the year
}

func (p period) column(start time.Time) column {
	month := i18n.T(months[start.Month()-1])
	switch p {
	case perMonth:
		year := strconv.Itoa(start.Year())
		return column{short: strings.ToUpper(month[:1]), when: i18n.F("in %s %s", month, year), under: year}
	case perWeek:
		return column{short: start.Format("02"), when: i18n.F("in the week of %s", start.Format(i18n.T("Jan 2##day"))), under: month[:3]}
	}
	return column{short: start.Format("02"), when: i18n.F("on %s", start.Format(i18n.T("Jan 2##day"))), under: month[:3]}
}

// columns are those that end at until: all of them, or the last n months.
func (t timeline) columns(n int) ([]column, period) {
	first := t.since
	for date, v := range t.of {
		if v > 0 && (first == "" || date < first) {
			first = date
		}
	}
	began, err := time.ParseInLocation(time.DateOnly, first, t.until.Location())
	if err != nil || n < 1 {
		return nil, perDay
	}
	for p := perDay; ; p++ {
		var cols []column
		by := make(map[string]int) // the column of a date
		start, oldest := p.start(t.until), p.start(began)
		for ; len(cols) < n && !start.Before(oldest); start = p.before(start) {
			by[start.Format(time.DateOnly)] = len(cols)
			cols = append(cols, p.column(start))
		}
		if !start.Before(oldest) && p < perMonth {
			continue // there are more
		}
		for date, v := range t.of {
			if at, err := time.ParseInLocation(time.DateOnly, date, t.until.Location()); err == nil {
				if i, ok := by[p.start(at).Format(time.DateOnly)]; ok {
					cols[i].value += v
				}
			}
		}
		slices.Reverse(cols)
		return cols, p
	}
}

// fit is how many columns there is room for in w.
func fit(w int) int { return (min(w, readable) + 1) / columnWidth }

func (t timeline) draw(w int, ink Ink) []string { return t.scaled(w, ink, 0) }

// scaled draws it as high as most asks for, or as its highest column does.
func (t timeline) scaled(w int, ink Ink, most float64) []string {
	w = min(w, readable)
	cols, per := t.columns(fit(w))
	if len(cols) < 2 || !slices.ContainsFunc(cols, func(c column) bool { return c.value > 0 }) {
		return nil // nothing to compare
	}
	out := heading(t.title+", "+per.String(), w, ink)
	top, last := cols[0], cols[len(cols)-1]
	for _, c := range cols {
		if c.value > top.value {
			top = c
		}
	}
	most = cmp.Or(most, top.value)
	for row := columnHeight - 1; row >= 0; row-- {
		var line strings.Builder
		for _, c := range cols {
			line.WriteString(left(cell(c.value, most, row), columnWidth))
		}
		if l := strings.TrimRight(line.String(), " "); l != "" {
			out = append(out, paint(ink.Bar, l))
		}
	}
	names, under := "", ""
	for i, c := range cols {
		names += left(c.short, columnWidth)
		at := i * columnWidth
		if i > 0 && c.under == cols[i-1].under || at+width(c.under) > w {
			continue
		}
		if at > 0 && at <= width(under) { // the one before has hardly any columns
			under = ""
		}
		under = left(under, at) + c.under
	}
	out = append(out, paint(ink.Muted, strings.TrimRight(names, " ")), paint(ink.Muted, under))
	said := i18n.F("Most: %s %s.", t.write(top.value), top.when)
	if last != top {
		said += " " + per.current() + ": " + t.write(last.value) + "."
	}
	return append(out, wrapped(said, w, ink.Muted)...)
}

// together are timelines of what is to be compared: they have one scale.
type together []timeline

func (t together) draw(w int, ink Ink) (out []string) {
	most := 0.0
	for _, l := range t {
		cols, _ := l.columns(fit(w))
		for _, c := range cols {
			most = max(most, c.value)
		}
	}
	for _, l := range t {
		if len(out) > 0 {
			out, l.title = append(out, ""), i18n.F("%s (same scale)", l.title)
		}
		out = append(out, l.scaled(w, ink, most)...)
	}
	return out
}

var eighths = []string{" ", "▁", "▂", "▃", "▄", "▅", "▆", "▇", "█"}

// cell is what the column of value has in a row, counted from the bottom.
func cell(value, most float64, row int) string {
	if value <= 0 {
		return ""
	}
	full := max(1, int(math.Round(value/most*columnHeight*8)))
	return strings.Repeat(eighths[max(0, min(8, full-row*8))], columnWidth-1)
}

// calendar has a cell for each day of the last weeks, by how many hours there
// were.
type calendar struct {
	title string
	of    amounts
	until time.Time
}

var (
	months   = []i18n.Text{"January", "February", "March", "April", "May", "June", "July", "August", "September", "October", "November", "December"}
	weekdays = []i18n.Text{"Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"}
	shades   = []string{"░", "▒", "▓", "█"}
	shadeOf  = []i18n.Text{"1 h", "2 h", "4 h", "more##hours"} // up to
)

// shade is which of the shades so many hours have.
func shade(hours float64) int {
	switch {
	case hours <= 1:
		return 0
	case hours <= 2:
		return 1
	case hours <= 4:
		return 2
	}
	return 3
}

func (c calendar) draw(w int, ink Ink) []string {
	const names, most = 4, 53
	weeks := min(most, (w-names+1)/2)
	if weeks < 1 {
		return nil
	}
	out := heading(c.title, w, ink)
	day := time.Date(c.until.Year(), c.until.Month(), c.until.Day(), 12, 0, 0, 0, c.until.Location()) // noon: no hour is skipped there
	first := day.AddDate(0, 0, -int(day.Weekday())-7*(weeks-1))

	above := ""
	for week := range weeks {
		for d := range 7 {
			if at := first.AddDate(0, 0, week*7+d); at.Day() == 1 {
				if name := i18n.T(months[at.Month()-1])[:3]; names+week*2+len(name) <= w {
					above = left(above, week*2) + name
				}
			}
		}
	}
	out = append(out, paint(ink.Muted, strings.Repeat(" ", names)+above))
	for d, name := range weekdays {
		line := paint(ink.Muted, i18n.T(name)) + " "
		for week := range weeks {
			at := first.AddDate(0, 0, week*7+d)
			if at.After(day) {
				break
			}
			if week > 0 {
				line += " "
			}
			if h := c.of[at.Format(time.DateOnly)]; h > 0 {
				s := shade(h)
				line += paint(ink.Bar, shades[s])
			} else {
				line += paint(ink.Muted, "·")
			}
		}
		out = append(out, line)
	}
	legend := i18n.T("Up to:")
	wide := width(legend)
	legend = paint(ink.Muted, legend)
	for i, s := range shades {
		if wide += 3 + width(i18n.T(shadeOf[i])); wide > w {
			out, legend, wide = append(out, legend), "", 2+width(i18n.T(shadeOf[i]))
		} else {
			legend += " "
		}
		legend += paint(ink.Bar, s) + " " + paint(ink.Muted, i18n.T(shadeOf[i]))
	}
	return append(out, legend)
}

func whole(n int) string { return i18n.Whole(n) }

// decimal writes 8.27 as "8.3".
func decimal(f float64) string {
	return i18n.Decimal(strconv.FormatFloat(f, 'f', 1, 64))
}

func size(b int64) string { return i18n.Decimal(transfer.FormatBytes(b)) }

func speed(bps float64) string { return size(int64(bps)) + "/s" }

// hours writes how long something took.
func hours(h float64) string {
	m := int(math.Round(h * 60))
	switch {
	case m >= 600:
		return whole(int(math.Round(h))) + " h"
	case m < 60:
		return strconv.Itoa(m) + " min"
	case m%60 == 0:
		return strconv.Itoa(m/60) + " h"
	}
	return strconv.Itoa(m/60) + " h " + strconv.Itoa(m%60) + " min"
}

// days writes how many days so many hours are.
func days(h float64) string {
	if h/24 >= 100 {
		return i18n.F("%s days", whole(int(math.Round(h/24))))
	}
	if d := strconv.FormatFloat(h/24, 'f', 1, 64); d != "1.0" {
		return i18n.F("%s days", i18n.Decimal(strings.TrimSuffix(d, ".0")))
	}
	return i18n.T("1 day")
}

// count writes "1 anime", "108 animes".
func count(n int, one, more string) string {
	if n == 1 {
		return "1 " + one
	}
	return whole(n) + " " + more
}

// onDay writes a date of the data, "2026-12-24", as the user reads them.
func onDay(date string) string {
	t, err := time.Parse(time.DateOnly, date)
	if err != nil {
		return date
	}
	return t.Format(i18n.T("2006-01-02##day"))
}

// among writes "a, b and c".
func among(of []string) string {
	if len(of) < 2 {
		return strings.Join(of, "")
	}
	return strings.Join(of[:len(of)-1], ", ") + i18n.T(" and ") + of[len(of)-1]
}

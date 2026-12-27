package catalog

import (
	"cmp"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"

	"anicli-tui/internal/i18n"
)

// Filter picks anime out of the catalog by what MyAnimeList says of them.
// What is left empty lets all through.
type Filter struct {
	Genres  []string // all of them, as in Entry.Genres
	Studios []string // any of them
	Types   []string // any of them
	Years   []Years  // any of them
	Score   float64  // at least
	Order   Order
}

// Years goes from one to the other, both included.
type Years struct{ From, To int }

func (y Years) String() string {
	if y.From == y.To {
		return strconv.Itoa(y.From)
	}
	return fmt.Sprintf("%d-%d", y.From, y.To)
}

func (y Years) label() string {
	if y.From == y.To {
		return strconv.Itoa(y.From)
	}
	return i18n.F("%d to %d", y.From, y.To)
}

// ParseYears reads "2015" and "2010-2019".
func ParseYears(text string) (Years, error) {
	from, to, ranged := strings.Cut(strings.TrimSpace(text), "-")
	if !ranged {
		to = from
	}
	a, err := strconv.Atoi(strings.TrimSpace(from))
	b, err2 := strconv.Atoi(strings.TrimSpace(to))
	if err != nil || err2 != nil || a < 1900 || b > 2100 || a > b {
		return Years{}, i18n.Errorf("invalid year %q (e.g. 2015 or 2010-2019)", text)
	}
	return Years{a, b}, nil
}

// Order is how the anime are sorted.
type Order string

const (
	AsGiven Order = ""      // by title, or by how well they match a search
	ByScore Order = "score" // the best first
	ByYear  Order = "year"  // the newest first
	ByFame  Order = "fame"  // those that most people of MyAnimeList have first
)

// Empty tells whether f lets all through, in whatever order.
func (f Filter) Empty() bool {
	return len(f.Genres)+len(f.Studios)+len(f.Types)+len(f.Years) == 0 && f.Score == 0
}

// without gives f with nothing asked of one kind.
func (f Filter) without(k Kind) Filter {
	switch k {
	case Studio:
		f.Studios = nil
	case Type:
		f.Types = nil
	case Year:
		f.Years = nil
	case Score:
		f.Score = 0
	}
	return f
}

// Match tells whether f lets e through.
func (f Filter) Match(e Entry) bool {
	for _, g := range f.Genres {
		if !slices.Contains(e.Genres, g) {
			return false
		}
	}
	if len(f.Studios) > 0 && !slices.ContainsFunc(e.Studios, func(s string) bool { return slices.Contains(f.Studios, s) }) {
		return false
	}
	if len(f.Types) > 0 && !slices.Contains(f.Types, e.Type) {
		return false
	}
	if len(f.Years) > 0 && (e.Year == nil || !slices.ContainsFunc(f.Years, func(y Years) bool { return y.has(e) })) {
		return false
	}
	return f.Score == 0 || e.Score != nil && *e.Score >= f.Score
}

func (y Years) has(e Entry) bool {
	return e.Year != nil && int(*e.Year) >= y.From && int(*e.Year) <= y.To
}

// Pick gives the entries that f lets through, in its order.
func (f Filter) Pick(entries []Entry) []Entry {
	if !f.Empty() {
		var out []Entry
		for _, e := range entries {
			if f.Match(e) {
				out = append(out, e)
			}
		}
		entries = out
	}
	if f.Order == AsGiven {
		return entries
	}
	entries = slices.Clone(entries)
	number := func(p *int64) int64 {
		if p == nil {
			return 0
		}
		return *p
	}
	score := func(e Entry) float64 {
		if e.Score == nil {
			return 0
		}
		return *e.Score
	}
	slices.SortStableFunc(entries, func(a, b Entry) int {
		switch f.Order {
		case ByScore:
			return cmp.Compare(score(b), score(a))
		case ByYear:
			return cmp.Compare(number(b.Year), number(a.Year))
		default: // ByFame
			return cmp.Compare(cmp.Or(a.Fame, 1<<40), cmp.Or(b.Fame, 1<<40))
		}
	})
	return entries
}

// String says what f asks for in a few words: "" if nothing.
func (f Filter) String() string {
	var out []string
	for _, g := range f.Genres {
		out = append(out, GenreLabel(g))
	}
	either := func(list []string) {
		if len(list) > 0 {
			out = append(out, strings.Join(list, i18n.T(" or ")))
		}
	}
	either(f.Studios)
	var types, years []string
	for _, t := range f.Types {
		types = append(types, TypeLabel(t))
	}
	for _, y := range f.Years {
		years = append(years, y.label())
	}
	either(types)
	either(years)
	if f.Score > 0 {
		out = append(out, i18n.F("score %s", scoreLabel(f.Score)))
	}
	switch f.Order {
	case ByScore:
		out = append(out, i18n.T("by score"))
	case ByYear:
		out = append(out, i18n.T("by year"))
	case ByFame:
		out = append(out, i18n.T("by popularity"))
	}
	return strings.Join(out, " · ")
}

func scoreLabel(s float64) string {
	return i18n.F("%s or more", strconv.FormatFloat(s, 'f', -1, 64))
}

// Kind is one of the things that a filter asks for.
type Kind int

const (
	Genre Kind = iota
	Studio
	Type
	Year
	Score
	Sorting
)

func (k Kind) String() string {
	return [...]string{i18n.T("Genre"), i18n.T("Studio"), i18n.T("Type"), i18n.T("Year"), i18n.T("Score"), i18n.T("Order")}[k]
}

// Choice is something that a filter may ask for.
type Choice struct {
	Value string // for Toggle
	Label string
	Count int // the anime that have it, of those that the rest of the filter lets through
	On    bool
}

// Choices lists what f may ask for of one kind in entries: the most common
// first, or by itself where it has an order.
func (f Filter) Choices(entries []Entry, k Kind) []Choice {
	if k == Sorting {
		return []Choice{
			{Value: string(AsGiven), Label: i18n.T("Title"), On: f.Order == AsGiven},
			{Value: string(ByScore), Label: i18n.T("Score"), On: f.Order == ByScore},
			{Value: string(ByYear), Label: i18n.T("Newest"), On: f.Order == ByYear},
			{Value: string(ByFame), Label: i18n.T("Most popular on MyAnimeList"), On: f.Order == ByFame},
		}
	}
	rest := f.without(k)
	count := make(map[string]int)
	years := make(map[int]int)
	var scores []float64
	for _, e := range entries {
		if !rest.Match(e) {
			continue
		}
		switch k {
		case Genre:
			for _, g := range e.Genres {
				count[g]++
			}
		case Studio:
			for _, s := range e.Studios {
				count[s]++
			}
		case Type:
			if e.Type != "" {
				count[e.Type]++
			}
		case Year:
			if e.Year != nil {
				years[int(*e.Year)]++
			}
		case Score:
			if e.Score != nil {
				scores = append(scores, *e.Score)
			}
		}
	}
	var out []Choice
	switch k {
	case Year:
		decades := make(map[int]int)
		for y, n := range years {
			decades[y/10*10] += n
		}
		for d, n := range decades {
			y := Years{d, d + 9}
			out = append(out, Choice{Value: y.String(), Label: y.label(), Count: n, On: slices.Contains(f.Years, y)})
		}
		for y, n := range years {
			y := Years{y, y}
			out = append(out, Choice{Value: y.String(), Label: y.label(), Count: n, On: slices.Contains(f.Years, y)})
		}
		sort.Slice(out, func(i, j int) bool { // decades first, the newest of each first
			if a, b := len(out[i].Value), len(out[j].Value); a != b {
				return a > b
			}
			return out[i].Value > out[j].Value
		})
	case Score:
		for _, s := range []float64{9, 8.5, 8, 7.5, 7, 6.5, 6, 5} {
			n := 0
			for _, v := range scores {
				if v >= s {
					n++
				}
			}
			out = append(out, Choice{Value: strconv.FormatFloat(s, 'f', -1, 64), Label: scoreLabel(s), Count: n, On: f.Score == s})
		}
	default:
		label, on := GenreLabel, f.Genres
		switch k {
		case Studio:
			label, on = func(s string) string { return s }, f.Studios
		case Type:
			label, on = TypeLabel, f.Types
		}
		for _, v := range on { // what is asked for stays, also when nothing has it
			count[v] += 0
		}
		for v, n := range count {
			out = append(out, Choice{Value: v, Label: label(v), Count: n, On: slices.Contains(on, v)})
		}
		sort.Slice(out, func(i, j int) bool {
			if out[i].Count != out[j].Count {
				return out[i].Count > out[j].Count
			}
			return Normalize(out[i].Label) < Normalize(out[j].Label)
		})
	}
	return out
}

// Toggle asks for a choice, or no longer.
func (f *Filter) Toggle(k Kind, value string) {
	flip := func(list []string) []string {
		if i := slices.Index(list, value); i >= 0 {
			return slices.Delete(slices.Clone(list), i, i+1)
		}
		return append(slices.Clone(list), value)
	}
	switch k {
	case Genre:
		f.Genres = flip(f.Genres)
	case Studio:
		f.Studios = flip(f.Studios)
	case Type:
		f.Types = flip(f.Types)
	case Year:
		y, err := ParseYears(value)
		if err != nil {
			return
		}
		if i := slices.Index(f.Years, y); i >= 0 {
			f.Years = slices.Delete(slices.Clone(f.Years), i, i+1)
		} else {
			f.Years = append(slices.Clone(f.Years), y)
		}
	case Score:
		if s, _ := strconv.ParseFloat(value, 64); s != f.Score {
			f.Score = s
		} else {
			f.Score = 0
		}
	case Sorting:
		f.Order = Order(value)
	}
}

// Asked says what f asks for of one kind: "" if nothing.
func (f Filter) Asked(k Kind) string {
	switch k {
	case Genre:
		return Filter{Genres: f.Genres}.String()
	case Studio:
		return Filter{Studios: f.Studios}.String()
	case Type:
		return Filter{Types: f.Types}.String()
	case Year:
		return Filter{Years: f.Years}.String()
	case Score:
		if f.Score > 0 {
			return scoreLabel(f.Score)
		}
	case Sorting:
		for _, c := range f.Choices(nil, Sorting) {
			if c.On {
				return c.Label
			}
		}
	}
	return ""
}

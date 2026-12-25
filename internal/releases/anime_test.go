package releases

import (
	"slices"
	"testing"

	"anicli-tui/internal/seasons"
)

// The main title counts, whatever the other ones say.
func TestPartByTheMainTitle(t *testing.T) {
	a := seasons.Anime{MALID: 1, Title: "Some Show Part 2", Names: []string{"Some Show Season 1 Part 3"}, Format: "TV", Year: 2020, Month: 1, Episodes: 12}
	if got := Of(a, []seasons.Anime{a}); got.Part != 2 || got.Before != 0 || got.Whole != nil {
		t.Errorf("%+v", got)
	}
}

// Which part of its season each member of a family is. The families are real
// ones, as AniList had them on 2026-12-24.
func TestParts(t *testing.T) {
	type member struct {
		title        string
		format       string
		year, month  int
		episodes     int
		part, before int
		season       int
		whole        string
	}
	for name, family := range map[string][]member{
		"each part has a name of its own": {
			{"BLEACH", "TV", 2004, 10, 366, 0, 0, 1, ""},
			{"BLEACH: MEMORIES OF NOBODY", "MOVIE", 2006, 12, 1, 0, 0, 0, ""},
			{"BLEACH: Sennen Kessen-hen", "TV", 2022, 10, 13, 1, 0, 2, ""},
			{"BLEACH: Sennen Kessen-hen - Ketsubetsu-tan", "TV", 2023, 7, 13, 2, 13, 2, "BLEACH: Sennen Kessen-hen"},
			{"BLEACH: Sennen Kessen-hen - Soukoku-tan", "TV", 2024, 10, 14, 3, 26, 2, "BLEACH: Sennen Kessen-hen"},
			{"BLEACH: Sennen Kessen-hen - Kashin-tan", "TV", 2026, 7, 10, 4, 40, 2, "BLEACH: Sennen Kessen-hen"},
		},
		"by numbers": {
			{"Dr. STONE", "TV", 2019, 7, 24, 0, 0, 1, ""},
			{"Dr. STONE: STONE WARS", "TV", 2021, 1, 11, 0, 0, 2, ""},
			{"Dr. STONE: Ryuusui", "SPECIAL", 2022, 7, 1, 0, 0, 3, ""},
			{"Dr. STONE: NEW WORLD", "TV", 2023, 4, 11, 1, 0, 3, ""},
			{"Dr. STONE: NEW WORLD Part 2", "TV", 2023, 10, 11, 2, 11, 3, "Dr. STONE: NEW WORLD"},
			{"Dr. STONE: SCIENCE FUTURE", "TV", 2025, 1, 12, 1, 0, 4, ""},
			{"Dr. STONE: SCIENCE FUTURE Part 2", "TV", 2025, 7, 12, 2, 12, 4, "Dr. STONE: SCIENCE FUTURE"},
			{"Dr. STONE: SCIENCE FUTURE Part 3", "TV", 2026, 4, 13, 3, 24, 4, "Dr. STONE: SCIENCE FUTURE"},
		},
		"the first season too": {
			{"SPY×FAMILY", "TV", 2022, 4, 12, 1, 0, 1, ""},
			{"SPY×FAMILY Part 2", "TV", 2022, 10, 13, 2, 12, 1, ""},
			{"SPY×FAMILY Season 2", "TV", 2023, 10, 12, 0, 0, 2, ""},
		},
		"two at a time": {
			{"Tensei Shitara Slime Datta Ken", "TV", 2018, 10, 24, 0, 0, 1, ""},
			{"Tensei Shitara Slime Datta Ken 4th Season Part 1 & 2", "TV", 2026, 4, 24, 1, 0, 4, ""},
			{"Tensei Shitara Slime Datta Ken 4th Season Part 3 & Part 4", "TV", 2027, 7, 0, 3, 24, 4, "Tensei Shitara Slime Datta Ken 4th Season Part 1 & 2"},
			{"Tensei Shitara Slime Datta Ken 4th Season Part 5", "TV", 2028, 4, 0, 5, 24, 4, "Tensei Shitara Slime Datta Ken 4th Season Part 1 & 2"},
		},
		"in halves": {
			{"Jujutsu Kaisen", "TV", 2020, 10, 24, 0, 0, 1, ""},
			{"Jujutsu Kaisen 2nd Season", "TV", 2023, 7, 23, 0, 0, 2, ""},
			{"Jujutsu Kaisen: Shimetsu Kaiyuu - Zenpen", "TV", 2026, 1, 12, 1, 0, 3, ""},
			{"Jujutsu Kaisen: Shimetsu Kaiyuu - Kouhen", "TV", 2027, 10, 0, 2, 12, 3, "Jujutsu Kaisen: Shimetsu Kaiyuu - Zenpen"},
		},
		// These are seasons, even though each begins with what another is called.
		"other seasons": {
			{"Toaru Majutsu no Index", "TV", 2008, 10, 24, 0, 0, 1, ""},
			{"Toaru Kagaku no Railgun", "TV", 2009, 10, 24, 0, 0, 2, ""},
			{"Toaru Kagaku no Railgun S", "TV", 2013, 4, 24, 0, 0, 3, ""},
			{"Toaru Kagaku no Railgun: Mini", "ONA", 2014, 4, 24, 0, 0, 4, ""},
		},
		"another one, of the same name": {
			{"Kino no Tabi: the Beautiful World", "TV", 2003, 4, 13, 0, 0, 1, ""},
			{"Kino no Tabi: the Beautiful World - The Animated Series", "TV", 2017, 10, 12, 0, 0, 2, ""},
			{"Kino no Tabi: Another World", "TV", 2020, 10, 12, 0, 0, 3, ""},
		},
		"made again": {
			{"Fruits Basket", "TV", 2001, 7, 26, 0, 0, 1, ""},
			{"Fruits Basket", "TV", 2019, 4, 25, 0, 0, 2, ""},
		},
		"with more than the series": {
			{"Some Show", "TV", 2020, 1, 12, 0, 0, 1, ""},
			{"Some Show: Long Road", "TV", 2021, 1, 12, 0, 0, 2, ""},
			{"Some Show: Long Road - Picnic", "OVA", 2021, 6, 2, 0, 0, 3, ""},
			{"Some Show: Long Road - The Film", "MOVIE", 2021, 9, 1, 0, 0, 0, ""},
			{"Some Show: Long Road R2 - Zero", "TV", 2022, 1, 12, 0, 0, 3, ""},
			{"Some Show: Prologue", "OVA", 2022, 6, 1, 0, 0, 4, ""},
			{"Some Show: Prologue - Dawn", "TV", 2022, 10, 12, 0, 0, 4, ""},
			{"Some Show: Short Road", "TV", 2023, 1, 12, 1, 0, 5, ""},
			{"Some Show: Short Road - Picnic", "OVA", 2023, 6, 2, 0, 0, 6, ""},
			{"Some Show: Short Road - The End", "TV", 2024, 1, 12, 2, 12, 5, "Some Show: Short Road"},
			{"Some Show: Short Road - The Very End Part 3", "SPECIAL", 2024, 5, 2, 3, 24, 5, "Some Show: Short Road"},
		},
		"films": {
			{"Kizumonogatari Part 1: Tekketsu-hen", "MOVIE", 2016, 1, 1, 1, 0, 0, ""},
			{"Kizumonogatari Part 2: Nekketsu-hen", "MOVIE", 2016, 8, 1, 2, 0, 0, ""},
			{"Kizumonogatari Part 2: Nekketsu-hen - Again", "MOVIE", 2017, 8, 1, 2, 0, 0, ""},
			{"Some Film", "MOVIE", 2018, 8, 1, 1, 0, 0, ""},
			{"Some Film: Part 2", "MOVIE", 2019, 8, 1, 2, 0, 0, ""},
			{"Some Story", "TV", 2020, 1, 12, 0, 0, 1, ""},
			{"Some Story: Part 2", "MOVIE", 2021, 8, 1, 2, 0, 0, ""},
		},
	} {
		var of []seasons.Anime
		for i, m := range family {
			of = append(of, seasons.Anime{MALID: int64(i + 1), AniList: int64(i + 1), Title: m.title, Format: m.format, Year: m.year, Month: m.month, Episodes: m.episodes})
		}
		slices.Reverse(of) // in whatever order they come
		for i, m := range family {
			a := Of(of[len(of)-1-i], of)
			var whole []string
			if m.whole != "" {
				whole = []string{m.whole}
			}
			if a.Part != m.part || a.Before != m.before || a.Season != m.season || !slices.Equal(a.Whole, whole) {
				t.Errorf("%s: %q is part %d with %d episodes before it, of season %d, %q; want %d, %d, %d, %q", name, m.title, a.Part, a.Before, a.Season, a.Whole, m.part, m.before, m.season, m.whole)
			}
		}
	}
}

package stats

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"anicli-tui/internal/mal"
	"anicli-tui/internal/tally"
	"anicli-tui/internal/watch"
)

func TestNumbersAsTheyAreRead(t *testing.T) {
	for got, want := range map[string]string{
		whole(0): "0", whole(999): "999", whole(2439): "2.439", whole(1234567): "1.234.567",
		decimal(8.26): "8,3", decimal(10): "10,0",
		size(836 << 30): "836,0 GiB", size(12): "12 B", speed(1.5 * (1 << 20)): "1,5 MiB/s",
		hours(0): "0 min", hours(.6): "36 min", hours(1): "1 h", hours(4.84): "4 h 50 min", hours(9.999): "10 h", hours(10.1): "10 h", hours(978.6): "979 h", hours(1978.6): "1.979 h",
		days(979): "40,8 dias", days(24): "1 dia", days(12): "0,5 dias", days(48): "2 dias", days(24 * 1000): "1.000 dias",
		count(1, "anime", "animes"): "1 anime", count(0, "anime", "animes"): "0 animes",
		onDay("2026-12-24"): "24/12/26", among([]string{"a", "b", "c"}): "a, b e c", among([]string{"a"}): "a", among(nil): "",
		decade("1990"): "Anos 90", decade("2010"): "Anos 2010",
	} {
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}

// drawn joins what a block draws, with | after each line.
func drawn(b block, w int) string { return strings.Join(b.draw(w, Ink{}), "|\n") }

func TestCharts(t *testing.T) {
	three := bars{title: "Notas", of: []bar{{"10", 4, "4"}, {"9", 2, "2"}, {"8", 0, "0"}, {"7", .01, "0,01"}}, note: "Do que você viu.", numbers: true}
	long := bars{title: "Os maiores", of: []bar{{"Um nome que não cabe ao lado", 10, "10 GiB"}, {"Curto", 5, "5 GiB"}}}
	bytes := func(f float64) string { return size(int64(f)) }
	line := func(of amounts, since string) timeline {
		return timeline{title: "Baixado", of: of, since: since, until: now, write: bytes}
	}
	for name, c := range map[string]struct {
		b    block
		w    int
		want string
	}{
		"beside their names": {three, 23, `
Notas|
10  ━━━━━━━━━━━━━━ 4|
 9  ━━━━━━━ 2|
 8  0|
 7  ╸ 0,01|
Do que você viu.`},
		"under their names": {long, 23, `
Os maiores|
Um nome que não cabe ao|
lado|
━━━━━━━━━━━━━━━━ 10 GiB|
Curto|
━━━━━━━━ 5 GiB`},
		"few figures": {tiles{"", []tile{{"1", "a"}, {"2", "b"}}}, 90, `
1      2|
a      b`},
		"figures": {tiles{"Sua lista", []tile{{"108", "animes"}, {"2.439", "episódios"}, {"979 h", "40,8 dias"}}}, 23, `
Sua lista|
108           2.439|
animes        episódios|
979 h|
40,8 dias`},
		"figures of even width": {tiles{"", []tile{{"108", "animes"}, {"2.439", "episódios"}, {"979 h", "40,8 dias"}}}, 33, `
108         2.439       979 h|
animes      episódios   40,8 dias`},
		"figures of their width": {tiles{"", []tile{{"34", "contêineres"}, {"1.095", "vídeos"}, {"836,0 GiB", "ocupados"}}}, 33, `
34            1.095    836,0 GiB|
contêineres   vídeos   ocupados`},
		"a table":       {rows{"", []pair{{"Um", "1 h"}, {"Mais", "2 h"}}, "Nota."}, 23, "\nUm    1 h|\nMais  2 h|\nNota."},
		"a long table":  {rows{"", []pair{{"Dia com mais", "24/12/26: 6 episódios"}}, ""}, 22, "\nDia com mais|\n  24/12/26: 6|\n  episódios"},
		"no bars":       {bars{title: "Tipos", note: "Sem os planejados."}, 23, "\n"},
		"nothing yet":   {line(nil, ""), 23, "\n"},
		"only today":    {line(amounts{day(0): 5}, ""), 23, "\n"},
		"nothing since": {line(nil, day(5)), 23, "\n"},
		"days": {line(amounts{day(3): 1000, day(1): 500, day(0): 1}, day(5)), 23, `
Baixado, por dia|
      ██|
      ██|
      ██    ▄▄|
      ██    ██|
      ██    ██ ▁▁|
19 20 21 22 23 24|
dez|
Mais: 1000 B em 21/12.|
Hoje: 1 B.`},
		"weeks": {line(amounts{day(26): 100, day(24): 60, day(4): 40, day(0): 120}, ""), 23, `
Baixado, por semana|
            ██|
▁▁          ██|
██          ██|
██ ▇▇       ██|
██ ██       ██|
22 29 06 13 20|
nov   dez|
Mais: 160 B na semana|
de 20/12.`},
		"the last months": {line(amounts{day(400): 900, day(200): 100, day(330): 200, day(0): 50}, ""), 38, `
Baixado, por mês|
   ██|
   ██|
   ██             ▄▄|
   ██             ██                ▂▂|
   ██             ██                ██|
D  J  F  M  A  M  J  J  A  S  O  N  D|
   2026|
Mais: 200 B em janeiro de 2026. Neste|
mês: 50 B.`},
	} {
		if got, want := drawn(c.b, c.w), strings.TrimPrefix(c.want, "\n"); got != want {
			t.Errorf("%s:\n%s\nwant\n%s", name, got, want)
		}
	}

	both := together{line(amounts{day(1): 1000, day(0): 100}, day(2)), line(amounts{day(1): 200}, day(2))}
	if got, want := drawn(both, 38), `Baixado, por dia|
   ██|
   ██|
   ██|
   ██|
   ██ ▄▄|
22 23 24|
dez|
Mais: 1000 B em 23/12. Hoje: 100 B.|
|
Baixado (mesma escala), por dia|
   ██|
22 23 24|
dez|
Mais: 200 B em 23/12. Hoje: 0 B.`; got != want {
		t.Errorf("to one scale:\n%s\nwant\n%s", got, want)
	}
	if cols, per := line(amounts{day(200): 0, day(1): 100, day(0): 200}, "").columns(12); len(cols) != 2 || per != perDay {
		t.Errorf("days with nothing before the first: %d columns %v", len(cols), per)
	}
	if got := drawn(together{line(nil, day(2)), line(amounts{day(1): 200}, day(2))}, 38); strings.Contains(got, "escala") || strings.HasPrefix(got, "|") {
		t.Errorf("alone:\n%s", got)
	}
}

func TestCalendarHasTheLastWeeks(t *testing.T) {
	c := calendar{"Horas por dia", amounts{day(0): 5, day(1): .5, day(2): 1.5, day(3): 4, day(4): 24, day(30): 1, day(300): 9}, now}
	if got, want := drawn(c, 14), `Horas por dia|
      dez|
dom · · · · █|
seg · · · · ▓|
ter ░ · · · ▒|
qua · · · · ░|
qui · · · · █|
sex · · · ·|
sáb · · · ·|
Até: ░ 1 h|
▒ 2 h ▓ 4 h|
█ mais`; got != want {
		t.Errorf("five weeks:\n%s\nwant\n%s", got, want)
	}
	year := c.draw(200, Ink{})
	if w := width(year[2]); w != 4+53*2-1 || !strings.Contains(strings.Join(year, ""), "jan") || strings.Count(strings.Join(year, ""), "█") != 4 {
		t.Errorf("a year in %d columns:\n%s", w, strings.Join(year, "\n"))
	}
	if got := c.draw(4, Ink{}); got != nil {
		t.Errorf("without room: %q", got)
	}
	for hours, want := range map[float64]int{.1: 0, 1: 0, 1.1: 1, 2: 1, 3: 2, 4: 2, 4.1: 3, 30: 3} {
		if shade(hours) != want {
			t.Errorf("%v h has shade %d", hours, shade(hours))
		}
	}
}

// full is a Stats with something of everything, over so many days.
func full(over int) *Stats {
	var src Sources
	src.Now = now
	for i, title := range []string{"Youkoso Jitsuryoku Shijou Shugi no Kyoushitsu e 2nd Season", "Kage no Jitsuryokusha ni Naritakute!", "86", "Supercalifragilisticexpialidociousnomatogatari", "かげの実力者になりたくて！かげの実力者になりたくて！かげの実力者になりたくて！"} {
		for k, status := range []string{mal.StatusCompleted, mal.StatusWatching} {
			it := entry(title, status, 5+i, 12, 10-i*2+k, 7, "Action", "Sci-Fi", "Idols (Female)", "Award Winning")
			it.Node.Studios = []mal.Tag{{Name: "TMS Entertainment"}, {Name: "Studio " + title}}
			it.Node.StartSeason.Year = 1988 + 9*i
			src.List = append(src.List, it)
		}
		src.Episodes = append(src.Episodes, watch.Episode{Anime: title, Watched: true, At: at(i * over / 5), WatchedAt: at(i * over / 5), Seen: float64(1400 * (i + 1))})
	}
	src.Episodes = append(src.Episodes, watch.Episode{Anime: "86", Watched: true})
	src.List = append(src.List, entry("Airing", mal.StatusPlanToWatch, 0, 0, 0, 0))
	src.Log = tally.Log{Device: "a", Days: make(map[string]map[string]tally.Day)}
	for i := 0; i < over; i += 1 + over/40 {
		n := int64(i%7) << 30
		src.Log.Days[day(i)] = map[string]tally.Day{
			"a": {Received: tally.Flow{Bytes: n, Timed: n, Ms: 90000, Top: 40 << 20}, Sent: tally.Flow{Bytes: n * 3, Timed: n, Ms: 80000, Top: 30 << 20}, Done: 3, Failed: 1, Episodes: 3, SeenMs: int64(i%9) * 2400000},
			"b": {Moved: tally.Flow{Bytes: n}, Checked: tally.Flow{Bytes: n}, Encoded: 2, Before: 9 << 30, After: 4 << 30},
		}
	}
	st := Of(src)
	st.Backup = &Backup{ReadAt: now, Containers: 34, Unread: 1, Videos: 1095, Bytes: 836 << 30, Twice: 5 << 30, Completed: &Completed{86, 20, 3}}
	for i := range 12 {
		n := Named{Name: fmt.Sprintf("Um grupo de nome comprido & %d amigos", i), Count: 200 - i, Bytes: int64(100-i) << 30}
		st.Backup.Groups, st.Backup.Anime = append(st.Backup.Groups, n), append(st.Backup.Anime, n)
	}
	st.Backup.Remotes = st.Backup.Groups[:2]
	st.Backup.Quality, st.Backup.Codecs = []Named{{Name: "1080p", Count: 9, Bytes: 1 << 40}, {Count: 2}}, []Named{{Name: "HEVC", Count: 9}, {Count: 2}}
	st.Backup.Sent = []Sent{{day(over), 5 << 30}, {day(0), 9 << 30}}
	return st
}

// Months begin anywhere, and no line of a chart is wider for that.
func TestChartsFitOnAnyDay(t *testing.T) {
	for ago := range 100 {
		until := now.AddDate(0, 0, -ago)
		for _, over := range []int{9, 70, 500} {
			of := amounts{tally.DateOf(until.AddDate(0, 0, -over)): 1, tally.DateOf(until): 3}
			for w := 9; w < 40; w++ {
				for _, b := range []block{calendar{"Horas", of, until}, timeline{title: "Horas", of: of, until: until, write: hours}} {
					for _, l := range b.draw(w, Ink{}) {
						if width(l) > w {
							t.Fatalf("%T of %d days up to %v takes %d of %d columns: %q", b, over, until, width(l), w, l)
						}
					}
				}
			}
		}
	}
}

// Whatever the width, no line is wider, and every word is there.
func TestPagesFitAnyWidth(t *testing.T) {
	for _, over := range []int{3, 60, 700} {
		st := full(over)
		for _, sec := range st.Sections() {
			var words []string
			for _, l := range sec.Draw(200, Ink{}) {
				for _, w := range strings.Fields(l) {
					if strings.IndexFunc(w, func(r rune) bool { return strings.ContainsRune("━╸▁▂▃▄▅▆▇█░▒▓·", r) }) < 0 {
						words = append(words, w)
					}
				}
			}
			if len(words) < 20 {
				t.Errorf("%s of %d days has only %q", sec.Name, over, words)
			}
			for w := 18; w < 120; w += 1 + w/12 {
				lines := sec.Draw(w, Ink{})
				all := strings.Join(strings.Fields(strings.Join(lines, "")), "")
				for i, l := range lines {
					if width(l) > w {
						t.Errorf("%s, %d days, %d columns: line %d takes %d: %q", sec.Name, over, w, i, width(l), l)
					}
					if strings.TrimRight(l, " ") != l {
						t.Errorf("%s: spaces at the end of %q", sec.Name, l)
					}
				}
				if w < 38 {
					continue
				}
				for _, word := range words {
					if !strings.Contains(all, word) && !slices.Contains(ofColumns, word) && !isDate(word) {
						t.Errorf("%s, %d days, %d columns: no %q in\n%s", sec.Name, over, w, word, strings.Join(lines, "\n"))
						break
					}
				}
			}
		}
	}
}

// isDate tells the labels of columns, which are fewer where it is narrow.
func isDate(w string) bool {
	if w = strings.TrimRight(w, ".,"); len(w) <= 2 || len(w) == 4 && strings.HasPrefix(w, "20") {
		return true
	}
	return slices.ContainsFunc(months, func(m string) bool { return m[:3] == w || m == w })
}

// ofColumns are the words that change with the width, as columns do from days
// to weeks and months.
var ofColumns = []string{"dia", "semana", "mês", "Hoje:", "Nesta", "Neste", "semana:", "mês:", "por", "em", "na", "de"}

func TestPagesWithoutData(t *testing.T) {
	st := &Stats{now: now}
	for i, want := range []string{"MyAnimeList", "MyAnimeList", "MyAnimeList", "Nada foi assistido", "não foi lido", "Nada foi transferido"} {
		sec := st.Sections()[i]
		if got := strings.Join(sec.Draw(38, Ink{}), " "); !strings.Contains(got, want) || sec.Key != Keys[i] {
			t.Errorf("%s says %q", sec.Name, got)
		}
	}
	st = Of(Sources{Now: now, List: []mal.UserAnimeItem{entry("Planned", mal.StatusPlanToWatch, 0, 12, 0, 8, "Action")}})
	for _, sec := range st.Sections()[:3] {
		if lines := sec.Draw(38, Ink{}); len(lines) < 2 {
			t.Errorf("%s of a list with nothing begun: %q", sec.Name, lines)
		}
	}
}

func TestInkIsOnlyPaint(t *testing.T) {
	mark := func(s string) string { return "\x1b[1m" + s + "\x1b[0m" }
	ink := Ink{Title: mark, Strong: mark, Text: mark, Muted: mark, Bar: mark}
	for _, sec := range full(60).Sections() {
		plain, painted := sec.Draw(38, Ink{}), sec.Draw(38, ink)
		for i := range painted {
			if strings.Contains(painted[i], "\x1b[1m\x1b[0m") {
				t.Errorf("%s: paints nothing in %q", sec.Name, painted[i])
			}
			painted[i] = strings.NewReplacer("\x1b[1m", "", "\x1b[0m", "").Replace(painted[i])
		}
		if !slices.Equal(plain, painted) {
			t.Errorf("%s isn't the same painted", sec.Name)
		}
	}
}

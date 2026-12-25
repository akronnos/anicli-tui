package stats

import (
	"flag"
	"fmt"
	"os"
	"strings"
	"testing"

	"anicli-tui/internal/mal"
	"anicli-tui/internal/tally"
	"anicli-tui/internal/watch"
)

var update = flag.Bool("update", false, "write testdata/pages.txt anew")

// sample is a Stats with a bit of everything.
func sample() *Stats {
	film := entry("Kimi no Na wa.", mal.StatusCompleted, 1, 1, 10, 8.8, "Drama", "Romance")
	film.Node.MediaType, film.Node.EpisodeSeconds, film.Node.StartSeason.Year = "movie", 6420, 2016
	old := entry("Neon Genesis Evangelion", mal.StatusCompleted, 26, 26, 9, 8.4, "Drama", "Mecha")
	old.Node.StartSeason.Year = 1995
	untimed := entry("Tokyo Ghoul", mal.StatusCompleted, 12, 12, 6, 7.8, "Action", "Drama")
	untimed.Node.EpisodeSeconds = 0
	src := Sources{Now: now, List: []mal.UserAnimeItem{
		film, old, untimed,
		entry("Kage no Jitsuryokusha ni Naritakute!", mal.StatusCompleted, 20, 20, 9, 8.2, "Action", "Fantasy", "Drama"),
		entry("Shingeki no Kyojin", mal.StatusCompleted, 25, 25, 8, 8.6, "Action", "Drama"),
		entry("86", mal.StatusCompleted, 11, 11, 9, 8.3, "Action", "Drama"),
		entry("Sousou no Frieren", mal.StatusWatching, 10, 28, 0, 9.3, "Fantasy"),
		entry("One Piece", mal.StatusWatching, 4, 0, 0, 8.7, "Fantasy"),
		entry("Monster", mal.StatusPlanToWatch, 0, 74, 0, 8.9, "Drama"),
	}}
	for i := range src.List {
		src.List[i].Node.Studios = []mal.Tag{{Name: []string{"Madhouse", "Bones"}[i%2]}}
	}
	seen := func(anime string, ago int, minutes float64, watched bool) {
		src.Episodes = append(src.Episodes, watch.Episode{Anime: anime, Watched: watched, At: at(ago), WatchedAt: at(ago), Seen: minutes * 60})
	}
	seen("86", 45, 24, true)
	seen("86", 44, 200, false)
	seen("Sousou no Frieren", 2, 96, true)
	seen("Sousou no Frieren", 1, 0, true) // by hand
	flow := func(gib, secs, top int64) tally.Flow {
		return tally.Flow{Bytes: gib << 30, Timed: gib << 30, Ms: secs * 1000, Top: top << 20}
	}
	src.Log = tally.Log{Device: "a", Days: map[string]map[string]tally.Day{
		day(20): {"a": {Received: flow(3, 100, 40), Done: 1}},
		day(3):  {"a": {Sent: flow(8, 800, 12), Done: 2, Failed: 1}, "b": {Received: flow(2, 100, 30), Done: 1}},
		day(1):  {"b": {Moved: flow(9, 0, 0), Checked: flow(5, 0, 0), Encoded: 12, Before: 20 << 30, After: 8 << 30, Done: 3, Episodes: 2, SeenMs: 48 * 60000}},
		day(0):  {"a": {Received: flow(1, 100, 11), Done: 1, SeenMs: 70 * 60000}},
	}}
	st := Of(src)
	st.Backup = &Backup{
		ReadAt: now, Containers: 34, Unread: 2, Videos: 1095, Bytes: 840 << 30, Twice: 5 << 30, Completed: &Completed{6, 3, 1},
		Anime:   []Named{{Name: "Kage no Jitsuryokusha ni Naritakute!", Bytes: 149 << 30}, {Name: "Sword Art Online", Bytes: 53 << 30}},
		Remotes: []Named{{Name: "entropy", Bytes: 836 << 30}, {Name: "gdrive", Bytes: 4 << 30}},
		Quality: []Named{{Name: "1080p", Count: 1000, Bytes: 800 << 30}, {Name: "SD", Count: 15, Bytes: 4 << 30}, {Count: 80, Bytes: 32 << 30}},
		Codecs:  []Named{{Name: "HEVC", Count: 718}, {Name: "AVC", Count: 134}, {Count: 243}},
		Sent:    []Sent{{day(8), 5 << 30}, {day(2), 9 << 30}},
	}
	for i := range 12 {
		st.Backup.Groups = append(st.Backup.Groups, Named{Name: fmt.Sprintf("Grupo %d", i), Count: 200 - 15*i})
	}
	return st
}

// The pages as they are read, at the width that a phone leaves them. With
// -update, they are written anew: read them.
func TestPages(t *testing.T) {
	var got strings.Builder
	for _, s := range sample().Sections() {
		fmt.Fprintf(&got, "===== %s =====\n%s\n\n", s.Title, strings.Join(s.Draw(38, Ink{}), "\n"))
	}
	const file = "testdata/pages.txt"
	if *update {
		if err := os.WriteFile(file, []byte(got.String()), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	g, w := strings.Split(got.String(), "\n"), strings.Split(string(raw), "\n")
	for i := range max(len(g), len(w)) {
		if i >= len(g) || i >= len(w) || g[i] != w[i] {
			t.Fatalf("line %d is another:\n got %q\nwant %q", i+1, g[i:min(len(g), i+3)], w[i:min(len(w), i+3)])
		}
	}
}

// What is said only where there is reason to.
func TestPagesSayNoMoreThanThereIs(t *testing.T) {
	page := func(st *Stats, key string) string {
		for _, s := range st.Sections() {
			if s.Key == key {
				return strings.Join(strings.Fields(strings.Join(s.Draw(72, Ink{}), " ")), " ") // on one line
			}
		}
		t.Fatal(key)
		return ""
	}
	st := sample()
	st.List = listOf([]mal.UserAnimeItem{entry("Short", mal.StatusCompleted, 3, 3, 0, 0, "Drama")})
	st.Watched = watchedOf(Sources{Now: now, Episodes: []watch.Episode{{Anime: "A", At: at(3), Seen: 600}, {Anime: "A", At: at(5), Seen: 300}}})
	st.Backup.Remotes, st.Backup.Groups, st.Backup.Unread, st.Backup.Twice = st.Backup.Remotes[:1], st.Backup.Groups[:10], 1, 0
	st.Transfers.After, st.Transfers.Here, st.Transfers.Moved.Bytes = 21<<30, nil, 0
	for key, c := range map[string]struct{ has, hasnt []string }{
		"resumo":         {[]string{"1 h 30 min anime episódios de vídeo"}, []string{"Nota média"}},
		"lista":          {[]string{"1 h 30 min"}, []string{"sem parar", "nota média", "Suas notas", "Falta ver", "ainda não se sabe", "não diz a duração", "O ano com mais"}},
		"vistos":         {[]string{"Últimos 30 dias 15 min Dia com mais 21/12/26: 10 min Animes"}, []string{"Horas, por dia", "episódio, ", "Maior sequência", "seguidos", "só marcado"}},
		"backup":         {[]string{"1 contêiner não pôde ser lido: os vídeos dele não contam."}, []string{"Onde estão", "E mais", "em mais de um contêiner"}},
		"transferencias": {[]string{"de 20,0 GiB para 21,0 GiB Baixado é"}, []string{"menos", "Movido", "Neste dispositivo"}},
	} {
		got := page(st, key)
		for _, s := range c.has {
			if !strings.Contains(got, s) {
				t.Errorf("%s doesn't say %q:\n%s", key, s, got)
			}
		}
		for _, s := range c.hasnt {
			if strings.Contains(got, s) {
				t.Errorf("%s says %q:\n%s", key, s, got)
			}
		}
	}
	st.Backup.Unread, st.Transfers.Failed = 0, 0
	if got := page(st, "backup") + page(st, "transferencias"); strings.Contains(got, "ser lido") || strings.Contains(got, "falh") {
		t.Errorf("with nothing wrong:\n%s", got)
	}
	var many []mal.UserAnimeItem
	for range 5 {
		many = append(many, entry("Many", mal.StatusCompleted, 1, 1, 9, 9, "a", "b", "c", "d", "e", "f", "g", "h", "i", "j"))
	}
	st.List = listOf(many)
	if n := strings.Count(page(st, "gostos"), "em 5 notas"); n != 8 {
		t.Errorf("%d genres have the best scores", n)
	}
	empty := Section{blocks: []block{note("a"), note(""), note("b"), note("")}}
	if got := fmt.Sprintf("%q", empty.Draw(9, Ink{})); got != `["a" "" "b"]` {
		t.Errorf("a block with nothing: %s", got)
	}
}

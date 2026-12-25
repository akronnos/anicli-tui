package stats

import (
	"cmp"
	"fmt"
	"strconv"
	"strings"
	"time"

	"anicli-tui/internal/catalog"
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
var Keys = []string{"resumo", "lista", "gostos", "vistos", "backup", "transferencias"}

// Sections lays the statistics out in pages. One that has nothing to show says
// what it would take.
func (s *Stats) Sections() []Section {
	return []Section{
		{Keys[0], "Resumo", "Resumo", s.summary()},
		{Keys[1], "Lista", "Lista do MyAnimeList", s.List.page()},
		{Keys[2], "Gostos", "Gostos", s.List.tastes()},
		{Keys[3], "Vistos", "Vistos com o aniCLI", s.Watched.page(s.now)},
		{Keys[4], "Backup", "Backup", s.Backup.page(s.now)},
		{Keys[5], "Transf.", "Transferências", s.Transfers.page(s.now)},
	}
}

const (
	noList      = "Falta a sua lista do MyAnimeList: entre com a sua conta na aba MAL, ou com `anicli mal login`."
	noWatched   = "Nada foi assistido com o aniCLI ainda. Conta o que você vê com o player (P, ou `anicli play`) e pela biblioteca (B), em qualquer dispositivo que sincroniza."
	noBackup    = "O backup ainda não foi lido. Abra a janela dele (D), ou use `anicli backup`."
	notPlanned  = "Sem os que você só planeja ver."
	noTransfers = "Nada foi transferido desde que o aniCLI passou a contar. O que veio antes disso não está aqui."
)

func (s *Stats) summary() []block {
	var out []block
	if l := s.List; l == nil {
		out = append(out, tiles{title: "Sua lista no MyAnimeList"}, note(noList))
	} else {
		var said []string
		if l.Scored > 0 {
			said = append(said, "Nota média "+decimal(l.Score)+".")
		}
		if len(l.Genres) > 0 {
			var top []string
			for _, g := range l.Genres[:min(3, len(l.Genres))] {
				top = append(top, catalog.GenreLabel(g.Name))
			}
			said = append(said, "Mais vistos: "+among(top)+".")
		}
		out = append(out, tiles{"Sua lista no MyAnimeList", []tile{
			{whole(l.Anime), plural(l.Anime, "anime", "animes")},
			{whole(l.Episodes), plural(l.Episodes, "episódio", "episódios")},
			long(l.Hours),
		}}, note(strings.Join(said, " ")))
	}
	if w := s.Watched; w != nil {
		out = append(out, tiles{"Assistido com o aniCLI", []tile{
			{whole(w.Episodes), plural(w.Episodes, "episódio", "episódios")},
			{hours(w.Hours), "assistindo"},
			w.streak(),
		}})
	}
	if b := s.Backup; b != nil {
		out = append(out, tiles{"Backup", []tile{
			{whole(b.Containers), plural(b.Containers, "contêiner", "contêineres")},
			{whole(b.Videos), plural(b.Videos, "vídeo", "vídeos")},
			{size(b.Bytes), "ocupados"},
		}})
		if c := b.Completed; c != nil && c.Anime > 0 {
			out = append(out, note(fmt.Sprintf("Dos %s que você completou, %s.", count(c.Anime, "anime", "animes"), count(c.Whole, "está inteiro nele", "estão inteiros nele"))))
		}
	}
	if t := s.Transfers; t != nil {
		out = append(out, tiles{"Transferido desde " + onDay(t.Since), []tile{
			{size(t.Received.Bytes), "baixados"},
			{size(t.Sent.Bytes), "enviados"},
			{whole(t.Done), plural(t.Done, "concluída", "concluídas")},
		}})
	}
	return out
}

// long tells how long so many hours are.
func long(h float64) tile {
	if h < 24 {
		return tile{hours(h), "de vídeo"}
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
		return []block{note(noList)}
	}
	var s Section
	top := tiles{of: []tile{
		{whole(l.Anime), plural(l.Anime, "anime", "animes")},
		{whole(l.Episodes), plural(l.Episodes, "episódio", "episódios")},
		{hours(l.Hours), "assistindo"},
	}}
	if l.Hours >= 24 {
		top.of = append(top.of, tile{days(l.Hours), "sem parar"})
	}
	if l.Scored > 0 {
		top.of = append(top.of, tile{decimal(l.Score), "nota média"})
	}
	s.add(top)
	if l.Untimed > 0 {
		s.add(note("As horas não têm " + count(l.Untimed, "episódio", "episódios") + " de que o MyAnimeList não diz a duração."))
	}
	s.add(bars{title: "Situação", of: counted(l.Statuses, len(l.Statuses), mal.StatusLabelPT)})
	if l.Scored > 0 {
		b := bars{title: "Suas notas", numbers: true}
		for score := len(l.Scores); score > 0; score-- {
			n := l.Scores[score-1]
			b.of = append(b.of, bar{strconv.Itoa(score), float64(n), whole(n)})
		}
		if l.Others > 0 {
			b.note = "Sua média é " + decimal(l.Score) + ". A de todo mundo, para os mesmos animes, é " + decimal(l.Others) + "."
		}
		s.add(b)
	}
	if n := l.Left; n.Anime > 0 {
		s.add(tiles{"Falta ver", []tile{
			{whole(n.Anime), plural(n.Anime, "anime", "animes")},
			{whole(n.Episodes), plural(n.Episodes, "episódio", "episódios")},
			long(n.Hours),
		}})
	}
	if n := l.Left.Open; n > 0 {
		s.add(note(count(n, "anime fica", "animes ficam") + " fora do que falta ver: ainda não se sabe quantos episódios terão."))
	}
	s.add(bars{title: "Tipos", of: counted(l.Types, len(l.Types), typeLabel), note: notPlanned})
	decades := bars{title: "De quando são", of: counted(l.Decades, len(l.Decades), decade)}
	if y := l.Year; y.Count > 1 {
		decades.note = "O ano com mais animes é " + y.Name + ", com " + whole(y.Count) + "."
	}
	s.add(decades)
	longest := bars{title: "O que tomou mais tempo"}
	for _, n := range l.Longest {
		longest.of = append(longest.of, bar{n.Name, n.Hours, hours(n.Hours)})
	}
	s.add(longest)
	return s.blocks
}

func typeLabel(name string) string {
	if name == "?" {
		return "Não diz"
	}
	return catalog.TypeLabel(name)
}

// decade is what the years from first on are called.
func decade(first string) string {
	if strings.HasPrefix(first, "19") {
		first = first[2:]
	}
	return "Anos " + first
}

func (l *List) tastes() []block {
	if l == nil {
		return []block{note(noList)}
	}
	const mostSeen, best = 10, 8
	var s Section
	scores := func(title string, of []Named, least int, name func(string) string) rows {
		r := rows{title: title, note: "Com pelo menos " + whole(least) + " notas."}
		for _, n := range liked(of, least) {
			if len(r.of) < best {
				r.of = append(r.of, pair{name(n.Name), decimal(n.Score) + " em " + whole(n.Scored) + " notas"})
			}
		}
		return r
	}
	opinions := func(title string, of []Opinion) rows {
		r := rows{title: title}
		for _, o := range of {
			r.of = append(r.of, pair{o.Title, "você " + strconv.Itoa(o.Score) + ", todos " + decimal(o.Others)})
		}
		return r
	}
	s.add(
		bars{title: "Gêneros que você mais vê", of: counted(l.Genres, mostSeen, catalog.GenreLabel), note: notPlanned + " Um anime conta em cada um dos seus gêneros."},
		scores("Gêneros com as suas maiores notas", l.Genres, 5, catalog.GenreLabel),
		bars{title: "Estúdios que você mais vê", of: counted(l.Studios, mostSeen, itself)},
		scores("Estúdios com as suas maiores notas", l.Studios, 3, itself),
		opinions("Você gostou mais do que os outros", l.Above),
		opinions("Você gostou menos do que os outros", l.Below),
	)
	if len(l.Genres) == 0 {
		return []block{note("Os gêneros aparecem depois que você começar algum anime da sua lista.")}
	}
	return s.blocks
}

// streak is how many days in a row something was watched.
func (w *Watched) streak() tile {
	if w.Streak > 1 {
		return tile{whole(w.Streak) + " dias", "seguidos"}
	}
	return tile{whole(len(w.Days)), plural(len(w.Days), "dia", "dias")}
}

func (w *Watched) page(now time.Time) []block {
	if w == nil {
		return []block{note(noWatched)}
	}
	var s Section
	top := tiles{of: []tile{
		{whole(w.Episodes), plural(w.Episodes, "episódio", "episódios")},
		{hours(w.Hours), "assistindo"},
		{whole(len(w.Days)), plural(len(w.Days), "dia", "dias")},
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
		return count(d.Episodes, "episódio", "episódios") + ", " + hours(d.Hours)
	}
	if len(w.Days) > 0 {
		s.add(calendar{"Horas por dia", of, now})
		s.add(unlessDaily{timeline{title: "Horas", of: of, until: now, write: hours}})
		table := rows{of: []pair{{"Últimos 30 dias", said(w.Month)}, {"Dia com mais", onDay(w.Most.Date) + ": " + said(w.Most)}}}
		if w.Longest > 1 {
			table.of = append(table.of, pair{"Maior sequência", whole(w.Longest) + " dias seguidos"})
		}
		s.add(table)
	}
	anime := bars{title: "Animes"}
	for _, n := range w.Anime[:min(len(w.Anime), 10)] {
		anime.of = append(anime.of, bar{n.Name, n.Hours, hours(n.Hours)})
	}
	s.add(anime)
	about := "É o que você viu com o aniCLI, em todos os dispositivos que sincronizam."
	if w.ByHand > 0 {
		about += " " + count(w.ByHand, "episódio foi só marcado", "episódios foram só marcados") + " como visto, sem dia nem horas."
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

func orUntold(name string) string { return cmp.Or(name, "não diz") }

func (b *Backup) page(now time.Time) []block {
	if b == nil {
		return []block{note(noBackup)}
	}
	var s Section
	top := tiles{of: []tile{
		{whole(b.Containers), plural(b.Containers, "contêiner", "contêineres")},
		{whole(b.Videos), plural(b.Videos, "vídeo", "vídeos")},
		{size(b.Bytes), "ocupados"},
	}}
	if b.Videos > 0 {
		sum := int64(0)
		for _, q := range b.Quality {
			sum += q.Bytes
		}
		top.of = append(top.of, tile{size(sum / int64(b.Videos)), "por vídeo"})
	}
	s.add(top)
	if c := b.Completed; c != nil && c.Anime > 0 {
		lacks := c.Anime - c.Whole - c.Part
		s.add(bars{title: "Do que você completou", of: []bar{
			{"Inteiros nele", float64(c.Whole), whole(c.Whole)},
			{"Pela metade", float64(c.Part), whole(c.Part)},
			{"Faltam", float64(lacks), whole(lacks)},
		}, note: "Quais são, e onde estão: janela do backup (D), ou `anicli backup`."})
	}
	sized := func(title string, of []Named) bars {
		out := bars{title: title}
		for _, n := range of[:min(len(of), 10)] {
			out.of = append(out.of, bar{n.Name, float64(n.Bytes), size(n.Bytes)})
		}
		return out
	}
	s.add(sized("Os maiores", b.Anime))
	if len(b.Remotes) > 1 {
		s.add(sized("Onde estão", b.Remotes))
	}
	s.add(
		bars{title: "Qualidade", of: counted(b.Quality, len(b.Quality), orUntold)},
		bars{title: "Codec", of: counted(b.Codecs, len(b.Codecs), orUntold)},
	)
	const mostGroups = 10
	groups := bars{title: "Quem lançou", of: counted(b.Groups, mostGroups, orUntold), note: "Em vídeos, e pelo que dizem os nomes dos arquivos e das pastas."}
	if n := len(b.Groups) - mostGroups; n > 0 {
		videos := 0
		for _, g := range b.Groups[mostGroups:] {
			videos += g.Count
		}
		groups.note = "E mais " + count(n, "grupo", "grupos") + ", com " + count(videos, "vídeo", "vídeos") + ". Vale o que dizem os nomes dos arquivos e das pastas."
	}
	s.add(groups)
	of := make(amounts)
	for _, d := range b.Sent {
		of[d.Date] = float64(d.Bytes)
	}
	s.add(timeline{title: "O que chegou nele", of: of, until: now, write: func(f float64) string { return size(int64(f)) }})
	var said []string
	if !b.ReadAt.IsZero() {
		said = append(said, "Lido em "+b.ReadAt.Local().Format("02/01/06, às 15:04")+".")
	}
	if b.Unread > 0 {
		said = append(said, count(b.Unread, "contêiner não pôde ser lido: os vídeos dele", "contêineres não puderam ser lidos: os vídeos deles")+" não contam.")
	}
	if b.Twice > 0 {
		said = append(said, size(b.Twice)+" são de vídeos que estão em mais de um contêiner.")
	}
	s.add(note(strings.Join(said, " ")))
	return s.blocks
}

func (t *Transfers) page(now time.Time) []block {
	if t == nil {
		return []block{note(noTransfers)}
	}
	var s Section
	top := tiles{title: "Desde " + onDay(t.Since), of: []tile{
		{size(t.Received.Bytes), "baixados"},
		{size(t.Sent.Bytes), "enviados"},
		{whole(t.Done), plural(t.Done, "concluída", "concluídas")},
	}}
	if t.Failed > 0 {
		top.of = append(top.of, tile{whole(t.Failed), plural(t.Failed, "falhou", "falharam")})
	}
	s.add(top)
	speeds := rows{title: "Velocidade"}
	for _, way := range []struct {
		name string
		flow Flow
		sent bool
	}{{"Baixando", t.Received, false}, {"Enviando", t.Sent, true}} {
		var said []string
		if way.flow.Speed > 0 {
			said = append(said, speed(way.flow.Speed)+" em média")
		}
		for _, f := range t.Fastest {
			if f.Sent == way.sent {
				said = append(said, "a mais rápida a "+speed(float64(f.Speed))+", em "+onDay(f.Date))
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
	s.add(together{{"Baixado", in, t.Since, now, write}, {"Enviado", out, t.Since, now, write}})

	also := rows{title: "E também"}
	if n := t.Moved.Bytes; n > 0 {
		also.of = append(also.of, pair{"Movido no backup", size(n)})
	}
	if n := t.Checked.Bytes; n > 0 {
		also.of = append(also.of, pair{"Conferido", size(n)})
	}
	if t.Encoded > 0 {
		said := count(t.Encoded, "arquivo", "arquivos") + ", de " + size(t.Before) + " para " + size(t.After)
		if t.Before > 0 && t.After < t.Before {
			said += fmt.Sprintf(" (%d%% menos)", (t.Before-t.After)*100/t.Before)
		}
		also.of = append(also.of, pair{"Re-encodado", said})
	}
	if h := t.Here; h != nil {
		also.of = append(also.of, pair{"Neste dispositivo", size(h.Received.Bytes) + " baixados, " + size(h.Sent.Bytes) + " enviados"})
	}
	s.add(also, note("Baixado é o que veio para ficar. O que só passa pelo dispositivo a caminho do backup conta como enviado, e o que você assiste direto da internet não conta."))
	return s.blocks
}

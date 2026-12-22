package backup

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"anicli-tui/internal/transfer"
)

func count(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

// Summary is one line on an anime: what the backup has of it, or, when it
// has nothing, what there is to have.
func (a Anime) Summary() string {
	var parts []string
	if a.Score > 0 {
		parts = append(parts, fmt.Sprintf("★%d", a.Score))
	}
	if len(a.Containers) == 0 {
		eps, unknown := 0, false
		for _, it := range a.Items {
			eps += it.Want
			unknown = unknown || it.Want == 0
		}
		if len(a.Items) > 1 {
			parts = append(parts, count(len(a.Items), "título", "títulos"))
		}
		if eps > 0 && !unknown {
			parts = append(parts, strconv.Itoa(eps)+" ep")
		}
		if a.Folder == "" {
			parts = append(parts, "fora do Anitsu")
		}
		return strings.Join(parts, " · ")
	}
	eps := 0
	for _, g := range a.Groups {
		eps += len(g.Episodes)
	}
	return strings.Join(append(parts, strconv.Itoa(eps)+" ep", transfer.FormatBytes(a.Size)), " · ")
}

// Gaps are lines on what is missing of an anime that is in the backup.
func (a Anime) Gaps() []string {
	var out []string
	lacks := a.Lacks()
	for _, it := range lacks {
		switch {
		case it.In != nil:
			out = append(out, fmt.Sprintf("… %s: %d de %d ep%s", it.Name(), it.Have, it.Want, absent(it.In, it.Want)))
		case it.Want > 0:
			out = append(out, fmt.Sprintf("✗ %s (%d ep)", it.Name(), it.Want))
		default:
			out = append(out, "✗ "+it.Name())
		}
	}
	for _, g := range a.Short() {
		out = append(out, fmt.Sprintf("… %s: %d de %d ep%s", g.Name(), len(g.Episodes), g.Want, absent(g, g.Want)))
	}
	if slices.ContainsFunc(lacks, func(it Item) bool { return it.In == nil }) {
		for _, g := range a.Unknown() {
			out = append(out, fmt.Sprintf("? Não sei que temporada é: %s (%d ep)", g.Name(), len(g.Episodes)))
		}
	}
	return out
}

// absent says which episodes are missing, when the numbers tell and they are
// few.
func absent(g *Group, want int) string {
	have := make(map[int]bool)
	first := 0
	for _, e := range g.Episodes {
		n, err := strconv.Atoi(e)
		if err != nil {
			return ""
		}
		have[n] = true
		if first == 0 || n < first {
			first = n
		}
	}
	from := 1
	if first > want { // numbered on from the season before
		from = first
	}
	var gone []string
	for n := from; n < from+want; n++ {
		if !have[n] {
			gone = append(gone, strconv.Itoa(n))
		}
	}
	if len(gone) == 0 || len(gone) > 5 || len(gone) != want-len(g.Episodes) {
		return ""
	}
	return ", falta " + strings.Join(gone, ", ")
}

// Caveat says why something may be there and pass for missing, or nothing.
func (r *Report) Caveat() string {
	switch n := len(r.Unread); n {
	case 0:
		return ""
	case 1:
		return "1 contêiner não foi lido (" + r.Unread[0].Name + "): o que há nele aparece como se faltasse."
	default:
		return fmt.Sprintf("%d contêineres não foram lidos: o que há neles aparece como se faltasse.", n)
	}
}

// Slow says which container is taking long, and why, or nothing.
func Slow(cs []Container) string {
	for _, c := range cs {
		if c.Found > 0 {
			return fmt.Sprintf("%s é antigo e não tem índice: %d arquivos achados até agora. Só demora na primeira vez, e continua de onde parou se você sair.", c.Name, c.Found)
		}
	}
	return ""
}

// Summary is one line on what is there more than once.
func (c Copy) Summary() string {
	if c.Whole {
		return fmt.Sprintf("%s em %d cópias iguais", transfer.FormatBytes(c.Size), len(c.Containers))
	}
	return fmt.Sprintf("%s repetidos em %d contêineres", transfer.FormatBytes(c.Size), len(c.Containers))
}

package catalog

import (
	"encoding/json"
	"html"
	"os"
	"regexp"
	"strings"
	"unicode"

	"anicli-tui/internal/config"
)

// The synopses are more than twice as large as all the rest of the catalog,
// and rarely read: they have a file of their own.

var synopsisEnd = regexp.MustCompile(`(?is)\s*(\[Written by MAL Rewrite\]|\((source|fonte)\s*:[^()]*(\([^()]*\)[^()]*)*\))\s*$`)

// cleanSynopsis leaves out who wrote it, and what a terminal would take for a
// command.
func cleanSynopsis(s string) string {
	s = html.UnescapeString(s)
	for {
		t := synopsisEnd.ReplaceAllString(s, "")
		if t == s {
			break
		}
		s = t
	}
	paragraphs := strings.FieldsFunc(s, func(r rune) bool { return r == '\n' || r == '\r' })
	out := paragraphs[:0]
	for _, p := range paragraphs {
		p = strings.Map(func(r rune) rune {
			if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
				return -1
			}
			return r
		}, strings.ReplaceAll(p, "\t", " "))
		if p = strings.Join(strings.Fields(p), " "); p != "" {
			out = append(out, p)
		}
	}
	return strings.Join(out, "\n")
}

func saveSynopses(byID map[int64]string) error {
	data, err := json.Marshal(byID)
	if err != nil {
		return err
	}
	return config.WriteFileSecure(config.SynopsesCachePath(), data)
}

// Synopses gives what each anime is about, in English, by Entry.ID: nothing
// if the catalog wasn't read yet.
func Synopses() map[int64]string {
	raw, err := os.ReadFile(config.SynopsesCachePath())
	if err != nil {
		return nil
	}
	var byID map[int64]string
	if json.Unmarshal(raw, &byID) != nil {
		return nil
	}
	return byID
}

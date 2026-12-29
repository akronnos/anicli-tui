package watch

import (
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/mux"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/player"
)

var (
	// The folders of the Anitsu structure that anime folders are in.
	reLetter = regexp.MustCompile(`(?i)^(?:letra [a-z]|0-9)$`)
	// Folders inside an anime's: seasons, extras, releases.
	reInside   = regexp.MustCompile(`(?i)^(?:\[|s\d{1,2}$|(?:season|temporada|parte?|cour)[ ._-]*\d{1,2}$|\d{1,2}(?:st|nd|rd|th|[ªaº])[ ._-]*(?:season|temporada)$|(?:specials?|extras?|ovas?|bonus|ncop|nced|creditless)$)`)
	reTitleEnd = regexp.MustCompile(`(?i)\s+(?:-\s+\d|s\d{1,2}\b|season\b|\(|\[|(?:480|720|1080|2160)p\b).*$`)
)

// fold is a name as it is compared: lower case, letters and digits only.
func fold(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return unicode.ToLower(r)
		}
		return -1
	}, s)
}

// catalogIndex maps the folded names of the anime folders there are to the
// folders. Called with s.mu held.
func (s *Store) catalogIndex() map[string]string {
	if s.known == nil || s.now().Sub(s.knownAt) > 10*time.Minute {
		s.known = make(map[string]string)
		for _, dir := range s.folders() {
			if f := fold(path.Base(dir)); f != "" {
				s.known[f] = dir
			}
		}
		s.knownAt = s.now()
	}
	return s.known
}

// slashed is the path of it inside its source.
func slashed(it player.Item) string {
	return strings.Trim(strings.ReplaceAll(it.Path, "\\", "/"), "/")
}

// place tells which anime it is of, and its path in the anime's folder, from
// where it lies: in the folder of its anime, as on Anitsu, in backups and in
// downloads. Called with s.mu held.
func (s *Store) place(it player.Item) (anime, rel string) {
	p := slashed(it)
	segs := strings.Split(p, "/")
	dirs := segs[:len(segs)-1]
	known := s.catalogIndex()
	at := -1 // the anime's folder in segs
	for i := len(dirs) - 1; i >= 0 && at < 0; i-- {
		if _, ok := known[fold(dirs[i])]; ok {
			at = i
		}
	}
	switch {
	case at >= 0:
	case it.Source == player.SourceArchive && len(dirs) > 0:
		at = 0 // a container has its anime's folder at the top
	case it.Source == player.SourceTorrent && it.Release != "":
		anime = strings.TrimSpace(reTitleEnd.ReplaceAllString(strings.TrimSpace(reLeadingTags.ReplaceAllString(it.Release, "")), ""))
		if dir, ok := known[fold(anime)]; ok {
			anime = path.Base(dir)
		}
	default:
		for i, d := range dirs {
			if reLetter.MatchString(d) && i+1 < len(dirs) {
				at = i + 1
			}
		}
		if at < 0 && len(dirs) > 0 {
			at = len(dirs) - 1
			for at > 0 && reInside.MatchString(dirs[at]) {
				at--
			}
		}
	}
	rel = p
	if at >= 0 {
		anime, rel = segs[at], strings.Join(segs[at+1:], "/")
	}
	if anime == "" {
		anime = strings.TrimSuffix(path.Base(p), path.Ext(p))
	}
	return anime, rel
}

// kept returns what is known of it, nil if nothing is. What was moved inside its
// container may be kept as what it was before. Called with s.mu held.
func (s *Store) kept(it player.Item) *Episode {
	anime, rel := s.place(it)
	e := s.eps[Episode{Anime: anime, Rel: rel}.key()]
	if e == nil && it.Was != "" {
		it.Path, it.Was = it.Was, ""
		return s.kept(it)
	}
	return e
}

// identify tells which anime and episode it is. Called with s.mu held.
func (s *Store) identify(it player.Item) Episode {
	anime, rel := s.place(it)
	if e := s.kept(it); e != nil {
		anime, rel = e.Anime, e.Rel
	}
	season, number, kind := mux.ParseEpisode(slashed(it))
	return Episode{
		Anime:  anime,
		Rel:    rel,
		Season: season,
		Number: number,
		Kind:   kind,
		Target: it.Origin,
		Dir:    dirOf(it),
		Size:   it.Size,
	}
}

var reLeadingTags = regexp.MustCompile(`^(?:\s*\[[^\]]*\]\s*)+`)

// dirOf is the target of the folder the file it is in ("" = none).
func dirOf(it player.Item) string {
	parent := func(p string) string {
		if d := path.Dir(strings.Trim(p, "/")); d != "." {
			return d
		}
		return ""
	}
	switch it.Source {
	case player.SourceLocal:
		return filepath.Dir(it.Origin)
	case player.SourceRclone:
		dir, _ := archive.SplitRemoteParent(it.Origin)
		return dir
	case player.SourceAnitsu:
		return parent(it.Origin)
	}
	kind, src, inner, ok := player.Locate(it.Origin)
	switch {
	case !ok:
	case kind == player.SourceArchive:
		return paths.FormatRemotePartialTarget(src, parent(inner))
	case kind == player.SourceTorrent:
		return paths.FormatNyaaTarget(src, parent(inner))
	}
	return ""
}

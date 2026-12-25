package stats

import (
	"cmp"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"anicli-tui/internal/releases"
	"anicli-tui/internal/tally"
)

// Backup is what the backup has, as it was read last. What the names of its
// videos don't say is under "".
type Backup struct {
	ReadAt     time.Time  `json:"read_at"`
	Containers int        `json:"containers"`
	Unread     int        `json:"unread,omitempty"` // of them, those that couldn't be read
	Videos     int        `json:"videos"`
	Bytes      int64      `json:"bytes"`
	Twice      int64      `json:"twice,omitempty"` // of them, what is there already in another container
	Anime      []Named    `json:"anime"`           // the largest first
	Remotes    []Named    `json:"remotes"`
	Groups     []Named    `json:"groups"`  // who released its videos
	Quality    []Named    `json:"quality"` // the best first
	Codecs     []Named    `json:"codecs"`
	Sent       []Sent     `json:"sent"` // in order
	Completed  *Completed `json:"completed,omitempty"`
}

// Sent is what got to the backup on a day.
type Sent struct {
	Date  string `json:"date"`
	Bytes int64  `json:"bytes"`
}

// Completed is how much of what the user completed the backup has.
type Completed struct {
	Anime int `json:"anime"`
	Whole int `json:"whole"`
	Part  int `json:"part"` // with episodes missing
}

func backupOf(s Sources) *Backup {
	if s.Backup == nil || len(s.Backup.Containers) == 0 {
		return nil
	}
	b := &Backup{ReadAt: s.ReadAt, Containers: len(s.Backup.Containers)}
	remotes, groups, quality, codecs, anime := tallied{}, tallied{}, tallied{}, tallied{}, tallied{}
	spelled := make(map[string]tallied) // how a group writes its name, by that in small letters
	sent := make(map[string]int64)
	titles := make(titles)
	for _, c := range s.Backup.Containers {
		b.Bytes += c.Size
		remote, _, ok := strings.Cut(c.Target, ":")
		if !ok || strings.Contains(remote, "/") {
			remote = "local"
		}
		remotes.add(remote).Bytes += c.Size
		c.Arrived(func(at time.Time, size int64) { sent[tally.DateOf(at)] += size })
		if !c.Read {
			b.Unread++
		}
		for _, f := range c.Files {
			b.Videos++
			by, height, codec := titles.made(f.Path)
			key := strings.ToLower(by)
			if spelled[key] == nil {
				spelled[key] = tallied{}
			}
			spelled[key].add(by)
			groups.add(key).Bytes += f.Size
			quality.add(class(height)).Bytes += f.Size
			codecs.add(codec).Bytes += f.Size
		}
	}
	for _, g := range s.Backup.Groups {
		a := anime.add(path.Base(g.Anime))
		a.Count += len(g.Episodes) - 1
		a.Bytes += g.Size
	}
	b.Anime, b.Remotes = anime.sorted(byBytes), remotes.sorted(byBytes)
	b.Groups, b.Codecs = lastUntold(groups.sorted(byCount)), lastUntold(codecs.sorted(byCount))
	for i, g := range b.Groups {
		b.Groups[i].Name = spelled[g.Name].sorted(byCount)[0].Name
	}
	b.Quality = lastUntold(quality.sorted(func(n Named) float64 { return float64(-slices.Index(classes, n.Name)) }))
	for _, date := range slices.Sorted(maps.Keys(sent)) {
		b.Sent = append(b.Sent, Sent{date, sent[date]})
	}
	if r := s.Report; r != nil {
		b.Twice = r.Spare()
		if len(s.List) > 0 {
			b.Completed = &Completed{}
			for _, a := range slices.Concat(r.Whole, r.Partial, r.Missing) {
				for _, it := range a.Items {
					b.Completed.Anime++
					if it.Whole() {
						b.Completed.Whole++
					} else if it.Have > 0 {
						b.Completed.Part++
					}
				}
			}
		}
	}
	return b
}

// lastUntold moves what the names don't say to the end.
func lastUntold(of []Named) []Named {
	slices.SortStableFunc(of, func(a, b Named) int { return cmp.Compare(untold(a), untold(b)) })
	return of
}

func untold(n Named) int {
	if n.Name == "" {
		return 1
	}
	return 0
}

var classes = []string{"2160p", "1440p", "1080p", "720p", "SD"}

// class is what a video of so many lines is called. Films have fewer than the
// screens that they are made for: 1920x816.
func class(height int) string {
	switch {
	case height == 0:
		return ""
	case height > 1440:
		return "2160p"
	case height > 1080:
		return "1440p"
	case height > 720:
		return "1080p"
	case height > 576:
		return "720p"
	}
	return "SD"
}

// titles are the names of files and folders that were read. Reading one takes
// some 0.2 ms, and folders have many files.
type titles map[string]releases.Title

func (t titles) read(name string) releases.Title {
	r, ok := t[name]
	if !ok {
		r = releases.Read(name)
		t[name] = r
	}
	return r
}

// made tells who released a video, how many lines it has and its codec. It
// goes by the video's name and, for what that doesn't say, by its folders', the
// closest first.
func (t titles) made(p string) (group string, height int, codec string) {
	names := strings.Split(p, "/")
	slices.Reverse(names)
	for _, n := range names {
		r := t.read(n)
		height, codec = cmp.Or(height, r.Height), cmp.Or(codec, r.Codec)
	}
	for _, n := range names { // "[Group] Name - 01.mkv"
		if g := t.read(n).Group(); g != "" && !reNoGroup.MatchString(g) {
			return g, height, codec
		}
	}
	for i, n := range names { // "Name - 01 [1080p][Group].mkv", "Name.S01E01.1080p.x264-GROUP.mkv"
		if i == 0 {
			n = strings.TrimSuffix(n, path.Ext(n))
		}
		if g := signed(n); g != "" {
			return g, height, codec
		}
	}
	return "", height, codec
}

var (
	reLastTags = regexp.MustCompile(`(?:\s*(?:\[[^\[\]]*\]|\([^()]*\)))+\s*$`)
	reSquare   = regexp.MustCompile(`\[[^\[\]]+\]`)
	reScene    = regexp.MustCompile(`(?i)(?:[xh]\.?26[45]|hevc|avc|av1|aac[\d.]*|flac[\d.]*|opus[\d.]*|ac-?3|ddp?[\d.]*|dts|remux)-([\pL\d]{2,})$`)
	reNoGroup  = regexp.MustCompile(`(?i)^(?:[\d.\s]+|v\d|s\d.*|temporada.*|season.*|filmes?|movies?|ovas?|oads?|onas?|especia(?:l|is)|specials?|extras?|side story|completo|tv|(?:.*\s)?(?:[aá]udios?|legendas?|subs|dublado|legendado)(?:\s.*)?)$`)
)

// signed is the group that a name has at its end, or "".
func signed(name string) string {
	tags := reSquare.FindAllString(reLastTags.FindString(name), -1)
	for _, tag := range slices.Backward(tags) {
		if g := releases.Read(tag).Group(); g != "" && !reNoGroup.MatchString(g) {
			return g
		}
	}
	if m := reScene.FindStringSubmatch(name); m != nil {
		return m[1]
	}
	return ""
}

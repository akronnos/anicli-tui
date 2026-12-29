package mux

import (
	"cmp"
	"math"
	"path"
	"slices"
	"strconv"
	"strings"

	"anicli-tui/internal/i18n"
)

// Match is a file of a source that was given to a video by hand, by what
// identifies each. It wins over what their names tell.
type Match struct{ Video, File string }

// hand has the matches made by hand as the pairing looks them up.
type hand struct {
	of    map[string][]string // the files of a video
	taken map[string]bool     // the files that have a video
}

func byHand(ms []Match) hand {
	h := hand{make(map[string][]string), make(map[string]bool)}
	for _, m := range ms {
		h.of[m.Video] = append(h.of[m.Video], m.File)
		h.taken[m.File] = true
	}
	return h
}

func (h hand) has(v *file) bool { return len(h.of[v.id()]) > 0 }

// split tells the files of s that v was given from those that are still to be
// matched by their names.
func (h hand) split(v *file, s source) (given []*file, rest source) {
	rest.label = s.label
	for _, f := range s.files {
		switch id := f.id(); {
		case slices.Contains(h.of[v.id()], id):
			given = append(given, f)
		case !h.taken[id]:
			rest.files = append(rest.files, f)
		}
	}
	return given, rest
}

// pair matches the files, those given by hand first. A job whose files are the
// same as before keeps what was read of them.
func (p *Plan) pair() {
	pairs, unpaired := pairFiles(p.videos, p.audio, p.subs, p.matches...)
	was := p.Jobs
	p.Jobs, p.Unpaired = nil, unpaired
	for _, f := range slices.Concat(p.videos, p.audio.files(), p.subs.files()) {
		f.uses = 0
	}
	for _, pr := range pairs {
		j := &Job{notes: pr.notes}
		if i := slices.IndexFunc(was, func(o *Job) bool { return o.pair.same(pr) }); i >= 0 {
			j = was[i]
		}
		j.pair = pr
		for _, f := range j.files() {
			f.uses++
		}
		p.Jobs = append(p.Jobs, j)
	}
	p.build()
}

func (p pair) same(o pair) bool {
	return p.video == o.video && slices.Equal(p.audio, o.audio) && slices.Equal(p.subs, o.subs) && slices.Equal(p.guessed, o.guessed)
}

// Matches are those made by hand, to use with a later plan.
func (p *Plan) Matches() []Match { return slices.Clone(p.matches) }

// SetMatches matches the files again, with these given by hand. Those of files
// that the plan doesn't have are left out.
func (p *Plan) SetMatches(ms []Match) {
	p.matches = slices.DeleteFunc(slices.Clone(ms), func(m Match) bool {
		return byID(p.videos, m.Video) == nil || byID(p.sourceFiles(), m.File) == nil
	})
	p.pair()
}

// Match gives files to videos by hand. What was given before to one of them in
// the same source gives way.
func (p *Plan) Match(ms ...Match) {
	all := p.Matches()
	for _, m := range ms {
		all = slices.DeleteFunc(all, func(o Match) bool {
			return o.File == m.File || o.Video == m.Video && p.either(o.File, m.File)
		})
		all = append(all, m)
	}
	p.SetMatches(all)
}

// Unmatch takes back what was matched by hand with a video or file.
func (p *Plan) Unmatch(id string) {
	p.SetMatches(slices.DeleteFunc(p.Matches(), func(m Match) bool { return m.Video == id || m.File == id }))
}

// ByHand reports whether something was given by hand to this video or file.
func (p *Plan) ByHand(id string) bool {
	return slices.ContainsFunc(p.matches, func(m Match) bool { return m.Video == id || m.File == id })
}

// either reports whether an episode takes only one of two files: a source gives
// it one, but for bare subtitles in different languages.
func (p *Plan) either(a, b string) bool {
	for _, r := range []role{p.audio, p.subs} {
		for _, s := range r.sources {
			f, g := byID(s.files, a), byID(s.files, b)
			if f != nil && g != nil && !(f.bareSubtitle() && g.bareSubtitle() && f.nameLang != g.nameLang) {
				return true
			}
		}
	}
	return false
}

// sourceFiles are the files of all the sources, each of them once.
func (p *Plan) sourceFiles() []*file {
	var out []*file
	seen := make(map[string]bool)
	for _, f := range slices.Concat(p.audio.files(), p.subs.files()) {
		if !seen[f.id()] {
			seen[f.id()] = true
			out = append(out, f)
		}
	}
	return out
}

func byID(files []*file, id string) *file {
	if i := slices.IndexFunc(files, func(f *file) bool { return f.id() == id }); i >= 0 {
		return files[i]
	}
	return nil
}

// Candidate is what a video or a file can be matched with by hand.
type Candidate struct {
	Match
	Name    string
	Episode string // "S01E05", or "" when the name gives none
	Folder  string
	Kinds   [2]bool // of which sources it is, by transfer.MuxTrackKind; none for a video
	On      bool    // they go together already
	With    string  // what else it goes with
}

// Candidates lists the files that the video id can be given, or the videos that
// the file id can go to. likely is the one that its name is closest to.
func (p *Plan) Candidates(id string) (out []Candidate, likely int) {
	goes := make(map[string][]*file) // what each file or video goes with now
	for _, j := range p.Jobs {
		v := j.pair.video
		for _, f := range j.files()[1:] {
			goes[v.id()], goes[f.id()] = append(goes[v.id()], f), append(goes[f.id()], v)
		}
	}
	about, list := byID(p.videos, id), p.sourceFiles()
	ofVideo := about != nil
	if !ofVideo {
		if about, list = byID(list, id), p.videos; about == nil {
			return nil, 0
		}
	}
	folder := foldersOf(list)
	best := math.Inf(1)
	for i, f := range list {
		c := Candidate{Match: Match{Video: id, File: f.id()}, Name: f.item.Title, Episode: f.key.String(), Folder: folder[path.Dir(f.item.Path)]}
		if ofVideo {
			for kind, r := range []role{p.audio, p.subs} {
				c.Kinds[kind] = byID(r.files(), f.id()) != nil
			}
		} else {
			c.Match = Match{Video: f.id(), File: id}
		}
		for _, o := range goes[f.id()] {
			if o.id() == id {
				c.On = true
			} else if c.With == "" {
				c.With = cmp.Or(o.key.String(), o.item.Title)
			}
		}
		far := about.farFrom(f)
		switch {
		case c.On:
			far = -1
		case c.With != "":
			far += 0.6 // rather a free one, when it is as near
		}
		if far < best {
			best, likely = far, i
		}
		out = append(out, c)
	}
	return out, likely
}

// farFrom is how different the names of two files say that they are: in
// episodes, as long as both have a number.
func (f *file) farFrom(o *file) float64 {
	far := 5000.0
	a, errA := strconv.ParseFloat(f.key.ep, 64)
	b, errB := strconv.ParseFloat(o.key.ep, 64)
	if errA == nil && errB == nil {
		far = math.Abs(a - b)
	}
	if f.key.kind != o.key.kind {
		far += 10000
	}
	if f.show != o.show {
		far += 0.1
	}
	return far
}

// foldersOf names the folders that files are in, with the one above where two are
// called the same.
func foldersOf(files []*file) map[string]string {
	out, called := make(map[string]string), make(map[string]int)
	for _, f := range files {
		dir := path.Dir(f.item.Path)
		if _, ok := out[dir]; !ok {
			out[dir] = strings.Trim(path.Base(dir), "./")
			called[out[dir]]++
		}
	}
	for dir, name := range out {
		if up := strings.Trim(path.Base(path.Dir(dir)), "./"); called[name] > 1 && up != "" {
			out[dir] = up + "/" + name
		}
	}
	return out
}

// Alike are the matches that follow from m in the folders of its two files, for
// episodes that are as far apart as those: when 13 goes with 1, 14 goes with 2.
// Those that are so already aren't told, nor what was matched by hand, unless the
// video of m was too: then it is being done again.
func (p *Plan) Alike(m Match) []Match {
	v, f := byID(p.videos, m.Video), byID(p.sourceFiles(), m.File)
	if v == nil || f == nil {
		return nil
	}
	a, errA := strconv.Atoi(v.key.ep)
	b, errB := strconv.Atoi(f.key.ep)
	if errA != nil || errB != nil {
		return nil
	}
	again := p.ByHand(m.Video)
	next := func(o, of *file) bool {
		return (again || !p.ByHand(o.id())) && path.Dir(o.item.Path) == path.Dir(of.item.Path) && o.show == of.show &&
			o.key.kind == of.key.kind && o.key.season == of.key.season && o.nameLang == of.nameLang && o != of
	}
	goes := make(map[Match]bool)
	for _, j := range p.Jobs {
		for _, o := range j.files() {
			goes[Match{j.pair.video.id(), o.id()}] = true
		}
	}
	numbered := make(map[string][]*file)
	for _, g := range p.sourceFiles() {
		if next(g, f) {
			numbered[g.key.ep] = append(numbered[g.key.ep], g)
		}
	}
	var out []Match
	for _, w := range p.videos {
		n, err := strconv.Atoi(w.key.ep)
		if err != nil || !next(w, v) {
			continue
		}
		got := newestVersions(numbered[strconv.Itoa(n+b-a)])
		if len(got) != 1 {
			continue
		}
		if to := (Match{w.id(), got[0].id()}); !goes[to] {
			out = append(out, to)
		}
	}
	return out
}

// MatchNamed gives a file to a video by hand, as "video => file": the episode
// of each ("E13"), or a part of its name or folder that no other has.
func (p *Plan) MatchNamed(text string) error {
	video, name, ok := strings.Cut(text, "=>")
	if video, name = strings.TrimSpace(video), strings.TrimSpace(name); !ok || video == "" || name == "" {
		return i18n.Errorf("a match is \"video => file\": %q", text)
	}
	v, err := called(p.videos, video, true)
	if err != nil {
		return err
	}
	f, err := called(p.sourceFiles(), name, false)
	if err != nil {
		return err
	}
	p.Match(Match{v.id(), f.id()})
	return nil
}

// called finds the one of files, of the videos or of the sources, that name is of.
func called(files []*file, name string, videos bool) (*file, error) {
	text := strings.ToLower(name)
	for _, is := range []func(*file) bool{
		func(f *file) bool { return strings.ToLower(f.name()) == text },
		func(f *file) bool { return strings.ToLower(f.key.String()) == text },
		func(f *file) bool { return strings.Contains(strings.ToLower(f.item.Path), text) },
	} {
		var got []*file
		for _, f := range files {
			if is(f) {
				got = append(got, f)
			}
		}
		switch {
		case len(got) == 1:
			return got[0], nil
		case len(got) > 1 && videos:
			return nil, i18n.Errorf("%q fits %d of the videos (%s): give more of the name", name, len(got), someNames(got))
		case len(got) > 1:
			return nil, i18n.Errorf("%q fits %d files of the sources (%s): give more of the name", name, len(got), someNames(got))
		}
	}
	if videos {
		return nil, i18n.Errorf("%q fits none of the videos", name)
	}
	return nil, i18n.Errorf("%q fits no file of the sources", name)
}

// someNames lists the first names of files.
func someNames(files []*file) string {
	var names []string
	for _, f := range files[:min(len(files), 3)] {
		names = append(names, f.item.Title)
	}
	if len(files) > 3 {
		names = append(names, "…")
	}
	return strings.Join(names, ", ")
}

func (f *file) bareSubtitle() bool { return f.standalone && isSubtitleName(f.name()) }

// Checked reports whether the files of the job were read.
func (j *Job) Checked() bool { return j.info != nil }

// ID identifies the video of the job.
func (j *Job) ID() string { return j.pair.video.id() }

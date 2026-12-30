package mux

import (
	"cmp"
	"context"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"anicli-tui/internal/i18n"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/transfer"
)

// A merged file keeps the name of the video's release, and so do its folders,
// without what is no longer true of it: the group, the version, the checksum,
// and how many languages the audio has.

// crcMark stands for the checksum in the name of a file yet to be written.
const crcMark = "[CRC32]"

// gapMark stands for what was taken out of a name, until closeGaps.
const gapMark = "\x00"

var (
	reDateTag      = regexp.MustCompile(`^[\[(](?:19|20)\d\d(?:0[1-9]|1[0-2])(?:0[1-9]|[12]\d|3[01])[\])]$`)
	reVersionTag   = regexp.MustCompile(`(?i)([\[(])v\d([\])])`)
	reVersionAfter = regexp.MustCompile(`(?i)(\d)[ ._-]?v\d([^0-9a-z]|$)`)
	reAudioCount   = regexp.MustCompile(`(?i)\b(?:dual|multi)[ ._-]*[aáÁ]udio\b`)
	reAudioTag     = regexp.MustCompile(`(?i)([\[(])\s*(?:dual|multi)\s*([\])])`)
	reAudioToken   = regexp.MustCompile(`([ .])DUAL([ .])`)
	reWrittenCRC   = regexp.MustCompile(`^\[[0-9A-F]{8}\]$`)

	reTrailGroup = regexp.MustCompile(`(\[[^\[\]\s]+\])(?:[ ._]*\[CRC32\])?$`)
	reSceneGroup = regexp.MustCompile(`-([A-Za-z0-9]+)$`)
	reNumberTag  = regexp.MustCompile(`(?i)^\d+(?:\.5)?(?:v\d)?$`)
	reYear       = regexp.MustCompile(`\b(?:19|20)\d\d\b`)
	reWord       = regexp.MustCompile(`\pL{3}`)
	// What brackets say of a release besides its group and what reTech has.
	reAbout = regexp.MustCompile(`(?i)^(?:(?:bd|bd-?rip|bd-?remux|blu-?ray|br-?rip|web|web-?dl|web-?rip|hdtv|tv|tv-?rip|dvd|dvd-?rip|remux|u?hd|fhd|hdr|sdr` +
		`|ovas?|onas?|oads?|sp|specials?|especia(?:l|is)|movies?|filmes?|extras?|ost|creditless|nc(?:op|ed)` +
		`|dual|multi(?:ple)?|[aá]udios?|(?:soft|hard)?subs?|subbed|subtitles?|legendas?|legendad[oa]|dub(?:bed)?|dublad[oa]|raw` +
		`|batch|complet[aeo]|(?:un)?censored|uncut|sem|censura|seasons?|temporadas?|parte?|cour|vol(?:ume)?|end|fim|final|new|rev|proper|repack` +
		`|jpn?|jap|japanese|japon[eê]s|en|eng|english|ingl[eê]s|pt|por|br|ptbr|portuguese|portugu[eê]s|spa|spanish|cr|amzn|nf|dsnp|s?\d+)(?:[ ._+&,/-]+|$))+$`)
)

// closeGaps closes the holes that taking words out of a name left, along with
// brackets that have nothing else in them.
func closeGaps(name string) string {
	for _, g := range []struct {
		re   *regexp.Regexp
		keep string
	}{
		{reGapBrackets, ""},
		{reGapFirst, "$1"},
		{reGapLast, "$1"},
		{reGap, ""},
	} {
		for {
			at := g.re.FindStringSubmatchIndex(name)
			if at == nil {
				break
			}
			before, after := name[:at[0]], name[at[1]:]
			if g.keep != "" {
				name = before + name[at[2]:at[3]] + after
				continue
			}
			sep, next := name[at[2]:at[3]], name[at[4]:at[5]]
			switch {
			case before == "" && sep == "":
				next = ""
			case after == "":
				sep, next = strings.TrimRight(sep, " _-"), ""
			case sep != "":
				next = ""
			}
			name = before + sep + next + after
		}
	}
	return name
}

var (
	reGapBrackets = regexp.MustCompile(`([ _.]*)[\[(][\s,+/|._-]*\x00[\s,+/|._-]*[\])]([ _.]*)`)
	reGapFirst    = regexp.MustCompile(`([\[(])[\s,+/|._-]*\x00[\s,+/|._-]*`)
	reGapLast     = regexp.MustCompile(`[\s,+/|._-]*\x00[\s,+/|._-]*([\])])`)
	reGap         = regexp.MustCompile(`([\s,+/|._-]*)\x00([\s,+/|._-]*)`)
)

// mergedRel returns the path of the file merged from the video at rel. The
// first keep names of the path stay as they are. tag takes the place of the
// release's group, which just goes when tag is empty. languages tells how many
// the audio has in a part of the path: rel itself, or a folder of it.
func mergedRel(rel string, keep int, tag string, languages func(part string) int) string {
	segs := strings.Split(rel, "/")
	at := 0
	for i, seg := range segs {
		at += len(seg)
		if i >= keep {
			segs[i] = mergedName(seg, tag, languages(rel[:at]), i < len(segs)-1)
		}
		at++
	}
	return strings.Join(segs, "/")
}

// mergedName is mergedRel for one name of the path. Folders only change where
// they state something: "Season 1" and the anime's title stay.
func mergedName(full, tag string, languages int, folder bool) string {
	if bare, ok := paths.Unnoted(full); ok && folder {
		return paths.Note(mergedName(bare, tag, languages, folder)) // the picture is the same
	}
	name := full
	if !folder {
		name = strings.TrimSuffix(name, ".mkv")
	}
	if crcs := reCRC.FindAllStringIndex(name, -1); len(crcs) > 0 {
		if at := crcs[len(crcs)-1]; !reDateTag.MatchString(name[at[0]:at[1]]) {
			mark := crcMark
			if folder {
				mark = "[" + gapMark + "]"
			}
			name = name[:at[0]] + mark + name[at[1]:]
		}
	}
	name = reVersionTag.ReplaceAllString(name, "${1}"+gapMark+"${2}")
	name = reVersionAfter.ReplaceAllString(name, "$1$2")

	want := ""
	switch {
	case languages > 2:
		want = "Multi-Audio"
	case languages == 2:
		want = "Dual-Audio"
	}
	stated := false
	for _, r := range []struct {
		re            *regexp.Regexp
		before, after string
	}{{reAudioCount, "", ""}, {reAudioTag, "${1}", "${2}"}, {reAudioToken, "${1}", "${2}"}} {
		if stated || !r.re.MatchString(name) {
			continue
		}
		stated = want != ""
		if stated && strings.Contains(strings.ToLower(r.re.FindString(name)), strings.ToLower(want[:4])) {
			continue // right as it is written
		}
		name = r.re.ReplaceAllString(name, r.before+cmp.Or(want, gapMark)+r.after)
	}
	name = closeGaps(name)

	sep := " "
	if !strings.Contains(name, " ") {
		if strings.Contains(name, "_") {
			sep = "_"
		} else if strings.Count(name, ".") > 1 {
			sep = "."
		}
	}
	tag = cleanTag(tag)
	at, end, kind := findGroup(name)
	if stated || folder && kind == groupNone {
		want = ""
	}
	switch kind {
	case groupTrail:
		before := strings.TrimRight(name[:at], " ._")
		gap := name[len(before):at]
		if want != "" {
			before += gap + "[" + want + "]"
		}
		if tag != "" {
			before += gap + "[" + tag + "]"
		}
		name = before + name[end:]
	case groupScene:
		name = addAudioTag(name[:at], want, sep)
		if tag != "" {
			name += "-" + strings.ReplaceAll(tag, " ", sep)
		}
	case groupLead:
		name = strings.TrimLeft(name[end:], " ._-")
		fallthrough
	default:
		name = addAudioTag(name, want, sep)
		switch {
		case tag == "" || folder && kind == groupNone:
		case sep == ".":
			name += "-" + strings.ReplaceAll(tag, " ", sep)
		default:
			name = "[" + tag + "]" + sep + name
		}
	}
	if strings.Trim(name, " ._-") == "" {
		return full
	}
	name = fitName(name)
	if !folder {
		name += ".mkv"
	}
	return name
}

// maxName is how long a name may be for paths.SafeName to leave it whole,
// with ".mkv" and with the checksum, which is longer than its mark.
const maxName = 150 - len(".mkv") - len("[00000000]") + len(crcMark)

// fitName shortens a long name, but not its checksum.
func fitName(name string) string {
	tail := ""
	if at := strings.LastIndex(name, crcMark); at >= 0 {
		name, tail = name[:at], name[at:]
	}
	if r, room := []rune(name), max(maxName-len([]rune(tail)), 0); len(r) > room {
		name = strings.TrimRight(string(r[:room]), " ._-")
	}
	return name + tail
}

// Where a name has the release's group.
type groupKind int

const (
	groupNone  groupKind = iota
	groupLead            // "[Group] Show - 01"
	groupTrail           // "Show S01 (BD 1080p) [Group]"
	groupScene           // "Show.S01E01.1080p.x264-GROUP"
)

// findGroup finds the release's group in a name, brackets or dash included.
func findGroup(name string) (at, end int, kind groupKind) {
	if m := reReleaseTag.FindStringSubmatchIndex(name); m != nil {
		text, rest := name[m[2]:m[3]], name[m[1]:]
		// "[Oshi no Ko] - 01" starts with its title.
		title := strings.Contains(strings.TrimSpace(text), " ") && !hasTitle(rest)
		if isGroup(text) && !title && strings.Trim(rest, " ._-") != "" {
			return m[0], m[1], groupLead
		}
	}
	// The others only in names that tell how the video was made: brackets
	// and dashes end titles too.
	tech := reTech.FindAllStringIndex(reYear.ReplaceAllString(name, "____"), -1)
	if len(tech) == 0 {
		return 0, 0, groupNone
	}
	if m := reTrailGroup.FindStringSubmatchIndex(name); m != nil && m[2] > 0 && isGroup(name[m[2]+1:m[3]-1]) {
		return m[2], m[3], groupTrail
	}
	// Right after the codecs: "WEB-DL" and "Spider-Man" have no group.
	if m := reSceneGroup.FindStringIndex(name); m != nil && tech[len(tech)-1][1] == m[0] {
		return m[0], m[1], groupScene
	}
	return 0, 0, groupNone
}

// ReleaseGroup is who made a release, going by the name of its folder or of one
// of its files without the extension; "" when it doesn't say.
func ReleaseGroup(name string) string {
	name, _ = paths.Unnoted(name)
	name = reCRC.ReplaceAllString(strings.ReplaceAll(name, "_", " "), crcMark)
	at, end, kind := findGroup(strings.TrimSpace(name))
	if kind == groupNone {
		return ""
	}
	return strings.Trim(strings.TrimSpace(name)[at:end], "[]()- ")
}

// isGroup reports whether what is in brackets can be a group's name.
func isGroup(text string) bool {
	text = strings.TrimSpace(text)
	return text != "" && "["+text+"]" != crcMark && !reNumberTag.MatchString(text) && !reTech.MatchString(text) && !reAbout.MatchString(text)
}

// hasTitle reports whether a name has words besides those that tell the
// season, the episode and the format.
func hasTitle(name string) bool {
	for _, re := range []*regexp.Regexp{reBrackets, reSeasonMark, reTech} {
		name = re.ReplaceAllString(name, " ")
	}
	return reWord.MatchString(name)
}

// addAudioTag puts the audio tag, if any, last or right before the checksum.
func addAudioTag(name, tag, sep string) string {
	if tag == "" {
		return name
	}
	if sep == "." {
		return name + "." + tag
	}
	tag = "[" + tag + "]"
	before, after, ok := strings.Cut(name, crcMark)
	switch {
	case !ok:
		return name + sep + tag
	case strings.HasSuffix(before, sep) || before == "":
		return before + tag + sep + crcMark + after
	}
	return before + tag + crcMark + after
}

// cleanTag drops what a tag can't have in a file name, and the brackets,
// which are added.
func cleanTag(tag string) string {
	tag = strings.NewReplacer("[", "", "]", "", "/", "", "\\", "").Replace(tag)
	if tag = strings.TrimSpace(tag); tag == "" {
		return ""
	}
	return paths.SafeName(tag)
}

// rename names every job's file, and its folders, after what is in them now.
func (p *Plan) rename() {
	// A folder has as many languages as the episode in it with the most.
	languages := make(map[string]int)
	for _, j := range p.Jobs {
		if j.Err != nil {
			continue
		}
		langs := make(map[string]bool)
		for _, t := range j.tracks {
			if t.kind == transfer.MuxAudio {
				langs[t.lang] = true
			}
		}
		for _, rel := range []string{j.pair.video.rel, j.pair.video.bare} {
			for at := range rel {
				if rel[at] == '/' {
					languages[rel[:at]] = max(languages[rel[:at]], len(langs))
				}
			}
		}
		j.languages = len(langs)
	}
	taken := make(map[string]bool)
	name := func(j *Job, rel string) string {
		if j.Err == nil && len(j.tracks) > 0 {
			whole := rel
			rel = mergedRel(rel, j.pair.video.keep, p.opts.Tag, func(part string) int {
				if part == whole {
					return j.languages
				}
				return languages[part]
			})
		}
		return uniqueRel(rel, taken)
	}
	for _, j := range p.Jobs {
		j.Rel = name(j, j.pair.video.rel)
	}
	for _, j := range p.Jobs {
		if j.bare = ""; j.pair.video.bare != "" {
			j.bare = name(j, j.pair.video.bare)
		}
	}
}

// settle has the episodes of a release go on where some of them are already,
// with the note on its folder or without it. has tells whether there is an
// earlier result at a path.
func (p *Plan) settle(has func(rel string) bool) {
	items := make([]paths.PlannedItem, len(p.Jobs))
	for i, j := range p.Jobs {
		items[i] = paths.PlannedItem{RelPath: j.Rel, Plain: j.bare}
	}
	for i, it := range paths.Settled(items, has) {
		p.Jobs[i].Rel, p.Jobs[i].bare = it.RelPath, it.Plain
	}
}

// ContainerPending reports whether the upload is named after a folder whose
// name depends on what the merged files will have, which Analyze finds out.
func (p *Plan) ContainerPending() bool {
	return slices.ContainsFunc(p.Jobs, func(j *Job) bool {
		root, _, _ := strings.Cut(j.pair.video.rel, "/")
		return j.pair.video.keep == 0 && (mergedName(root, p.opts.Tag, 1, true) != root || mergedName(root, p.opts.Tag, 2, true) != root)
	})
}

// SetTag changes the tag that takes the place of the release's group.
func (p *Plan) SetTag(tag string) {
	p.opts.Tag = tag
	p.rename()
}

// seal returns name, a path, with the checksum of the finished file in place
// of its mark.
func seal(ctx context.Context, name, file string, tracker *transfer.Tracker) (string, error) {
	at := strings.LastIndex(name, crcMark)
	if at < 0 {
		return name, nil
	}
	tracker.SetActivity(i18n.T("Computing the checksum…"))
	defer tracker.ClearActivity("")
	f, err := os.Open(file)
	if err != nil {
		return "", err
	}
	defer f.Close()
	sum, buf := crc32.NewIEEE(), make([]byte, 1<<20)
	for {
		n, err := f.Read(buf)
		_, _ = sum.Write(buf[:n])
		if err == io.EOF {
			break
		}
		if err = cmp.Or(err, ctx.Err()); err != nil {
			return "", err
		}
	}
	return name[:at] + fmt.Sprintf("[%08X]", sum.Sum32()) + name[at+len(crcMark):], nil
}

// writtenAs lists the files that are there under the name dst, a path, with
// any checksum where dst has crcMark.
func writtenAs(dst string) []string {
	dir, base := filepath.Split(dst)
	if !strings.Contains(base, crcMark) {
		if _, err := os.Stat(dst); err != nil {
			return nil
		}
		return []string{dst}
	}
	var out []string
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if sealedAs(base, e.Name()) {
			out = append(out, dir+e.Name())
		}
	}
	return out
}

// sealedAs reports whether file is name with a checksum in place of crcMark,
// or name itself when it has no mark.
func sealedAs(name, file string) bool {
	before, after, ok := strings.Cut(name, crcMark)
	if !ok {
		return name == file
	}
	rest, ok := strings.CutPrefix(file, before)
	if !ok {
		return false
	}
	crc, ok := strings.CutSuffix(rest, after)
	return ok && reWrittenCRC.MatchString(crc)
}

// reMuxSuffix matches the end of the names Job.destination gives to files
// that would otherwise replace a source.
var reMuxSuffix = regexp.MustCompile(` \[mux(?: \d+)?\]\.mkv$`)

// ownOutputs finds among files, slash paths, those that an earlier merge of
// others among them wrote, by their names. They are no sources.
func ownOutputs(files []string, tag string) map[string]bool {
	unsealed := func(p string) string {
		dir, base := path.Split(p)
		if at := reCRC.FindAllStringIndex(base, -1); len(at) > 0 {
			last := at[len(at)-1]
			base = base[:last[0]] + crcMark + base[last[1]:]
		}
		return dir + base
	}
	type naming struct {
		name, tag string
		languages int
		folder    bool
	}
	known := make(map[naming]string)
	named := func(n naming) string {
		to, ok := known[n]
		if !ok {
			to = mergedName(n.name, n.tag, n.languages, n.folder)
			known[n] = to
		}
		return to
	}
	// results lists the names that merging f may give, but its own. Which of
	// the folders in its path are the release's is not known here.
	results := func(f string) map[string]bool {
		out := make(map[string]bool)
		segs := strings.Split(f, "/")
		last := len(segs) - 1
		for _, tag := range []string{tag, ""} {
			for inFolder := 1; inFolder <= 3; inFolder++ {
				dirs := slices.Clone(segs[:last])
				for i := last; i >= 0; i-- {
					if i < last {
						if dirs[i] = named(naming{segs[i], tag, inFolder, true}); dirs[i] == segs[i] {
							continue
						}
					}
					for languages := 1; languages <= inFolder; languages++ {
						out[strings.Join(append(slices.Clone(dirs), named(naming{segs[last], tag, languages, false})), "/")] = true
					}
				}
			}
		}
		delete(out, unsealed(f))
		return out
	}

	sources, from := make(map[string]map[string]bool), make(map[string][]string)
	original := make(map[string]bool) // no merge writes anything but .mkv
	for _, f := range files {
		if !transfer.IsVideoFile(f) || reMuxSuffix.MatchString(f) {
			continue
		}
		mkv := strings.TrimSuffix(f, path.Ext(f)) + ".mkv"
		self := unsealed(mkv)
		original[self] = original[self] || mkv != f
		sources[self] = results(mkv)
		for to := range sources[self] {
			from[to] = append(from[to], self)
		}
	}
	own := make(map[string]bool)
	for _, f := range files {
		name := unsealed(reMuxSuffix.ReplaceAllString(f, ".mkv"))
		own[f] = name != unsealed(f) && sources[name] != nil ||
			// Two that may each come from the other are both kept.
			slices.ContainsFunc(from[name], func(source string) bool { return original[source] || !sources[name][source] })
	}
	return own
}

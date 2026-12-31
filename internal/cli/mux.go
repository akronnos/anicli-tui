package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/backup"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/config"
	"anicli-tui/internal/crypto"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/mux"
	"anicli-tui/internal/once"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/player"
	"anicli-tui/internal/transfer"
)

func newMuxCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "mux",
		Aliases: []string{"merge"},
		Short:   i18n.T("Join video, audio and subtitles of different files in a single .mkv, without re-encoding"),
		Long: i18n.T(`Joins the video of one source with the audio and/or subtitles of others in a .mkv per
episode, copying the tracks as they are (needs FFmpeg). The sources can be anything that
anicli takes: Anitsu Cloud, World Cloud, Nyaa, AnimeTosho, .tar.enc containers
(remote:), local folders/files and rclone remotes.

Whole folders and torrents are matched by season and episode number. What has no match is
listed instead of guessed; use --dry-run to only look, and --match to match it by hand.
Repeat --audio and --subs to add up tracks of several sources in the same episode.
The delay of each episode is measured by comparing the audio of the other sources with
the video's (the Japanese one, if there is; a dub works too, by its music and effects).
Loose subtitles (.ass/.srt) have no audio: they go in without a delay, or with the given one.
--audio-delay/--subs-delay use a fixed delay instead of the measured one (0: none).
Episodes cut differently are put in step part by part: what the source has more is cut
out, and where it lacks something the video's own audio plays. Only then is its audio
encoded again (as Opus, or as FLAC if it was lossless). Where that can't be done, as with
another speed, the episode is left out: --different-cuts merges it with the delay of the
beginning.`),
	}
	cmd.AddCommand(newMuxDownloadCmd(), newMuxStreamCmd(), newMuxPresetsCmd())
	return cmd
}

const muxExamples i18n.Text = `  # video of Nyaa, dub of Anitsu and subtitles of AnimeTosho
  anicli mux %[1]s --video nyaa:1234567 --audio "Animes/Letra F/Frieren" --audio-lang por \
    --subs tosho:686871 --subs-lang por%[2]s
  # two dubs, and subtitles of two groups, the second 1.5 s later (fixed delay)
  anicli mux %[1]s --video nyaa:1234567 --audio ~/Dub/PT --audio ~/Dub/EN \
    --subs nyaa:7654321 --subs ~/Subtitles/Fansub --subs-delay 0,1500%[2]s
  # several subtitles of one source: --dry-run numbers the tracks, --subs-track picks
  anicli mux %[1]s --video nyaa:1234567 --subs nyaa:7654321 --subs-track 1,3%[2]s
  anicli mux %[1]s --video nyaa:1234567 --subs nyaa:7654321 --subs-track "por signs" --subs-track eng%[2]s
  # loose subtitles (.ass/.srt) half a second earlier, keeping the video's
  anicli mux %[1]s --video ~/Videos/Frieren --subs ~/Subtitles/Frieren --subs-delay -500 --keep-subs%[2]s
  # preset: jpn audio of the video + por of the other source, and the subtitles of both
  anicli mux %[1]s --preset dual --video nyaa:1234567 --subs nyaa:7654321%[2]s
  # an episode that the names don't match (see --dry-run)
  anicli mux %[1]s --video nyaa:1234567 --audio ~/Dub --match "E07.5 => Recap"%[2]s
  # only see which episodes match
  anicli mux %[1]s --video nyaa:1234567 --audio "remote:gdrive:Letra F/Frieren.tar.enc" --dry-run`

type cliMuxFlags struct {
	video, audio, subs    []string
	audioLangs, subsLangs []string
	audioTracks           []string
	subsTracks            []string
	audioDelay, subsDelay []int
	audioDefault          string
	subsDefault           string
	keepAudio, keepSubs   []string
	preset                string
	tag                   string
	dryRun                bool
	tempDir               string
	askPassword           bool
	passwordStdin         bool
	covers, noCovers      bool
	ost, noOST            bool
	ostFormat             ostFormatFlag
	differentCuts         bool
	matches               []string
}

// keepAll is the value of --keep-audio and --keep-subs without languages.
const keepAll = "all"

// registerTracks adds the flags a preset can hold.
func (f *cliMuxFlags) registerTracks(cmd *cobra.Command) {
	fl := cmd.Flags()
	fl.StringSliceVar(&f.audioLangs, "audio-lang", nil, i18n.T("Only audio in these languages, the first one as default (e.g. por,jpn)"))
	fl.StringSliceVar(&f.subsLangs, "subs-lang", nil, i18n.T("Only subtitles in these languages, the first one as default (e.g. por,eng)"))
	fl.StringSliceVar(&f.keepAudio, "keep-audio", nil, i18n.T("Also keep the video's own audio: all of it, or --keep-audio=jpn"))
	fl.StringSliceVar(&f.keepSubs, "keep-subs", nil, i18n.T("Also keep the video's own subtitles: all of them, or --keep-subs=por,eng"))
	fl.Lookup("keep-audio").NoOptDefVal = keepAll
	fl.Lookup("keep-subs").NoOptDefVal = keepAll
	fl.StringVar(&f.audioDefault, "audio-default", "", i18n.T("Language of the default audio, which also comes first (e.g. jpn)"))
	fl.StringVar(&f.subsDefault, "subs-default", "", i18n.T("Language of the default subtitles, which also come first (e.g. por)"))
}

func (f *cliMuxFlags) register(cmd *cobra.Command) {
	f.registerTracks(cmd)
	fl := cmd.Flags()
	fl.StringVar(&f.tag, "tag", "", i18n.T("Tag instead of the group's in the file names, e.g. --tag Me makes \"[Me] …\" (default: mux_tag; empty takes the group's away)"))
	fl.StringVar(&f.preset, "preset", "", i18n.T("Preset of tracks (see `anicli mux presets`); the other options win over it"))
	fl.StringArrayVar(&f.video, "video", nil, i18n.T("Source of the video; names the files that are made (repeatable)"))
	fl.StringArrayVar(&f.audio, "audio", nil, i18n.T("Source of the audio (repeat it to add up sources; without it, the video's audio stays)"))
	fl.StringArrayVar(&f.subs, "subs", nil, i18n.T("Source of the subtitles: videos or .ass/.srt/.vtt/.sup (repeat it to add up sources; without it, the video's stay)"))
	fl.StringArrayVar(&f.audioTracks, "audio-track", nil, i18n.T("Only these audio tracks, the first one as default: number of --dry-run or text (language, name); repeatable"))
	fl.StringArrayVar(&f.subsTracks, "subs-track", nil, i18n.T("Only these subtitles, the first one as default: number of --dry-run or text (e.g. 1,3 or \"por signs\"); repeatable"))
	fl.IntSliceVar(&f.audioDelay, "audio-delay", nil, i18n.T("Fixed delay of the audio of --audio in ms, one for all the sources or one per source (negative is earlier); without it, it is measured by the audio"))
	fl.IntSliceVar(&f.subsDelay, "subs-delay", nil, i18n.T("Fixed delay of the subtitles of --subs in ms, one for all the sources or one per source (negative is earlier); without it, it is measured by the audio"))
	fl.StringArrayVar(&f.matches, "match", nil, i18n.T("Match a video with a file of the sources by hand, as 'video => file': the episode of each (E13) or a part of its name (repeatable)"))
	fl.BoolVar(&f.differentCuts, "different-cuts", false, i18n.T("Also merge the episodes that can't be put in step all through, with the delay of the beginning"))
	fl.BoolVar(&f.dryRun, "dry-run", false, i18n.T("Only show the matches and the tracks, without merging"))
	fl.StringVar(&f.tempDir, "temp-dir", "", i18n.T("Temporary folder (default: the largest disk there is)"))
	fl.BoolVar(&f.askPassword, "ask-password", false, i18n.T("Ask for the password of the containers"))
	fl.BoolVar(&f.passwordStdin, "password-stdin", false, i18n.T("Read the password from the first line of stdin"))
	fl.BoolVar(&f.covers, "covers", true, i18n.T("Include the cover (cover.jpg) of the anime and that of each season in their folders"))
	fl.BoolVar(&f.noCovers, "no-covers", false, i18n.T("Don't include covers"))
	fl.BoolVar(&f.ost, "ost", false, i18n.T("Also download/include the anime's OST when there is one"))
	fl.BoolVar(&f.noOST, "no-ost", false, i18n.T("Don't include the OST with the anime"))
	f.ostFormat.register(cmd)
	_ = cmd.MarkFlagRequired("video")
}

// check rejects flags that would silently do nothing.
func (f *cliMuxFlags) check() error {
	if len(f.audio) == 0 && len(f.subs) == 0 {
		return i18n.Error("say where the audio (--audio) and/or subtitles (--subs) come from")
	}
	if len(f.audio) == 0 && (len(f.audioDelay) > 0 || len(f.keepAudio) > 0) {
		return i18n.Error("--audio-delay and --keep-audio are for the source of --audio, which wasn't given")
	}
	if len(f.subs) == 0 && (len(f.subsDelay) > 0 || len(f.keepSubs) > 0) {
		return i18n.Error("--subs-delay and --keep-subs are for the source of --subs, which wasn't given")
	}
	if len(f.audioTracks) > 0 && len(f.audioLangs) > 0 {
		return i18n.Error("use --audio-lang or --audio-track, not both")
	}
	if len(f.subsTracks) > 0 && len(f.subsLangs) > 0 {
		return i18n.Error("use --subs-lang or --subs-track, not both")
	}
	return nil
}

// keepFlag reads --keep-audio or --keep-subs: whether to keep the video's
// tracks, and in which languages.
func keepFlag(v []string) (keep bool, langs []string) {
	for _, l := range v {
		switch strings.ToLower(strings.TrimSpace(l)) {
		case "false", "":
			return false, nil
		case keepAll, "true":
			return true, nil
		}
		langs = append(langs, l)
	}
	return len(langs) > 0, langs
}

// applyTo changes in t what the flags given say.
func (f *cliMuxFlags) applyTo(cmd *cobra.Command, kind string, t *config.MuxTracks) {
	langs, keep, def := f.audioLangs, f.keepAudio, f.audioDefault
	if kind == "subs" {
		langs, keep, def = f.subsLangs, f.keepSubs, f.subsDefault
	}
	if cmd.Flags().Changed(kind + "-lang") {
		t.Langs = langs
	}
	if cmd.Flags().Changed("keep-" + kind) {
		t.Keep, t.KeepLangs = keepFlag(keep)
	}
	if cmd.Flags().Changed(kind + "-default") {
		t.Default = def
	}
}

// sources says where the audio and the subtitles come from and what to take:
// what the preset does, with the other flags on top.
func (f *cliMuxFlags) sources(cmd *cobra.Command, settings config.Settings) (audio, subs mux.TrackSource, err error) {
	var p config.MuxPreset
	if f.preset != "" {
		var ok bool
		if p, ok = settings.FindMuxPreset(f.preset); !ok {
			var names []string
			for _, p := range settings.AllMuxPresets() {
				names = append(names, p.Name)
			}
			return audio, subs, i18n.Errorf("there is no preset %q (there are: %s)", f.preset, strings.Join(names, ", "))
		}
		if p.SameSource && len(f.audio) == 0 {
			f.audio = f.subs
			if len(f.audioDelay) == 0 {
				f.audioDelay = f.subsDelay
			}
		} else if p.SameSource && len(f.subs) == 0 {
			f.subs = f.audio
			if len(f.subsDelay) == 0 {
				f.subsDelay = f.audioDelay
			}
		}
	}
	if err := f.check(); err != nil {
		return audio, subs, err
	}
	f.applyTo(cmd, "audio", &p.Audio)
	f.applyTo(cmd, "subs", &p.Subs)
	audio, subs = mux.PresetSources(p, f.audio, f.subs)
	// Without a source, the languages are about the video's own tracks.
	for _, own := range []struct {
		src   *mux.TrackSource
		langs []string
	}{{&audio, f.audioLangs}, {&subs, f.subsLangs}} {
		if len(own.src.Targets) == 0 && len(own.langs) > 0 {
			own.src.Langs = own.langs
		}
	}
	audio.Delays, subs.Delays = millis(f.audioDelay), millis(f.subsDelay)
	return audio, subs, nil
}

func millis(in []int) []time.Duration {
	var out []time.Duration
	for _, ms := range in {
		out = append(out, time.Duration(ms)*time.Millisecond)
	}
	return out
}

// prepare finds and pairs the sources, and prints the pairs. needPassword
// asks for the password even when no source is encrypted.
func (f *cliMuxFlags) prepare(ctx context.Context, cmd *cobra.Command, settings config.Settings, needPassword bool) (plan *mux.Plan, password string, status *statusLine, err error) {
	audio, subs, err := f.sources(cmd, settings)
	if err != nil {
		return nil, "", nil, err
	}
	targets := slices.Concat(f.video, audio.Targets, subs.Targets)
	needs := player.NeedsFor(targets)
	reenc := transfer.ReencodeOptionsFromSettings(settings)
	if dir := strings.TrimSpace(f.tempDir); dir != "" {
		reenc.TempDir = dir
	}
	res := player.ResolveOptions{
		RcloneBin:       settings.RcloneBin,
		RcloneFlags:     settings.RcloneFlags,
		NyaaBaseURL:     settings.NyaaBaseURL,
		TempDir:         reenc.TempDir,
		FallbackTempDir: reenc.FallbackTempDir,
	}
	if len(needs.Anitsu) > 0 {
		client, _, cerr := requireClientForTargets(ctx, needs.Anitsu)
		if cerr != nil {
			return nil, "", nil, cerr
		}
		res.Client = client
	}
	if needs.Password || needPassword {
		password, err = config.ResolvePassword(settings, config.PasswordOptions{
			AskInteractive: f.askPassword,
			FromStdin:      f.passwordStdin,
			PromptLabel:    i18n.T("Password of the container (.tar.enc)"),
		})
		if err != nil {
			return nil, "", nil, err
		}
		res.Password = password
	}
	covers := settings.IncludeCovers
	if cmd.Flags().Changed("covers") {
		covers = f.covers
	}
	covers = covers && !f.noCovers && !f.dryRun
	ost := settings.IncludeOST || f.ostFormat.given
	if cmd.Flags().Changed("ost") {
		ost = f.ost
	}
	ost = ost && !f.noOST
	if ost && (res.Client == nil || res.Client.IsPublicOnly()) { // it comes from Anitsu, wherever the episodes are from
		if client, _, cerr := requireClient(ctx); cerr == nil {
			res.Client = client
		}
	}
	tag := settings.MuxTag
	if cmd.Flags().Changed("tag") {
		tag = f.tag
	}

	status = newStatusLine(os.Stderr)
	defer status.Clear()
	var cat []catalog.Entry
	if covers || len(needs.Anitsu) > 0 || needs.Torrent {
		status.Set(i18n.T("Loading catalog..."))
		cat = loadCombinedCatalogForTargets(ctx, f.video, false)
	}
	plan, err = mux.Prepare(ctx, mux.Options{
		Video:         f.video,
		Audio:         audio,
		Subs:          subs,
		Resolve:       res,
		FFmpegBin:     reenc.Bin,
		Threads:       settings.Threads,
		ChunkSizeMB:   settings.ChunkSizeMB,
		RAMBufferMB:   settings.RAMBufferMB,
		Catalog:       cat,
		IncludeCovers: covers,
		IncludeOST:    ost,
		OSTFormat:     f.ostFormat.or(settings),
		Tag:           tag,
		Sync:          true,
		OnStatus:      status.Set,
		Older: func(ctx context.Context, idx *archive.ArchiveIndex, made []string) ([][]crypto.TarEntryMeta, string) {
			if cat == nil {
				cat = loadCombinedCatalogForTargets(ctx, f.video, false)
			}
			return backup.Older(ctx, idx, made, cat)
		},
	})
	if err != nil {
		return nil, "", nil, err
	}
	status.Clear()
	for _, m := range f.matches {
		if err := plan.MatchNamed(m); err != nil {
			plan.Close()
			return nil, "", nil, fmt.Errorf("--match: %w", err)
		}
	}
	printMuxPairs(os.Stdout, plan)
	if len(plan.Jobs) == 0 {
		plan.Close()
		return nil, "", nil, i18n.Error("no episode has all the sources; nothing to merge")
	}
	return plan, password, status, nil
}

// analyze reads the tracks of every pair and prints what goes in the files.
func (f *cliMuxFlags) analyze(ctx context.Context, plan *mux.Plan, status *statusLine) error {
	paired := len(plan.Jobs)
	err := plan.Analyze(ctx)
	status.Clear()
	if err != nil {
		return err
	}
	if len(plan.Jobs) != paired { // some aren't the same episode, by their audio
		printMuxPairs(os.Stdout, plan)
		if len(plan.Jobs) == 0 {
			return i18n.Error("no episode has all the sources; nothing to merge")
		}
	}
	for kind, patterns := range [][]string{f.audioTracks, f.subsTracks} {
		if len(patterns) > 0 {
			if err := plan.SelectTracks(transfer.MuxTrackKind(kind), patterns); err != nil {
				return err
			}
		}
	}
	if f.dryRun {
		printMuxChoices(os.Stdout, plan)
	}
	printMuxTracks(os.Stdout, plan)
	failed := 0
	for _, j := range plan.Jobs {
		if j.Err != nil {
			failed++
		}
	}
	if failed == len(plan.Jobs) || (failed > 0 && f.dryRun) {
		return i18n.Errorf("%d of %d episode(s) can't be merged", failed, len(plan.Jobs))
	}
	if f.differentCuts {
		return nil
	}
	var keep []*mux.Job
	var cut []int
	for i, j := range plan.Jobs {
		if j.Err == nil && j.DifferentCut() != "" {
			cut = append(cut, i+1)
		} else {
			keep = append(keep, j)
		}
	}
	if len(cut) == 0 {
		return nil
	}
	i18n.Printf("Left out, impossible to put in step (%s): --different-cuts merges them with the delay of the beginning\n", formatRanges(cut))
	if len(keep) == 0 {
		return i18n.Error("no episode to merge: none can be put in step")
	}
	if !f.dryRun {
		plan.Jobs = keep
	}
	return nil
}

func printMuxPairs(w io.Writer, plan *mux.Plan) {
	for _, warn := range plan.Warnings {
		i18n.Fprintf(w, "Warning: %s\n", warn)
	}
	pairs := plan.Pairs()
	if len(pairs) > 0 {
		i18n.Fprintf(w, "%d episode(s) to merge:\n", len(pairs))
	}
	for i, p := range pairs {
		fmt.Fprintf(w, "%3d. %s\n", i+1, strings.TrimSpace(path.Dir(p.Rel)+"/ "+p.Episode))
		i18n.Fprintf(w, "     video:     %s\n", p.Video)
		for _, a := range p.Audio {
			i18n.Fprintf(w, "     audio:     %s\n", a)
		}
		for _, s := range p.Subs {
			i18n.Fprintf(w, "     subtitles: %s\n", s)
		}
	}
	if len(plan.Unpaired) > 0 {
		i18n.Fprintf(w, "Without a match, left out (%d):\n", len(plan.Unpaired))
		for _, u := range plan.Unpaired {
			fmt.Fprintf(w, "  - %s: %s\n", u.Name, u.Reason)
		}
		if slices.ContainsFunc(plan.Unpaired, func(u mux.Unpaired) bool { return u.Video }) {
			fmt.Fprintln(w, i18n.T("--match 'video => file' matches them by hand. Of a folder with several releases, give only the folder of one."))
		}
	}
}

// printMuxChoices numbers every track the sources offer, for --audio-track
// and --subs-track.
func printMuxChoices(w io.Writer, plan *mux.Plan) {
	for _, k := range []struct {
		kind       transfer.MuxTrackKind
		name, flag string
	}{{transfer.MuxAudio, i18n.T("Audio"), "--audio-track"}, {transfer.MuxSubtitle, i18n.T("Subtitles"), "--subs-track"}} {
		groups := plan.TrackGroups(k.kind)
		if len(groups) == 0 {
			continue
		}
		i18n.Fprintf(w, "%s (* goes in, > is the default; %s picks):\n", k.name, k.flag)
		label := ""
		for i, g := range groups {
			if g.Label != label {
				label = g.Label
				fmt.Fprintf(w, "  %s\n", label)
			}
			mark := " "
			switch {
			case g.On && g.Default:
				mark = ">"
			case g.On:
				mark = "*"
			}
			fmt.Fprintf(w, "  %s %2d. %s", mark, i+1, g)
			if g.Episodes < len(plan.Jobs) {
				i18n.Fprintf(w, " (in %d of %d)", g.Episodes, len(plan.Jobs))
			}
			fmt.Fprintln(w)
		}
	}
}

// printMuxTracks lists the output tracks, once for all the episodes that
// have the same ones, then what to look out for.
func printMuxTracks(w io.Writer, plan *mux.Plan) {
	var order []string
	groups := make(map[string][]int)
	for i, j := range plan.Jobs {
		if j.Err != nil {
			continue
		}
		t := j.Tracks()
		if _, ok := groups[t]; !ok {
			order = append(order, t)
		}
		groups[t] = append(groups[t], i+1)
	}
	if len(order) > 0 {
		fmt.Fprintln(w, i18n.T("Tracks:"))
	}
	for _, t := range order {
		fmt.Fprintf(w, "  %s: %s\n", formatRanges(groups[t]), t)
	}
	order, groups = nil, make(map[string][]int)
	for i, j := range plan.Jobs {
		if s := j.Sync(); j.Err == nil && s != "" {
			if _, ok := groups[s]; !ok {
				order = append(order, s)
			}
			groups[s] = append(groups[s], i+1)
		}
	}
	if len(order) > 0 {
		fmt.Fprintln(w, i18n.T("Sync (measured by the audio):"))
	}
	for _, s := range order {
		fmt.Fprintf(w, "  %s: %s\n", formatRanges(groups[s]), s)
	}
	if len(order) > 0 {
		fmt.Fprintln(w, i18n.T("Names ([CRC32] becomes the checksum of the finished file):"))
	}
	folder := ""
	for i, j := range plan.Jobs {
		if j.Err != nil {
			continue
		}
		if dir := path.Dir(j.Rel); dir != folder {
			folder = dir
			fmt.Fprintf(w, "  %s/\n", dir)
		}
		fmt.Fprintf(w, "%3d. %s\n", i+1, path.Base(j.Rel))
	}
	for _, l := range plan.Lacks() {
		numbers := make([]int, len(l.Jobs))
		for i, at := range l.Jobs {
			numbers[i] = at + 1
		}
		if l.Everywhere() {
			i18n.Fprintf(w, "Note: %s\n", l.Tell(""))
		} else {
			i18n.Fprintf(w, "Warning: %s\n", l.Tell(formatRanges(numbers)))
		}
	}
	for i, j := range plan.Jobs {
		if j.Err != nil {
			i18n.Fprintf(w, "Error (%d): %v\n", i+1, j.Err)
			continue
		}
		for _, n := range j.Remarks() {
			i18n.Fprintf(w, "Note (%d): %s\n", i+1, n)
		}
		for _, n := range j.Notes() {
			i18n.Fprintf(w, "Warning (%d): %s\n", i+1, n)
		}
	}
}

// formatRanges writes ascending numbers compactly: "1–3, 5".
func formatRanges(nums []int) string {
	var parts []string
	for i := 0; i < len(nums); {
		k := i
		for k+1 < len(nums) && nums[k+1] == nums[k]+1 {
			k++
		}
		if k == i {
			parts = append(parts, strconv.Itoa(nums[i]))
		} else {
			parts = append(parts, fmt.Sprintf("%d–%d", nums[i], nums[k]))
		}
		i = k + 1
	}
	return strings.Join(parts, ", ")
}

func newMuxDownloadCmd() *cobra.Command {
	var (
		flags  cliMuxFlags
		outDir string
		force  bool
	)
	cmd := &cobra.Command{
		Use:     "download",
		Aliases: []string{"dl"},
		Short:   i18n.T("Merge and save locally in <folder>/<Anime>/..."),
		Example: fmt.Sprintf(i18n.T(muxExamples), "download", " -o ~/Videos"),
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			settings, err := config.Load()
			if err != nil {
				return err
			}
			if strings.TrimSpace(outDir) == "" {
				outDir = settings.DownloadDir
			}
			plan, _, status, err := flags.prepare(ctx, cmd, settings, false)
			if err != nil {
				return err
			}
			defer plan.Close()
			if err := flags.analyze(ctx, plan, status); err != nil {
				return err
			}
			opts := mux.DownloadOptions{DestDir: outDir, Force: force}
			plan.FindOST(ctx, status.Set)
			status.Clear()
			printMuxOST(plan, plan.SongsToSave(outDir))
			if err := warnOfSpace(plan.CheckDownload(transfer.RoomAt(outDir), opts)); err != nil || flags.dryRun {
				return err
			}

			renderer := NewProgressRenderer(os.Stderr)
			tracker := transfer.NewTracker("Mux", renderer.Update)
			opts.Tracker = tracker
			res, err := plan.Download(ctx, opts)
			renderer.Finish(tracker.Snapshot())
			for _, s := range res.Skipped {
				i18n.Printf("Exists already, skipped (--force does it again): %s\n", s)
			}
			for _, fail := range res.Failed {
				if !fail.Known { // else printed with the tracks
					i18n.Fprintf(os.Stderr, "Failed: %s: %v\n", fail.Name, fail.Err)
				}
			}
			if len(res.Files) > 0 {
				i18n.Printf("Merged %d episode(s) (%s) in %s\n", len(res.Files), transfer.FormatBytes(res.Bytes), outDir)
			}
			if res.OSTErr != nil && ctx.Err() == nil {
				i18n.Fprintf(os.Stderr, "Warning: not all of the OST came: %v\n", res.OSTErr)
			}
			if err != nil {
				return err
			}
			if len(res.Failed) > 0 {
				return i18n.Errorf("%d of %d episode(s) weren't merged", len(res.Failed), len(plan.Jobs))
			}
			gotReleases(os.Stdout, slices.Concat(flags.video, flags.audio, flags.subs))
			return nil
		},
	}
	flags.register(cmd)
	cmd.Flags().StringVarP(&outDir, "out", "o", "", i18n.T("Destination folder (default: the downloads folder)"))
	cmd.Flags().BoolVar(&force, "force", false, i18n.T("Do files that are merged already again (the sources are never overwritten)"))
	return cmd
}

// printOutdated tells what the merge would take the place of, in the container
// that is there. Not being able to see it is no reason to stop a dry run.
func printOutdated(ctx context.Context, plan *mux.Plan, opts transfer.StreamOptions) {
	found, err := plan.FindUploaded(ctx, opts)
	if err == nil && found == nil {
		return
	}
	var c *archive.Comparison
	if err == nil && opts.Password == "" {
		err = crypto.ErrEmptyPassword
	}
	if err == nil {
		c, err = plan.CompareUploaded(ctx, *found, opts)
	}
	if err != nil {
		i18n.Fprintf(os.Stderr, "Warning: couldn't see what the merge would take the place of: %v\n", err)
		return
	}
	old, warning := plan.Outdated(ctx, c.Index)
	if warning != "" {
		i18n.Fprintf(os.Stderr, "Warning: %s\n", warning)
	}
	i18n.Printf("Exists on the remote already: %s\n", found.RemotePath)
	for _, j := range plan.Jobs {
		for _, e := range old[j] {
			i18n.Printf("  taken out of it: %s (%s)\n", e.Path, transfer.FormatBytes(e.Size))
		}
	}
}

// muxHomes says which containers have the anime of a merge that makes a new one.
func muxHomes(ctx context.Context, plan *mux.Plan, opts transfer.StreamOptions) (out []string) {
	for _, h := range plan.FindHomes(once.With(ctx, &once.Memory{}), opts, homes(ctx)) {
		out = append(out, i18n.F("Warning: %s", homeHint(h, true)))
	}
	return out
}

// tellMuxHomes does so for a merge that isn't done yet, if it is to make a new one.
func tellMuxHomes(ctx context.Context, plan *mux.Plan, opts transfer.StreamOptions) {
	if opts.RemoteDir == "" {
		return
	}
	if found, err := plan.FindUploaded(ctx, opts); err != nil || found != nil {
		return
	}
	for _, hint := range muxHomes(ctx, plan, opts) {
		fmt.Fprintln(os.Stderr, hint)
	}
}

// printMuxOST tells what goes along of the OST, if it was asked for.
func printMuxOST(plan *mux.Plan, left []paths.PlannedItem) {
	if about := plan.AboutOST(left); about != "" {
		fmt.Println(about)
	}
}

// warnOfOST is transfer.WarnOfOST for what isn't a transfer yet.
func warnOfOST(status *statusLine) func(error) {
	return func(err error) {
		status.Clear()
		i18n.Fprintf(os.Stderr, "Warning: not all of the OST came: %v\n", err)
	}
}

// warnOfSpace prints the warning of a plan's check of the disk, if it has one.
func warnOfSpace(warning string, err error) error {
	if warning != "" {
		i18n.Fprintf(os.Stderr, "Warning: %s\n", warning)
	}
	return err
}

func newMuxStreamCmd() *cobra.Command {
	var (
		flags          cliMuxFlags
		remoteDir      string
		containerName  string
		flat           bool
		ifExists       = ifExistsFlags{merge: true}
		tempRemote     string
		driveChunkSize string
		rcloneFlags    []string
	)
	cmd := &cobra.Command{
		Use:     "stream",
		Aliases: []string{"str"},
		Short:   i18n.T("Merge and send encrypted (.tar.enc) to Google Drive with rclone"),
		Long: i18n.T(`Merges all the episodes and sends them in a single .tar.enc container. The upload has to
tell its exact size at the start, so the merge ends before it: keep temporary space for
the whole batch, or use --temp-remote to keep each finished episode on the remote and only
one at a time on the disk.
If any episode fails, nothing is sent.

If the container is there already, each merged episode takes the place of its older
version in it, and all else in there stays (--if-exists). --dry-run tells which go.`),
		Example: fmt.Sprintf(i18n.T(muxExamples), "stream", " -r gdrive:Animes"),
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			policy, err := ifExists.resolve(cmd)
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			settings, err := config.Load()
			if err != nil {
				return err
			}
			if !cmd.Flags().Changed("temp-remote") {
				tempRemote = settings.TempRemote
			}
			opts := transfer.StreamOptions{
				RemoteDir:      strings.TrimSpace(nonEmpty(remoteDir, settings.DefaultRemote)),
				RemoteChosen:   strings.TrimSpace(remoteDir) != "",
				ContainerName:  containerName,
				Flat:           flat,
				Threads:        settings.Threads,
				ChunkSizeMB:    settings.ChunkSizeMB,
				RAMBufferMB:    settings.RAMBufferMB,
				DriveChunkSize: nonEmpty(driveChunkSize, settings.DriveChunkSize),
				RcloneBin:      settings.RcloneBin,
				RcloneFlags:    slices.Concat(settings.RcloneFlags, rcloneFlags),
			}
			if opts.RemoteDir == "" && !flags.dryRun {
				return i18n.Error("no remote path was given (use --remote, or set `anicli config set default_remote gdrive:folder`)")
			}
			plan, pass, status, err := flags.prepare(ctx, cmd, settings, !flags.dryRun || flags.askPassword || flags.passwordStdin)
			if err != nil {
				return err
			}
			defer plan.Close()
			opts.Password = pass
			if containerName == "" {
				opts.Automatic = automatic(ctx, flags.video, settings)
			}
			if !flags.dryRun {
				if err := opts.Check(); err != nil {
					return err
				}
			}
			// Checked before reading the sources, unless the name depends on them.
			skip := func() (bool, error) {
				if policy != archive.IfExistsSkip || flags.dryRun {
					return false, nil
				}
				found, err := plan.FindUploaded(ctx, opts)
				if err != nil || found == nil {
					return false, err
				}
				printUpload(transfer.StreamResult{RemoteTarget: found.RemotePath, Skipped: true})
				return true, nil
			}
			pending := plan.ContainerPending()
			if !pending {
				if done, err := skip(); done || err != nil {
					return err
				}
			}
			if err := flags.analyze(ctx, plan, status); err != nil {
				return err
			}
			if pending {
				if done, err := skip(); done || err != nil {
					return err
				}
			}
			plan.FindOST(ctx, status.Set)
			status.Clear()
			printMuxOST(plan, plan.SongsToSend(nil))
			send := mux.StreamOptions{StreamOptions: opts, IfExists: policy, TempRemote: tempRemote}
			if flags.dryRun { // else Stream checks that first
				var remotes *archive.UploadRoom
				if opts.RemoteDir != "" {
					remotes = plan.AskRoom(ctx, nil, send, func(ctx context.Context, remote string) (archive.Space, error) {
						return archive.RemoteSpace(ctx, remote, opts.RcloneBin, opts.RcloneFlags)
					})
				}
				tellMuxHomes(ctx, plan, opts)
				if policy == archive.IfExistsUpgrade && opts.RemoteDir != "" {
					opts.Password = nonEmpty(pass, nonEmpty(os.Getenv(config.EnvPasswordVar), settings.DefaultPassword))
					printOutdated(ctx, plan, opts)
				}
				return warnOfSpace(plan.CheckSpace(transfer.RoomAt(plan.TempDir()), tempRemote, nil, remotes))
			}

			renderer := NewProgressRenderer(os.Stderr)
			tracker := transfer.NewTracker(nonEmpty(containerName, "Mux"), renderer.Update)
			send.Tracker = tracker
			send.OnNew = func(paths.Plan, transfer.StreamOptions) {
				for _, hint := range muxHomes(ctx, plan, opts) {
					renderer.Say(hint)
				}
			}
			res, err := plan.Stream(ctx, send)
			renderer.Finish(tracker.Snapshot())
			if err != nil {
				return err
			}
			printUpload(res)
			tellLeftovers(ctx, os.Stdout, os.Stderr, settings, send.Password, plan.Replaced())
			gotReleases(os.Stdout, slices.Concat(flags.video, flags.audio, flags.subs))
			return nil
		},
	}
	flags.register(cmd)
	fl := cmd.Flags()
	fl.StringVarP(&remoteDir, "remote", "r", "", i18n.T("rclone destination (e.g. gdrive:Animes)"))
	fl.StringVarP(&containerName, "container", "n", "", i18n.T("Container name (default: the anime's folder)"))
	fl.BoolVar(&flat, "flat", false, i18n.T("Send without making Anitsu's subfolder (0-9 / Letra X)"))
	ifExists.register(cmd)
	fl.StringVar(&tempRemote, "temp-remote", "", i18n.T("rclone remote for the finished episodes until the upload (e.g. gdrive:.anicli-tmp)"))
	fl.StringVar(&driveChunkSize, "drive-chunk-size", "", i18n.T("Size of rclone's Google Drive chunk"))
	fl.StringArrayVar(&rcloneFlags, "rclone-flag", nil, i18n.T("Extra flag given to rclone (repeatable)"))
	return cmd
}

func newMuxPresetsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "presets",
		Aliases: []string{"preset"},
		Short:   i18n.T("List, save and remove presets of tracks"),
		Long:    i18n.T("A preset keeps which tracks to take from each source, not the sources. Use it with\n--preset, or in window M of the TUI, which remembers the last one used."),
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			settings, err := config.Load()
			if err != nil {
				return err
			}
			for _, p := range settings.AllMuxPresets() {
				mark := " "
				if strings.EqualFold(p.Name, settings.MuxPreset) {
					mark = "*"
				}
				fmt.Fprintf(cmd.OutOrStdout(), "%s %s\n    %s\n", mark, p.Name, mux.DescribePreset(p))
			}
			return nil
		},
	}
	cmd.AddCommand(newMuxPresetsSaveCmd(), newMuxPresetsRemoveCmd())
	return cmd
}

func newMuxPresetsSaveCmd() *cobra.Command {
	var (
		flags cliMuxFlags
		same  bool
	)
	cmd := &cobra.Command{
		Use:   i18n.T("save <name>"),
		Short: i18n.T("Save a preset (options that aren't given stay as they were)"),
		Example: i18n.T(`  # jpn audio of the video + eng of the other source, subtitles only of the other source
  anicli mux presets save dual-eng --same-source --audio-lang eng --keep-audio=jpn --audio-default jpn --subs-default eng
  # only change the default audio of the one that comes with the program
  anicli mux presets save dual --audio-default por`),
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := strings.TrimSpace(args[0])
			if name == "" {
				return i18n.Error("give the name of the preset")
			}
			settings, err := config.Load()
			if err != nil {
				return err
			}
			p, ok := settings.FindMuxPreset(name)
			if !ok {
				p.Name = name
			}
			if cmd.Flags().Changed("same-source") {
				p.SameSource = same
			}
			flags.applyTo(cmd, "audio", &p.Audio)
			flags.applyTo(cmd, "subs", &p.Subs)
			settings.SetMuxPreset(p)
			if err := config.Save(settings); err != nil {
				return err
			}
			i18n.Fprintf(cmd.OutOrStdout(), "Preset %q saved. %s\n", p.Name, mux.DescribePreset(p))
			return nil
		},
	}
	flags.registerTracks(cmd)
	cmd.Flags().BoolVar(&same, "same-source", false, i18n.T("A single source for audio and subtitles"))
	return cmd
}

func newMuxPresetsRemoveCmd() *cobra.Command {
	return &cobra.Command{
		Use:     i18n.T("rm <name>"),
		Aliases: []string{"remove", "delete"},
		Short:   i18n.T("Remove a saved preset (the one that comes with the program goes back to its original)"),
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			settings, err := config.Load()
			if err != nil {
				return err
			}
			if !settings.DeleteMuxPreset(args[0]) {
				return i18n.Errorf("there is no saved preset called %q", args[0])
			}
			if _, ok := settings.FindMuxPreset(args[0]); ok {
				i18n.Fprintf(cmd.OutOrStdout(), "Preset %q is back to its original.\n", args[0])
			} else {
				i18n.Fprintf(cmd.OutOrStdout(), "Preset %q removed.\n", args[0])
				if strings.EqualFold(settings.MuxPreset, strings.TrimSpace(args[0])) {
					settings.MuxPreset = ""
				}
			}
			return config.Save(settings)
		},
	}
}

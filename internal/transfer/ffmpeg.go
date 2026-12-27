package transfer

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"anicli-tui/internal/childproc"
	"anicli-tui/internal/config"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/inspect"
	"anicli-tui/internal/paths"
)

// ReencodeOptions configures optional FFmpeg video transcoding applied during
// download, stream, or local upload.
type ReencodeOptions struct {
	Enabled              bool
	ForceSameCodec       bool     // when true (--force-reencode), never skip any video codec, and keep re-encodes that are no smaller
	DisableSkipSameCodec bool     // when true, do not automatically skip videos already matching VideoCodec
	SkipCodecs           []string // extra codec families/names to skip (e.g. "AV1", "AV2", "H.266")
	TempDir              string   // optional explicit scratch directory override
	FallbackTempDir      string   // optional disk-backed fallback (e.g., <download_dir>/.tmp)
	TempRemote           string   // optional rclone scratch remote path to offload batch encodes
	HTTPInput            bool     // read remote/archive/torrent inputs directly via loopback HTTP Range
	Bin                  string   // default "ffmpeg"
	VideoCodec           string   // default "libx265"
	CRF                  int      // default 24 (ignored if < 0 or copy)
	Preset               string   // default "medium"
	Threads              int      // 0 = auto (leave CPU/RAM headroom for UI smoothness)
	AudioCodec           string   // default "copy"
	ExtraArgs            []string // optional custom flags appended before destination path

	// Shrink, if set, takes in how large each video comes out.
	Shrink *Shrink `json:"-"`

	// input is what the probe behind a ReencodeDecision found out about the
	// input; ReencodeFile probes for it otherwise.
	input inputFacts
	// look, if set, is told now and then how large the output is, with share of
	// a video of so many bytes done. It may end the re-encode.
	look func(of, size int64, share float64) error
}

// inputFacts is what probing a re-encode's input with ffprobe found out.
type inputFacts struct {
	known       bool                  // a probe of the input filled these in
	durationSec float64               // how long it plays; 0 when unknown
	sizeBytes   int64                 // how big it is; 0 when unknown
	subCodecs   []string              // each subtitle stream's codec as inspect names it, in stream order
	audio       []inspect.AudioStream // its audio tracks, in stream order
}

// inputFactsFromProbe keeps what ReencodeFile needs from a probe's result.
// A probe finds at least one stream, so an empty info (callers pass one when
// they skipped probing) counts as unknown.
func inputFactsFromProbe(info inspect.VideoInfo, err error) inputFacts {
	if err != nil || len(info.Video)+len(info.Audio)+len(info.Subtitles) == 0 {
		return inputFacts{}
	}
	f := inputFacts{known: true, durationSec: info.DurationSec, sizeBytes: info.FileSize}
	for _, sub := range info.Subtitles {
		f.subCodecs = append(f.subCodecs, sub.Codec)
	}
	f.audio = append([]inspect.AudioStream(nil), info.Audio...)
	return f
}

// httpInputReconnectDelayMax caps, in seconds, how long ffmpeg waits between
// attempts to resume an HTTP input whose reply broke off. ffmpeg waits 0, 1,
// 3 and 7 s, then gives up once the next wait would pass the cap: about 11 s
// for each read that fails, and the demuxer tries a few reads before it
// stops. That rides out a reset or a short hiccup. Past it the callers fall
// back to downloading the file, which has its own retries. Tests lower it.
var httpInputReconnectDelayMax = 7

// ReencodeOptionsFromSettings constructs normalized ReencodeOptions from saved Settings.
func ReencodeOptionsFromSettings(s config.Settings) ReencodeOptions {
	s = s.Clamped()
	var fallbackTmp string
	if strings.TrimSpace(s.DownloadDir) != "" {
		fallbackTmp = filepath.Join(s.DownloadDir, ".tmp")
	}
	return ReencodeOptions{
		Enabled:              s.FFmpegReencode,
		ForceSameCodec:       false,
		DisableSkipSameCodec: !s.FFmpegSkipSameCodec,
		SkipCodecs:           append([]string(nil), s.FFmpegSkipCodecs...),
		TempDir:              s.TempDir,
		FallbackTempDir:      fallbackTmp,
		TempRemote:           s.TempRemote,
		HTTPInput:            s.FFmpegHTTPInput,
		Bin:                  s.FFmpegBin,
		VideoCodec:           s.FFmpegCodec,
		CRF:                  s.FFmpegCRF,
		Preset:               s.FFmpegPreset,
		Threads:              s.FFmpegThreads,
		AudioCodec:           s.FFmpegAudio,
		ExtraArgs:            strings.Fields(s.FFmpegExtraArgs),
	}
}

// CreateReencodeTempDir creates a scratch directory for large FFmpeg media
// staging, strongly preferring real disk-backed directories (e.g., cache dir,
// download dir, or data dir) with the largest free space instead of a small
// RAM-backed /tmp tmpfs mount.
func CreateReencodeTempDir(opts ReencodeOptions, prefix string) (dir string, avail uint64, err error) {
	return createReencodeTempDirWithRanker(opts, prefix, fsSpaceInfo)
}

type tempDirCandidate struct {
	path    string
	avail   uint64
	isTmpfs bool
	hasStat bool
	order   int
}

func createReencodeTempDirWithRanker(
	opts ReencodeOptions,
	prefix string,
	spaceFn func(string) (uint64, bool, bool),
) (string, uint64, error) {
	tryDir := func(parent string) (string, uint64, error) {
		if err := os.MkdirAll(parent, 0o700); err != nil {
			return "", 0, err
		}
		d, err := os.MkdirTemp(parent, prefix)
		if err != nil {
			return "", 0, err
		}
		avail, _, ok := spaceFn(d)
		if !ok {
			avail = 0
		}
		return d, avail, nil
	}

	lastErr := i18n.Error("no writable temporary directory found")
	for _, parent := range reencodeTempParents(opts, spaceFn) {
		d, av, err := tryDir(parent)
		if err == nil {
			return d, av, nil
		}
		lastErr = err
	}
	return "", 0, lastErr
}

// ReencodeTempParent is where CreateReencodeTempDir is to make its folder.
func ReencodeTempParent(opts ReencodeOptions) string {
	return reencodeTempParents(opts, fsSpaceInfo)[0]
}

// reencodeTempParents is where that folder may go, the best place first.
func reencodeTempParents(opts ReencodeOptions, spaceFn func(string) (uint64, bool, bool)) []string {
	// Respect explicit user overrides first.
	var parents []string
	for _, p := range []string{
		strings.TrimSpace(os.Getenv("ANICLI_TMP_DIR")),
		strings.TrimSpace(opts.TempDir),
	} {
		if p != "" {
			parents = append(parents, p)
		}
	}

	rawCands := []string{
		filepath.Join(config.CacheDir(), "tmp"),
		strings.TrimSpace(opts.FallbackTempDir),
		filepath.Join(config.DataDir(), "tmp"),
		filepath.Join(config.DefaultDownloadDir(), ".tmp"),
		os.TempDir(),
	}
	seen := make(map[string]struct{}, len(rawCands))
	cands := make([]tempDirCandidate, 0, len(rawCands))
	for i, raw := range rawCands {
		if raw == "" {
			continue
		}
		clean := filepath.Clean(raw)
		if _, dup := seen[clean]; dup {
			continue
		}
		seen[clean] = struct{}{}
		av, isTmpfs, ok := spaceFn(clean)
		cands = append(cands, tempDirCandidate{
			path:    clean,
			avail:   av,
			isTmpfs: isTmpfs,
			hasStat: ok,
			order:   i,
		})
	}

	sort.SliceStable(cands, func(i, j int) bool {
		a, b := cands[i], cands[j]
		if a.hasStat && b.hasStat {
			// Avoid tmpfs when a non-tmpfs disk candidate exists, unless tmpfs has >4x more space and disk < 1 GiB.
			if a.isTmpfs != b.isTmpfs {
				if !a.isTmpfs && (a.avail >= 1<<30 || b.avail <= a.avail*4) {
					return true
				}
				if !b.isTmpfs && (b.avail >= 1<<30 || a.avail <= b.avail*4) {
					return false
				}
			}
			if a.avail != b.avail {
				return a.avail > b.avail
			}
		} else if a.hasStat != b.hasStat {
			return a.hasStat
		}
		return a.order < b.order
	})

	for _, c := range cands {
		parents = append(parents, c.path)
	}
	return parents
}

func (o ReencodeOptions) withDefaults() ReencodeOptions {
	out := o
	if strings.TrimSpace(out.Bin) == "" {
		out.Bin = "ffmpeg"
	}
	if strings.TrimSpace(out.VideoCodec) == "" {
		out.VideoCodec = "libx265"
	}
	if strings.TrimSpace(out.Preset) == "" {
		out.Preset = "medium"
	}
	if strings.TrimSpace(out.AudioCodec) == "" {
		out.AudioCodec = "copy"
	}
	return out
}

// ResolveFFmpeg verifies that the configured ffmpeg binary exists in PATH.
func ResolveFFmpeg(bin string) (string, error) {
	if strings.TrimSpace(bin) == "" {
		bin = "ffmpeg"
	}
	resolved, err := exec.LookPath(bin)
	if err != nil {
		return "", i18n.Errorf("`%s` wasn't found in PATH: install ffmpeg to re-encode", bin)
	}
	return resolved, nil
}

// TargetCodecFamily returns the canonical target video codec family (e.g.
// "HEVC", "H.264", "AV1") for o.VideoCodec, or "" when copy/unset.
func (o ReencodeOptions) TargetCodecFamily() string {
	vc := strings.TrimSpace(o.withDefaults().VideoCodec)
	if vc == "" || strings.EqualFold(vc, "copy") {
		return ""
	}
	return inspect.NormalizeVideoCodec(vc)
}

// TargetCodecLabel returns a human-readable codec name for UI/status logs.
func (o ReencodeOptions) TargetCodecLabel() string {
	if fam := o.TargetCodecFamily(); fam != "" {
		return fam
	}
	return o.withDefaults().VideoCodec
}

// SkippedCodecFamilies returns the deduplicated canonical video codec families
// that should skip video transcoding under o, or nil if skipping is disabled.
func (o ReencodeOptions) SkippedCodecFamilies() []string {
	norm := o.withDefaults()
	if o.ForceSameCodec || strings.EqualFold(norm.VideoCodec, "copy") {
		return nil
	}
	var inputs []string
	if !o.DisableSkipSameCodec {
		if target := norm.TargetCodecFamily(); target != "" {
			inputs = append(inputs, target)
		}
	}
	inputs = append(inputs, o.SkipCodecs...)
	return config.ParseSkipCodecs(inputs...)
}

// HasSkipRules reports whether probing a video for codec skipping can skip
// re-encoding.
func (o ReencodeOptions) HasSkipRules() bool {
	return o.Enabled && len(o.SkippedCodecFamilies()) > 0
}

// FormatSkippedCodecsSummary formats detected skipped codecs (or configured skip
// families as fallback) for progress/status messages.
func FormatSkippedCodecsSummary(detected []string, opts ReencodeOptions) string {
	if fams := config.ParseSkipCodecs(detected...); len(fams) > 0 {
		return strings.Join(fams, "/")
	}
	if fams := opts.SkippedCodecFamilies(); len(fams) > 0 {
		return strings.Join(fams, "/")
	}
	return opts.TargetCodecLabel()
}

// NeedsVideoReencode reports whether the video stream(s) in info require
// transcoding. Returns false when every video stream matches an active skip
// rule (target codec unless DisableSkipSameCodec, or any entry in SkipCodecs).
func NeedsVideoReencode(info inspect.VideoInfo, opts ReencodeOptions) bool {
	if !opts.Enabled {
		return false
	}
	norm := opts.withDefaults()
	if strings.EqualFold(norm.VideoCodec, "copy") {
		return false
	}
	if opts.ForceSameCodec {
		return true
	}
	skipList := norm.SkippedCodecFamilies()
	if len(skipList) == 0 || len(info.Video) == 0 {
		return true
	}
	skipSet := make(map[string]bool, len(skipList))
	for _, fam := range skipList {
		skipSet[fam] = true
	}
	for _, v := range info.Video {
		if !skipSet[inspect.NormalizeVideoCodec(v.Codec)] {
			return true
		}
	}
	return false
}

// ReencodeDecision captures whether FFmpeg work can be skipped for a file
// (already in a skipped codec) or how it should run.
type ReencodeDecision struct {
	SkipAll       bool
	DetectedCodec string
	EffectiveOpts ReencodeOptions
}

// DecideReencodeFromInfo decides whether to skip FFmpeg, copy video while
// transcoding audio, or run full video+audio transcoding based on probed metadata.
func DecideReencodeFromInfo(info inspect.VideoInfo, probeErr error, opts ReencodeOptions) ReencodeDecision {
	if !opts.Enabled {
		return ReencodeDecision{SkipAll: true}
	}
	norm := opts.withDefaults()
	// Hand what the probe found to ReencodeFile, which then needs no probe of
	// its own.
	norm.input = inputFactsFromProbe(info, probeErr)
	if opts.ForceSameCodec {
		return ReencodeDecision{EffectiveOpts: norm}
	}
	var detected string
	if probeErr == nil && len(info.Video) > 0 {
		detected = info.Video[0].Codec
		isCopyVideo := strings.EqualFold(norm.VideoCodec, "copy")
		if !isCopyVideo && !NeedsVideoReencode(info, norm) {
			// Nothing to do either when every audio track would be copied
			// as it is: the file stays as it came.
			if strings.EqualFold(norm.AudioCodec, "copy") || keepsEveryAudioTrack(info.Audio, norm) {
				return ReencodeDecision{
					SkipAll:       true,
					DetectedCodec: detected,
				}
			}
			eff := norm
			eff.VideoCodec = "copy"
			return ReencodeDecision{
				DetectedCodec: detected,
				EffectiveOpts: eff,
			}
		}
	}
	return ReencodeDecision{
		DetectedCodec: detected,
		EffectiveOpts: norm,
	}
}

// DecideLocalReencode probes a local media file and returns the re-encode decision.
func DecideLocalReencode(ctx context.Context, filePath string, opts ReencodeOptions) ReencodeDecision {
	if !opts.HasSkipRules() {
		return DecideReencodeFromInfo(inspect.VideoInfo{}, nil, opts)
	}
	info, err := inspect.InspectLocalWithFFprobe(ctx, filePath, siblingFFprobe(opts.Bin))
	return DecideReencodeFromInfo(info, err, opts)
}

func siblingFFprobe(ffmpegBin string) string {
	return ResolveFFprobe(ffmpegBin)
}

// ResolveFFprobe resolves ffprobe as a sibling of ffmpegBin when ffmpegBin is an
// explicit path, or returns "" so callers fall back to PATH lookup.
func ResolveFFprobe(ffmpegBin string) string {
	b := strings.TrimSpace(ffmpegBin)
	if b == "" || b == "ffmpeg" {
		return ""
	}
	resolved := b
	if !strings.ContainsRune(b, filepath.Separator) && !strings.Contains(b, "/") {
		if lp, err := exec.LookPath(b); err == nil {
			resolved = lp
		}
	}
	dir := filepath.Dir(resolved)
	for _, name := range []string{"ffprobe", "ffprobe.exe"} {
		cand := filepath.Join(dir, name)
		if info, err := os.Stat(cand); err == nil && !info.IsDir() {
			return cand
		}
	}
	return ""
}

// IsVideoFile reports whether p has a recognized video container extension.
func IsVideoFile(p string) bool {
	ext := strings.ToLower(path.Ext(strings.ReplaceAll(strings.TrimSpace(p), "\\", "/")))
	switch ext {
	case ".mkv", ".mp4", ".m4v", ".avi", ".webm", ".mov", ".ts", ".m2ts", ".mpg", ".mpeg", ".flv", ".wmv", ".ogm":
		return true
	default:
		return false
	}
}

// ReencodeOutputRelPath returns the relative path after transcoding a video
// into Matroska (.mkv), leaving non-video paths untouched.
func ReencodeOutputRelPath(relPath string) string {
	if !IsVideoFile(relPath) {
		return relPath
	}
	ext := path.Ext(relPath)
	if strings.EqualFold(ext, ".mkv") {
		return relPath
	}
	return strings.TrimSuffix(relPath, ext) + ".mkv"
}

// ReencodeOutputLocalPath returns the target local file path after transcoding
// a video into Matroska (.mkv).
func ReencodeOutputLocalPath(destPath string) string {
	if !IsVideoFile(destPath) {
		return destPath
	}
	ext := filepath.Ext(destPath)
	if strings.EqualFold(ext, ".mkv") {
		return destPath
	}
	return strings.TrimSuffix(destPath, ext) + ".mkv"
}

// ReencodeFile transcodes srcPath into dstPath (as Matroska .mkv preserving all
// video, audio, subtitle, and font attachment streams) and reports progress to tracker.
//
// A re-encode is lossy, so one that does not make the file meaningfully
// smaller only makes the video worse: sources already encoded at a low
// bitrate can even come out larger. Unless opts.ForceSameCodec is set,
// dstPath then gets the source's video stream copied as it is instead,
// with audio and subtitles handled as configured.
func ReencodeFile(
	ctx context.Context,
	srcPath, dstPath string,
	opts ReencodeOptions,
	tracker *Tracker,
	label string,
) error {
	opts = opts.withDefaults()
	ffmpegBin, err := ResolveFFmpeg(opts.Bin)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dstPath), 0o755); err != nil {
		return err
	}

	// The input's duration gives the progress its percentage and tells a
	// finished encode from one whose input broke off; its subtitle codecs say
	// which subtitles Matroska needs converted, and its size whether the
	// re-encode paid off. The decision's probe usually found them already.
	if !opts.input.known {
		opts.input = probeInput(ctx, srcPath, opts.Bin)
	}
	run := ffmpegRun{
		bin:         ffmpegBin,
		src:         srcPath,
		durationSec: opts.input.durationSec,
		tracker:     tracker,
		label:       paths.SafeName(path.Base(strings.ReplaceAll(label, "\\", "/"))),
	}
	if run.label == "" {
		run.label = filepath.Base(srcPath)
	}
	of := sourceSize(srcPath, opts.input)
	var (
		size  int64
		share float64
	)
	run.look = func(s int64, sh float64) error {
		size, share = s, sh
		if opts.look == nil {
			return nil
		}
		return opts.look(of, size, share)
	}
	if err := run.reencode(ctx, dstPath, opts); err != nil {
		if errors.Is(err, syscall.ENOSPC) && share >= guessFrom {
			opts.Shrink.Add(int64(share*float64(of)), size) // the next one needn't come this far
		}
		return err
	}
	if st, err := os.Stat(dstPath); err == nil {
		opts.Shrink.Add(of, st.Size())
		tracker.reencoded(of, st.Size())
	}
	return nil
}

func (r ffmpegRun) reencode(ctx context.Context, dstPath string, opts ReencodeOptions) error {
	if err := r.run(ctx, buildFFmpegArgs(r.src, dstPath, opts), dstPath, "ffmpeg"); err != nil {
		return err
	}
	r.look = nil // how large a second pass gets says nothing of the others
	switch {
	case opts.ForceSameCodec:
		return nil
	case strings.EqualFold(strings.TrimSpace(opts.VideoCodec), "copy"):
		return r.keepSourceAudioUnlessSmaller(ctx, dstPath, opts)
	}
	return r.keepSourceVideoUnlessSmaller(ctx, dstPath, opts)
}

// reencodeMinSavingPct is how much smaller than its source, in percent, a
// re-encode must come out to be kept. Saving less is not worth a generation
// of quality loss.
const reencodeMinSavingPct = 5

// reencodeSavesEnough reports whether a re-encode of outSize bytes from a
// source of srcSize bytes saves enough to keep. With either size unknown it
// keeps the re-encode, as before this check existed.
func reencodeSavesEnough(srcSize, outSize int64) bool {
	if srcSize <= 0 || outSize <= 0 {
		return true
	}
	return outSize*100 <= srcSize*(100-reencodeMinSavingPct)
}

// sourceSize returns the size of a re-encode's input: a local file's from
// the disk, an HTTP input's from the probe. 0 when unknown.
func sourceSize(src string, in inputFacts) int64 {
	if isHTTPInput(src) {
		return in.sizeBytes
	}
	if st, err := os.Stat(src); err == nil {
		return st.Size()
	}
	return in.sizeBytes
}

// keepSourceVideoUnlessSmaller replaces the re-encode at dstPath with a
// copy of the source whose video stream is copied as it is, when the
// re-encode saved too little. If that copy fails (a source gone or a full
// disk) the re-encode stays: it is a valid video, only a larger one.
func (r ffmpegRun) keepSourceVideoUnlessSmaller(ctx context.Context, dstPath string, opts ReencodeOptions) error {
	srcSize := sourceSize(r.src, opts.input)
	var outSize int64
	if st, err := os.Stat(dstPath); err == nil {
		outSize = st.Size()
	}
	if reencodeSavesEnough(srcSize, outSize) {
		return nil
	}
	copyOpts := opts
	copyOpts.VideoCodec = "copy"
	copyOpts.ExtraArgs = withoutFilters(opts.ExtraArgs, false)
	tmp := dstPath + ".copy"
	err := r.run(ctx, buildFFmpegArgs(r.src, tmp, copyOpts), tmp, i18n.T("ffmpeg (copy)"))
	if err == nil {
		// With audio converted too, the source's size says little about
		// what the video alone saved: converting the audio may have grown
		// or shrunk the file by itself. The copy carries the same audio, so
		// it settles which to keep.
		if st, serr := os.Stat(tmp); serr == nil && reencodeSavesEnough(st.Size(), outSize) {
			_ = os.Remove(tmp)
			return nil
		}
		err = os.Rename(tmp, dstPath)
	}
	if err != nil {
		_ = os.Remove(tmp)
		if ctx.Err() != nil {
			// Stopped: like any stopped encode, this one is not done.
			_ = os.Remove(dstPath)
			return ctx.Err()
		}
		r.notify(i18n.F("ffmpeg: re-encoding %s didn't make it smaller (%s → %s), but copying the original video failed; the re-encode was kept (%v)",
			r.label, FormatBytes(srcSize), FormatBytes(outSize), err))
		return nil
	}
	r.notify(i18n.F("ffmpeg: re-encoding %s didn't make it smaller (%s → %s); the original video was kept",
		r.label, FormatBytes(srcSize), FormatBytes(outSize)))
	return nil
}

// keepSourceAudioUnlessSmaller handles a run that copied the video and
// converted audio: when that left the file no smaller than its source, the
// conversion only cost quality (lossy tracks whose bitrate the probe could
// not tell), and dstPath gets the source's streams copied as they are. Audio
// is a small part of a file, so any saving counts here.
func (r ffmpegRun) keepSourceAudioUnlessSmaller(ctx context.Context, dstPath string, opts ReencodeOptions) error {
	if strings.EqualFold(strings.TrimSpace(opts.AudioCodec), "copy") {
		return nil
	}
	srcSize := sourceSize(r.src, opts.input)
	var outSize int64
	if st, err := os.Stat(dstPath); err == nil {
		outSize = st.Size()
	}
	if srcSize <= 0 || outSize <= 0 || outSize < srcSize {
		return nil
	}
	copyOpts := opts
	copyOpts.AudioCodec = "copy"
	copyOpts.ExtraArgs = withoutFilters(opts.ExtraArgs, true)
	tmp := dstPath + ".copy"
	err := r.run(ctx, buildFFmpegArgs(r.src, tmp, copyOpts), tmp, i18n.T("ffmpeg (copy)"))
	if err == nil {
		err = os.Rename(tmp, dstPath)
	}
	if err != nil {
		_ = os.Remove(tmp)
		if ctx.Err() != nil {
			_ = os.Remove(dstPath)
			return ctx.Err()
		}
		r.notify(i18n.F("ffmpeg: converting the audio of %s didn't make it smaller (%s → %s), but copying the original failed; the conversion was kept (%v)",
			r.label, FormatBytes(srcSize), FormatBytes(outSize), err))
		return nil
	}
	r.notify(i18n.F("ffmpeg: converting the audio of %s didn't make it smaller (%s → %s); the original audio was kept",
		r.label, FormatBytes(srcSize), FormatBytes(outSize)))
	return nil
}

// withoutFilters drops the video filter options (and their values) from
// ffmpeg arguments, and the audio ones too when audio is true: ffmpeg
// refuses to filter a stream it copies.
func withoutFilters(args []string, audio bool) []string {
	var out []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if isVideoFilterFlag(a) || (audio && isAudioFilterFlag(a)) {
			i++ // its value
			continue
		}
		out = append(out, a)
	}
	return out
}

func isVideoFilterFlag(a string) bool {
	return a == "-vf" || a == "-filter_complex" || a == "-lavfi" ||
		strings.HasPrefix(a, "-vf:") || strings.HasPrefix(a, "-filter:v") || strings.HasPrefix(a, "-filter:V")
}

func isAudioFilterFlag(a string) bool {
	return a == "-af" || a == "-filter_complex" || a == "-lavfi" ||
		strings.HasPrefix(a, "-af:") || strings.HasPrefix(a, "-filter:a")
}

// keepsEveryAudioTrack reports whether every track in tracks would be
// copied as it is (true for none).
func keepsEveryAudioTrack(tracks []inspect.AudioStream, opts ReencodeOptions) bool {
	if hasAudioFilter(opts.ExtraArgs) {
		return len(tracks) == 0
	}
	for _, a := range tracks {
		if !keepAudioTrack(a, opts) {
			return false
		}
	}
	return true
}

// keepAudioTrack reports whether converting audio track a to
// opts.AudioCodec would only make it worse, so it is copied as it is
// instead: it is in that codec already (unless same-codec skipping is off),
// or it is lossy and the target is lossless, or it is lossy and converting
// would not save reencodeMinSavingPct of its bitrate. --force-reencode
// converts every track.
func keepAudioTrack(a inspect.AudioStream, opts ReencodeOptions) bool {
	if opts.ForceSameCodec {
		return false
	}
	src := inspect.NormalizeAudioCodec(a.Codec)
	if src == "" {
		return false
	}
	target := audioEncoderFamily(opts.AudioCodec)
	if src == target && !opts.DisableSkipSameCodec {
		return true
	}
	if losslessAudio(src) {
		return false
	}
	if losslessAudio(target) {
		return true
	}
	if a.BitrateBPS > 0 {
		if t := targetAudioBitrate(opts, a.Channels); t > 0 && !reencodeSavesEnough(a.BitrateBPS, t) {
			return true
		}
	}
	return false
}

// audioEncoderFamily names the codec an FFmpeg audio encoder writes, as
// inspect names a track's codec.
func audioEncoderFamily(enc string) string {
	enc = strings.ToLower(strings.TrimSpace(enc))
	if enc == "dca" {
		return "DTS"
	}
	return inspect.NormalizeAudioCodec(enc)
}

// losslessAudio reports whether codec (as inspect names it) is lossless.
func losslessAudio(codec string) bool {
	switch codec {
	case "FLAC", "TrueHD", "DTS-HD MA", "PCM", "ALAC", "WAVPACK", "TTA", "APE", "MLP":
		return true
	}
	return false
}

// Default bitrates, in kb/s, that ffmpeg n9.1's encoders pick for 1 to 8
// channels when given none (measured): aac spends 128k per channel pair,
// 69k per single channel and 16k on LFE; libopus 64k per Opus stream plus
// 32k per coupled pair; ac3 and eac3 stop at 448k (5.1 at most).
var defaultAudioKbps = map[string][8]int64{
	"aac":       {69, 128, 197, 256, 325, 341, 410, 469},
	"libopus":   {64, 96, 160, 192, 256, 320, 384, 416},
	"ac3":       {96, 192, 320, 384, 448, 448, 448, 448},
	"ac3_fixed": {96, 192, 320, 384, 448, 448, 448, 448},
	"eac3":      {96, 192, 320, 384, 448, 448, 448, 448},
}

// targetAudioBitrate returns, in bits per second, the bitrate opts would
// convert a track of channels channels to: the extra arguments' -b:a, or
// else the encoder's default. 0 when unknown (a quality-based mode, a
// per-track bitrate, or an encoder whose default is not known).
func targetAudioBitrate(opts ReencodeOptions, channels int) int64 {
	for i, a := range opts.ExtraArgs {
		switch {
		case a == "-b:a" || a == "-ab":
			if i+1 < len(opts.ExtraArgs) {
				return parseFFmpegBitrate(opts.ExtraArgs[i+1])
			}
			return 0
		case strings.HasPrefix(a, "-b:a:") || a == "-q:a" || a == "-qscale:a" || a == "-aq" || a == "-vbr":
			return 0
		}
	}
	kbps, ok := defaultAudioKbps[strings.ToLower(strings.TrimSpace(opts.AudioCodec))]
	if !ok || channels < 1 || channels > len(kbps) {
		return 0
	}
	return kbps[channels-1] * 1000
}

// parseFFmpegBitrate parses a bitrate as ffmpeg takes one ("96k", "1.5M",
// "128000"), or returns 0.
func parseFFmpegBitrate(v string) int64 {
	v = strings.TrimSpace(v)
	mult := 1.0
	if n := len(v); n > 0 {
		switch v[n-1] {
		case 'k', 'K':
			mult, v = 1e3, v[:n-1]
		case 'M':
			mult, v = 1e6, v[:n-1]
		case 'G':
			mult, v = 1e9, v[:n-1]
		}
	}
	f, err := strconv.ParseFloat(v, 64)
	if err != nil || f <= 0 {
		return 0
	}
	return int64(f * mult)
}

// hasAudioFilter reports whether ffmpeg arguments filter audio: then every
// track is converted, as a copied track cannot be filtered.
func hasAudioFilter(args []string) bool {
	return slices.ContainsFunc(args, isAudioFilterFlag)
}

// opusLayouts are the channel layouts libopus takes (Vorbis channel order).
// It refuses the rest, 5.1(side) included, which is how ffmpeg decodes
// AC3, E-AC3 and DTS 5.1: aformat converts those to the nearest of these.
const opusLayoutFilter = "aformat=channel_layouts=mono|stereo|3.0|quad|5.0|5.1|6.1|7.1"

// audioTrackArgs returns per-track audio options for a run converting audio:
// tracks that converting would only make worse are copied, and libopus gets
// channel layouts it takes.
func audioTrackArgs(opts ReencodeOptions) []string {
	ac := strings.ToLower(strings.TrimSpace(opts.AudioCodec))
	if ac == "copy" || hasAudioFilter(opts.ExtraArgs) {
		return nil
	}
	opus := ac == "libopus"
	if !opts.input.known {
		if opus {
			return []string{"-filter:a", opusLayoutFilter}
		}
		return nil
	}
	var args []string
	for i, a := range opts.input.audio {
		n := strconv.Itoa(i)
		if keepAudioTrack(a, opts) {
			args = append(args, "-c:a:"+n, "copy")
		} else if opus {
			args = append(args, "-filter:a:"+n, opusLayoutFilter)
		}
	}
	return args
}

// ffmpegRun runs ffmpeg passes over one input, reporting their progress.
type ffmpegRun struct {
	bin         string
	src         string  // the input: a local path or an HTTP input URL
	durationSec float64 // how long the input plays; 0 when unknown
	tracker     *Tracker
	label       string // the file's name for progress and errors

	stdin *os.File // what ffmpeg reads as pipe:0; run closes it

	// mergeName, when set, says src is a source of a merge, and what to call
	// it. A source that breaks off leaves the output at its full length, only
	// with that source's tracks cut short, so any failed read fails the merge.
	mergeName string
	// onProgress, when set, gets the share [0..1) done so far.
	onProgress func(frac float64)
	look       func(size int64, share float64) error // ReencodeOptions.look
}

// lookEvery is how often the disk is looked at while ffmpeg writes to it.
var lookEvery = 5 * time.Second

// fits tells whether the rest of a file, of which share is there with size
// bytes, can still be written to dir. Half of what is expected has to fit.
func (r ffmpegRun) fits(dir string, size int64, share float64) error {
	room := RoomAt(dir)
	if room.Scarce() {
		return i18n.Errorf("ffmpeg (%s): no disk space in %s (%s): %w", r.label, dir, room, syscall.ENOSPC)
	}
	if r.look != nil {
		if err := r.look(size, share); err != nil {
			return err
		}
	}
	if share < guessFrom {
		return nil
	}
	if left := int64(float64(size)/share) - size; !room.Fits(left / 2) {
		return &NoRoomError{Dir: dir, Need: left, Room: room}
	}
	return nil
}

// readFailed returns what a stderr line says went wrong reading the input, or
// "" when it says nothing of the kind.
func (r ffmpegRun) readFailed(line string) string {
	if !inputReadFailed(line, r.src) {
		return ""
	}
	if r.mergeName == "" {
		return cleanFFmpegLine(line)
	}
	_, cause, _ := strings.Cut(line, "Error during demuxing: ")
	if cause == "" {
		cause = strings.TrimPrefix(line, r.src+": ")
	}
	return r.mergeName + ": " + cleanFFmpegLine(cause)
}

// watchStderr reads ffmpeg's stderr to its end, keeping in log what an error
// message needs, and returns what it says went wrong reading the input.
func (r ffmpegRun) watchStderr(stderr io.Reader, log *ffmpegStderr) (inputErr string) {
	sc := bufio.NewScanner(stderr)
	sc.Buffer(make([]byte, 4096), 256*1024)
	for sc.Scan() {
		ln := strings.TrimSpace(sc.Text())
		if ln == "" {
			continue
		}
		if inputErr == "" {
			inputErr = r.readFailed(ln)
		}
		log.add(ln)
	}
	// Keep draining if the scanner gave up (over-long line) so ffmpeg can
	// never block on a full stderr pipe.
	_, _ = io.Copy(io.Discard, stderr)
	return inputErr
}

func (r ffmpegRun) notify(msg string) {
	if r.tracker != nil {
		r.tracker.SetActivity(msg)
	}
}

// run runs ffmpeg with args, which write dstPath, showing progress under
// tag. A pass that fails, or whose input broke off partway, leaves no
// dstPath behind.
func (r ffmpegRun) run(ctx context.Context, args []string, dstPath, tag string) error {
	ffmpegBin, durationSec, tracker, actBase := r.bin, r.durationSec, r.tracker, r.label
	cmd := exec.CommandContext(ctx, ffmpegBin, args...)
	if r.stdin != nil {
		defer r.stdin.Close()
		cmd.Stdin = r.stdin
	}

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return i18n.Errorf("open ffmpeg's progress output: %w", err)
	}
	var stderrLog ffmpegStderr
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		return i18n.Errorf("open ffmpeg's stderr: %w", err)
	}
	if err := childproc.Start(cmd); err != nil {
		return i18n.Errorf("start ffmpeg: %w", err)
	}
	if cmd.Process != nil {
		lowerProcessPriority(cmd.Process.Pid)
	}

	if r.stdin != nil {
		_ = r.stdin.Close() // ffmpeg has it now: whoever writes to it must see it exit
	}

	var inputErr string // the line where ffmpeg reports reading the input failed
	var stderrWG sync.WaitGroup
	stderrWG.Go(func() { inputErr = r.watchStderr(stderrPipe, &stderrLog) })

	var (
		outUS      int64
		outSecs    int64
		outTimeStr string
		speedStr   string
		totalSize  int64
		lastPrioAt time.Time
		prioChecks int
		looked     time.Time // at the disk
		full       error     // what that said, if it isn't enough
	)
	outDir := filepath.Dir(dstPath)
	sc := bufio.NewScanner(stdout)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		switch k {
		case "out_time_us", "out_time_ms":
			// Both are microseconds: ffmpeg has always written out_time_ms
			// in microseconds despite its name.
			if us, perr := strconv.ParseInt(strings.TrimSpace(v), 10, 64); perr == nil && us >= 0 {
				outUS = us
				outSecs = us / 1_000_000
				outTimeStr = formatMediaClock(outSecs)
			}
		case "speed":
			if sv := strings.TrimSpace(v); sv != "" && sv != "N/A" {
				speedStr = sv
			}
		case "total_size":
			if sz, perr := strconv.ParseInt(strings.TrimSpace(v), 10, 64); perr == nil && sz > 0 {
				totalSize = sz
			}
		case "progress":
			// Re-apply nice/ioprio once x265/svtav1 worker pthreads have spawned.
			if cmd.Process != nil && prioChecks < 3 && (lastPrioAt.IsZero() || time.Since(lastPrioAt) >= 1500*time.Millisecond) {
				lowerProcessPriority(cmd.Process.Pid)
				lastPrioAt = time.Now()
				prioChecks++
			}
			if v != "end" && full == nil && time.Since(looked) > lookEvery {
				share := 0.0
				if durationSec > 0 {
					share = min(1, float64(outUS)/1e6/durationSec)
				}
				if full = r.fits(outDir, totalSize, share); full != nil {
					_ = cmd.Process.Kill()
				}
				looked = time.Now()
			}
			if r.onProgress != nil && durationSec > 0 {
				r.onProgress(math.Min(0.995, float64(outUS)/1e6/durationSec))
			}
			if tracker != nil {
				var fileFrac, speedMult, remainSec, epTotalSec float64
				if sv := strings.TrimSuffix(strings.TrimSpace(speedStr), "x"); sv != "" {
					if parsed, perr := strconv.ParseFloat(sv, 64); perr == nil && parsed > 0 {
						speedMult = parsed
					}
				}
				var parts []string
				if durationSec > 0 && outSecs >= 0 {
					fileFrac = math.Min(0.995, float64(outSecs)/durationSec)
					parts = append(parts, fmt.Sprintf("%s %2.0f%%", tag, fileFrac*100))
					if outTimeStr != "" {
						parts = append(parts, outTimeStr+"/"+formatMediaClock(int64(durationSec)))
					}
					if speedMult > 0 {
						remainSec = math.Max(0, durationSec-float64(outSecs)) / speedMult
						epTotalSec = durationSec / speedMult
					}
				} else {
					parts = append(parts, tag)
					if outTimeStr != "" {
						parts = append(parts, outTimeStr)
					}
				}
				if speedStr != "" {
					parts = append(parts, speedStr)
				}
				if totalSize > 0 {
					parts = append(parts, FormatBytes(totalSize))
				}
				tracker.SetTranscodeProgress(fileFrac, speedMult, remainSec, epTotalSec, speedStr, strings.Join(parts, " · "))
			}
		}
	}

	// Finish both pipes before Wait (which closes them): ffmpeg must never block
	// on a full stdout pipe if the progress scanner stopped early, and the
	// final stderr lines carry the error ("No space left on device" detection
	// depends on them).
	_, _ = io.Copy(io.Discard, stdout)
	stderrWG.Wait()
	waitErr := cmd.Wait()
	if waitErr == nil && ctx.Err() != nil {
		// Stopped mid-encode: ffmpeg can exit 0 just before the kill, having
		// read only part of an input whose server shut down with ctx.
		waitErr = ctx.Err()
	}
	if tracker != nil {
		tracker.ClearActivity("")
	}
	if waitErr != nil {
		_ = os.Remove(dstPath)
		msg := stderrLog.summary()
		if full != nil && ctx.Err() == nil {
			return full
		}
		if stderrLog.noSpace || isFFmpegNoSpaceError(waitErr, msg) {
			return i18n.Errorf("ffmpeg (%s): no disk space in %s (%s): %w (%s)", actBase, outDir, RoomAt(outDir), waitErr, msg)
		}
		if msg != "" {
			return fmt.Errorf("ffmpeg (%s): %w (%s)", actBase, waitErr, msg)
		}
		return fmt.Errorf("ffmpeg (%s): %w", actBase, waitErr)
	}
	// When reading the input fails partway, ffmpeg stops reading, finishes the
	// output with what it has and still exits 0: a half episode that would
	// otherwise be kept (and skipped on reruns) as done.
	if inputErr != "" && r.mergeName != "" {
		_ = os.Remove(dstPath)
		return mergeSourceError(actBase, inputErr)
	}
	if inputErr != "" && encodeEndedEarly(outUS, durationSec) {
		_ = os.Remove(dstPath)
		at := formatMediaClock(outSecs)
		if durationSec > 0 {
			at = i18n.F("%s of %s", at, formatMediaClock(int64(durationSec)))
		}
		return i18n.Errorf("ffmpeg (%s): reading the input failed at %s; the incomplete video was discarded (%s)", actBase, at, inputErr)
	}
	info, statErr := os.Stat(dstPath)
	if statErr != nil || info.Size() == 0 {
		_ = os.Remove(dstPath)
		return i18n.Errorf("ffmpeg gave no valid output for %s", actBase)
	}
	return nil
}

// isHTTPInput reports whether src is a URL (a loopback HTTP input) rather
// than a local file.
func isHTTPInput(src string) bool {
	return strings.HasPrefix(src, "http://") || strings.HasPrefix(src, "https://")
}

// probeInput probes src, a local file or an HTTP input URL (which the local
// inspection cannot take: it starts with os.Stat), for what ReencodeFile
// needs to know. When the probe fails, nothing is known.
func probeInput(ctx context.Context, src, ffmpegBin string) inputFacts {
	return inputFactsFromProbe(ProbeMedia(ctx, src, ffmpegBin, 45*time.Second))
}

// ProbeMedia runs the ffprobe that belongs to ffmpegBin on src, a local file
// or an HTTP input URL.
func ProbeMedia(ctx context.Context, src, ffmpegBin string, timeout time.Duration) (inspect.VideoInfo, error) {
	pctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	ffprobe := siblingFFprobe(ffmpegBin)
	if isHTTPInput(src) {
		return inspect.InspectURLWithFFprobe(pctx, src, ffprobe, src, 0)
	}
	return inspect.InspectLocalWithFFprobe(pctx, src, ffprobe)
}

// inputReadFailed reports whether an ffmpeg stderr line says reading input
// failed partway. ffmpeg 6.1 and later log "Error during demuxing: …";
// older versions log "<input>: <error>".
func inputReadFailed(line, input string) bool {
	return strings.Contains(line, "Error during demuxing") || strings.HasPrefix(line, input+": ")
}

// encodeEndedEarly reports whether an output that reached outUS microseconds
// stops short of an input playing durationSec seconds. The output's last
// timestamp trails the container's duration by a frame or so even when
// nothing is missing, and a read error at the very end of a damaged file
// should not fail the whole encode: so the last 2% still counts as finished,
// but never less than 1 s or more than 5 s. With no known duration, any read
// error counts as ending early.
func encodeEndedEarly(outUS int64, durationSec float64) bool {
	if durationSec <= 0 {
		return true
	}
	slack := math.Min(5, math.Max(1, durationSec*0.02))
	return float64(outUS)/1e6 < durationSec-slack
}

// ffmpegStderr keeps what an error message needs from ffmpeg's stderr. The
// cause of a failure is logged first, and what follows is mostly its
// consequences ("Task finished with error", "Conversion failed!"); SVT-AV1
// also prints a banner of its own there whatever the log level. So it keeps
// the first lines that say something, and the last one in case the failure
// came late, after other errors (a damaged input logs one per bad frame).
type ffmpegStderr struct {
	head    []string // the first meaningful lines, cleaned and distinct
	last    string   // the last meaningful line
	more    bool     // meaningful lines came between head and last
	other   string   // the last line of all, for when none is meaningful
	noSpace bool     // some line said the disk is full
}

const (
	ffmpegErrHeadLines = 2
	ffmpegErrLineRunes = 160
)

func (e *ffmpegStderr) add(line string) {
	if strings.Contains(strings.ToLower(line), "no space left on device") {
		e.noSpace = true
	}
	line = cleanFFmpegLine(line)
	if ffmpegErrConsequence(line) {
		e.other = line
		return
	}
	if len(e.head) < ffmpegErrHeadLines {
		if !slices.Contains(e.head, line) {
			e.head = append(e.head, line)
		}
		return
	}
	if e.last != "" && e.last != line {
		e.more = true
	}
	e.last = line
}

// summary joins the kept lines, the cause first.
func (e *ffmpegStderr) summary() string {
	parts := append([]string(nil), e.head...)
	if e.last != "" && !slices.Contains(parts, e.last) {
		if e.more {
			parts = append(parts, "…")
		}
		parts = append(parts, e.last)
	}
	if len(parts) == 0 && e.other != "" {
		parts = append(parts, e.other)
	}
	for i, p := range parts {
		if r := []rune(p); len(r) > ffmpegErrLineRunes {
			parts[i] = string(r[:ffmpegErrLineRunes-1]) + "…"
		}
	}
	return strings.Join(parts, " | ")
}

// ffmpegLogAddress matches the address in a log line's "[libx265 @ 0x5d…]".
var ffmpegLogAddress = regexp.MustCompile(` @ 0x[0-9a-fA-F]+`)

// cleanFFmpegLine drops the memory addresses ffmpeg puts in its log prefixes,
// keeping the component's name.
func cleanFFmpegLine(line string) string {
	return strings.TrimSpace(ffmpegLogAddress.ReplaceAllString(line, ""))
}

// ffmpegErrConsequence reports whether a stderr line only follows from an
// earlier failure, or is an encoder's banner, rather than saying what failed.
func ffmpegErrConsequence(line string) bool {
	if strings.HasPrefix(line, "Svt[info]") || strings.HasPrefix(line, "Svt[warn]") || strings.HasPrefix(line, "SvtMalloc[") {
		return true
	}
	for _, s := range []string{
		"Task finished with error",
		"Terminating thread with",
		"Error sending frames to consumers",
		"Could not open encoder before EOF",
		"Nothing was written into output file",
		"Error opening output file", // "… file <dst>." and "… files: <error>" after the line with the cause
		"Conversion failed!",
	} {
		if strings.Contains(line, s) {
			return true
		}
	}
	return false
}

func isFFmpegNoSpaceError(waitErr error, stderrMsg string) bool {
	if errors.Is(waitErr, syscall.ENOSPC) || strings.Contains(strings.ToLower(stderrMsg), "no space left on device") {
		return true
	}
	var exitErr *exec.ExitError
	// FFmpeg encodes -ENOSPC (-28) as POSIX unsigned byte exit status 228.
	return errors.As(waitErr, &exitErr) && exitErr.ExitCode() == 228
}

func buildFFmpegArgs(srcPath, dstPath string, opts ReencodeOptions) []string {
	args := []string{
		"-y",
		"-hide_banner",
		"-loglevel", "error",
		"-progress", "pipe:1",
		"-nostats",
	}
	if isHTTPInput(srcPath) {
		// The loopback input serves byte ranges, so when a reply breaks off
		// ffmpeg can ask again from where it stopped. Without this it ends
		// the input there.
		args = append(args, "-reconnect", "1", "-reconnect_delay_max", strconv.Itoa(httpInputReconnectDelayMax))
	}
	args = append(args,
		"-i", srcPath,
		// Keep all real video, audio, subtitle, and font attachment streams safely
		// (0:V? skips attached_pic image thumbnails that break video encoders).
		"-map", "0:V?",
		"-map", "0:a?",
		"-map", "0:s?",
		"-map", "0:t?",
		"-c:v", opts.VideoCodec,
	)

	hasExtraFlag := func(flags ...string) bool {
		for _, a := range opts.ExtraArgs {
			if slices.Contains(flags, a) {
				return true
			}
		}
		return false
	}

	vc := strings.ToLower(strings.TrimSpace(opts.VideoCodec))
	if vc != "copy" {
		ram := systemTotalRAMBytes()
		effThreads := effectiveFFmpegThreads(opts, runtime.NumCPU(), ram)
		if isX265(vc) {
			// -threads does not cap x265: ffmpeg hands it to x265 as the
			// number of frames encoded at once, which only adds memory, while
			// x265's worker pool still takes every core. pools caps the pool.
			if effThreads > 0 && !hasExtraFlag("-x265-params") {
				params := fmt.Sprintf("pools=%d:frame-threads=%d", effThreads, x265FrameThreads(effThreads+1))
				if la := x265LowRAMLookahead(opts.Preset); la > 0 && ram > 0 && ram <= 4<<30 {
					params += ":rc-lookahead=" + strconv.Itoa(la)
				}
				args = append(args, "-x265-params", params)
			}
		} else if effThreads > 0 && !hasExtraFlag("-threads") {
			args = append(args, "-threads", strconv.Itoa(effThreads))
		}
		if opts.CRF >= 0 && !hasExtraFlag("-crf", "-cq", "-qp", "-b:v", "-global_quality", "-qp_i", "-qp_p", "-rc", "-rc_mode", "-q:v", "-qscale:v") {
			args = append(args, qualityArgs(vc, opts.CRF)...)
		}
		if opts.Preset != "" && !hasExtraFlag("-preset", "-quality") {
			args = append(args, presetArgs(vc, opts.Preset)...)
		}
	}
	args = append(args, "-c:a", opts.AudioCodec)
	args = append(args, audioTrackArgs(opts)...)
	args = append(args, "-c:s", "copy")
	// Matroska cannot hold every subtitle codec that other containers can:
	// convert those, stream by stream, and copy the rest.
	for i, c := range opts.input.subCodecs {
		if to := matroskaSubtitleCodec(c); to != "" {
			args = append(args, "-c:s:"+strconv.Itoa(i), to)
		}
	}
	args = append(args,
		"-c:t", "copy",
		"-max_muxing_queue_size", "1024",
		"-f", "matroska",
	)
	args = append(args, opts.ExtraArgs...)
	args = append(args, dstPath)
	return args
}

// matroskaSubtitleCodec returns the codec a subtitle stream in codec (as
// inspect names it) must be converted to for Matroska, or "" when Matroska
// takes it as it is. MP4's text subtitles (mov_text) make ffmpeg fail with
// "Subtitle codec mov_text is not supported"; they become SubRip, which keeps
// their text and timing.
func matroskaSubtitleCodec(codec string) string {
	if strings.EqualFold(strings.TrimSpace(codec), "mov_text") {
		return "subrip"
	}
	return ""
}

func isX265(vc string) bool { return vc == "libx265" || vc == "x265" }

// x265LowRAMLookahead returns the rc-lookahead to give x265 at preset on a
// machine with little RAM, or 0 to keep the preset's own. A shorter lookahead
// holds fewer frames, but x265 refuses one shorter than the preset's B-frame
// runs: 4 up to medium, 8 at slow and slower, 15 at veryslow and placebo
// (x265 4.4), and never more than 16. ultrafast and superfast look 5 and 10
// frames ahead already.
func x265LowRAMLookahead(preset string) int {
	switch strings.ToLower(strings.TrimSpace(preset)) {
	case "ultrafast", "superfast":
		return 0
	case "veryfast", "faster", "fast", "medium":
		return 8
	default:
		return 16
	}
}

// x265FrameThreads returns how many frames x265 encodes at once when left to
// choose for a pool of n threads. Asked for a pool one short of the
// machine's cores (the automatic thread count), it would pick for that, a
// step below what it picks for the machine: 1 frame instead of 2 at 3 of 4
// cores, which encoded 1080p 15% slower (measured, x265 4.4). So callers ask
// for n+1, which keeps x265's own choice for the machine.
func x265FrameThreads(n int) int {
	switch {
	case n >= 32:
		return 5
	case n >= 16:
		return 4
	case n >= 8:
		return 3
	case n >= 4:
		return 2
	default:
		return 1
	}
}

// encoderFamily names the families of video encoders whose options differ.
func encoderFamily(vc string) string {
	switch {
	case strings.HasPrefix(vc, "libx264"), isX265(vc):
		return "x26x"
	case vc == "libsvtav1":
		return "svtav1"
	case strings.Contains(vc, "nvenc"):
		return "nvenc"
	case strings.HasSuffix(vc, "_qsv"):
		return "qsv"
	case strings.HasSuffix(vc, "_amf"):
		return "amf"
	case strings.HasSuffix(vc, "_vaapi"):
		return "vaapi"
	case strings.HasSuffix(vc, "_videotoolbox"), strings.HasSuffix(vc, "_mf"),
		strings.HasSuffix(vc, "_v4l2m2m"), strings.HasPrefix(vc, "libaom"),
		strings.HasPrefix(vc, "libvpx"):
		return "nopreset"
	default:
		return ""
	}
}

// qualityArgs asks encoder vc for constant quality crf, given on x264's CRF
// scale (0-51). Hardware encoders ignore -crf (ffmpeg only warns), so each
// gets its own constant-quality control on the same 0-51 scale. AV1 hardware
// encoders on VA-API and AMF count QP up to 255 and VideoToolbox has a 1-100
// quality of its own: those get none and keep their default rate control.
func qualityArgs(vc string, crf int) []string {
	q := strconv.Itoa(crf)
	q1 := strconv.Itoa(max(1, crf)) // 0 means "automatic" to these
	switch encoderFamily(vc) {
	case "nvenc":
		// Without -b:v 0, NVENC's VBR aims at its default 2 Mb/s and cq
		// is only a floor.
		return []string{"-rc", "vbr", "-cq", q1, "-b:v", "0"}
	case "qsv":
		return []string{"-global_quality", q1} // ICQ
	case "vaapi":
		if strings.HasPrefix(vc, "av1") {
			return nil
		}
		return []string{"-qp", q} // CQP
	case "amf":
		if strings.HasPrefix(vc, "av1") {
			return nil
		}
		args := []string{"-rc", "cqp", "-qp_i", q, "-qp_p", q}
		if strings.HasPrefix(vc, "h264") {
			args = append(args, "-qp_b", q)
		}
		return args
	}
	if strings.HasSuffix(vc, "_videotoolbox") || strings.HasSuffix(vc, "_mf") || strings.HasSuffix(vc, "_v4l2m2m") {
		return nil
	}
	return []string{"-crf", q}
}

// x264Presets are x264's and x265's preset names, fastest first.
var x264Presets = []string{"ultrafast", "superfast", "veryfast", "faster", "fast", "medium", "slow", "slower", "veryslow", "placebo"}

// presetArgs translates preset, named on x264's scale, into the preset
// option of encoder vc. medium asks each encoder for its own default trade
// of speed for compression, and each name away from it moves one of the
// encoder's steps, as far as it has them. A preset that is not one of those
// names goes to the encoder as given, so an encoder's own ("p5" for NVENC,
// "6" for SVT-AV1) still works.
func presetArgs(vc, preset string) []string {
	preset = strings.TrimSpace(preset)
	idx := slices.Index(x264Presets, strings.ToLower(preset))
	step := idx - slices.Index(x264Presets, "medium") // < 0: faster
	switch encoderFamily(vc) {
	case "svtav1":
		// SVT-AV1 numbers its presets -2 (slowest) to 13; its default is 8.
		if idx >= 0 {
			return []string{"-preset", strconv.Itoa(min(13, 8-step))}
		}
	case "nvenc":
		// p1 (fastest) to p7; p4 is the default. NVENC's own slow, medium
		// and fast are older presets, so the x264 names map to pN.
		if idx >= 0 {
			return []string{"-preset", "p" + strconv.Itoa(min(7, max(1, 4+step)))}
		}
	case "qsv":
		// veryfast to veryslow, as x264 names them; medium is the default.
		if idx >= 0 {
			return []string{"-preset", x264Presets[min(8, max(2, idx))]}
		}
	case "amf":
		// speed, balanced (the default) or quality; -quality is the name
		// every ffmpeg version knows.
		switch {
		case idx < 0:
		case step <= -2:
			preset = "speed"
		case step <= 0:
			preset = "balanced"
		default:
			preset = "quality"
		}
		return []string{"-quality", preset}
	case "vaapi", "nopreset":
		return nil
	}
	return []string{"-preset", preset}
}

func effectiveFFmpegThreads(opts ReencodeOptions, cpus int, totalRAMBytes uint64) int {
	if opts.Threads > 0 {
		return opts.Threads
	}
	if cpus <= 1 {
		return 1
	}
	// Leave 1 CPU core free for desktop/compositor responsiveness without halving encode speed.
	t := cpus - 1
	if totalRAMBytes > 0 && totalRAMBytes <= 2<<30 {
		lowRAMCap := max(1, cpus/2)
		if lowRAMCap < t {
			t = lowRAMCap
		}
	}
	return max(1, t)
}

func formatMediaClock(secs int64) string {
	if secs < 0 {
		secs = 0
	}
	h := secs / 3600
	m := (secs % 3600) / 60
	s := secs % 60
	if h > 0 {
		return fmt.Sprintf("%d:%02d:%02d", h, m, s)
	}
	return fmt.Sprintf("%02d:%02d", m, s)
}

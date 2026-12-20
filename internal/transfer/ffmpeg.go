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
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"anicli-tui/internal/childproc"
	"anicli-tui/internal/config"
	"anicli-tui/internal/inspect"
	"anicli-tui/internal/paths"
)

// ReencodeOptions configures optional FFmpeg video transcoding applied during
// download, stream, or local upload.
type ReencodeOptions struct {
	Enabled              bool
	ForceSameCodec       bool     // when true (--force-reencode), never skip any video codec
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

	// durationSec is how long the input plays, when the probe behind a
	// ReencodeDecision measured it; ReencodeFile probes for it otherwise.
	durationSec float64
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

// AvailableSpace reports the bytes an unprivileged process can still write on
// the filesystem holding path (or its nearest existing parent). ok is false
// when that is unknown, including on platforms other than Linux.
func AvailableSpace(path string) (avail uint64, ok bool) {
	avail, _, ok = fsSpaceInfo(path)
	return avail, ok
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

	// Respect explicit user overrides first.
	explicit := []string{
		strings.TrimSpace(os.Getenv("ANICLI_TMP_DIR")),
		strings.TrimSpace(opts.TempDir),
	}
	var lastErr error
	for _, p := range explicit {
		if p == "" {
			continue
		}
		if d, av, err := tryDir(p); err == nil {
			return d, av, nil
		} else {
			lastErr = err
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
		if d, av, err := tryDir(c.path); err == nil {
			return d, av, nil
		} else {
			lastErr = err
		}
	}
	if lastErr == nil {
		lastErr = errors.New("nenhum diretório temporário gravável encontrado")
	}
	return "", 0, lastErr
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
		return "", fmt.Errorf("executável `%s` não encontrado no PATH: instale o ffmpeg para usar re-encode", bin)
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
	// Hand the probed duration to ReencodeFile, which then needs no probe of
	// its own.
	norm.durationSec = 0
	if probeErr == nil {
		norm.durationSec = info.DurationSec
	}
	if opts.ForceSameCodec {
		return ReencodeDecision{EffectiveOpts: norm}
	}
	var detected string
	if probeErr == nil && len(info.Video) > 0 {
		detected = info.Video[0].Codec
		isCopyVideo := strings.EqualFold(norm.VideoCodec, "copy")
		if !isCopyVideo && !NeedsVideoReencode(info, norm) {
			if strings.EqualFold(norm.AudioCodec, "copy") {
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

	args := buildFFmpegArgs(srcPath, dstPath, opts)
	cmd := exec.CommandContext(ctx, ffmpegBin, args...)

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("abrir saída de progresso ffmpeg: %w", err)
	}
	const maxErrLines = 6
	stderrLines := make([]string, 0, maxErrLines)
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		return fmt.Errorf("abrir stderr ffmpeg: %w", err)
	}
	if err := childproc.Start(cmd); err != nil {
		return fmt.Errorf("iniciar ffmpeg: %w", err)
	}
	if cmd.Process != nil {
		lowerProcessPriority(cmd.Process.Pid)
	}

	// The duration gives the progress its percentage and tells a finished
	// encode from one whose input broke off. The decision's probe usually
	// measured it already.
	durationSec := opts.durationSec
	if durationSec <= 0 {
		durationSec = probeInputDuration(ctx, srcPath, opts.Bin)
	}

	var inputErr string // the line where ffmpeg reports reading the input failed
	var stderrWG sync.WaitGroup
	stderrWG.Add(1)
	go func() {
		defer stderrWG.Done()
		sc := bufio.NewScanner(stderrPipe)
		sc.Buffer(make([]byte, 4096), 256*1024)
		for sc.Scan() {
			ln := strings.TrimSpace(sc.Text())
			if ln == "" {
				continue
			}
			if inputErr == "" && inputReadFailed(ln, srcPath) {
				inputErr = ln
			}
			if len(stderrLines) == maxErrLines {
				copy(stderrLines, stderrLines[1:])
				stderrLines[maxErrLines-1] = ln
			} else {
				stderrLines = append(stderrLines, ln)
			}
		}
		// Keep draining if the scanner gave up (over-long line) so ffmpeg can
		// never block on a full stderr pipe.
		_, _ = io.Copy(io.Discard, stderrPipe)
	}()

	var (
		outUS      int64
		outSecs    int64
		outTimeStr string
		speedStr   string
		totalSize  int64
		lastPrioAt time.Time
		prioChecks int
	)
	actBase := paths.SafeName(path.Base(strings.ReplaceAll(label, "\\", "/")))
	if actBase == "" {
		actBase = filepath.Base(srcPath)
	}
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
					parts = append(parts, fmt.Sprintf("ffmpeg %2.0f%%", fileFrac*100))
					if outTimeStr != "" {
						parts = append(parts, outTimeStr+"/"+formatMediaClock(int64(durationSec)))
					}
					if speedMult > 0 {
						remainSec = math.Max(0, durationSec-float64(outSecs)) / speedMult
						epTotalSec = durationSec / speedMult
					}
				} else {
					parts = append(parts, "ffmpeg")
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
		msg := strings.TrimSpace(strings.Join(stderrLines, " | "))
		if len(msg) > 400 {
			msg = "..." + msg[len(msg)-397:]
		}
		if isFFmpegNoSpaceError(waitErr, msg) {
			outDir := filepath.Dir(dstPath)
			if avail, _, ok := fsSpaceInfo(outDir); ok {
				return fmt.Errorf("ffmpeg (%s): sem espaço em disco em %s (%s livres): %w (%s)", actBase, outDir, FormatBytes(int64(avail)), waitErr, msg)
			}
			return fmt.Errorf("ffmpeg (%s): sem espaço em disco em %s: %w (%s)", actBase, outDir, waitErr, msg)
		}
		if msg != "" {
			return fmt.Errorf("ffmpeg (%s): %w (%s)", actBase, waitErr, msg)
		}
		return fmt.Errorf("ffmpeg (%s): %w", actBase, waitErr)
	}
	// When reading the input fails partway, ffmpeg stops reading, finishes the
	// output with what it has and still exits 0: a half episode that would
	// otherwise be kept (and skipped on reruns) as done.
	if inputErr != "" && encodeEndedEarly(outUS, durationSec) {
		_ = os.Remove(dstPath)
		at := formatMediaClock(outSecs)
		if durationSec > 0 {
			at += " de " + formatMediaClock(int64(durationSec))
		}
		return fmt.Errorf("ffmpeg (%s): a leitura da entrada falhou em %s; vídeo incompleto descartado (%s)", actBase, at, inputErr)
	}
	info, statErr := os.Stat(dstPath)
	if statErr != nil || info.Size() == 0 {
		_ = os.Remove(dstPath)
		return fmt.Errorf("ffmpeg não gerou saída válida para %s", actBase)
	}
	return nil
}

// isHTTPInput reports whether src is a URL (a loopback HTTP input) rather
// than a local file.
func isHTTPInput(src string) bool {
	return strings.HasPrefix(src, "http://") || strings.HasPrefix(src, "https://")
}

// probeInputDuration returns how long src plays, in seconds, or 0 when that
// is unknown. src is a local file or an HTTP input URL, which the local
// inspection cannot take: it starts with os.Stat.
func probeInputDuration(ctx context.Context, src, ffmpegBin string) float64 {
	pctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	ffprobe := siblingFFprobe(ffmpegBin)
	var (
		info inspect.VideoInfo
		err  error
	)
	if isHTTPInput(src) {
		info, err = inspect.InspectURLWithFFprobe(pctx, src, ffprobe, src, 0)
	} else {
		info, err = inspect.InspectLocalWithFFprobe(pctx, src, ffprobe)
	}
	if err != nil {
		return 0
	}
	return info.DurationSec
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

func isFFmpegNoSpaceError(waitErr error, stderrMsg string) bool {
	if strings.Contains(strings.ToLower(stderrMsg), "no space left on device") {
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

	hasExtraFlag := func(flag string) bool {
		for _, a := range opts.ExtraArgs {
			if a == flag {
				return true
			}
		}
		return false
	}

	isCopy := strings.EqualFold(opts.VideoCodec, "copy")
	if !isCopy {
		effThreads := effectiveFFmpegThreads(opts, runtime.NumCPU(), systemTotalRAMBytes())
		if effThreads > 0 && !hasExtraFlag("-threads") {
			args = append(args, "-threads", strconv.Itoa(effThreads))
		}
		if opts.CRF >= 0 && !hasExtraFlag("-crf") && !hasExtraFlag("-cq") && !hasExtraFlag("-qp") && !hasExtraFlag("-b:v") {
			args = append(args, "-crf", strconv.Itoa(opts.CRF))
		}
		if opts.Preset != "" && !hasExtraFlag("-preset") && supportsPresetFlag(opts.VideoCodec) {
			args = append(args, "-preset", opts.Preset)
		}
		// On low-RAM (<=4 GiB) systems running software libx265, bound worker pool and
		// lookahead frames to avoid swapping and desktop stutter.
		ram := systemTotalRAMBytes()
		vcLower := strings.ToLower(strings.TrimSpace(opts.VideoCodec))
		if effThreads > 0 && ram > 0 && ram <= 4<<30 && (vcLower == "libx265" || vcLower == "x265") && !hasExtraFlag("-x265-params") {
			args = append(args, "-x265-params", fmt.Sprintf("pools=%d:rc-lookahead=8", effThreads))
		}
	}
	args = append(args,
		"-c:a", opts.AudioCodec,
		"-c:s", "copy",
		"-c:t", "copy",
		"-max_muxing_queue_size", "1024",
		"-f", "matroska",
	)
	args = append(args, opts.ExtraArgs...)
	args = append(args, dstPath)
	return args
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

func supportsPresetFlag(codec string) bool {
	c := strings.ToLower(strings.TrimSpace(codec))
	switch {
	case strings.Contains(c, "264"),
		strings.Contains(c, "265"),
		strings.Contains(c, "hevc"),
		strings.Contains(c, "svtav1"):
		return true
	default:
		return false
	}
}

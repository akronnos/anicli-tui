package inspect

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path"
	"strconv"
	"strings"
	"time"

	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/childproc"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/paths"
)

type VideoStream struct {
	Codec      string  `json:"codec"`
	Profile    string  `json:"profile,omitempty"`
	Width      int     `json:"width"`
	Height     int     `json:"height"`
	FPS        float64 `json:"fps,omitempty"`
	BitDepth   int     `json:"bit_depth,omitempty"`
	PixFmt     string  `json:"pix_fmt,omitempty"`
	HDR        bool    `json:"hdr,omitempty"`
	BitrateBPS int64   `json:"bitrate_bps,omitempty"`
	Language   string  `json:"language,omitempty"`
	Title      string  `json:"title,omitempty"`
	Default    bool    `json:"default,omitempty"`
}

type AudioStream struct {
	Codec      string `json:"codec"`
	Channels   int    `json:"channels"`
	Layout     string `json:"layout,omitempty"`
	SampleRate int    `json:"sample_rate,omitempty"`
	BitrateBPS int64  `json:"bitrate_bps,omitempty"`
	Language   string `json:"language,omitempty"`
	Title      string `json:"title,omitempty"`
	Default    bool   `json:"default,omitempty"`
	Forced     bool   `json:"forced,omitempty"`
}

type SubtitleStream struct {
	Codec    string `json:"codec"`
	Language string `json:"language,omitempty"`
	Title    string `json:"title,omitempty"`
	Default  bool   `json:"default,omitempty"`
	Forced   bool   `json:"forced,omitempty"`
}

type VideoInfo struct {
	Target            string           `json:"target"`
	Container         string           `json:"container"`
	FileSize          int64            `json:"file_size"`
	DurationSec       float64          `json:"duration_sec"`
	StartSec          float64          `json:"-"` // first timestamp (ffprobe only); MPEG-TS clocks start anywhere
	OverallBitrateBPS int64            `json:"overall_bitrate_bps"`
	Video             []VideoStream    `json:"video"`
	Audio             []AudioStream    `json:"audio"`
	Subtitles         []SubtitleStream `json:"subtitles"`
	FontCount         int              `json:"font_count"`
	ChapterCount      int              `json:"chapter_count"`
	Engine            string           `json:"engine"`
	Score             QualityScore     `json:"quality_score"`
	FolderTotalBytes  int64            `json:"folder_total_bytes,omitempty"`
	FolderVideoCount  int              `json:"folder_video_count,omitempty"`
	FolderFileCount   int              `json:"folder_file_count,omitempty"`

	// Missing is how many bytes of the list of tracks are after what was read of the
	// file (ParseMKVHeader). There may be more tracks in them than these.
	Missing int64 `json:"-"`
}

var videoExts = map[string]struct{}{
	".mkv": {}, ".mp4": {}, ".m4v": {}, ".webm": {}, ".avi": {},
	".ts": {}, ".m2ts": {}, ".mov": {}, ".ogm": {}, ".flv": {},
}

func IsVideoFilename(name string) bool {
	ext := strings.ToLower(path.Ext(name))
	_, ok := videoExts[ext]
	return ok
}

// ResolveFirstVideo finds the target video file to inspect: if remotePath is a
// directory, recursively walks the first branch until it finds a video file.
func ResolveFirstVideo(ctx context.Context, client *anitsu.Client, remotePath string) (string, int64, error) {
	remotePath = strings.Trim(remotePath, "/")
	listing, err := client.List(ctx, remotePath)
	if err != nil {
		// Not a directory -> treat as file and probe size.
		pr, perr := client.Probe(ctx, remotePath)
		if perr != nil {
			return "", 0, i18n.Errorf("inspect %q: %w", remotePath, perr)
		}
		return remotePath, pr.Total, nil
	}
	// BFS / shallow-first search for the first video file in the folder.
	queue := []*anitsu.DirectoryListing{listing}
	visited := 0
	for len(queue) > 0 && visited < 12 {
		cur := queue[0]
		queue = queue[1:]
		visited++

		// Prefer direct video files sorted naturally before descending into subdirs.
		var dirs []string
		var vids []anitsu.FileInfo
		for _, f := range cur.Files {
			if f.IsDirectory {
				dirs = append(dirs, paths.JoinRemote(cur.Path, f.Name))
			} else if IsVideoFilename(f.Name) {
				vids = append(vids, f)
			}
		}
		if len(vids) > 0 {
			best := vids[0]
			for _, v := range vids[1:] {
				if paths.NaturalCompare(v.Name, best.Name) < 0 {
					best = v
				}
			}
			return paths.JoinRemote(cur.Path, best.Name), best.Size, nil
		}
		for _, d := range dirs {
			if sub, serr := client.List(ctx, d); serr == nil {
				queue = append(queue, sub)
			}
		}
	}
	return "", 0, i18n.Errorf("no video file found in %q", remotePath)
}

// InspectLocal inspects a local video file using ffprobe (or native MKV fallback).
func InspectLocal(ctx context.Context, filePath string) (VideoInfo, error) {
	return InspectLocalWithFFprobe(ctx, filePath, "")
}

// InspectURLWithFFprobe inspects a loopback or remote HTTP media URL via
// ffprobe and returns metadata attributed to displayTarget and totalSize.
func InspectURLWithFFprobe(ctx context.Context, mediaURL, ffprobeBin, displayTarget string, totalSize int64) (VideoInfo, error) {
	if strings.TrimSpace(ffprobeBin) == "" {
		bin, err := exec.LookPath("ffprobe")
		if err != nil {
			return VideoInfo{}, err
		}
		ffprobeBin = bin
	}
	return runFFprobe(ctx, ffprobeBin, mediaURL, displayTarget, totalSize)
}

// InspectLocalWithFFprobe inspects a local video file using the given ffprobe
// binary path (falling back to PATH lookup and the native MKV/EBML parser).
func InspectLocalWithFFprobe(ctx context.Context, filePath, ffprobeBin string) (VideoInfo, error) {
	st, err := os.Stat(filePath)
	if err != nil {
		return VideoInfo{}, err
	}
	if strings.TrimSpace(ffprobeBin) == "" {
		if bin, lerr := exec.LookPath("ffprobe"); lerr == nil {
			ffprobeBin = bin
		}
	}
	if ffprobeBin != "" {
		info, ferr := runFFprobe(ctx, ffprobeBin, filePath, filePath, st.Size())
		if ferr == nil {
			return info, nil
		}
	}
	// Fallback: native EBML/MKV parser on first 512 KiB.
	f, err := os.Open(filePath)
	if err != nil {
		return VideoInfo{}, err
	}
	defer f.Close()
	buf := make([]byte, 512*1024)
	n, _ := io.ReadFull(f, buf)
	info, err := ParseMKVHeader(buf[:n], st.Size())
	if err != nil {
		return VideoInfo{}, i18n.Errorf("ffprobe isn't available, and the native parser failed: %w", err)
	}
	info.Target = filePath
	return info, nil
}

// InspectRemote inspects a remote Anitsu video (or first video inside a folder)
// using tiny HTTP Range requests via an ephemeral localhost proxy for ffprobe,
// falling back to the pure-Go MKV/EBML header parser if ffprobe is missing.
// When remotePath is a folder, also populates total folder size and video count.
func InspectRemote(ctx context.Context, client *anitsu.Client, remotePath string) (VideoInfo, error) {
	videoPath, size, err := ResolveFirstVideo(ctx, client, remotePath)
	if err != nil {
		return VideoInfo{}, err
	}
	if size <= 0 {
		if pr, perr := client.Probe(ctx, videoPath); perr == nil {
			size = pr.Total
		}
	}

	// If remotePath was a folder (different from resolved videoPath), scan folder
	// sizes concurrently in the background while probing the video header!
	var folderSumCh chan SizeSummary
	cleanTarget := strings.Trim(remotePath, "/")
	if cleanTarget != "" && cleanTarget != strings.Trim(videoPath, "/") {
		folderSumCh = make(chan SizeSummary, 1)
		scanCtx, scanCancel := context.WithTimeout(ctx, 10*time.Second)
		go func() {
			defer scanCancel()
			if files, serr := client.ScanFolder(scanCtx, cleanTarget, nil); serr == nil {
				folderSumCh <- SummarizeFiles([]string{cleanTarget}, files)
			} else {
				folderSumCh <- SizeSummary{}
			}
		}()
	}

	attachFolder := func(info VideoInfo) VideoInfo {
		if folderSumCh != nil {
			select {
			case sum := <-folderSumCh:
				info.FolderTotalBytes = sum.TotalBytes
				info.FolderVideoCount = sum.VideoFiles
				info.FolderFileCount = sum.TotalFiles
			case <-time.After(4 * time.Second):
			case <-ctx.Done():
			}
		}
		return info
	}

	info, err := InspectRemoteFile(ctx, client, videoPath, size)
	if err != nil {
		return VideoInfo{}, err
	}
	return attachFolder(info), nil
}

// InspectRemoteFile probes a specific remote video file using tiny HTTP Range
// requests via an ephemeral localhost proxy for ffprobe, falling back to the
// pure-Go MKV/EBML header parser if ffprobe is missing.
func InspectRemoteFile(ctx context.Context, client *anitsu.Client, videoPath string, size int64) (VideoInfo, error) {
	if size <= 0 {
		if pr, perr := client.Probe(ctx, videoPath); perr == nil {
			size = pr.Total
		}
	}
	// Primary path: ffprobe over an ephemeral localhost Range proxy with 1 MiB
	// LRU block caching & block-1 prefetch (cookie stays in-process).
	if ffprobeBin, err := exec.LookPath("ffprobe"); err == nil {
		probeCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
		defer cancel()
		proxyURL, closeProxy, perr := startRangeProxy(probeCtx, client, videoPath, size)
		if perr == nil {
			defer closeProxy()
			info, ferr := runFFprobe(probeCtx, ffprobeBin, proxyURL, videoPath, size)
			if ferr == nil {
				return info, nil
			}
		}
	}

	// Fallback path: fetch first 512 KiB via HTTP Range and parse MKV EBML natively.
	end := int64(512*1024 - 1)
	if size > 0 && end >= size {
		end = size - 1
	}
	resp, err := client.OpenDownload(ctx, videoPath, 0, end)
	if err != nil {
		return VideoInfo{}, i18n.Errorf("read remote header: %w", err)
	}
	defer resp.Body.Close()
	buf, err := io.ReadAll(io.LimitReader(resp.Body, 512*1024))
	if err != nil {
		return VideoInfo{}, err
	}
	info, err := ParseMKVHeader(buf, size)
	if err != nil {
		return VideoInfo{}, i18n.Errorf("native inspection needs an MKV, or `ffprobe` installed: %w", err)
	}
	info.Target = videoPath
	return info, nil
}

// Block cache settings for media probes (ffprobe over a remote file): 1 MiB
// blocks, read-ahead of up to 8 of them, and room for twice that.
const (
	ProbeBlockSize   = 1 << 20
	ProbeReadAhead   = 8
	ProbeCacheBlocks = 2 * ProbeReadAhead
	// probeHeadBytes and probeTailBytes are fetched as soon as a probe starts:
	// the head holds a container's header, and the tail holds Matroska's Cues
	// and Tags (mkvmerge writes them last; ffprobe seeks there for them) or
	// the index of an MP4 that was not made "faststart".
	probeHeadBytes = 2 << 20
	probeTailBytes = 1 << 20
)

// PrefetchProbeWindows starts fetching the head and the tail of a file of
// size bytes in parallel, before the probe asks for either.
func PrefetchProbeWindows(ctx context.Context, bra *BufferedBlockReaderAt, size int64) {
	bra.PrefetchRange(ctx, 0, probeHeadBytes)
	if size > probeHeadBytes {
		bra.PrefetchRange(ctx, size-probeTailBytes, probeTailBytes)
	}
}

func startRangeProxy(ctx context.Context, client *anitsu.Client, remotePath string, totalSize int64) (string, func(), error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", nil, err
	}
	ext := path.Ext(remotePath)
	if ext == "" {
		ext = ".mkv"
	}

	var bra *BufferedBlockReaderAt
	if totalSize > 0 {
		bra = NewBufferedBlockFuncReaderAt(totalSize, ProbeBlockSize, ProbeCacheBlocks, func(reqCtx context.Context, p []byte, off int64) (int, error) {
			end := off + int64(len(p)) - 1
			if end >= totalSize {
				end = totalSize - 1
			}
			resp, err := client.OpenDownload(reqCtx, remotePath, off, end)
			if err != nil {
				return 0, err
			}
			defer resp.Body.Close()
			return io.ReadFull(resp.Body, p)
		}).Bind(ctx, ProbeReadAhead)
		PrefetchProbeWindows(ctx, bra, totalSize)
	}

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if bra != nil {
			w.Header().Set("Accept-Ranges", "bytes")
			rs := io.NewSectionReader(&ctxReadSeekerAdapter{ctx: r.Context(), cra: bra}, 0, totalSize)
			http.ServeContent(w, r, "media"+ext, time.Time{}, rs)
			return
		}
		if r.Method == http.MethodHead {
			w.Header().Set("Accept-Ranges", "bytes")
			if totalSize > 0 {
				w.Header().Set("Content-Length", strconv.FormatInt(totalSize, 10))
			}
			w.WriteHeader(http.StatusOK)
			return
		}
		var start, end int64 = 0, -1
		if rng := r.Header.Get("Range"); strings.HasPrefix(rng, "bytes=") {
			spec := strings.TrimPrefix(rng, "bytes=")
			a, b, _ := strings.Cut(spec, "-")
			if v, err := strconv.ParseInt(strings.TrimSpace(a), 10, 64); err == nil && v >= 0 {
				start = v
			}
			if strings.TrimSpace(b) != "" {
				if v, err := strconv.ParseInt(strings.TrimSpace(b), 10, 64); err == nil && v >= start {
					end = v
				}
			}
		}
		resp, err := client.OpenDownload(r.Context(), remotePath, start, end)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()

		w.Header().Set("Accept-Ranges", "bytes")
		if cr := resp.Header.Get("Content-Range"); cr != "" {
			w.Header().Set("Content-Range", cr)
		}
		if cl := resp.Header.Get("Content-Length"); cl != "" {
			w.Header().Set("Content-Length", cl)
		}
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, resp.Body)
	})

	srv := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() { _ = srv.Serve(ln) }()
	cleanup := func() {
		cctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = srv.Shutdown(cctx)
		_ = ln.Close()
	}
	return fmt.Sprintf("http://%s/media%s", ln.Addr().String(), ext), cleanup, nil
}

type ctxReadSeekerAdapter struct {
	ctx context.Context
	cra ContextReaderAt
}

func (a *ctxReadSeekerAdapter) ReadAt(p []byte, off int64) (int, error) {
	return a.cra.ReadAtContext(a.ctx, p, off)
}

type ffprobeOut struct {
	Format struct {
		FormatName     string `json:"format_name"`
		FormatLongName string `json:"format_long_name"`
		Duration       string `json:"duration"`
		StartTime      string `json:"start_time"`
		Size           string `json:"size"`
		BitRate        string `json:"bit_rate"`
	} `json:"format"`
	Streams []struct {
		CodecType      string            `json:"codec_type"`
		CodecName      string            `json:"codec_name"`
		Profile        string            `json:"profile"`
		Width          int               `json:"width"`
		Height         int               `json:"height"`
		PixFmt         string            `json:"pix_fmt"`
		BitsPerRaw     string            `json:"bits_per_raw_sample"`
		ColorPrimaries string            `json:"color_primaries"`
		ColorTransfer  string            `json:"color_transfer"`
		AvgFrameRate   string            `json:"avg_frame_rate"`
		RFrameRate     string            `json:"r_frame_rate"`
		BitRate        string            `json:"bit_rate"`
		Channels       int               `json:"channels"`
		ChannelLayout  string            `json:"channel_layout"`
		SampleRate     string            `json:"sample_rate"`
		Disposition    map[string]int    `json:"disposition"`
		Tags           map[string]string `json:"tags"`
	} `json:"streams"`
	Chapters []json.RawMessage `json:"chapters"`
}

func runFFprobe(ctx context.Context, ffprobeBin, input, targetLabel string, knownSize int64) (VideoInfo, error) {
	cmd := exec.CommandContext(ctx, ffprobeBin,
		"-v", "error",
		"-print_format", "json",
		"-show_format",
		"-show_streams",
		"-show_chapters",
		"-analyzeduration", "1000000",
		"-probesize", "1500000",
		input,
	)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := childproc.Run(cmd); err != nil {
		said := strings.TrimSpace(stderr.String())
		switch {
		case ctx.Err() != nil: // which killed it
			return VideoInfo{}, context.Cause(ctx)
		case childproc.Killed(err):
			return VideoInfo{}, i18n.Errorf("the system ended ffprobe (%w), maybe for lack of memory", err)
		case said == "":
			return VideoInfo{}, fmt.Errorf("ffprobe: %w", err)
		}
		return VideoInfo{}, fmt.Errorf("ffprobe: %w (%s)", err, said)
	}

	var raw ffprobeOut
	if err := json.Unmarshal(stdout.Bytes(), &raw); err != nil {
		return VideoInfo{}, i18n.Errorf("decode ffprobe's output: %w", err)
	}

	info := VideoInfo{
		Target:       targetLabel,
		Container:    cleanContainer(raw.Format.FormatName, raw.Format.FormatLongName),
		FileSize:     knownSize,
		ChapterCount: len(raw.Chapters),
		Engine:       "ffprobe",
	}
	if info.FileSize <= 0 {
		info.FileSize, _ = strconv.ParseInt(raw.Format.Size, 10, 64)
	}
	info.DurationSec, _ = strconv.ParseFloat(raw.Format.Duration, 64)
	info.StartSec, _ = strconv.ParseFloat(raw.Format.StartTime, 64)
	info.OverallBitrateBPS, _ = strconv.ParseInt(raw.Format.BitRate, 10, 64)
	if info.OverallBitrateBPS <= 0 && info.FileSize > 0 && info.DurationSec > 0 {
		info.OverallBitrateBPS = int64((float64(info.FileSize) * 8.0) / info.DurationSec)
	}

	for _, st := range raw.Streams {
		lang := tagCI(st.Tags, "language")
		title := tagCI(st.Tags, "title")
		def := st.Disposition["default"] == 1
		forced := st.Disposition["forced"] == 1
		br, _ := strconv.ParseInt(st.BitRate, 10, 64)
		if br <= 0 {
			br, _ = strconv.ParseInt(tagCI(st.Tags, "bps"), 10, 64)
		}

		switch st.CodecType {
		case "video":
			// Skip attached cover art MJPEG/PNG streams
			if st.Disposition["attached_pic"] == 1 {
				continue
			}
			depth := inferBitDepth(st.BitsPerRaw, st.PixFmt, st.Profile)
			hdr := st.ColorPrimaries == "bt2020" || st.ColorTransfer == "smpte2084" || st.ColorTransfer == "arib-std-b67"
			fps := parseRatio(st.AvgFrameRate)
			if fps <= 0 || fps > 240 {
				fps = parseRatio(st.RFrameRate)
			}
			info.Video = append(info.Video, VideoStream{
				Codec:      NormalizeVideoCodec(st.CodecName),
				Profile:    st.Profile,
				Width:      st.Width,
				Height:     st.Height,
				FPS:        fps,
				BitDepth:   depth,
				PixFmt:     st.PixFmt,
				HDR:        hdr,
				BitrateBPS: br,
				Language:   lang,
				Title:      title,
				Default:    def,
			})
		case "audio":
			sr, _ := strconv.Atoi(st.SampleRate)
			codec := normalizeAudioCodec(st.CodecName)
			if codec == "DTS" && strings.Contains(strings.ToUpper(st.Profile), "MA") {
				codec = "DTS-HD MA"
			}
			info.Audio = append(info.Audio, AudioStream{
				Codec:      codec,
				Channels:   st.Channels,
				Layout:     st.ChannelLayout,
				SampleRate: sr,
				BitrateBPS: br,
				Language:   lang,
				Title:      title,
				Default:    def,
				Forced:     forced,
			})
		case "subtitle":
			info.Subtitles = append(info.Subtitles, SubtitleStream{
				Codec:    normalizeSubCodec(st.CodecName),
				Language: lang,
				Title:    title,
				Default:  def,
				Forced:   forced,
			})
		case "attachment":
			mime := strings.ToLower(tagCI(st.Tags, "mimetype"))
			fn := strings.ToLower(tagCI(st.Tags, "filename"))
			if strings.Contains(mime, "font") || strings.Contains(mime, "truetype") || strings.Contains(mime, "opentype") ||
				strings.HasSuffix(fn, ".ttf") || strings.HasSuffix(fn, ".otf") || strings.HasSuffix(fn, ".woff") || strings.HasSuffix(fn, ".ttc") {
				info.FontCount++
			}
		}
	}

	if len(info.Video) == 0 && len(info.Audio) == 0 && len(info.Subtitles) == 0 {
		return info, i18n.Error("no media track found")
	}
	info.Score = Evaluate(info)
	return info, nil
}

func inferBitDepth(bitsRaw, pixFmt, profile string) int {
	if n, err := strconv.Atoi(strings.TrimSpace(bitsRaw)); err == nil && n > 0 {
		return n
	}
	pf := strings.ToLower(pixFmt)
	pr := strings.ToLower(profile)
	switch {
	case strings.Contains(pf, "12le") || strings.Contains(pf, "12be") || strings.Contains(pr, "12"):
		return 12
	case strings.Contains(pf, "10le") || strings.Contains(pf, "10be") || strings.Contains(pf, "p010") || strings.Contains(pr, "10"):
		return 10
	case pf != "":
		return 8
	default:
		return 0
	}
}

func parseRatio(s string) float64 {
	numStr, denStr, ok := strings.Cut(strings.TrimSpace(s), "/")
	if !ok {
		v, _ := strconv.ParseFloat(s, 64)
		return v
	}
	num, err1 := strconv.ParseFloat(numStr, 64)
	den, err2 := strconv.ParseFloat(denStr, 64)
	if err1 != nil || err2 != nil || den == 0 {
		return 0
	}
	return num / den
}

func tagCI(tags map[string]string, key string) string {
	for k, v := range tags {
		if strings.EqualFold(k, key) {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func cleanContainer(shortName, longName string) string {
	s := strings.ToLower(shortName)
	switch {
	case strings.Contains(s, "matroska"):
		return "Matroska / MKV"
	case strings.Contains(s, "mp4") || strings.Contains(s, "mov"):
		return "MP4 / ISO-BMFF"
	case strings.Contains(s, "webm"):
		return "WebM"
	case strings.Contains(s, "mpegts"):
		return "MPEG-TS"
	case longName != "":
		return longName
	default:
		return shortName
	}
}

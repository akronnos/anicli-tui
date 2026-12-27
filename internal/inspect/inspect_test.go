package inspect

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"anicli-tui/internal/anitsu"
)

func TestQualityScoreRubricOrdering(t *testing.T) {
	// S-tier Blu-ray 1080p HEVC 10-bit + FLAC dual-audio + PT-BR ASS + fonts + chapters
	bluray := VideoInfo{
		FileSize:          1_200_000_000,
		DurationSec:       1440,
		OverallBitrateBPS: 6_600_000,
		Video: []VideoStream{{
			Codec: "HEVC", Width: 1920, Height: 1080, BitDepth: 10, FPS: 23.976, BitrateBPS: 5_200_000,
		}},
		Audio: []AudioStream{
			{Codec: "FLAC", Channels: 2, SampleRate: 48000, Language: "jpn"},
			{Codec: "AAC", Channels: 2, SampleRate: 48000, Language: "por", Title: "Português (BR)"},
		},
		Subtitles: []SubtitleStream{
			{Codec: "ASS/SSA", Language: "por", Title: "PT-BR Completa"},
		},
		FontCount:    12,
		ChapterCount: 5,
	}
	sBluray := Evaluate(bluray)
	if sBluray.Grade != "S" || sBluray.Total < 90 {
		t.Fatalf("expected S grade >= 90 for Blu-ray 10-bit release, got %+v", sBluray)
	}

	// Low-tier 480p low-bitrate 8-bit H.264 MP3 no subs
	low := VideoInfo{
		FileSize:          55_000_000,
		DurationSec:       1440,
		OverallBitrateBPS: 300_000,
		Video: []VideoStream{{
			Codec: "H.264", Width: 640, Height: 480, BitDepth: 8, FPS: 23.976, BitrateBPS: 220_000,
		}},
		Audio: []AudioStream{
			{Codec: "MP3", Channels: 2, SampleRate: 44100, Language: "jpn"},
		},
	}
	sLow := Evaluate(low)
	if sLow.Total >= 50 || sLow.Grade != "D" {
		t.Fatalf("expected D grade < 50 for low-bitrate 480p release, got %+v", sLow)
	}
	if sBluray.Total <= sLow.Total+40 {
		t.Fatalf("expected huge score gap: bluray=%d vs low=%d", sBluray.Total, sLow.Total)
	}
}

func TestInspectRealMKVLocalRemoteRangeAndNativeEBML(t *testing.T) {
	ffmpegBin, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not installed")
	}

	tmp := t.TempDir()
	subFile := filepath.Join(tmp, "ptbr.ass")
	assContent := `[Script Info]
Title: PT-BR Test
ScriptType: v4.00+

[V4+ Styles]
Format: Name, Fontname, Fontsize, PrimaryColour, SecondaryColour, OutlineColour, BackColour, Bold, Italic, Underline, StrikeOut, ScaleX, ScaleY, Spacing, Angle, BorderStyle, Outline, Shadow, Alignment, MarginL, MarginR, MarginV, Encoding
Style: Default,Arial,20,&H00FFFFFF,&H000000FF,&H00000000,&H00000000,0,0,0,0,100,100,0,0,1,2,2,2,10,10,10,1

[Events]
Format: Layer, Start, End, Style, Name, MarginL, MarginR, MarginV, Effect, Text
Dialogue: 0,0:00:00.00,0:00:01.00,Default,,0,0,0,,Hello world!
`
	if err := os.WriteFile(subFile, []byte(assContent), 0o644); err != nil {
		t.Fatal(err)
	}

	mkvPath := filepath.Join(tmp, "ep01.mkv")
	cmd := exec.Command(ffmpegBin,
		"-y",
		"-f", "lavfi", "-i", "color=c=blue:s=1280x720:r=24:d=2",
		"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000:duration=2",
		"-f", "lavfi", "-i", "sine=frequency=660:sample_rate=48000:duration=2",
		"-i", subFile,
		"-map", "0:v:0", "-map", "1:a:0", "-map", "2:a:0", "-map", "3:s:0",
		"-c:v", "libx264", "-pix_fmt", "yuv420p",
		"-c:a:0", "aac", "-metadata:s:a:0", "language=jpn", "-metadata:s:a:0", "title=Japonês",
		"-c:a:1", "aac", "-metadata:s:a:1", "language=por", "-metadata:s:a:1", "title=Português (BR)",
		"-c:s", "ass", "-metadata:s:s:0", "language=por", "-metadata:s:s:0", "title=PT-BR Completa",
		mkvPath,
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg generate sample mkv failed: %v (%s)", err, string(out))
	}

	rawMKV, err := os.ReadFile(mkvPath)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Test Pure-Go Native EBML/MKV parser directly (zero ffprobe dependency!)
	nativeInfo, err := ParseMKVHeader(rawMKV, int64(len(rawMKV)))
	if err != nil {
		t.Fatalf("ParseMKVHeader failed: %v", err)
	}
	if len(nativeInfo.Video) != 1 || nativeInfo.Video[0].Width != 1280 || nativeInfo.Video[0].Height != 720 || nativeInfo.Video[0].Codec != "H.264" {
		t.Fatalf("native video mismatch: %+v", nativeInfo.Video)
	}
	if len(nativeInfo.Audio) != 2 || len(nativeInfo.Subtitles) != 1 || nativeInfo.Subtitles[0].Codec != "ASS/SSA" {
		t.Fatalf("native tracks mismatch: audio=%+v subs=%+v", nativeInfo.Audio, nativeInfo.Subtitles)
	}

	// 2. Test InspectLocal (uses ffprobe when present)
	localInfo, err := InspectLocal(context.Background(), mkvPath)
	if err != nil {
		t.Fatalf("InspectLocal failed: %v", err)
	}
	if len(localInfo.Video) != 1 || len(localInfo.Audio) != 2 || len(localInfo.Subtitles) != 1 {
		t.Fatalf("InspectLocal tracks mismatch: %+v", localInfo)
	}
	if localInfo.Score.Total <= 0 || localInfo.Score.Grade == "" {
		t.Fatalf("expected valid quality score: %+v", localInfo.Score)
	}

	// 3. Test InspectRemote on a folder path via mock Anitsu HTTP Range server!
	var rangeReqs atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/files":
			p := r.URL.Query().Get("path")
			if p == "Animes/Letra T/TestAnime" {
				_ = json.NewEncoder(w).Encode(anitsu.DirectoryListing{
					Path: p,
					Files: []anitsu.FileInfo{
						{Name: "ep01.mkv", IsDirectory: false, Size: int64(len(rawMKV))},
					},
				})
				return
			}
			w.WriteHeader(http.StatusNotFound)
		case "/api/download":
			total := int64(len(rawMKV))
			rng := r.Header.Get("Range")
			if strings.HasPrefix(rng, "bytes=") {
				rangeReqs.Add(1)
				spec := strings.TrimPrefix(rng, "bytes=")
				a, b, _ := strings.Cut(spec, "-")
				start, _ := strconv.ParseInt(strings.TrimSpace(a), 10, 64)
				end := total - 1
				if strings.TrimSpace(b) != "" {
					if parsed, err := strconv.ParseInt(strings.TrimSpace(b), 10, 64); err == nil && parsed < total {
						end = parsed
					}
				}
				slice := rawMKV[start : end+1]
				w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, total))
				w.Header().Set("Content-Length", strconv.Itoa(len(slice)))
				w.WriteHeader(http.StatusPartialContent)
				_, _ = w.Write(slice)
				return
			}
			w.Header().Set("Content-Length", strconv.FormatInt(total, 10))
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(rawMKV)
		}
	}))
	defer srv.Close()

	client, err := anitsu.NewClientWithCookie(srv.URL, "sb-auth-auth-token.0=test")
	if err != nil {
		t.Fatal(err)
	}
	remInfo, err := InspectRemote(context.Background(), client, "Animes/Letra T/TestAnime")
	if err != nil {
		t.Fatalf("InspectRemote(folder) failed: %v", err)
	}
	if remInfo.Target != "Animes/Letra T/TestAnime/ep01.mkv" {
		t.Fatalf("unexpected resolved video target: %q", remInfo.Target)
	}
	if len(remInfo.Audio) != 2 || len(remInfo.Subtitles) != 1 || remInfo.Subtitles[0].Language != "por" {
		t.Fatalf("unexpected remote inspect tracks: %+v", remInfo)
	}
	if rangeReqs.Load() == 0 {
		t.Fatal("expected HTTP Range requests during remote inspection")
	}
	if remInfo.FolderTotalBytes != int64(len(rawMKV)) || remInfo.FolderVideoCount != 1 {
		t.Fatalf("expected folder total bytes=%d videoCount=1, got bytes=%d videos=%d", len(rawMKV), remInfo.FolderTotalBytes, remInfo.FolderVideoCount)
	}
}

func TestSummarizeFilesAndEstimatedTar(t *testing.T) {
	files := []anitsu.RemoteFile{
		{RemotePath: "Animes/Letra R/Re-Zero/S1/ep01.mkv", Size: 500 * 1024 * 1024},
		{RemotePath: "Animes/Letra R/Re-Zero/S1/ep02.mkv", Size: 700 * 1024 * 1024},
		{RemotePath: "Animes/Letra R/Re-Zero/S2/ep01.mkv", Size: 600 * 1024 * 1024},
		{RemotePath: "Animes/Letra R/Re-Zero/cover.jpg", Size: 200 * 1024},
	}
	sum := SummarizeFiles([]string{"Animes/Letra R/Re-Zero"}, files)
	if sum.TotalFiles != 4 || sum.VideoFiles != 3 {
		t.Fatalf("unexpected counts: %+v", sum)
	}
	wantVid := int64(1800 * 1024 * 1024)
	if sum.VideoBytes != wantVid || sum.AvgVideoBytes != 600*1024*1024 {
		t.Fatalf("unexpected video bytes/avg: %+v", sum)
	}
	if sum.MinVideoBytes != 500*1024*1024 || sum.MaxVideoBytes != 700*1024*1024 {
		t.Fatalf("unexpected min/max: %+v", sum)
	}
	if sum.EstimatedTar <= sum.TotalBytes {
		t.Fatalf("estimated tar.enc should exceed raw bytes: est=%d raw=%d", sum.EstimatedTar, sum.TotalBytes)
	}
	if len(sum.Subfolders) != 3 {
		t.Fatalf("expected 3 folder buckets, got %d: %+v", len(sum.Subfolders), sum.Subfolders)
	}
}

func TestNormalizeVideoCodecAliases(t *testing.T) {
	cases := map[string]string{
		"hevc":             "HEVC",
		"libx265":          "HEVC",
		"x265":             "HEVC",
		"H.265":            "HEVC",
		"hevc_nvenc":       "HEVC",
		"V_MPEGH/ISO/HEVC": "HEVC",
		"h264":             "H.264",
		"libx264":          "H.264",
		"h264_vaapi":       "H.264",
		"V_MPEG4/ISO/AVC":  "H.264",
		"av1":              "AV1",
		"libsvtav1":        "AV1",
		"av1_qsv":          "AV1",
		"av2":              "AV2",
		"av02":             "AV2",
		"libaom-av2":       "AV2",
		"h266":             "H.266",
		"H.266":            "H.266",
		"vvc":              "H.266",
		"libvvenc":         "H.266",
		"V_MPEGI/ISO/VVC":  "H.266",
		"libvpx-vp9":       "VP9",
		"libvpx":           "VP8",
		"mpeg-4":           "MPEG-4",
		"":                 "",
	}
	for in, want := range cases {
		if got := NormalizeVideoCodec(in); got != want {
			t.Errorf("NormalizeVideoCodec(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestRichness(t *testing.T) {
	for _, c := range []struct {
		codec  string
		height int
		kbps   int64
		want   float64
	}{
		{"h264", 1080, 6000, 1}, {"", 1080, 6000, 1}, {"x265", 1036, 3600, 1}, {"AV1", 1080, 3300, 1}, {"vp9", 720, 1950, 1},
		{"HEVC", 2160, 10800, 1}, {"AVC", 576, 600, .5}, {"xvid", 480, 1680, 1}, {"AVC", 1080, 0, 0},
	} {
		if got := Richness(c.codec, c.height, c.kbps*1000); got < c.want-.001 || got > c.want+.001 {
			t.Errorf("%s at %d lines and %d kbps: %f, want %f", c.codec, c.height, c.kbps, got, c.want)
		}
	}
	if got := VideoBitrate(1_000_000, 8); got != 850_000 {
		t.Errorf("the video has %d bits a second", got)
	}
	if !SameSize(1036, 1080) || !SameSize(576, 480) || SameSize(720, 1080) {
		t.Error("sizes of pictures")
	}
}

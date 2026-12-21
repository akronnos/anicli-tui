package transfer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/paths"
)

// MuxInput is one source file of a merge.
type MuxInput struct {
	Src   string        // local path or HTTP input URL
	Name  string        // for error messages
	Delay time.Duration // plays its tracks this much later (earlier when negative)
	// StartSec is subtracted from the input's timestamps. Set it only for
	// containers whose clock starts anywhere (MPEG-TS): elsewhere a track that
	// starts late is meant to.
	StartSec float64
}

// MuxTrackKind is the kind of a track taken from an input.
type MuxTrackKind int

const (
	MuxAudio MuxTrackKind = iota
	MuxSubtitle
)

func (k MuxTrackKind) spec() string {
	if k == MuxSubtitle {
		return "s"
	}
	return "a"
}

// MuxTrack is one audio or subtitle track of a merge's output.
type MuxTrack struct {
	Kind       MuxTrackKind
	Input      int    // index into MuxSpec.Inputs
	Index      int    // position among that input's tracks of the same kind
	Codec      string // as inspect names it
	Language   string // replaces the track's language when set
	Title      string // replaces the track's name when set
	SetDefault bool   // write the default flag as Default says instead of keeping the source's
	Default    bool
}

// MuxSpec describes one output of a merge. The first input gives the video,
// the chapters and the file's tags.
type MuxSpec struct {
	Inputs      []MuxInput
	Tracks      []MuxTrack
	Attachments []int   // inputs whose attachments (subtitle fonts) come along
	DurationSec float64 // how long the video plays; 0 when unknown
}

// ErrMergeSource reports that a source stopped being readable during a merge.
var ErrMergeSource = errors.New("a leitura de uma das fontes falhou")

// IsNoSpaceError reports whether an ffmpeg run failed because the disk is full.
func IsNoSpaceError(err error) bool {
	return err != nil && isFFmpegNoSpaceError(err, err.Error())
}

// MuxFile merges the tracks spec lists into a Matroska file at dstPath,
// copying every stream as it is. A source that stops being readable partway
// fails the merge with ErrMergeSource and leaves no dstPath behind. onProgress, when set, gets
// the share [0..1) done so far.
func MuxFile(ctx context.Context, ffmpegBin string, spec MuxSpec, dstPath string, tracker *Tracker, label string, onProgress func(float64)) error {
	if len(spec.Inputs) == 0 {
		return errors.New("nenhuma fonte para mesclar")
	}
	bin, err := ResolveFFmpeg(ffmpegBin)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dstPath), 0o755); err != nil {
		return err
	}
	run := ffmpegRun{
		bin:         bin,
		durationSec: spec.DurationSec,
		tracker:     tracker,
		label:       paths.SafeName(path.Base(strings.ReplaceAll(label, "\\", "/"))),
		onProgress:  onProgress,
	}
	for _, in := range spec.Inputs {
		run.merge = append(run.merge, mergeSource{src: in.Src, name: in.Name})
	}
	return run.run(ctx, buildMuxArgs(spec, dstPath), dstPath, "mux")
}

func buildMuxArgs(spec MuxSpec, dstPath string) []string {
	args := []string{
		"-y",
		"-hide_banner",
		"-loglevel", "error",
		"-progress", "pipe:1",
		"-nostats",
		// Without this ffmpeg moves every input to start at 0 on its own, so a
		// file whose only track starts late (a dub in an .mka) would play
		// early against the video.
		"-copyts",
	}
	for _, in := range spec.Inputs {
		if isHTTPInput(in.Src) {
			args = append(args, "-reconnect", "1", "-reconnect_delay_max", strconv.Itoa(httpInputReconnectDelayMax))
		}
		if off := in.Delay.Seconds() - in.StartSec; off != 0 {
			args = append(args, "-itsoffset", strconv.FormatFloat(off, 'f', 6, 64))
		}
		args = append(args, "-i", in.Src)
	}

	args = append(args, "-map", "0:V")
	for _, t := range spec.Tracks {
		args = append(args, "-map", fmt.Sprintf("%d:%s:%d", t.Input, t.Kind.spec(), t.Index))
	}
	for _, i := range spec.Attachments {
		args = append(args, "-map", fmt.Sprintf("%d:t?", i))
	}
	args = append(args, "-map_metadata", "0", "-map_chapters", "0", "-c", "copy")

	var count [2]int
	for _, t := range spec.Tracks {
		out := fmt.Sprintf(":%s:%d", t.Kind.spec(), count[t.Kind])
		count[t.Kind]++
		if t.Kind == MuxSubtitle {
			if to := matroskaSubtitleCodec(t.Codec); to != "" {
				args = append(args, "-c"+out, to)
			}
		}
		if t.Language != "" {
			args = append(args, "-metadata:s"+out, "language="+t.Language)
		}
		if t.Title != "" {
			args = append(args, "-metadata:s"+out, "title="+t.Title)
		}
		if t.SetDefault {
			flag := "-default"
			if t.Default {
				flag = "+default"
			}
			args = append(args, "-disposition"+out, flag)
		}
		if spec.Inputs[t.Input].Delay < 0 {
			// Moved earlier, the track's first packets can fall before 0.
			// Matroska has no room there, so ffmpeg would push everything
			// else later instead, chapters excepted.
			args = append(args, "-bsf"+out, beforeZeroFilter(t.Kind))
		}
	}
	return append(args,
		"-max_muxing_queue_size", "1024",
		"-f", "matroska",
		dstPath,
	)
}

// beforeZeroFilter returns the bitstream filter for a track moved earlier:
// what ends before 0 goes, and a subtitle line already showing at 0 stays
// for the rest of its time.
func beforeZeroFilter(kind MuxTrackKind) string {
	if kind == MuxSubtitle {
		return "noise=drop='lte((pts+duration)*tb,0)',setts=duration='if(lt(PTS,0),DURATION+PTS,DURATION)':ts='max(TS,0)'"
	}
	return "noise=drop='lt(pts*tb,0)'"
}

// remoteRampBytes is how much RemoteOpener reads over one connection before
// it opens the parallel ones.
const remoteRampBytes = 2 << 20

// RemoteOpener opens an Anitsu Cloud file for reading from any offset. A
// probe or a seek only costs one request over a warm connection; a reader
// that keeps going gets parallel Range requests, like the other downloads.
type RemoteOpener struct {
	Client     *anitsu.Client
	RemotePath string
	Size       int64
	Threads    int
	ChunkBytes int64
	RAMBytes   int64
	Tracker    *Tracker
}

// Open returns the file from byte off on.
func (o *RemoteOpener) Open(ctx context.Context, off int64) (io.ReadCloser, error) {
	first, err := OpenWithIdleTimeout(ctx, func(bodyCtx context.Context) (io.ReadCloser, error) {
		return o.Client.OpenPlaybackFrom(bodyCtx, o.RemotePath, off)
	})
	if err != nil {
		return nil, err
	}
	next := off + remoteRampBytes
	if o.Threads < 2 || o.Size-next < o.ChunkBytes {
		return first, nil
	}
	return &rampReader{ctx: ctx, o: o, cur: first, left: remoteRampBytes, next: next}, nil
}

// OpenWithIdleTimeout opens a stream whose reads fail with
// ErrReadIdleTimeout when no bytes arrive for GetReadIdleTimeout.
func OpenWithIdleTimeout(ctx context.Context, open func(context.Context) (io.ReadCloser, error)) (io.ReadCloser, error) {
	bodyCtx, cancel := context.WithCancel(ctx)
	rc, err := open(bodyCtx)
	if err != nil {
		cancel()
		return nil, err
	}
	return &idleTimeoutBody{ctx: ctx, body: rc, cancel: cancel}, nil
}

// rampReader reads the first left bytes from cur, then the rest from an
// OrderedRangeReader starting at next.
type rampReader struct {
	ctx  context.Context
	o    *RemoteOpener
	cur  io.ReadCloser
	left int64
	next int64
	ring bool
}

func (r *rampReader) Read(p []byte) (int, error) {
	if !r.ring && r.left == 0 {
		_ = r.cur.Close()
		base := r.next
		r.cur = NewFuncOrderedRangeReader(r.ctx, r.o.Size-base, r.o.Threads, r.o.ChunkBytes, r.o.RAMBytes, r.o.Tracker,
			func(ctx context.Context, start, end int64, dst []byte) error {
				return fetchRemoteRange(ctx, r.o.Client, r.o.RemotePath, r.o.Size, base+start, base+end, dst)
			})
		r.ring = true
	}
	if !r.ring && int64(len(p)) > r.left {
		p = p[:r.left]
	}
	n, err := r.cur.Read(p)
	if !r.ring {
		r.left -= int64(n)
	}
	return n, err
}

func (r *rampReader) Close() error { return r.cur.Close() }

package transfer

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/childproc"
	"anicli-tui/internal/i18n"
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

	// Parts, of a source cut differently from the video, are what to play and
	// when, in place of Delay: they follow each other from 0 to the end. Its
	// audio is encoded again.
	Parts         []MuxPart
	VideoAudio    int     // the video's audio track that fills in where Video says so
	VideoStartSec float64 // where in the output the video begins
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
	Channels   int    // of an audio track; 0 when unknown
	SampleRate int    // of an audio track; 0 when unknown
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
var ErrMergeSource = i18n.Error("reading one of the sources failed")

// IsNoSpaceError reports whether an ffmpeg run failed because the disk is full.
func IsNoSpaceError(err error) bool {
	return err != nil && isFFmpegNoSpaceError(err, err.Error())
}

// MuxFile merges the tracks spec lists into a Matroska file at dstPath,
// copying every stream as it is, but for the audio of a source in parts. A
// source that stops being readable partway fails the merge with ErrMergeSource
// and leaves no dstPath behind. onProgress, when set, gets the share [0..1)
// done so far.
func MuxFile(ctx context.Context, ffmpegBin string, spec MuxSpec, dstPath string, tracker *Tracker, label string, onProgress func(float64)) error {
	if len(spec.Inputs) == 0 {
		return i18n.Error("no source to merge")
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
	if len(spec.Inputs) == 1 {
		run.src, run.mergeName = spec.Inputs[0].Src, spec.Inputs[0].Name
		args := append([]string{"-progress", "pipe:1", "-nostats"}, muxSourceArgs(spec, 0)...)
		return run.run(ctx, append(args, "-y", dstPath), dstPath, "mux")
	}
	return run.join(ctx, spec, dstPath)
}

func mergeSourceError(label, cause string) error {
	return i18n.Errorf("ffmpeg (%s): %w; the incomplete file was discarded (%s)", label, ErrMergeSource, cause)
}

// join merges the inputs of spec into dstPath: an ffmpeg for each writes the
// tracks taken from it to a pipe, and one more writes the file from the
// joined streams, with its index.
func (r ffmpegRun) join(ctx context.Context, spec MuxSpec, dstPath string) (err error) {
	ctx, cancel := context.WithCancelCause(ctx)
	var sources []*muxSource
	defer func() {
		cancel(nil)
		for _, s := range sources {
			_ = s.wait()
		}
		if err != nil {
			_ = os.Remove(dstPath)
		}
	}()
	var streams []io.Reader
	for i, in := range spec.Inputs {
		if i > 0 && !spec.uses(i) {
			continue
		}
		s := &muxSource{input: i, run: ffmpegRun{bin: r.bin, src: in.Src, mergeName: in.Name, label: r.label}}
		if err := s.start(ctx, append(muxSourceArgs(spec, i), "pipe:1")); err != nil {
			return err
		}
		sources = append(sources, s)
		streams = append(streams, s.stdout)
	}
	read, write, err := os.Pipe()
	if err != nil {
		return err
	}
	growPipe(read)
	r.src, r.stdin = "pipe:0", read
	out := &joinOutput{w: write}
	joined := make(chan error, 1)
	go func() {
		err := joinMatroska(out, streams, func(tracks []int) [][2]int { return spec.trackOrder(sources, tracks) },
			func(i int) error { return sources[i].wait() })
		if err != nil && !out.failed {
			cancel(err) // before ffmpeg takes the end of the pipe for that of the file
		}
		_ = write.Close()
		joined <- err
	}()
	outErr := r.run(ctx, []string{
		"-progress", "pipe:1", "-nostats", "-hide_banner", "-loglevel", "error",
		"-copyts", "-f", "matroska", "-i", "pipe:0",
		"-map", "0", "-c", "copy",
		"-max_muxing_queue_size", "1024",
		"-f", "matroska", "-y", dstPath,
	}, dstPath, "mux")
	stopped := context.Cause(ctx) // nil when ffmpeg ended by itself
	cancel(nil)
	joinErr := <-joined
	return cmp.Or(stopped, outErr, joinErr)
}

// joinOutput notes when writing fails: the ffmpeg reading it is gone, and its
// own error says why.
type joinOutput struct {
	w      io.Writer
	failed bool
}

func (o *joinOutput) Write(p []byte) (int, error) {
	n, err := o.w.Write(p)
	o.failed = o.failed || err != nil
	return n, err
}

// uses reports whether anything is taken from input i.
func (spec MuxSpec) uses(i int) bool {
	return slices.Contains(spec.Attachments, i) || slices.ContainsFunc(spec.Tracks, func(t MuxTrack) bool { return t.Input == i })
}

// trackOrder returns where each output track comes from: the source, and the
// position among the tracks it wrote, of which tracks has the counts.
func (spec MuxSpec) trackOrder(sources []*muxSource, tracks []int) [][2]int {
	var order [][2]int
	next := make([]int, len(sources))
	own := 0
	for _, t := range spec.Tracks {
		if t.Input == 0 {
			own++
		}
	}
	for ; next[0] < tracks[0]-own; next[0]++ { // the video comes first
		order = append(order, [2]int{0, next[0]})
	}
	for _, t := range spec.Tracks {
		s := slices.IndexFunc(sources, func(s *muxSource) bool { return s.input == t.Input })
		order = append(order, [2]int{s, next[s]})
		next[s]++
	}
	return order
}

// muxSource is the ffmpeg that reads one of the inputs being joined.
type muxSource struct {
	input  int
	run    ffmpegRun
	cmd    *exec.Cmd
	stdout io.ReadCloser

	stderr   sync.WaitGroup
	log      ffmpegStderr
	inputErr string
	done     bool
	err      error
}

func (s *muxSource) start(ctx context.Context, args []string) error {
	s.cmd = exec.CommandContext(ctx, s.run.bin, args...)
	stderr, err := s.cmd.StderrPipe()
	if err == nil {
		s.stdout, err = s.cmd.StdoutPipe()
	}
	if err == nil {
		err = childproc.Start(s.cmd)
	}
	if err != nil {
		return i18n.Errorf("start ffmpeg: %w", err)
	}
	growPipe(s.stdout)
	lowerProcessPriority(s.cmd.Process.Pid)
	s.stderr.Go(func() { s.inputErr = s.run.watchStderr(stderr, &s.log) })
	return nil
}

// wait returns how reading the source went, once its output was read to the
// end or its context is over.
func (s *muxSource) wait() error {
	if s.done {
		return s.err
	}
	s.done = true
	s.stderr.Wait()
	err := s.cmd.Wait()
	switch msg := s.log.summary(); {
	case s.inputErr != "":
		s.err = mergeSourceError(s.run.label, s.inputErr)
	case err != nil && msg != "":
		s.err = fmt.Errorf("ffmpeg (%s): %s: %w (%s)", s.run.label, s.run.mergeName, err, msg)
	case err != nil:
		s.err = fmt.Errorf("ffmpeg (%s): %s: %w", s.run.label, s.run.mergeName, err)
	}
	return s.err
}

// muxSourceArgs returns the arguments that copy what spec takes from input i,
// without the output's name.
func muxSourceArgs(spec MuxSpec, i int) []string {
	in := spec.Inputs[i]
	args := []string{
		"-hide_banner",
		"-loglevel", "error",
		// Without this ffmpeg moves every input to start at 0 on its own, so a
		// file whose only track starts late (a dub in an .mka) would play
		// early against the video.
		"-copyts",
	}
	args = append(args, httpInputArgs(in.Src)...)
	if off := in.Delay.Seconds() - in.StartSec; off != 0 {
		args = append(args, "-itsoffset", strconv.FormatFloat(off, 'f', 6, 64))
	}
	args = append(args, "-i", in.Src)
	parts := len(in.Parts) > 0
	if parts && slices.ContainsFunc(spec.Tracks, func(t MuxTrack) bool { return t.Input == i && t.Kind == MuxAudio }) {
		args = append(args, partInputs(spec, in)...)
	}

	chapters := "-1"
	if i == 0 {
		chapters = "0"
		args = append(args, "-map", "0:V")
	}
	var tracks []MuxTrack
	for _, t := range spec.Tracks {
		if t.Input == i {
			from := fmt.Sprintf("0:%s:%d", t.Kind.spec(), t.Index)
			if parts && t.Kind == MuxAudio {
				from = fmt.Sprintf("[a%d]", len(tracks))
			}
			tracks = append(tracks, t)
			args = append(args, "-map", from)
		}
	}
	if parts {
		if graph := partGraph(in, tracks); graph != "" {
			args = append(args, "-filter_complex", graph)
		}
	}
	if slices.Contains(spec.Attachments, i) {
		args = append(args, "-map", "0:t?")
	}
	args = append(args, "-map_chapters", chapters, "-c", "copy")
	if len(spec.Inputs) > 1 {
		// The last ffmpeg moves all tracks together when one starts before 0;
		// each on its own would leave them out of step.
		args = append(args, "-avoid_negative_ts", "disabled")
	}

	var count [2]int
	for _, t := range tracks {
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
		} else if len(spec.Inputs) > 1 {
			// Changes nothing, but keeps ffmpeg from giving the first track of
			// each source the default flag when none of them has it.
			args = append(args, "-disposition"+out, "+0")
		}
		if parts {
			if t.Kind == MuxAudio {
				args = append(args, partEncoder(t, out)...)
			} else {
				args = append(args, "-bsf"+out, partTimes(in, t.Codec))
			}
		} else if in.Delay < 0 {
			// Moved earlier, the track's first packets can fall before 0.
			// Matroska has no room there, so ffmpeg would push everything
			// else later instead, chapters excepted.
			args = append(args, "-bsf"+out, beforeZeroFilter(t.Kind))
		}
	}
	return append(args,
		"-max_muxing_queue_size", "1024",
		"-f", "matroska",
	)
}

func httpInputArgs(src string) []string {
	if !isHTTPInput(src) {
		return nil
	}
	return []string{"-reconnect", "1", "-reconnect_delay_max", strconv.Itoa(httpInputReconnectDelayMax)}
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

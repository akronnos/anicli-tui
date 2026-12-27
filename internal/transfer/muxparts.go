package transfer

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// MuxPart is a stretch of the output that an input fills, of a source that was
// cut differently from the video: no single delay puts all of it in step.
type MuxPart struct {
	Start, End float64 // seconds of the output
	Later      float64 // how much later than in the source it plays
	// Video says that the source has nothing here. The sound is the video's
	// own, and there are no subtitles.
	Video bool
}

// source returns the seconds of the source that p plays.
func (p MuxPart) source() (start, end float64) { return p.Start - p.Later, p.End - p.Later }

// partFade hides the click of two sounds that don't meet, in seconds.
const partFade = 0.005

// RecodedAs names the codec that a track of a source in parts comes out in, as
// it has to be put together again: what is lossless stays so.
func RecodedAs(codec string) string {
	if losslessAudio(codec) {
		return "FLAC"
	}
	return "Opus"
}

// partInputs are the pieces of the video that fill in for a source: an input
// of ffmpeg for each, after the source's own.
func partInputs(spec MuxSpec, in MuxInput) (args []string) {
	video := spec.Inputs[0]
	for _, p := range in.Parts {
		if !p.Video {
			continue
		}
		args = append(args, httpInputArgs(video.Src)...)
		if at := p.Start - in.VideoStartSec; at > partFade {
			args = append(args, "-ss", seconds(at))
		}
		args = append(args, "-i", video.Src)
	}
	return args
}

// partGraph is the filter that puts the audio tracks of in together from its
// parts. Track n comes out as [an].
func partGraph(in MuxInput, tracks []MuxTrack) string {
	var graph []string
	for n, t := range tracks {
		if t.Kind != MuxAudio {
			continue
		}
		format := "aformat=sample_rates=48000"
		if RecodedAs(t.Codec) == "FLAC" && t.SampleRate > 0 {
			format = "aformat=sample_rates=" + strconv.Itoa(t.SampleRate)
		}
		if l := channelLayout(t.Channels); l != "" {
			format += ":channel_layouts=" + l
		}
		var all strings.Builder
		fill := 0
		for i, p := range in.Parts {
			length := p.End - p.Start
			from, cut := fmt.Sprintf("0:a:%d", t.Index), ""
			if p.Video {
				fill++
				from, cut = fmt.Sprintf("%d:a:%d", fill, in.VideoAudio), fmt.Sprintf("asetpts=PTS-STARTPTS+(%s)/TB", seconds(max(0, in.VideoStartSec-p.Start)))
			} else {
				start, end := p.source()
				cut = fmt.Sprintf("atrim=start=%s:end=%s,asetpts=PTS-(%s)/TB", seconds(max(0, start)), seconds(end), seconds(start))
			}
			// Each part lasts what it should even if the source has holes or
			// ends early, or all that follows would be out of step.
			graph = append(graph, fmt.Sprintf("[%s]%s,%s,aresample=async=1:first_pts=0,apad=whole_dur=%s,atrim=end=%s,afade=t=in:d=%g,afade=t=out:st=%s:d=%g[a%dp%d]",
				from, cut, format, seconds(length), seconds(length), partFade, seconds(max(0, length-partFade)), partFade, n, i))
			fmt.Fprintf(&all, "[a%dp%d]", n, i)
		}
		graph = append(graph, fmt.Sprintf("%sconcat=n=%d:v=0:a=1[a%d]", &all, len(in.Parts), n))
	}
	return strings.Join(graph, ";")
}

// partEncoder returns the options that encode the audio track with the output
// specifier out.
func partEncoder(t MuxTrack, out string) []string {
	if RecodedAs(t.Codec) == "FLAC" {
		return []string{"-c" + out, "flac"}
	}
	// Enough for another pass over lossy sound not to be heard.
	kbps := min(512, 96*max(1, t.Channels))
	if t.Channels == 0 {
		kbps = 192
	}
	return []string{"-c" + out, "libopus", "-b" + out, strconv.Itoa(kbps) + "k"}
}

func channelLayout(channels int) string {
	all := []string{"mono", "stereo", "3.0", "quad", "5.0", "5.1", "6.1", "7.1"} // those that libopus takes
	if channels < 1 || channels > len(all) {
		return ""
	}
	return all[channels-1]
}

// partTimes returns the bitstream filter that moves the packets of a subtitle
// track to where their part plays. Lines of what was cut out go, but one that
// shows mostly after it begins there.
func partTimes(in MuxInput, codec string) string {
	parts := slices.DeleteFunc(slices.Clone(in.Parts), func(p MuxPart) bool { return p.Video })
	if len(parts) == 0 {
		return "noise=drop=1"
	}
	var gone []string
	last := len(parts) - 1
	first, _ := parts[last].source()
	ts, length := later(first, parts[last]), shorter(first)
	for i := last; i >= 0; i-- {
		start, end := parts[i].source()
		if i < last {
			ts = fmt.Sprintf("if(lt(TS*TB,%s),%s,%s)", seconds(end), later(start, parts[i]), ts)
			length = fmt.Sprintf("if(lt(TS*TB,%s),%s,%s)", seconds(end), shorter(start), length)
		}
		before := ""
		if i > 0 {
			_, e := parts[i-1].source()
			before = fmt.Sprintf("gte(pts*tb,%s)*", seconds(e))
		}
		gone = append(gone, fmt.Sprintf("%slte((pts+duration/2)*tb,%s)", before, seconds(start)))
	}
	moved := fmt.Sprintf("setts=duration='%s':ts='%s'", length, ts)
	if pictures := codec == "PGS" || codec == "VobSub"; pictures {
		return moved // one that is left out may be what takes another off the screen
	}
	return "noise=drop='" + strings.Join(gone, "+") + "'," + moved
}

func later(start float64, p MuxPart) string {
	return fmt.Sprintf("max(TS,%s/TB)+(%s)/TB", parenthesis(start), seconds(p.Later))
}

func shorter(start float64) string {
	return fmt.Sprintf("max(0,DURATION-max(0,%s/TB-TS))", parenthesis(start))
}

func parenthesis(s float64) string { return "(" + seconds(s) + ")" }

func seconds(s float64) string { return strconv.FormatFloat(s, 'f', 4, 64) }

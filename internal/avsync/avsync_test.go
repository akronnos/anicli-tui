package avsync

import (
	"context"
	"fmt"
	"math"
	"math/rand/v2"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// noise is pink-ish noise whose loudness wanders, like a soundtrack: no
// stretch of it repeats.
func noise(n int, seed uint64) []float32 {
	r := rand.New(rand.NewPCG(seed, 1))
	out := make([]float32, n)
	var lp float64
	for i := range out {
		lp = 0.9*lp + 0.1*r.NormFloat64()
		env := 0.2 + 0.8*math.Abs(math.Sin(float64(i)/Rate*1.7)*math.Sin(float64(i)/Rate*0.31))
		out[i] = float32(lp * env * 0.5)
	}
	return out
}

func TestBestMatch(t *testing.T) {
	other := noise(30*Rate, 1)
	hiss := noise(10*Rate, 9)
	const lag = 12345
	ref := make([]float32, 10*Rate)
	for i := range ref {
		ref[i] = 0.5*other[lag+i] + 0.1*hiss[i] // quieter, and not alone
	}
	if m := bestMatch(ref, other); m.lag != lag || m.score < 0.9 || m.rival > 0.3 {
		t.Errorf("found %+v, want lag %d", m, lag)
	}
	if m := bestMatch(ref, noise(30*Rate, 2)); m.score >= minScore && m.rival <= maxRival {
		t.Errorf("unrelated audio matched: %+v", m)
	}
	if m := bestMatch(ref, other[:len(ref)-1]); m.lag != -1 {
		t.Errorf("a window shorter than the reference matched: %+v", m)
	}
}

// gen writes an audio file with ffmpeg and returns it as a Track.
func gen(t *testing.T, dir, name string, args ...string) Track {
	t.Helper()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg isn't available")
	}
	p := filepath.Join(dir, name)
	if out, err := exec.Command("ffmpeg", append(append([]string{"-nostdin", "-v", "error", "-y"}, args...), p)...).CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg %v: %v\n%s", args, err, out)
	}
	out, err := exec.Command("ffprobe", "-v", "error", "-show_entries", "format=duration", "-of", "csv=p=0", p).Output()
	if err != nil {
		t.Fatal(err)
	}
	d, _ := strconv.ParseFloat(strings.TrimSpace(string(out)), 64)
	return Track{Src: p, Duration: d}
}

const soundtrack = "anoisesrc=d=80:c=pink:r=48000:a=0.5:s=7,volume='0.2+0.8*abs(sin(t*1.7)*sin(t*0.31))':eval=frame"

func TestMeasure(t *testing.T) {
	dir := t.TempDir()
	ref := gen(t, dir, "ref.mka", "-f", "lavfi", "-i", soundtrack, "-c:a", "flac")
	measure := func(other Track) Result {
		t.Helper()
		r, err := Measure(context.Background(), Options{FFmpeg: "ffmpeg", Ref: ref, Other: other})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}

	// Another encode, quieter and 0.75 s late: it must play 0.75 s earlier.
	late := gen(t, dir, "late.m4a", "-f", "lavfi", "-i", soundtrack, "-af", "adelay=750:all=1,volume=-6dB", "-c:a", "aac", "-b:a", "96k")
	if r := measure(late); len(r.Points) != 3 || r.Change != nil || math.Abs(r.Delay+0.75) > 0.002 {
		t.Errorf("late: %+v", r)
	}

	// 2 s missing from 40 s on: in step before, 2 s early after.
	cut := gen(t, dir, "cut.mka", "-f", "lavfi", "-i", soundtrack, "-filter_complex",
		"[0:a]atrim=0:40,asetpts=PTS-STARTPTS[a];[0:a]atrim=42,asetpts=PTS-STARTPTS[b];[a][b]concat=n=2:v=0:a=1", "-c:a", "libopus")
	r := measure(cut)
	if c := r.Change; c == nil || c.Gradual || math.Abs(c.From) > 0.002 || math.Abs(c.To-2) > 0.002 || c.After > 40 || c.Before < 40 || r.Delay != c.From {
		t.Errorf("cut: %+v %+v", r, r.Change)
	}

	if r := measure(gen(t, dir, "other.mka", "-f", "lavfi", "-i", strings.Replace(soundtrack, "s=7", "s=8", 1), "-c:a", "flac")); r.Measured() {
		t.Errorf("unrelated audio was measured: %+v", r)
	}

	short := gen(t, dir, "short.mka", "-f", "lavfi", "-i", "anoisesrc=d=20", "-c:a", "flac")
	if _, err := Measure(context.Background(), Options{FFmpeg: "ffmpeg", Ref: short, Other: short}); err == nil {
		t.Error("a 20 s file was measured")
	}
	if _, err := Measure(context.Background(), Options{FFmpeg: "ffmpeg", Ref: ref, Other: Track{Src: filepath.Join(dir, "missing.mka"), Duration: 80}}); err == nil {
		t.Error("a missing file was measured")
	}
}

// A long search goes piece by piece: nothing may fall between two of them, and
// the best fit of all counts.
func TestBetween(t *testing.T) {
	dir := t.TempDir()
	ref := gen(t, dir, "ref.mka", "-f", "lavfi", "-i", soundtrack, "-c:a", "flac")
	m := measurer{o: Options{FFmpeg: "ffmpeg", Ref: ref, Other: ref}}
	for _, lag := range []float64{0.5, 20.93, 20.95, 20.97, 20.99, 21, 21.02, 23} { // a piece is 21 s
		at := 10 + offGrid + lag
		p, ok, err := m.between(t.Context(), at, -25, at-10-0.5)
		if err != nil || !ok || math.Abs(p.Delay) > 0.001 {
			t.Errorf("%g s after the search begins: %+v, %v, %v", lag, p, ok, err)
		}
	}

	// The scene at 30 s plays at 5 s, and under a hiss again at 50 s.
	m.o.Other = gen(t, dir, "twice.mka", "-f", "lavfi", "-i", soundtrack, "-f", "lavfi", "-i", "anoisesrc=d=80:c=white:r=48000:a=0.1:s=5", "-f", "lavfi", "-i", strings.Replace(soundtrack, "s=7", "s=8", 1),
		"-filter_complex", "[0:a]asplit[a][b];[a]atrim=30:50,asetpts=PTS-STARTPTS[x];[b]atrim=30:50,asetpts=PTS-STARTPTS[c];[1:a]atrim=0:20[h];[c][h]amix=inputs=2:normalize=0[y];"+
			"[2:a]asplit[d][e];[d]atrim=0:5[before];[e]atrim=30:55,asetpts=PTS-STARTPTS[middle];[before][x][middle][y]concat=n=4:v=0:a=1", "-c:a", "flac")
	p, ok, err := m.between(t.Context(), 35+offGrid, -25, 35)
	if err != nil || !ok || math.Abs(p.Delay-25) > 0.001 || p.Score < 0.95 {
		t.Errorf("the clean one of two: %+v, %v, %v", p, ok, err)
	}
	m.o.Ref, m.o.Other = m.o.Other, ref // and both are found when they are asked for
	for at, want := range map[float64]float64{10: -25, 55: 20} {
		if p, ok, err := m.at(t.Context(), at+offGrid, want); err != nil || !ok || math.Abs(p.Delay-want) > 0.001 {
			t.Errorf("at %g s: %+v, %v, %v", at, p, ok, err)
		}
	}
}

// How well two versions fit is judged where they really lie: an encoder may
// have moved one by some milliseconds.
func TestAlike(t *testing.T) {
	other := noise(40*Rate, 1)
	ref := other[5*Rate : 35*Rate]
	for _, moved := range []int{0, 100, -100} {
		fits := alike(ref, other, 5*Rate-moved)
		sum := 0.0
		for _, f := range fits {
			sum += f
		}
		if mean := sum / float64(len(fits)); len(fits) != 30*ticksASec || mean < 0.9 {
			t.Errorf("moved by %d samples: %d ticks, alike by %.2f", moved, len(fits), mean)
		}
	}
	sum := 0.0
	for _, f := range alike(ref, noise(40*Rate, 2), 5*Rate) {
		sum += f
	}
	if mean := sum / (30 * ticksASec); math.Abs(mean) > 0.05 {
		t.Errorf("unrelated: alike by %.2f", mean)
	}
}

func TestUnexplained(t *testing.T) {
	const s = ticksASec
	fits, sound := make([]float64, 400*s), make([]float64, 400*s)
	for i := range fits {
		fits[i], sound[i] = 0.5, 0.1
	}
	foreign := func(from, to int) {
		clear(fits[from*s : to*s])
	}
	foreign(20, 25) // too short to tell
	if where, total := unexplained(fits, sound, 200*s, 0); where != 0 || total != 0 {
		t.Errorf("nothing: %.1f, %.1f", where, total)
	}
	foreign(100, 300) // the change is put in the middle of it, with 30 s that only the reference has
	where, total := unexplained(fits, sound, 160*s, 30*s)
	if math.Abs(total-170) > 8 || math.Abs(where-240) > 4 {
		t.Errorf("another episode: look at %.1f s, %.1f s in all", where, total)
	}
	clear(sound[100*s : 300*s]) // silence is no sign of anything
	if _, total := unexplained(fits, sound, 160*s, 30*s); total != 0 {
		t.Errorf("silence: %.1f s", total)
	}
}

func TestSeconds(t *testing.T) {
	for d, want := range map[float64]string{1.25: "+1.25 s", -0.5: "−0.50 s", 0: "+0.00 s"} {
		if got := Seconds(d); got != want {
			t.Errorf("Seconds(%v) = %q, want %q", d, got, want)
		}
	}
	if got := Clock(3725); got != "1:02:05" {
		t.Errorf("Clock = %q", got)
	}
}

// Releases made of pieces of one soundtrack are told apart into these pieces.
func TestMeasureSections(t *testing.T) {
	dir := t.TempDir()
	const length = 420
	sound := func(name, noise, loudness string) Track {
		return gen(t, dir, name, "-f", "lavfi", "-i", "anoisesrc=d=420:r=8000:"+noise+",volume='"+loudness+"':eval=frame", "-c:a", "flac")
	}
	ref := sound("ref.mka", "c=pink:a=0.5:s=7", "0.2+0.8*abs(sin(t*1.7)*sin(t*0.31))")
	another := sound("another.mka", "c=pink:a=0.5:s=8", "0.2+0.8*abs(sin(t*1.7)*sin(t*0.31))")
	dub := sound("dub.mka", "c=white:a=0.35:s=3", "abs(sin(t*0.9))")
	// made puts pieces of the soundtrack together, given by where they begin and
	// end in it. Those from 1000 on are of another one.
	made := func(name, over string, pieces ...[2]float64) Track {
		var graph strings.Builder
		for i, p := range pieces {
			in := 0
			if p[0] >= 1000 {
				in, p[0], p[1] = 1, p[0]-1000, p[1]-1000
			}
			fmt.Fprintf(&graph, "[%d:a]atrim=%g:%g,asetpts=PTS-STARTPTS[p%d];", in, p[0], p[1], i)
		}
		for i := range pieces {
			fmt.Fprintf(&graph, "[p%d]", i)
		}
		fmt.Fprintf(&graph, "concat=n=%d:v=0:a=1%s", len(pieces), over)
		return gen(t, dir, name, "-i", ref.Src, "-i", another.Src, "-i", dub.Src, "-filter_complex", graph.String(), "-c:a", "flac")
	}
	for _, c := range []struct {
		name   string
		over   string
		pieces [][2]float64
		want   []Section
		delay  float64
	}{
		{"an opening is missing", "", [][2]float64{{0, 100}, {190, length}}, []Section{{0, 100, 0}, {190, length, 90}}, 0},
		{"before the first point", "", [][2]float64{{0, 20}, {110, length}}, []Section{{0, 20, 0}, {110, length, 90}}, 0},
		{"after the last point", "", [][2]float64{{0, 392}, {1000, 1030}, {392, length}}, []Section{{0, 392, 0}, {392, length, -30}}, 0},
		{"something more", "", [][2]float64{{0, 150.5}, {1000, 1012.25}, {150.5, length}}, []Section{{0, 150.5, 0}, {150.5, length, -12.25}}, 0},
		{"three changes", "", [][2]float64{{2, 100}, {105.5, 230}, {1000, 1007}, {230, 330}, {331, length}}, []Section{{0, 100, 2}, {105.5, 230, 7.5}, {230, 330, 0.5}, {331, length, 1.5}}, 2},
		{"and back", "", [][2]float64{{0, 90}, {1000, 1005}, {90, 340}, {345, length}}, []Section{{0, 90, 0}, {90, 340, -5}, {345, length, 0}}, 0},
		{"away and back between two points", "", [][2]float64{{0, 60}, {1000, 1005}, {60, 190}, {195, 300}, {303, length}}, []Section{{0, 60, 0}, {60, 190, -5}, {195, 300, 0}, {303, length, 3}}, 0},
		{"another scene of another length", "", [][2]float64{{0, 200}, {1000, 1010}, {230, length}}, []Section{{0, 205, 0}, {225, length, 20}}, 0},
		{"another scene at the last point", "", [][2]float64{{0, 325}, {1000, 1078}, {405, length}}, []Section{{0, 364, 0}, {366, length, 2}}, 0},
		{"under a dub", ",volume=-6dB[m];[m][2:a]amix=inputs=2:normalize=0:duration=first", [][2]float64{{0, 100}, {190, length}}, []Section{{0, 100, 0}, {190, length, 90}}, 0},
		{"a frame more", "", [][2]float64{{0, 160}, {1000, 1000.042}, {160, length}}, nil, -0.021},
		{"a frame less", "", [][2]float64{{0, 160}, {160.042, length}}, nil, 0.021},
		{"a frame more, and one less later", "", [][2]float64{{0, 100}, {1000, 1000.042}, {100, 250}, {250.042, length}}, nil, -0.021},
		{"a frame at a time", "", [][2]float64{{0, 100}, {100.042, 200}, {200.042, 300}, {300.042, length}}, []Section{{0, 200, 0.021}, {200.084, length, 0.105}}, 0.021},
		{"a frame more besides an opening", "", [][2]float64{{0, 100}, {190, 300}, {1000, 1000.042}, {300, length}}, []Section{{0, 100, 0}, {190, length, 89.979}}, 0},
		{"two frames less", "", [][2]float64{{0, 160}, {160.0834, length}}, []Section{{0, 160, 0}, {160.0834, length, 0.0834}}, 0},
		{"it begins with sponsors", "", [][2]float64{{1000, 1015}, {0, length}}, nil, -15},
		{"it lacks the beginning", "", [][2]float64{{60, length}}, nil, 60},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r, err := Measure(t.Context(), Options{FFmpeg: "ffmpeg", Ref: ref, Other: made(strings.ReplaceAll(c.name, " ", "-")+".mka", c.over, c.pieces...)})
			if err != nil {
				t.Fatal(err)
			}
			ok := math.Abs(r.Delay-c.delay) < 0.005 && len(r.Sections) == len(c.want) && (r.Change != nil) == (c.want != nil)
			for i := range min(len(c.want), len(r.Sections)) {
				g, w, slack := r.Sections[i], c.want[i], 0.35
				switch c.name { // anywhere in the scene will do
				case "another scene of another length":
					slack = 5.1
				case "another scene at the last point":
					slack = 39.1
				}
				ok = ok && math.Abs(g.Start-w.Start) < slack && math.Abs(g.End-w.End) < slack && math.Abs(g.Delay-w.Delay) < 0.005
				if i > 0 { // what lies between is just what is missing
					before := r.Sections[i-1]
					ok = ok && math.Abs(g.Start-before.End-max(0, g.Delay-before.Delay)) < 0.001
				}
			}
			if !ok {
				t.Errorf("delay %.3f, change %+v\nsections %+v\nwant     %+v", r.Delay, r.Change, r.Sections, c.want)
			}
		})
	}

	// Another episode with the same opening and ending isn't a cut of this one.
	if r, err := Measure(t.Context(), Options{FFmpeg: "ffmpeg", Ref: ref, Other: made("episode.mka", "", [2]float64{0, 100}, [2]float64{1000, 1203}, [2]float64{300, length})}); err != nil || r.Change == nil || r.Sections != nil {
		t.Errorf("another episode: %+v %+v %v", r, r.Change, err)
	}
	// Not even when its ending is in step within a frame.
	if r, err := Measure(t.Context(), Options{FFmpeg: "ffmpeg", Ref: ref, Other: made("episode-frame.mka", "", [2]float64{0, 100}, [2]float64{1000, 1200.042}, [2]float64{300, length})}); err != nil || r.Change == nil || r.Sections != nil {
		t.Errorf("another episode, a frame longer: %+v %+v %v", r, r.Change, err)
	}
	// Nor is what keeps changing.
	var many [][2]float64
	for i := range 14 {
		many = append(many, [2]float64{float64(i * 30), float64(i*30) + 29.5})
	}
	r, err := Measure(t.Context(), Options{FFmpeg: "ffmpeg", Ref: ref, Other: made("many.mka", "", many...)})
	if err != nil || r.Change == nil || r.Sections != nil {
		t.Errorf("14 pieces: %+v %+v %v", r, r.Change, err)
	}
}

// Changes that one delay does for aren't told apart.
func TestTogether(t *testing.T) {
	for _, c := range []struct{ name, in, want string }{
		{"one", "0-420:0", "0-420:0"},
		{"a frame more", "0-100:0 100-420:-0.042", "0-420:-0.021"},
		{"a frame at a time", "0-100:0 100.042-200:0.042 200.042-300:0.084 300.042-420:0.126", "0-200:0.021 200.084-420:0.105"},
		{"up and down", "0-100:0.042 100-200:0 200.084-300:0.084 300-420:0.042", "0-200:0.021 200.042-420:0.063"},
		{"after an opening", "0-100:0 190-200:90 200-420:89.958", "0-100:0 189.979-420:89.979"},
	} {
		var in []Section
		for _, f := range strings.Fields(c.in) {
			var sec Section
			if _, err := fmt.Sscanf(f, "%g-%g:%g", &sec.Start, &sec.End, &sec.Delay); err != nil {
				t.Fatal(err)
			}
			in = append(in, sec)
		}
		var got []string
		for _, sec := range together(in) {
			r := func(f float64) float64 { return math.Round(f*1000) / 1000 }
			got = append(got, fmt.Sprintf("%g-%g:%g", r(sec.Start), r(sec.End), r(sec.Delay)))
		}
		if s := strings.Join(got, " "); s != c.want {
			t.Errorf("%s: %s, want %s", c.name, s, c.want)
		}
	}
}

// What drifts by less than anyone notices needs no other speed.
func TestOneDelay(t *testing.T) {
	points := func(delays ...float64) (out []Point) {
		for i, d := range delays {
			out = append(out, Point{At: float64(i), Delay: d})
		}
		return out
	}
	for _, c := range []struct {
		s    search
		want float64
		ok   bool
	}{
		{search{points: points(1, 1.042)}, 1.021, true},
		{search{points: points(1, 1.02, 1.04, 1.07), gradual: true}, 1.035, true},
		{search{points: points(1.07, 1, 1.07), lost: true}, 1.035, true},
		{search{points: points(1, 1.042), lost: true, foreign: true}, 0, false},
		{search{points: points(1, 1.042, 0.95)}, 0, false},
	} {
		if d, ok := c.s.oneDelay(); ok != c.ok || ok && math.Abs(d-c.want) > 1e-9 {
			t.Errorf("%+v: %v, %v", c.s, d, ok)
		}
	}
}

// A clock a little off adds up to a drift of which no step is a change.
func TestSmallSteps(t *testing.T) {
	dir := t.TempDir()
	ref := gen(t, dir, "ref.mka", "-f", "lavfi", "-i", strings.Replace(soundtrack, "d=80", "d=420", 1), "-c:a", "flac")
	slow := gen(t, dir, "slow.mka", "-i", ref.Src, "-af", "asetrate=47990,aresample=48000", "-c:a", "flac") // 0.09 s longer
	r, err := Measure(t.Context(), Options{FFmpeg: "ffmpeg", Ref: ref, Other: slow})
	if err != nil || r.Change == nil || !r.Change.Gradual || r.Sections != nil {
		t.Errorf("%+v %+v %v", r, r.Change, err)
	}
}

// A delay that grows little by little is another speed, and not a cut.
func TestDrifts(t *testing.T) {
	a, b := Point{At: 100, Delay: 0.1}, Point{At: 1300, Delay: 1.3}
	s := &search{}
	for i, step := range []struct {
		p     Point
		drift bool
	}{{Point{At: 700, Delay: 0.1}, false}, {Point{At: 700, Delay: 1.3}, false}, {Point{At: 700, Delay: 1.0}, false}, {Point{At: 700, Delay: 0.72}, false}, {Point{At: 400, Delay: 0.41}, true}} {
		if got := s.drifts(a, step.p, b); got != step.drift {
			t.Errorf("step %d: %v", i, got)
		}
	}
}

func TestLength(t *testing.T) {
	for sec, want := range map[float64]string{0.0417: "0.04 s", 0.0834: "0.08 s", 0.1: "0.1 s", 2: "2.0 s", 59.4: "59.4 s", 59.96: "1 min", 90: "1 min 30 s"} {
		if got := Length(sec); got != want {
			t.Errorf("Length(%v) = %q, want %q", sec, got, want)
		}
	}
}

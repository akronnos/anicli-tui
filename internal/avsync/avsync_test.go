package avsync

import (
	"context"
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

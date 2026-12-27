package transfer

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"os/exec"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"anicli-tui/internal/childproc"
	"anicli-tui/internal/i18n"
)

// ErrDamaged says that what arrived on a remote isn't what was sent there.
var ErrDamaged = i18n.Error("arrived damaged")

// errOther says that what is there now came from somewhere else, such as
// another device.
var errOther = i18n.Error("there is another file in its place")

// checkWait is the time between two looks at what arrived.
var checkWait = 2 * time.Second

// Rcat is a file that goes to a remote through `rclone rcat`, as it is made.
type Rcat struct {
	Bin            string
	Flags          []string // the user's
	DriveChunkSize string   // unless Flags say it
	Target         string
	Name           string // what messages call it: the name in Target, if empty
	Size           int64
	TellsMD5       bool     // the service is known to tell the MD5 of what it has
	KeepsCut       bool     // what is cut short may stay there, as in a folder, so it is deleted
	Once           bool     // it can't be made again right away, so it isn't sent once more
	Tracker        *Tracker // may be nil
}

func (r *Rcat) name() string { return cmp.Or(r.Name, path.Base(r.Target)) }

// Send has send give the file to rcat, and makes sure that what arrived is what
// was sent: byMD5 tells that the service has the same MD5. What was damaged on
// the way is deleted, as it would count as uploaded, and sent once more.
func (r Rcat) Send(ctx context.Context, send func(rcat func(io.Reader) error) error) (byMD5 bool, err error) {
	name := r.name()
	left := false // something damaged may be there
	var heads [][]byte
	for again := false; ; again = true {
		err = send(func(from io.Reader) (err error) {
			in := &rcatInput{from: from, size: r.Size}
			byMD5, err = r.once(ctx, in)
			heads = append(heads, in.head)
			left = left || errors.Is(err, ErrDamaged)
			return err
		})
		if err == nil || !left {
			if err != nil && r.KeepsCut {
				_ = r.discard(ctx, heads, 15*time.Second)
			}
			return byMD5, err
		}
		stuck := r.discard(ctx, heads, time.Minute)
		left = stuck != nil
		switch damaged := errors.Is(err, ErrDamaged); {
		case errors.Is(stuck, errOther):
			return false, i18n.Errorf("%s arrived damaged on the remote, and now %w: try again", name, errOther)
		case damaged && !again && !r.Once && ctx.Err() == nil: // over the damaged one, if it is still there
			if r.Tracker != nil {
				r.Tracker.Warn(i18n.F("%s arrived damaged on the remote, so it had to be sent again", name))
			}
			continue
		case left:
			return false, i18n.Errorf("%s %w on the remote and couldn't be deleted (%v): delete %s before you try again, or it counts as sent", name, ErrDamaged, stuck, r.Target)
		case ctx.Err() != nil:
			return false, ctx.Err()
		case damaged && r.Once:
			return false, errors.New(i18n.F("%s arrived damaged on the remote and was deleted from there: try again", name))
		case damaged:
			return false, i18n.Errorf("%s %w on the remote twice in a row and was deleted from there: try again later", name, ErrDamaged)
		}
		return false, err
	}
}

// once sends the file, and returns ErrDamaged if something else arrived.
func (r *Rcat) once(ctx context.Context, in *rcatInput) (byMD5 bool, err error) {
	ignored := slices.Contains(r.Flags, "--ignore-checksum")
	if !ignored && !comparesUploads(ctx, r.Bin) {
		in.sum = md5.New()
	}
	args := []string{"rcat", "--size", fmt.Sprint(r.Size)}
	if chunk := strings.TrimSpace(r.DriveChunkSize); chunk != "" && !slices.ContainsFunc(r.Flags, func(f string) bool { return strings.HasPrefix(f, "--drive-chunk-size") }) {
		args = append(args, "--drive-chunk-size", chunk)
	}
	cmd := exec.CommandContext(ctx, r.Bin, slices.Concat(args, r.Flags, []string{r.Target})...)
	in.stop = func() { _ = cmd.Process.Kill() }
	cmd.Stdin = in
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return false, err
	}
	began := time.Now()
	if err := childproc.Start(cmd); err != nil {
		return false, i18n.Errorf("start rclone rcat: %w", err)
	}
	end := standBack(ctx, cmd)
	// All it says is read before Wait, which closes the pipe as soon as rclone
	// ends and could cut off the last lines, usually the actual error.
	said := collectRcloneStderr(stderr, r.Tracker)
	err = cmd.Wait()
	end()
	switch {
	case in.n > r.Size, strings.Contains(said, "corrupted on transfer"):
		return false, ErrDamaged // of what is beyond the size, rclone says nothing
	case ctx.Err() != nil:
		return false, ctx.Err()
	case in.failed != nil:
		return false, in.failed
	case err != nil && said != "":
		return false, i18n.Errorf("rclone rcat failed: %w (%s)", err, said)
	case err != nil:
		return false, i18n.Errorf("rclone rcat failed: %w", err)
	case in.sum != nil:
		return r.check(ctx, in, began)
	}
	return r.TellsMD5 && !ignored, nil
}

// check asks the service what arrived. Newer rclones compare it by themselves,
// with what the service answers to the upload.
func (r *Rcat) check(ctx context.Context, sent *rcatInput, began time.Time) (byMD5 bool, err error) {
	if r.Tracker != nil {
		checking := i18n.T("Checking what arrived…")
		r.Tracker.SetActivity(checking)
		defer r.Tracker.ClearActivity(checking)
	}
	sum := hex.EncodeToString(sent.sum.Sum(nil))
	for try := range 4 {
		if try > 0 {
			select {
			case <-time.After(checkWait):
			case <-ctx.Done():
			}
		}
		var there struct {
			Size    int64
			ModTime time.Time
			Hashes  struct {
				MD5 string `json:"md5"`
			}
		}
		out, aerr := r.ask(ctx, "lsjson", "--stat", "--hash", "--hash-type", "md5")
		if err = aerr; err == nil {
			err = json.Unmarshal(out, &there)
		}
		if err != nil {
			continue
		}
		told := there.Hashes.MD5
		if (there.Size < 0 || there.Size == r.Size) && (told == "" || strings.EqualFold(told, sum)) {
			return told != "", nil
		}
		if there.ModTime.Before(began.Add(-2 * time.Second)) {
			err = i18n.Error("the remote still shows the earlier one")
		}
	}
	if err == nil {
		mine, merr := r.mine(ctx, [][]byte{sent.head})
		if mine {
			return false, ErrDamaged
		}
		err = cmp.Or(merr, i18n.Error("it is gone from there"))
	}
	if ctx.Err() != nil {
		err = i18n.Error("cancelled##error")
	}
	if r.Tracker != nil {
		r.Tracker.Warn(i18n.F("Couldn't check whether %s arrived whole: %v", r.name(), err))
	}
	return false, nil // it was sent, and nobody says that it is damaged
}

// mine reports whether what was sent is there, or the start of it: no other
// container starts so. If it is something else, the error is errOther.
func (r *Rcat) mine(ctx context.Context, heads [][]byte) (bool, error) {
	out, err := r.ask(ctx, "cat", "--count", fmt.Sprint(rcatHead))
	switch {
	case isRcloneNotFound(err):
		return false, nil
	case err != nil:
		return false, err
	case !slices.ContainsFunc(heads, func(h []byte) bool { return bytes.HasPrefix(h, out) }):
		return false, errOther
	}
	return true, nil
}

// discard deletes what arrived damaged or cut short, unless rclone did it
// already.
func (r *Rcat) discard(ctx context.Context, heads [][]byte, limit time.Duration) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), limit)
	defer cancel()
	mine, err := r.mine(ctx, heads)
	if !mine {
		return err
	}
	if _, err = r.ask(ctx, "deletefile"); isRcloneNotFound(err) {
		return nil
	}
	return err
}

// ask runs a command of rclone's on what was sent.
func (r *Rcat) ask(ctx context.Context, args ...string) ([]byte, error) {
	out, err := childproc.Output(exec.CommandContext(ctx, r.Bin, slices.Concat(args, ReadRcloneFlags(r.Flags), []string{r.Target})...))
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		lines := strings.Split(strings.TrimSpace(string(exit.Stderr)), "\n")
		if why := cleanRcloneLogLine(lines[len(lines)-1]); why != "" {
			err = fmt.Errorf("%w: %s", err, why)
		}
	}
	return out, err
}

func isRcloneNotFound(err error) bool {
	var exit *exec.ExitError
	return errors.As(err, &exit) && (exit.ExitCode() == 3 || exit.ExitCode() == 4)
}

var rcloneCompares sync.Map // by executable

// comparesUploads reports whether this rclone compares what `rcat --size` sent
// with what arrived. It does since v1.76.0, for free.
func comparesUploads(ctx context.Context, bin string) bool {
	if known, ok := rcloneCompares.Load(bin); ok {
		return known.(bool)
	}
	out, err := childproc.Output(exec.CommandContext(ctx, bin, "version"))
	var major, minor int
	if _, serr := fmt.Sscanf(string(out), "rclone v%d.%d", &major, &minor); err != nil || serr != nil {
		return false
	}
	known := major > 1 || minor >= 76
	rcloneCompares.Store(bin, known)
	return known
}

const rcatHead = 16 // of a container, all that has the salt

// rcatInput is what rclone gets of a file.
type rcatInput struct {
	from io.Reader
	size int64
	n    int64
	head []byte
	sum  hash.Hash // nil if nobody needs it

	failed error  // why not all of it came
	stop   func() // has rclone end at once
}

func (in *rcatInput) Read(p []byte) (int, error) {
	n, err := in.from.Read(p)
	in.n += int64(n)
	in.head = append(in.head, p[:min(n, rcatHead-len(in.head))]...)
	if in.sum != nil {
		_, _ = in.sum.Write(p[:n])
	}
	if err == io.EOF && in.n < in.size {
		err = i18n.Errorf("%d bytes were missing: %w", in.size-in.n, io.ErrUnexpectedEOF)
	}
	if err != nil && err != io.EOF {
		in.failed = err
		in.stop() // it would take what it has for all of a small file
	}
	return n, err
}

// collectRcloneStderr shows what rclone says until it ends, and returns the
// last of it.
func collectRcloneStderr(r io.Reader, tracker *Tracker) string {
	sc := bufio.NewScanner(r)
	sc.Split(scanLinesOrCR)
	sc.Buffer(make([]byte, 4096), 64*1024)
	var lines []string
	for sc.Scan() {
		line := cleanRcloneLogLine(sc.Text())
		if line == "" {
			continue
		}
		lines = append(lines, line)
		if len(lines) > 16 {
			lines = lines[len(lines)-16:]
		}
		if tracker != nil {
			tracker.SetNotice("rclone: " + line)
		}
	}
	_, _ = io.Copy(io.Discard, r) // after a line that is too long: rclone must not block on it
	if tracker != nil && len(lines) > 0 {
		tracker.ClearActivity("rclone: " + lines[len(lines)-1])
	}
	return strings.Join(lines, " | ")
}

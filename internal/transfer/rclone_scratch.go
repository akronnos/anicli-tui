package transfer

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"

	"anicli-tui/internal/childproc"
	"anicli-tui/internal/i18n"
)

// RcloneScratchSession manages an ephemeral remote staging directory (under
// `temp_remote`) used to offload finished re-encoded episodes during large
// batch streams so local disk holds only a single episode at a time.
type RcloneScratchSession struct {
	scratchDir     string
	rcloneBin      string
	rcloneFlags    []string
	driveChunkSize string
	tracker        *Tracker
	cleanOnce      sync.Once
}

// NewRcloneScratchSession creates a temporary session targeting a fresh
// uniquely named subdirectory inside tempRemoteRoot. Returns nil if tempRemoteRoot
// is empty.
func NewRcloneScratchSession(
	tempRemoteRoot, rcloneBin string,
	rcloneFlags []string,
	driveChunkSize string,
	tracker *Tracker,
) (*RcloneScratchSession, error) {
	root := strings.TrimSpace(tempRemoteRoot)
	if root == "" {
		return nil, nil
	}
	bin := strings.TrimSpace(rcloneBin)
	if bin == "" {
		bin = "rclone"
	}
	if _, err := exec.LookPath(bin); err != nil {
		return nil, i18n.Errorf("`%s` wasn't found in PATH for temp_remote: %w", bin, err)
	}
	var rb [6]byte
	_, _ = rand.Read(rb[:])
	dir := JoinRclonePath(root, fmt.Sprintf(".anicli-tmp-%s", hex.EncodeToString(rb[:])))
	return &RcloneScratchSession{
		scratchDir:     dir,
		rcloneBin:      bin,
		rcloneFlags:    append([]string(nil), rcloneFlags...),
		driveChunkSize: strings.TrimSpace(driveChunkSize),
		tracker:        tracker,
	}, nil
}

// ScratchDir returns the remote scratch path used by this session.
func (s *RcloneScratchSession) ScratchDir() string {
	if s == nil {
		return ""
	}
	return s.scratchDir
}

// StageEncodedFile uploads localEncodedPath into the scratch remote using
// `rclone rcat --size`, removes localEncodedPath immediately upon success, and
// returns a lazy OpenStream reader backed by `rclone cat`.
func (s *RcloneScratchSession) StageEncodedFile(
	ctx context.Context,
	localEncodedPath, remoteLeafName, displayLabel string,
) (size int64, openFn func(context.Context) (io.ReadCloser, error), err error) {
	if s == nil {
		return 0, nil, i18n.Error("nil rclone temp_remote session")
	}
	st, err := os.Stat(localEncodedPath)
	if err != nil {
		return 0, nil, err
	}
	size = st.Size()
	remoteFile := JoinRclonePath(s.scratchDir, remoteLeafName)

	if s.tracker != nil {
		s.tracker.SetActivity(i18n.F("temp_remote: sending %s", displayLabel))
	}
	to := Rcat{
		Bin:            s.rcloneBin,
		Flags:          append(slices.Clone(s.rcloneFlags), "--drive-use-trash=false"), // the trash takes space too
		DriveChunkSize: s.driveChunkSize,
		Target:         remoteFile,
		Name:           displayLabel,
		Size:           size,
		Tracker:        s.tracker,
	}
	if _, err := to.Send(ctx, func(rcat func(io.Reader) error) error {
		f, err := os.Open(localEncodedPath)
		if err != nil {
			return err
		}
		defer f.Close()
		return rcat(f)
	}); err != nil {
		return 0, nil, fmt.Errorf("temp_remote: %w", err)
	}

	_ = os.Remove(localEncodedPath)

	rcloneBin := s.rcloneBin
	rcloneFlags := append([]string(nil), s.rcloneFlags...)
	openFn = func(rctx context.Context) (io.ReadCloser, error) {
		return openRcloneCatReader(rctx, rcloneBin, rcloneFlags, remoteFile, s.tracker)
	}
	return size, openFn, nil
}

// Cleanup purges the temporary remote staging directory using a bounded
// background timeout even if the caller's context was canceled.
func (s *RcloneScratchSession) Cleanup() {
	if s == nil {
		return
	}
	s.cleanOnce.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		args := []string{"purge"}
		args = append(args, s.rcloneFlags...)
		args = append(args, "--drive-use-trash=false", s.scratchDir) // the trash takes space too
		_ = childproc.Run(exec.CommandContext(ctx, s.rcloneBin, args...))
	})
}

type rcloneCatReadCloser struct {
	cmd        *exec.Cmd
	stdout     io.ReadCloser
	stderrMu   sync.Mutex
	stderrText string
	stderrDone chan struct{}
	closeOnce  sync.Once
	closeErr   error
}

func (r *rcloneCatReadCloser) Read(p []byte) (int, error) {
	return r.stdout.Read(p)
}

func (r *rcloneCatReadCloser) Close() error {
	r.closeOnce.Do(func() {
		_ = r.stdout.Close()
		if r.stderrDone != nil {
			<-r.stderrDone
		}
		if err := r.cmd.Wait(); err != nil {
			r.stderrMu.Lock()
			msg := r.stderrText
			r.stderrMu.Unlock()
			if msg != "" {
				r.closeErr = i18n.Errorf("rclone temp_remote cat failed: %w (%s)", err, msg)
			} else {
				r.closeErr = i18n.Errorf("rclone temp_remote cat failed: %w", err)
			}
		}
	})
	return r.closeErr
}

func openRcloneCatReader(
	ctx context.Context,
	rcloneBin string,
	rcloneFlags []string,
	remoteTarget string,
	tracker *Tracker,
) (io.ReadCloser, error) {
	args := []string{"cat"}
	args = append(args, rcloneFlags...)
	args = append(args, remoteTarget)

	cmd := exec.CommandContext(ctx, rcloneBin, args...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		return nil, err
	}
	if err := childproc.Start(cmd); err != nil {
		return nil, i18n.Errorf("start rclone temp_remote cat: %w", err)
	}
	rc := &rcloneCatReadCloser{
		cmd:        cmd,
		stdout:     stdout,
		stderrDone: make(chan struct{}),
	}
	go func() {
		defer close(rc.stderrDone)
		txt := collectRcloneStderr(stderrPipe, tracker)
		rc.stderrMu.Lock()
		rc.stderrText = txt
		rc.stderrMu.Unlock()
	}()
	return rc, nil
}

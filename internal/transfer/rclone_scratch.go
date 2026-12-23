package transfer

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"anicli-tui/internal/childproc"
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
		return nil, fmt.Errorf("executável `%s` não encontrado no PATH para temp_remote: %w", bin, err)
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
		return 0, nil, errors.New("sessão rclone temp_remote nil")
	}
	st, err := os.Stat(localEncodedPath)
	if err != nil {
		return 0, nil, err
	}
	size = st.Size()
	remoteFile := JoinRclonePath(s.scratchDir, remoteLeafName)

	args := []string{"rcat", "--size", fmt.Sprintf("%d", size)}
	hasDriveChunk := false
	for _, f := range s.rcloneFlags {
		if strings.HasPrefix(f, "--drive-chunk-size") {
			hasDriveChunk = true
			break
		}
	}
	if !hasDriveChunk && s.driveChunkSize != "" {
		args = append(args, "--drive-chunk-size", s.driveChunkSize)
	}
	args = append(args, s.rcloneFlags...)
	args = append(args, remoteFile)

	f, err := os.Open(localEncodedPath)
	if err != nil {
		return 0, nil, err
	}
	defer f.Close()

	if s.tracker != nil {
		s.tracker.SetActivity("temp_remote: enviando " + displayLabel)
	}
	cmd := exec.CommandContext(ctx, s.rcloneBin, args...)
	cmd.Stdin = bufio.NewReaderSize(f, 512*1024)
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		return 0, nil, err
	}
	if err := childproc.Start(cmd); err != nil {
		return 0, nil, fmt.Errorf("iniciar rclone temp_remote rcat: %w", err)
	}
	end := standBack(ctx, cmd)
	stderrSummary := collectRcloneStderr(stderrPipe, s.tracker)
	werr := cmd.Wait()
	end()
	if werr != nil {
		if stderrSummary != "" {
			return 0, nil, fmt.Errorf("temp_remote rcat %s: %w (%s)", remoteLeafName, werr, stderrSummary)
		}
		return 0, nil, fmt.Errorf("temp_remote rcat %s: %w", remoteLeafName, werr)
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
	if tracker != nil && len(lines) > 0 {
		tracker.ClearActivity("rclone: " + lines[len(lines)-1])
	}
	return strings.Join(lines, " | ")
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
				r.closeErr = fmt.Errorf("rclone temp_remote cat falhou: %w (%s)", err, msg)
			} else {
				r.closeErr = fmt.Errorf("rclone temp_remote cat falhou: %w", err)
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
		return nil, fmt.Errorf("iniciar rclone temp_remote cat: %w", err)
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

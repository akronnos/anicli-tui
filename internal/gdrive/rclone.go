package gdrive

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"anicli-tui/internal/childproc"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/transfer"
)

// Rclone is how rclone is called: by its name or path, and with the flags of
// the user, as one such as --config says which remotes there are.
type Rclone struct {
	Bin   string
	Flags []string
}

// command is rclone with args. It never asks for anything: nobody would see it.
func (r Rclone) command(ctx context.Context, args ...string) (*exec.Cmd, error) {
	bin := cmp.Or(strings.TrimSpace(r.Bin), "rclone")
	if _, err := exec.LookPath(bin); err != nil {
		return nil, i18n.Errorf("`%s` wasn't found in PATH: install rclone first", bin)
	}
	cmd := exec.CommandContext(ctx, bin, slices.Concat(args, transfer.ReadRcloneFlags(r.Flags), []string{"--ask-password=false"})...)
	cmd.WaitDelay = 2 * time.Second
	return cmd, nil
}

func (r Rclone) output(ctx context.Context, args ...string) ([]byte, error) {
	cmd, err := r.command(ctx, args...)
	if err != nil {
		return nil, err
	}
	out, err := childproc.Output(cmd)
	if err == nil {
		return out, nil
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		if said := reason(string(exit.Stderr)); said != "" {
			return nil, fmt.Errorf("rclone: %s", said)
		}
	}
	return nil, fmt.Errorf("rclone: %w", err)
}

var (
	reLogHead = regexp.MustCompile(`^\d{4}/\d\d/\d\d \d\d:\d\d:\d\d [A-Z]+\s*: `)
	reNoise   = regexp.MustCompile(`^(Code|Help): *("")?$`)
)

// reason is why rclone ended: the last that it logged, which may go on for some
// lines.
func reason(stderr string) string {
	var said []string
	for line := range strings.Lines(stderr) {
		line = strings.TrimSpace(line)
		if head := reLogHead.FindString(line); head != "" {
			said, line = nil, line[len(head):]
		}
		if line != "" && !reNoise.MatchString(line) {
			said = append(said, line)
		}
	}
	return strings.TrimPrefix(strings.Join(said, " "), "Fatal error: ")
}

// Remote is one that rclone knows.
type Remote struct {
	Name string // without the ":"
	Type string // "drive", "dropbox"…
}

// Kind is what the service is called.
func (r Remote) Kind() string {
	if name, ok := map[string]string{
		"drive": "Google Drive", "onedrive": "OneDrive", "dropbox": "Dropbox", "box": "Box", "mega": "MEGA",
		"pcloud": "pCloud", "s3": "S3", "b2": "Backblaze B2", "webdav": "WebDAV", "sftp": "SFTP", "ftp": "FTP", "smb": "SMB",
	}[r.Type]; ok {
		return name
	}
	return r.Type
}

// Remotes are those that rclone knows, by name.
func (r Rclone) Remotes(ctx context.Context) (out []Remote, err error) {
	said, err := r.output(ctx, "listremotes", "--long")
	if err != nil {
		return nil, err
	}
	for line := range strings.Lines(string(said)) {
		if name, kind, ok := strings.Cut(line, ":"); ok {
			out = append(out, Remote{name, strings.TrimSpace(kind)})
		}
	}
	return out, nil
}

// Clients are those that the remotes of Google Drive already have.
func (r Rclone) Clients(ctx context.Context) []Known {
	said, err := r.output(ctx, "config", "dump")
	if err != nil {
		return nil // they are only a help
	}
	var all map[string]map[string]string
	if json.Unmarshal(said, &all) != nil {
		return nil
	}
	var out []Known
	for name, has := range all {
		if c := (Client{has["client_id"], has["client_secret"]}); has["type"] == "drive" && c.ID != "" && c.Secret != "" {
			out = append(out, Known{Client: c, Remote: name})
		}
	}
	slices.SortFunc(out, func(a, b Known) int { return strings.Compare(a.Remote, b.Remote) })
	return Distinct(out)
}

// FreeName is one for a remote that rclone doesn't know yet.
func FreeName(known []Remote) string {
	for n := 1; ; n++ {
		name := "gdrive"
		if n > 1 {
			name = "gdrive" + strconv.Itoa(n)
		}
		if CheckName(name, known) == nil {
			return name
		}
	}
}

var reName = regexp.MustCompile(`^[\p{L}\p{N}_.+@]([\p{L}\p{N}_.+@ -]*[\p{L}\p{N}_.+@-])?$`)

// CheckName tells why a remote can't get name. One that rclone knows keeps it:
// rclone would replace that remote, and what it was signed in to.
func CheckName(name string, known []Remote) error {
	switch {
	case !reName.MatchString(name):
		return i18n.Error("the name may have letters, numbers, - and _ (e.g. gdrive2)")
	case slices.ContainsFunc(known, func(o Remote) bool { return o.Name == name }):
		return i18n.Errorf("rclone already has a remote called %s: give another name", name)
	}
	return nil
}

// Create has rclone keep a remote of Google Drive called name, with the token
// of a Login.
func (r Rclone) Create(ctx context.Context, name string, c Client, token string) error {
	known, err := r.Remotes(ctx)
	if err != nil {
		return err
	}
	if err := CheckName(name, known); err != nil {
		return err
	}
	args := []string{"config", "create", name, "drive", "scope=drive", "token=" + token, "--non-interactive"}
	if c != (Client{}) {
		args = append(args, "client_id="+c.ID, "client_secret="+c.Secret)
	}
	_, err = r.output(ctx, args...)
	return err
}

var reAPIOff = regexp.MustCompile(`(?i)has not been used in project|accessNotConfigured`)
var reLink = regexp.MustCompile(`https://[^\s,"]+`)

// Answers reads the top of a remote, and tells why it can't.
func (r Rclone) Answers(ctx context.Context, name string) error {
	_, err := r.output(ctx, "lsf", "--max-depth", "1", "--retries", "1", "--low-level-retries", "2", name+":")
	if err != nil && reAPIOff.MatchString(err.Error()) {
		return i18n.Errorf("the Google Drive API is off in the project of that client: turn it on at %s and wait some minutes",
			cmp.Or(reLink.FindString(err.Error()), "https://console.cloud.google.com/apis/library/drive.googleapis.com"))
	}
	return err
}

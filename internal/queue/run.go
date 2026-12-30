package queue

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"slices"
	"strings"
	"syscall"
	"time"

	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/archive"
	"anicli-tui/internal/auth"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/config"
	"anicli-tui/internal/crypto"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/transfer"
)

// Env is what a job runs with, besides itself.
type Env struct {
	Client   *anitsu.Client
	Settings config.Settings
	Catalog  []catalog.Entry // nil: loaded when a job needs it
	Password string          // the containers' password
	// SourcePassword is what a stream's sources open with ("" = Password).
	SourcePassword string
	Index          map[string]*archive.ArchiveIndex
	Indexed        *archive.ArchiveIndex // a restore's container, already read (nil: read it)
	Homes          archive.HomesOf       // for PreviewUploads: which containers have the anime of an upload (nil: nobody knows)
	// Aside reports whether other jobs wait for this one to end. A long one
	// then stops with archive.ErrAside, to go on after them. May be nil.
	Aside func() bool
}

// Run runs j, telling tracker how it goes. Its error is on tracker too.
func Run(ctx context.Context, j Job, env Env, tracker *transfer.Tracker) error {
	err := run(ctx, j, env, tracker)
	if err != nil && !errors.Is(err, archive.ErrAside) {
		if st := tracker.Snapshot().Stage; st != transfer.StageError && st != transfer.StageCancelled {
			tracker.SetError(err)
		}
	}
	return err
}

// catalog is the one of env, which is loaded first if j needs it.
func (j Job) catalog(ctx context.Context, env Env, tracker *transfer.Tracker) []catalog.Entry {
	if len(env.Catalog) > 0 || !j.Covers && !j.OST && j.Kind != Covers {
		return env.Catalog
	}
	tracker.SetStage(transfer.StageCovers, i18n.T("Loading catalog..."))
	anitsuCat, _ := catalog.LoadOrFetch(ctx, false, nil)
	wsCat, _ := catalog.LoadOrFetchWorldsub(ctx, false, nil)
	return catalog.MergeEntries(anitsuCat, wsCat)
}

// upload is how j, a Stream, is sent.
func (j Job) upload(ctx context.Context, env Env, tracker *transfer.Tracker) archive.MixedStreamOptions {
	s := env.Settings
	return archive.MixedStreamOptions{
		StreamOptions: transfer.StreamOptions{
			RemoteDir:      j.RemoteDir,
			RemoteChosen:   j.RemoteChosen,
			ContainerName:  j.Container,
			Automatic:      j.Automatic,
			Batch:          j.Batch,
			Password:       env.Password,
			Threads:        s.Threads,
			ChunkSizeMB:    s.ChunkSizeMB,
			RAMBufferMB:    s.RAMBufferMB,
			DriveChunkSize: s.DriveChunkSize,
			RcloneBin:      s.RcloneBin,
			RcloneFlags:    s.RcloneFlags,
			Reencode:       j.Reencode,
			Tracker:        tracker,
		},
		IfExists:       j.IfExists,
		IncludeCovers:  j.Covers,
		IncludeOST:     j.OST,
		OSTFormat:      j.OSTFormat,
		Catalog:        j.catalog(ctx, env, tracker),
		SourcePassword: cmp.Or(env.SourcePassword, env.Password),
		IndexCache:     env.Index,
		NyaaBaseURL:    s.NyaaBaseURL,
		NyaaStageFirst: j.StageFirst,
		Homes:          env.Homes,
	}
}

func run(ctx context.Context, j Job, env Env, tracker *transfer.Tracker) error {
	s := env.Settings
	client := env.Client
	if j.OST {
		client = OSTClient(ctx, client, s.BaseURL)
	}
	catalogFor := func() []catalog.Entry { return j.catalog(ctx, env, tracker) }
	switch j.Kind {
	case Download:
		return archive.DownloadMixed(ctx, client, j.Targets, archive.MixedDownloadOptions{
			DestDir:          j.DestDir,
			RemotePassword:   env.Password,
			IndexCache:       env.Index,
			IncludeCovers:    j.Covers,
			IncludeOST:       j.OST,
			OSTFormat:        j.OSTFormat,
			Threads:          s.Threads,
			Concurrency:      s.Concurrency,
			RcloneBin:        s.RcloneBin,
			RcloneFlags:      s.RcloneFlags,
			Reencode:         j.Reencode,
			Catalog:          catalogFor(),
			NyaaBaseURL:      s.NyaaBaseURL,
			TorrentSeedRatio: s.TorrentSeedRatio,
			Tracker:          tracker,
			WhatFits:         j.WhatFits,
		})

	case Stream:
		_, err := archive.StreamMixed(ctx, client, j.Targets, j.upload(ctx, env, tracker))
		return err

	case Restore:
		if len(j.Targets) != 1 {
			return i18n.Error("restore without a container")
		}
		_, err := archive.Restore(ctx, j.Targets[0], archive.RestoreOptions{
			DestDir:       j.DestDir,
			Password:      env.Password,
			SelectPaths:   j.Select,
			Index:         env.Indexed,
			KnownSize:     j.Size,
			Force:         j.Force,
			RcloneBin:     s.RcloneBin,
			RcloneFlags:   s.RcloneFlags,
			Reencode:      j.Reencode,
			IncludeCovers: j.Covers,
			IncludeOST:    j.OST,
			OSTFormat:     j.OSTFormat,
			Client:        client,
			Catalog:       catalogFor(),
			Tracker:       tracker,
			WhatFits:      j.WhatFits,
		})
		return err

	case Move:
		if len(j.Targets) != 1 {
			return i18n.Error("nothing to move")
		}
		return archive.Move(ctx, j.Targets[0], archive.MoveOptions{
			DeleteOptions:  DeleteOptions(s, j.Forever),
			To:             j.RemoteDir,
			DriveChunkSize: s.DriveChunkSize,
			Tracker:        tracker,
		})

	case Join:
		if len(j.Targets) != 1 {
			return i18n.Error("nothing to join")
		}
		return archive.Join(ctx, j.Targets[0], archive.JoinOptions{
			DeleteOptions:  DeleteOptions(s, j.Forever),
			Password:       env.Password,
			To:             j.RemoteDir,
			DriveChunkSize: s.DriveChunkSize,
			Tracker:        tracker,
		})

	case Copy:
		return archive.CopyToSecond(ctx, j.Targets, archive.SecondOptions{
			DeleteOptions:  DeleteOptions(s, j.Forever),
			To:             j.RemoteDir,
			Password:       env.Password,
			Replace:        j.Replace,
			Through:        j.Through,
			Anew:           j.Anew,
			DriveChunkSize: s.DriveChunkSize,
			Tracker:        tracker,
			Aside:          env.Aside,
		})

	case Check:
		return archive.Check(ctx, j.Targets, archive.CheckOptions{
			DeleteOptions: DeleteOptions(s, false),
			Password:      env.Password,
			Second:        s.SecondCopy,
			Again:         j.Again,
			Since:         j.Added,
			Tried:         j.Tried,
			Tracker:       tracker,
			Aside:         env.Aside,
		})

	case Covers:
		cat := catalogFor()
		if len(cat) == 0 {
			return i18n.Error("empty catalog")
		}
		if slices.ContainsFunc(j.Targets, transfer.IsOST) {
			client = OSTClient(ctx, client, s.BaseURL)
		}
		saved, err := transfer.DownloadCoversOnly(ctx, client, j.Targets, cat, j.DestDir, func(done, total int, name string) {
			tracker.SetCurrentFile(name, int64(done), int64(total))
			tracker.SetStage(transfer.StageCovers, fmt.Sprintf("%d/%d %s", done, total, name))
		})
		if err != nil {
			return err
		}
		tracker.SetStage(transfer.StageDone, transfer.CoversSaved(saved, j.DestDir))
		return nil

	case Extras:
		saved, err := transfer.DownloadExtrasOnly(ctx, client, j.Targets, transfer.PlanExtrasOptions{
			Client:        client,
			Catalog:       catalogFor(),
			IncludeCovers: j.Covers,
			IncludeOST:    j.OST,
			OSTFormat:     j.OSTFormat,
			OnStatus:      tracker.SetActivity,
		}, transfer.LocalDownloadOptions{
			DestDir:     j.DestDir,
			Threads:     s.Threads,
			Concurrency: 3,
			Tracker:     tracker,
			WhatFits:    j.WhatFits,
		})
		if err != nil {
			return err
		}
		tracker.SetStage(transfer.StageDone, i18n.F("%d cover/OST file(s) saved in %s", saved, j.DestDir))
		return nil
	}
	return i18n.Errorf("unknown kind of transfer: %q", j.Kind)
}

// DeleteOptions is how to delete, or move, what is on a remote, with the user's
// settings.
func DeleteOptions(s config.Settings, forever bool) archive.DeleteOptions {
	return archive.DeleteOptions{
		RcloneBin:   s.RcloneBin,
		RcloneFlags: slices.Clone(s.RcloneFlags),
		Forever:     forever,
		Keep:        []string{s.SyncRemote, s.TempRemote},
	}
}

// OSTClient returns a client that can list OST folders: World Cloud's
// public one can't, so the saved Anitsu session is used, if there is one.
func OSTClient(ctx context.Context, current *anitsu.Client, baseURL string) *anitsu.Client {
	if current != nil && !current.IsPublicOnly() {
		return current
	}
	sess, err := auth.LoadSession()
	if err != nil {
		return current
	}
	if auth.NeedsRefresh(sess, time.Now().Unix()) {
		if refreshed, rerr := auth.Refresh(ctx, sess); rerr == nil {
			sess = refreshed
			_ = auth.SaveSession(sess)
		}
	}
	if config.IsWorldsubBaseURL(baseURL) {
		baseURL = ""
	}
	if c, cerr := anitsu.NewClientWithSession(baseURL, sess, true); cerr == nil {
		return c
	}
	return current
}

// Delays are the waits before each try again of a job whose error may go
// away by itself. Past them, it waits for someone to try it again.
var Delays = []time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute}

// RetryIn says how long to wait before trying j again by itself, after it
// failed: false when it is not to be tried again by itself.
func RetryIn(j Job) (time.Duration, bool) {
	if !j.Retry || j.Attempts < 1 || j.Attempts > len(Delays) {
		return 0, false
	}
	return Delays[j.Attempts-1], true
}

// Failure records in j that a try of it failed with err.
func Failure(j *Job, err error) {
	j.Attempts++
	j.Error = err.Error()
	j.Retry = Retryable(err)
	var full *transfer.NoRoomError
	j.NoRoom = errors.As(err, &full) && (j.Kind == Download || j.Kind == Restore || j.Kind == Extras)
	var gone *archive.SecondGoneError
	j.Gone = errors.As(err, &gone)
}

// ByHand has j start over because the user says so: it gets its tries by itself
// back, and has another look at what was wrong.
func (j *Job) ByHand() {
	if j.Attempts = 0; j.Failed() {
		j.Tried = time.Now()
	}
}

// Retryable reports whether err may go away by itself: the network or a
// remote failed for a while. A wrong password, a missing file or a full
// disk stay as they are.
func Retryable(err error) bool {
	var trouble *archive.Trouble // with some of many: what is there already is skipped
	if errors.As(err, &trouble) {
		return slices.ContainsFunc(trouble.Failed, Retryable)
	}
	switch {
	case err == nil, errors.Is(err, context.Canceled), errors.Is(err, transfer.ErrDamaged), // twice, or it is still there
		errors.Is(err, crypto.ErrInvalidPadding), errors.Is(err, syscall.ENOSPC),
		errors.Is(err, fs.ErrNotExist), errors.Is(err, fs.ErrPermission):
		return false
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, io.ErrUnexpectedEOF),
		errors.Is(err, syscall.ECONNRESET), errors.Is(err, syscall.ECONNREFUSED),
		errors.Is(err, syscall.EPIPE), errors.Is(err, syscall.ETIMEDOUT),
		errors.Is(err, syscall.EHOSTUNREACH), errors.Is(err, syscall.ENETUNREACH):
		return true
	}
	var partial *archive.PartialError
	if errors.As(err, &partial) {
		return true
	}
	var status *anitsu.StatusError
	if errors.As(err, &status) {
		return status.Status >= 500 || status.Status == 429 || status.Status == 408
	}
	msg := strings.ToLower(err.Error())
	if says(msg, lasting, lastingOurs) {
		return false
	}
	var nerr net.Error
	if errors.As(err, &nerr) {
		return true
	}
	return says(msg, passing, passingOurs)
}

// says reports whether msg has any of the words of others, or of ours in any
// language: the user may pick another one while a transfer goes on.
func says(msg string, others []string, ours []i18n.Text) bool {
	return slices.ContainsFunc(others, func(w string) bool { return strings.Contains(msg, w) }) ||
		slices.ContainsFunc(ours, func(w i18n.Text) bool {
			return slices.ContainsFunc(i18n.Langs, func(lang string) bool { return strings.Contains(msg, i18n.In(lang, w)) })
		})
}

// What rclone, Drive and the rest say of errors that stay, and of those that
// pass, and what aniCLI's own messages say. Both languages have to be judged
// alike: a test goes through all the messages.
var (
	lasting = []string{
		"bad decrypt", "no space left", "storagequotaexceeded", "quota exceeded", "not found",
		"http 404", "http 403", "http 401", "error 404", "error 403", "permission denied",
	}
	lastingOurs = []i18n.Text{"wrong password##judge", "doesn't fit##judge", "not found##judge", "isn't set##judge"}
	passing     = []string{
		"timeout", "timed out", "deadline exceeded", "connection reset", "connection refused",
		"broken pipe", "unexpected eof", "tls handshake", "no such host", "network is unreachable",
		"temporary failure", "http 500", "http 502", "http 503", "http 504", "http 429",
		"error 500", "error 502", "error 503", "error 504", "error 429", "ratelimitexceeded",
		"backenderror", "internal error", "service unavailable", "too many requests",
		"corrupted on transfer",
	}
	passingOurs = []i18n.Text{
		"didn't answer##judge", "took too long##judge", "connection was cut##judge", "incomplete sequential stream##judge",
		"wrong size##judge", "arrived damaged##judge", "too many requests##judge",
		"timed out##judge", "timed out##judge limit", "changed on the cloud##judge",
	}
)

# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

aniCLI is a Go CLI and TUI for anime sources (Anitsu Cloud, World Cloud, Nyaa, AnimeTosho). It downloads, plays, merges and serves what they have, and keeps an encrypted backup on rclone remotes, mostly Google Drive. It must work on narrow phone terminals (Termux, 9:20). `docs/guide.md` describes every feature, command and key: read its section before changing a feature, and keep it up to date. `README.md` is only a short introduction: keep it that way. `anigui-rust/` is a reference copy, ignored by git: don't touch it.

## Commands

```bash
go build -o anicli ./cmd/anicli
go vet ./... && go test -race -timeout 30m ./...              # everything
go test ./internal/queue                                      # one package
go test -timeout 3m -run '^TestJoin$' ./internal/archive      # one test
go test ./internal/stats -update                              # rewrite testdata/pages.*.txt; read the diff
go test -run='^$' -bench=. -benchmem ./benchmarks/...
```

- Tests expect English: run them with `ANICLI_LANG` unset.
- `internal/archive` runs the real `rclone` and takes about 10 minutes, hence the `-timeout`. Tests that need `rclone` or `ffmpeg` are skipped where these are missing.
- Tests must not reach the user's home, remotes or the network. The `TestMain` of a package sees to it (temporary `HOME`, `ANICLI_*_DIR` and `RCLONE_CONFIG`, site URLs that lead nowhere). Made-up services are in `albumstest`, `anitsutest`, `seasonstest`, `seadextest`, `releasestest` and `archive/drivetest` (a Google Drive for the real rclone, which can also damage uploads).

## Architecture

`cmd/anicli` calls `cli.Execute(tui.Run)`: cobra commands in `internal/cli`, and the bubbletea interface in `internal/tui` when there is no command. Both are front ends over the same packages; logic that both need goes into those, not into either one.

**Targets.** Everything that can be chosen is a string, parsed by `paths.ParseTarget`: a plain Anitsu path, `worldsub:`, `local:`, `remote:<container>|<inner path>`, `nyaa:`, `tosho:` or `mkdir:`, optionally with ` => destination`. Selections, saved lists, the queue and CLI arguments all hold these. `paths.BuildPlan` makes the `Plan` of files that a transfer brings or sends.

**Transfers.** `internal/transfer` has downloads, encrypted streams, re-encoding, room checks and the `Tracker` whose `Snapshot` both front ends draw. `internal/archive` builds on it for the `.tar.enc` containers on remotes: listing, reading, uploading, restoring, moving, joining, deleting, the trash and the second copy. `StreamMixed` and `DownloadMixed` in `archive/mixed.go` take targets of several sources at once.

- Uploads go through `archive.Upload` or `StreamMixed`, never straight to `transfer.StreamToRemote`: an existing container must get a new part (`.partN.tar.enc`) and not be replaced by a few files.
- What is moved or deleted inside a container is a list in a part of its own, without files (`archive/changes.go`), until it is joined. An entry that was moved keeps its first path in `Was`: whatever finds files by path has to fall back to it.
- Everything is sent through `transfer/rcat.go`, which checks the MD5 of what arrived.
- The upload window's preview and the upload itself plan with the same `planMixed`; they have to say and do the same.
- A new kind of transfer has to say whether its bytes were received, sent, moved or only read (`transfer/work.go`), for the statistics.

**Queue.** `queue.Job` is a transfer as saved on disk; `queue.Run` runs it for the TUI and `anicli queue run` alike, so a new kind of job goes there. `queue.Retryable` decides what is tried again by the words of the error, in every language: new error texts may need their words there.

**Playing.** `player.Resolve` turns targets into a `Library` that a local HTTP server gives to external players with seeking, opening `.tar.enc` and torrents as they are read. `internal/library` serves the same over WebDAV and SMB to phones. `internal/traffic` slows transfers down while a player waits, and `internal/watch` keeps what was watched.

**What an anime is.** `catalog` has one entry per anime, `seasons` tells its season folders apart through AniList, and `backup` compares the containers with the MAL list. `releases`, `compare` and `mux` build on names and episode numbers parsed from files. `releases/upgrades.go` holds the backup against `seadex`, a hand-kept list of the best releases.

**State.** Settings are saved with `config.SaveChanges`, which writes only what changed, as a sync may have written the rest. `appsync` merges devices by adding up what each knows (`sums.go`), and overwrites nothing.

**TUI.** One `Model` (`model.go`) with a `ModalKind` for the open window; the state and keys of each window are in its own file. Slow work runs in a `tea.Cmd` and comes back as a message, often with a sequence number so that late answers are dropped. Test narrow screens too: the existing tests check that nothing is wider than the terminal or cut.

Anitsu, AnimeTosho, AniList and Apple's store refuse who asks too much. Reuse the caches that exist (`internal/once` while a window is open), and ask only for what is on screen or was chosen.

## Deleting

Deletions ask first, say what is nowhere else, and use Google Drive's trash unless told otherwise. Files on the remotes that aren't aniCLI's are never touched. A move deletes the original only after its copy was checked. `rclone cleanup` empties the trash of the whole account, whatever the path.

## Language

- Code, comments, tests, commits, README and commands are in English. Portuguese is only an optional language of the interface.
- Whatever the user reads goes through `internal/i18n`. The English text in the code is the key, and its Portuguese goes into `internal/i18n/pt.json` (sorted, same `%` verbs). Where one English text needs two in Portuguese, add a context after `##`, which is never shown (`"List##stats"`).
- `T` for a text, `F` with verbs, `N` and `Pick` for one and more, `Errorf` and `Error` for errors (`Error` for those declared in a package). Tables declared before the language is known use the type `i18n.Text` and are translated where they are drawn, as the language can change while aniCLI runs.
- Translate whole sentences, not pieces. Use `inEveryLanguage` in `internal/tui` for tests of narrow screens, as either language may be the longer one.
- `go test ./internal/i18n` reads the whole program and refuses missing or unused translations, texts shown without `i18n`, and Portuguese in the code.
- Never compare a translated text in the program. Commands, options, settings and JSON fields are the same in every language.
- Portuguese that has to stay: Anitsu's folders and their mirror on the remotes (`Letra A`..`Letra Z`), the `.juntando` and `.copiando` endings, and the words that recognise names of folders and releases (`temporada`, `dublado`).

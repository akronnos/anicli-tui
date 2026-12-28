# aniCLI — anime sources client, server and management tool, with a CLI and a TUI

Browse, download, watch and back up anime from Anitsu Cloud, World Cloud, Nyaa and AnimeTosho, in the terminal. Written in Go, and made to fit a phone in Termux as well as a wide screen. In English, with [Portuguese](#language) as an option.

This is the short version: the **[guide](docs/guide.md)** explains every feature, command and key.

## Features

- **Find**: search all the sources at once, or pick from the [catalog](docs/guide.md#choosing-from-the-catalog) by genre, studio, year and score. [Compare](docs/guide.md#comparing-sources) the video, audio and subtitles of several releases before you download.
- **Watch**: play from any source in [mpv, VLC or another player](docs/guide.md#playing-in-external-players), without downloading first. The [library](docs/guide.md#library-on-the-phone-and-tv) serves it all to your phone or TV over SMB and WebDAV.
- **Keep track**: [continue watching](docs/guide.md#continue-watching) where you stopped on any device, update MyAnimeList, [wait for a BD](docs/guide.md#awaited-releases) to come out, and see your [statistics](docs/guide.md#statistics).
- **Back up**: send encrypted `.tar.enc` containers straight to Google Drive, or any other `rclone` remote, without using the disk. An upload only adds [what is missing](docs/guide.md#containers-in-parts), and is [checked on arrival](docs/guide.md#checked-uploads).
- **Look after the backup**: see [what it lacks](docs/guide.md#backup-status) of your MAL list, spread it over [several remotes](docs/guide.md#backup-on-several-remotes), and keep a [second copy](docs/guide.md#second-copy-of-the-backup) on a disk.
- **Merge**: put the video, dub and subtitles of different releases into [one file](docs/guide.md#merging-tracks-of-different-files-mux), in sync even if they were cut differently, and without re-encoding what fits as it is.
- **Carry on**: transfers [survive closing](docs/guide.md#a-queue-that-survives-closing) and are tried again by themselves. Lists, settings and progress [sync](docs/guide.md#automatic-sync) between devices, encrypted.

## Install

It needs [Go](https://go.dev/dl/) 1.27 or newer to build:

```bash
go build -o anicli ./cmd/anicli
GOOS=linux GOARCH=arm64 go build -o anicli-arm64 ./cmd/anicli   # for Android (Termux)
```

These programs are used if they are in the `PATH`:

- **`rclone`**: for the backup and the sync. Preferably 1.76 or newer.
- **`ffmpeg`**: for merging and re-encoding.
- **`mpv`, `vlc`…**: to watch. On Termux, Android's video apps will do.

## Quick start

```bash
./anicli                                                # the TUI
./anicli login                                          # sign in to Anitsu; World Cloud needs no login

./anicli search "re:zero"
./anicli play "Animes/Letra F/Frieren"
./anicli download "Animes/Letra R/Re-Zero"
./anicli mux download --video nyaa:1234567 --audio "Animes/Letra F/Frieren" --audio-lang por

./anicli remotes create                                 # the backup's Google Drive; `remotes add gdrive:Animes` takes one that rclone has
./anicli config set-password                            # the containers' password: keep it, nothing else opens them
./anicli stream "Animes/Letra R/Re-Zero"                # encrypted, straight to the remote
./anicli backup                                         # what the backup lacks
./anicli remote restore Re-Zero.tar.enc --out ./restored
```

What to download, watch or send can come from any source, also mixed: a path on Anitsu, `worldsub:`, `nyaa:<id>`, `tosho:<id>`, `local:<path>` or `remote:<container>|<path>`. `./anicli --help` lists the commands, and the guide has [many more examples](docs/guide.md#quick-start).

A container opens without aniCLI too:

```bash
openssl enc -d -aes-256-cbc -pbkdf2 -in Re-Zero.tar.enc | tar -xf -
```

## Keys

| Key | Action |
|---|---|
| `1`–`9` | Browse, Search, Catalog, MAL, Lists, Remote, Local, Transfers, Settings |
| `Enter` / `Bksp` | Open / go back |
| `Space` / `e` | Mark an item / see what is marked |
| `/` / `f` | Search / filter |
| `P` / `W` | Watch / continue watching |
| `d` / `s` | Download / send to the backup |
| `M` / `F` | Merge / compare releases |
| `D` | Backup status |
| `B` | Library for the phone and TV |
| `I` | All about the item, with the synopsis |
| `Ctrl+P` | Find any action by name |
| `?` | All the keys of the current tab |

The mouse and touch work too. The guide has the [whole list](docs/guide.md#tui-main-shortcuts).

## Language

For Portuguese, change *Language* in `9 Settings`, or run `anicli config set language pt`. [More about it](docs/guide.md#language).

## Tests

```bash
go vet ./... && go test -race -timeout 30m ./...
```

They expect `ANICLI_LANG` to be unset, and those of `internal/archive` take about 10 minutes.

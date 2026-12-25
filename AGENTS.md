## Objective
- Anigui port to cli with tui

## Features
- TUI
- Auth
- encrypted upload stream to google drive using rclone
- Progress bar
- covers download
- option to create download lists / downloading using them
- option to specify container name for stream mode
- if omitted, use the anime directory name, still including it inside the container
- option to merge video, audio and subtitles from different files/sources without re-encoding (`mux`, `M` in the TUI), saved locally or streamed encrypted
- `mux` measures each episode's delay by comparing the sources' audio (`internal/avsync`), and leaves out episodes cut differently
- `compare` (`F` in the TUI) reads one episode per source, torrents included, tells editions apart by episode length and suggests what to merge
- `backup` (`D` in the TUI) compares the containers' contents with the MAL list: what is missing, incomplete, stored twice or in two releases; what is backed up gets a ☁ in the lists (`internal/backup`)
- delete (`x` in the Remoto and Local tabs and on what the backup has twice): asks first, says what is nowhere else, uses Google Drive's trash unless told otherwise
- that trash (`e` in the remotes window, `o`): compares what is in it with the backup first (`internal/backup/trash.go`). Emptying it asks twice, as it is the whole account's; single containers can be brought back or deleted for good (`internal/archive/untrash.go`), by the ID that Google Drive gives them, since two may have the same path. `internal/archive/drivetest` is a made-up Google Drive for the real rclone, to test that
- move (`m` in the Remoto tab, `remote move`): takes containers with their parts, or folders, to another remote of the backup; each file is copied, checked and only then deleted (`internal/archive/move.go`), and whatever is reading them goes on from the new place (`moved.go`)
- join (`J` in the Remoto tab, `remote join`): makes one file of a container and its parts, on its remote or another of the backup; the new file is sent under another name, checked, and only then takes the place of the old ones (`internal/archive/join.go`), and whatever is reading them goes on in it (`parts.go`)
- restores and players read each stretch in a single request, which is what fills the link on Google Drive, through one `rclone rcd --rc-serve` that also lists the folders (`internal/archive/remote_rc.go`); restoring again skips what the destination has
- season folders get their own cover and episode count from AniList (`internal/seasons`), on the screen and as `cover.jpg` in what is downloaded, sent, restored or merged (`internal/transfer/covers.go`); the catalog has one entry per anime. Covers alone are never added to a container that is there: they would make a part of it
- remote backup directory mirrors Anitsu's structure (`0-9`, `Letra A`..`Letra Z`)
- option to download/stream OST into `<Anime>/OST/*` alongside episodes (`<Anime>/<Season>/OST/*` for multi-season anime, matched by season number or year)
- ENV var for non-interactive password
- Setting default password
- Default remote cloud path
- option to spread the backup over several remotes, shown together
- the phone library also has the torrents of the saved lists and those being watched: listing them joins no swarm, at most three are open at once (`internal/library/source.go`), and a file is fetched whole only once it is played, not for a thumbnail (`Browsed` in `internal/nyaa/play.go`)
- watch progress (TUI, `play`, the phone library), "continue watching" and MAL updates that ask first. The app sync adds up what each device knows and overwrites nothing (`internal/watch/sync.go`; what else is added up is in the table of `internal/appsync/sums.go`)
- episodes marked as watched by hand (`b` in the lists, `b` and `u` in the "continue watching" window; `internal/watch/mark.go`), with a ✓ on what was watched. It goes by the file: `internal/player/file.go` says which one a row of a list is, just as the player would
- list of releases to wait for (`L`, `anicli releases`; `internal/releases`): the BD of a season or a film, not weekly episodes. It is looked for on Nyaa and AnimeTosho as aniCLI opens and every 6 hours (`release_checks`), and told once when it is out. Which season a torrent is of, or which part of one, and whether all of it is there, is told by its title (`title.go`, `judge.go`; checked against real titles in `testdata/judged.json`; what is a part of what comes from AniList's relations, `anime.go`) and by the AniDB number that AnimeTosho files it under. Requests go to a site one at a time: AnimeTosho refuses about a dozen at once. A transfer that brought a whole release marks it as got. `s` in that window (`anicli releases suggest`; `suggest.go`) suggests what to wait for, by the backup as it was read last against the MAL list: what has ended and is there only from the web, TV or DVD, going by its names, and what ended in the last two years and isn't there. What was taken off the list, or refused, is remembered for good, so that it isn't suggested again on any device
- before a download, restore or merge to this device, it checks that it fits (under WSL, also on the Windows drive that holds Linux's disk) and brings nothing otherwise; `--what-fits`, the window's Enter, or `r` on a refused one bring the files that do (`internal/transfer/room.go`)
- everything is sent through `internal/transfer/rcat.go`, which makes sure that what arrived is what was sent, by MD5: rclone compares it since v1.76.0, and for older ones aniCLI asks the service. What arrived damaged is deleted, as it would count as uploaded, and sent once more (a torrent that is sent as it comes can't be read again: the queue starts it over). What was cut short is deleted too, where it stays (in a folder; Google Drive drops it). What isn't ours is never touched. A move compares a copy that was there before with the original, before that one goes. `internal/archive/drivetest` takes uploads and can damage them
- uploads check the remote's room before they start, also with a single remote (`internal/archive/upload_room.go`). What a re-encode or `mux stream` makes waits in the temporary folder until all of it is ready: whether that and the upload fit is told by the files made so far, before each one and while it is made (`internal/transfer/batch.go`). It ends as soon as they clearly don't, and warns while they may not (`Snapshot.Caution`)
- while a torrent plays, the episodes left behind are deleted when the next one needs their room, and fetching stops before a disk that fills up is full (`internal/nyaa/play.go`); of a file that is larger than the disk only the stretch around the player is there, and what was played is deleted (`internal/nyaa/play_stretch.go`, `drop.go`)
- after a jump in a torrent, what the peers were asked for before is taken back, and for two seconds only what comes next is asked for, then more and more of the rest (`internal/nyaa/jump.go`). anacrolix asks for a piece from its beginning, so what comes before the player in its piece is skipped by writing in its private note of what came (`internal/nyaa/skip.go`; if a new version has no such note, nothing is skipped)
- peers that are gone are called again as soon as something is to be asked of them (`internal/nyaa/peers.go`): after a network drop, a long pause, or once a player goes back to what was deleted, as nearly all hang up once they were told of every piece. anacrolix alone waits until the tracker may be asked again, often half an hour. Connections that died without a word are noticed after about 20 s, as peers are called through a dialer that has TCP ask who is silent (`dial.go`; anacrolix turns that off and waits for 150 s), and right away once the computer slept for over a minute
- while a player waits for data, transfers go slowly (`player_first`, `internal/traffic`); it tries now and then whether that helps, and lets them go on if it doesn't
- statistics (`H`, `anicli stats [page]`): of the MAL list, of what was watched, of the backup and of transfers. `internal/stats` works them out (`stats.go`; `files.go` for the backup, whose groups, quality and codecs come from the names), lays the pages out (`sections.go`) and draws them for the TUI and the CLI alike (`draw.go`: bars, columns by day, week or month, a calendar; no line wider than asked for, nothing cut). What was transferred and watched is counted by day and device in `internal/tally`, which has only numbers: each device raises only its own, so that the sync adds them up by taking the greater ones, and a change in them alone is no reason to sync (`quiet` in `internal/appsync/sums.go`)
- whether bytes were received, sent, moved or only read is told by what the tracker's stage is, or by `CountAs` where that doesn't tell (`internal/transfer/work.go`): what comes just to be sent on counts as sent, and what was there already (`AddPresent`, `AddLocal`) as nothing. A new kind of transfer has to say what it is
- the app sync is also done without asking (`internal/appsync/auto.go`, `auto_sync`), on devices where it was done by hand once: as aniCLI opens, once a change was left alone for a minute, when someone is back, and as it closes, which waits for it. It takes what the last one by hand did, but never the sessions, whose codes work once. Settings are saved with `config.SaveChanges`, which writes only what was changed: a sync may have written the others meanwhile. Those that begin anew (their file was deleted, or `config reset --all`) forget the last sync, or the defaults would go to the other devices
- the catalog is picked by genre, studio, type, year and score, and sorted (`f` in its tab, `anicli catalog --genre`; `internal/catalog/filter.go`), and `I` tells in any tab what the anime in focus is about. Both come with the catalog's feed, which has them from MyAnimeList; the synopses wait in a file of their own (`internal/catalog/synopsis.go`), as they are most of it. World Cloud's entries borrow it all from the same title of the other catalog (`Borrow`)
- second copy of the backup (`C` in the Remoto tab, a section of `D`, `backup copy`; setting `second_copy`, which isn't synced): a folder of a disk or of another remote, with the same folders and files, best rated anime first (`internal/archive/second.go`, `internal/backup/second.go`). What passes by is opened and read to its end (`through.go`) and compared by MD5; what goes to a disk is read back from it, and goes on where it stopped (`second_local.go`). Nothing is deleted there because the backup lost it, nothing takes the place of what has more, and what is damaged never takes the place of another. A disk that isn't there isn't taken for an empty one (`SecondGoneError`)
- `backup check` (`v` in the window of `C` and in that section) reads containers to their end (`internal/archive/check.go`); what that told is kept by path, size and date in `checked.json`, with the MD5, so that a later check can tell what a disk changed even if nobody else knows it. Both take days, so in the queue they let other transfers go first (`archive.ErrAside`, `queue.Long`) and go on from there
- a sound when a transfer ends or fails for good (`internal/notify`): a notification in Termux, where its command is installed, else the terminal's bell. Nothing on Windows: under WSL it only goes to the terminals that came through SSH
- transfer queue that survives closing (resumed when asked, or with `anicli fila run`), with automatic retries of network errors

## Functionality
- Narrow terminals support (9:20)

## Additional files
- Benchmarks to measure speed

## Requirements
- Download/upload optimization for maximum speed

## Downloaded files structure
- files are bundled inside their anime directory (preserving nested release/season subfolders, optional `cover.jpg` in the anime's folder and in each season's, and `OST/*` directly under it, or under each season folder for multi-season anime)


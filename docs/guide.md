# aniCLI guide

How each feature works, with all the commands and keys. The [README](../README.md) has the short version, and how to install it.

- [Features](#features)
- [Language](#language)
- [Quick start](#quick-start)
- [TUI: main shortcuts](#tui-main-shortcuts)
- [Choosing from the catalog](#choosing-from-the-catalog)
- [Playing in external players](#playing-in-external-players)
- [Library on the phone and TV](#library-on-the-phone-and-tv)
- [Continue watching](#continue-watching)
- [Awaited releases](#awaited-releases)
- [Statistics](#statistics)
- [A queue that survives closing](#a-queue-that-survives-closing)
- [Automatic sync](#automatic-sync)
- [Sound when done](#sound-when-done)
- [When it doesn't fit on the disk](#when-it-doesnt-fit-on-the-disk)
- [Comparing sources](#comparing-sources)
- [Backup status](#backup-status)
- [Merging tracks of different files (`mux`)](#merging-tracks-of-different-files-mux)
- [Containers in parts](#containers-in-parts)
- [Moving and deleting inside a container](#moving-and-deleting-inside-a-container)
- [Checked uploads](#checked-uploads)
- [Deleting](#deleting)
- [Backup on several remotes](#backup-on-several-remotes)
- [Second copy of the backup](#second-copy-of-the-backup)
- [Benchmarks](#benchmarks)

## Features

- **Responsive interactive TUI (9:20 + desktop)**: 9 tabs (`1 Browse`, `2 Search`, `3 Catalog`, `4 MAL`, `5 Lists`, `6 Remote`, `7 Local`, `8 Transfers`, `9 Settings`; labels get shorter with the width), on screens from 36 columns on (also with the on-screen keyboard, at `36×14`), `hjkl`/arrow navigation, a window with the full text (`I`) for names that are too long for a narrow screen, and mouse/touch.
  - **It remembers where you were**: going back (`Bksp`/`←`/`h`) in Browse, Remote or Local puts the cursor on the folder you just left; `o`/`O` opens the exact folder of an item from Search, Catalog, MAL, Lists, Browse and the Selection Manager (`e`).
- **Anitsu login + public World Cloud support (`cloud.worldsub.workers.dev`)**: Discord OAuth2 PKCE with a manual fallback for Anitsu, plus full integration with the **World Fansub / World Cloud** catalog (no login needed; `W` on the first screen, a virtual `World Cloud (worldsub)` folder in `Browse`, unified `[WORLD]` results in `Search`/`Catalog`/MAL, Range downloads, inspection and `.tar.enc` streams straight to Drive from `cloud.worldsub.workers.dev/0:/...` or `worldsub:/0:/...` URLs).
- **Encrypted stream upload to Google Drive with `rclone` (no disk used)**:
  - Optimized pipeline: multi-connection HTTP/1.1 downloads (or local / Nyaa / repacked remote files) into a **bounded ring buffer in RAM** (`64 MiB` by default) → `tar` without compression, with an **embedded PAX index (`ANICLI-IDX-V1`)** → **OpenSSL AES-256-CBC/PBKDF2** (`.tar.enc`) → `rclone rcat --size <exact> --drive-chunk-size 64M`.
  - **Names and folders on Drive**: by default the container takes the [**name of the anime**](#the-name-of-a-container) without spaces (`_` instead, e.g. `No Game No Life` → `No_Game_No_Life.tar.enc`), inside Anitsu's structure (`0-9`, `Letra A`–`Letra Z`, or `--flat`), and keeps the original folder of the anime/seasons inside the file. Compatible with `openssl enc -d -aes-256-cbc -pbkdf2` and `anicli decrypt`.
  - **Complete a backup without sending it all again**: if the container already exists on Drive, only what is missing is sent, in a file next to it (`No_Game_No_Life.part2.tar.enc`), and nothing that was there is touched. Listing, peeking, playing and restoring treat the parts as one container. `--if-exists replace` replaces everything, `--if-exists skip` skips it, and `J` [joins the parts](#joining-into-a-single-file) into a single file (see [Containers in parts](#containers-in-parts)).
  - **Tidy a container without sending it again**: files and folders inside it get other names and places, or go away, in a few seconds, and it can be undone (see [Moving and deleting inside a container](#moving-and-deleting-inside-a-container)).
  - **See what an upload will do before it starts**: the upload window (`s`) says whether the container exists and on which remote, how many files go and how much that is, and what is lost by replacing it (see [Before sending](#before-sending)). If the anime is in a container with another name, it [offers that one](#there-under-another-name).
  - **Several anime at once**: what you mark in the tabs goes to one container for each anime, with all that you marked of it (see [Several anime at once](#several-anime-at-once)).
  - **Checked on arrival**: the MD5 of each upload is compared with that of what Google Drive received. What arrives damaged is deleted and sent again by itself. [How it works](#checked-uploads).
- **Watch in external players (`anicli play` / `P` key)**:
  - A local HTTP server with a random token in its URLs, **seeking (HTTP Range)** and an **M3U playlist** serves videos from **every source** — Anitsu Cloud, World Cloud, local files, `rclone` remotes, entries of `.tar.enc` containers (AES decrypted on demand, with instant seeking) and Nyaa torrents (downloaded on demand, first the stretch that the player asks for) — to **mpv, VLC, IINA, Celluloid, MX Player, mpv-android, Just Player** and others.
  - Finds the player by itself (on Termux it opens Android's video app through an intent, with the playlist of the next episodes), takes a command of your own (`player_cmd`, with `{url}`, `{mime}`, `{title}`) and opens to the local network with `--lan` / `player_bind lan`, to watch on the TV or phone. Nothing is written to disk but the temporary cache of torrents, deleted when it stops; what was just served stays in RAM, so that switching subtitles/audio doesn't stall.
- **Library on the phone and TV (`anicli library` / `B` key)**:
  - A read-only network folder (**SMB** and **WebDAV**), with a password and a fixed address: apps such as mpvRex, Kodi, Infuse or nPlayer browse Anitsu, World Cloud, the **backup** (each `.tar.enc` looks like a common folder), the lists (torrents included) and the downloads, and play straight from the source, one episode after another (see [Library on the phone and TV](#library-on-the-phone-and-tv)).
- **Local upload (`anicli upload` / `[7] Local`) and mixed sources with a chosen place (`=> destination`)**:
  - Sends local folders/files straight to `.tar.enc` (`anicli upload` or `U`/`7`), or combines items from **Anitsu**, **this device**, a **remote** (`remote:<file.tar.enc>|<subpath>`), **Nyaa** (`nyaa:<source>|<subpath>`) and **AnimeTosho** (`tosho:<id>|<subpath>`) in the same batch/list.
- **Any layout of folders inside the container**:
  - Give each item a subfolder/name of its own (`<target> => <subpath>`), create folders (`n` in the layout editor / `mkdir:<folder>` / `--mkdir`), rename folders or files (`r` / `--rename old=new`), take levels out (`u` / `--unwrap`), put everything under one root folder (`W` / `--wrap`), and manage folders directly in `[7] Local` and `[6] Remote` (`n` new folder, `R` rename).
  - Interactive tree view (**Selection (`e`) → `L` / `Tab`**, or **`Ctrl+L`** in the Download and `.tar.enc` Stream windows) with a preview of the final names and of the folder of the batch.
- **Nyaa / BitTorrent integration (`anicli nyaa` / `N` or `t` in Search)**:
  - Search, `peek`, local download and streaming straight to `.tar.enc` from an ID/URL/magnet/`.torrent`, choosing files (`-i`/`--select`), `--stage-first` in `temp_dir`, `--seed-ratio` and a conservative network profile (TCP first, passive DHT on demand, so as not to overload NAT/conntrack when ending or cancelling).
  - Downloads go on from where they stopped: what was downloaded stays in `<destination>/.anicli-torrents/<infohash>` when the download is cancelled or fails (deleted once it completes, or after 7 days without use). Files that the destination already has with the same size are skipped (`--force` downloads them again), and the metadata got from peers by magnet is kept in a cache. A direct stream deletes each file from the disk as soon as it is sent, so it takes about two files instead of the whole batch.
  - If the peers go away midway (the network dropped, the pause was long), aniCLI calls again those it knew, without waiting for the next question to the tracker, which may take half an hour. That goes for downloading, sending and watching. A connection that dies without a word is noticed in some 20 s, or right away if it was the computer that slept, and while nobody answers aniCLI tries some peers every 10 s. Meanwhile, what was asked of the peer that is gone comes from the others. qBittorrent itself takes about 2 min to give up on a dead connection, and until then takes no other from the same address.
  - <a id="deband"></a>**`[Deband]` in the name of the folder**: some releases have bands of colour in dark scenes and skies, which the player can smooth, but nothing in the file says so. When a torrent is downloaded, sent or merged, from Nyaa or AnimeTosho, aniCLI asks [SeaDex](#upgrades) about it, by its hash. If SeaDex recommends or requires *deband* for it, the folder of the release gets the note: `[Grp] Show S1 [Deband]`. In mpv, `b` turns the filter on.
    - The episodes keep their names, and a film that is a single file gets a folder. The folders of a `=> destination` that you typed stay as they are.
    - If the release is already there under the name without the note, on the disk or in the container, it goes on in that folder, and nothing comes twice. That goes the other way round too.
    - If SeaDex doesn't answer within 6 s, the transfer starts without the note, and says so.
- **AnimeTosho integration (`anicli tosho` / `A` or `Ctrl+S` in Search)**:
  - Searches [animetosho.net](https://animetosho.net) — a mirror of Nyaa, TokyoTosho, AniDex, nekoBT and AniTracker — through its official JSON feed (`feed.animetosho.net`), without scraping HTML; `aid:<n>` lists the releases of an AniDB anime, ★ marks SeaDex's picks and `K` sorts (recent, seeders, size, old).
  - Releases become `tosho:<id>` targets (`/view/<id>` and `/download/<id>/torrent` links, and the old `animetosho.org/view/<slug>.n<id>`, work too) and use the same BitTorrent engine as Nyaa: peek, partial selection, download, `.tar.enc` stream, player, size, covers and lists. The `.torrent` comes from AnimeTosho's storage (or from the original site when it keeps no copy), with the magnet in reserve.
  - The direct download links (fileditch, gofile etc.) aren't used: they ask for anti-bot pages or tokens.
  - The feed takes ~5–30 s to answer new searches (Cloudflare keeps each answer for 30 s); searches repeated in the same session come from memory for 10 min (`r` asks again).
- **Continue watching (`anicli continue` / `W` key)**: aniCLI notes how far you got with `P`, with `anicli play` and through the library on the phone or TV. One key opens the next episode, and a **Continue watching** folder in the library begins at the right one. What you saw elsewhere can be marked by hand (`b`), and watched episodes get a ✓ in the lists. Finished episodes can go to MyAnimeList, always asking first. [How it works](#continue-watching).
- **Awaited releases (`anicli releases` / `L` key)**: a list of what you are waiting to come out on BD, such as the last season of an anime or a film. aniCLI looks for it on Nyaa and AnimeTosho by itself and tells you when it is out. Until then, it says what there is (only volume 1, only without subtitles…). From there you can download, send, watch or compare it. It also suggests what to wait for: what your backup only has from WEB or DVD, and what ended recently and isn't in it. [How it works](#awaited-releases).
- **Statistics (`anicli stats` / `H` key)**: your MAL list in numbers (scores, hours, what is left to watch), the genres and studios you like most, what you watched each day, what the backup has and how much was downloaded and sent, adding up all your devices. [What counts](#statistics).
- **A queue that survives closing (`anicli queue`)**: downloads, streams, restores and covers/OST are kept until they end. If you close aniCLI before that, the next one asks whether to resume them, and they go on from where they stopped. What fails because of the network or the remote is tried again by itself. [How it works](#a-queue-that-survives-closing).
- **Sound when done**: the terminal tells when a transfer ends or fails for good, in the TUI and in the commands. On Android it can come as a notification, also with Termux off the screen. On Windows there is neither sound nor notice. [How it works](#sound-when-done).
- **Only starts if it fits**: downloads, restores and merges check the room on the destination disk first, under WSL also that of the Windows drive. If only a part fits, you can bring that part. Uploads check the room on the remote and, when they re-encode or merge, that of the temporary files too. [How it works](#when-it-doesnt-fit-on-the-disk).
- **Backup on several remotes (`anicli remotes` / `o` key in `6 Remote`)**: adds up the space of other `rclone` accounts or services. They all show together, and each upload goes to where the anime already is. aniCLI signs in to a [new Google Drive](#a-new-google-drive) by itself, without `rclone config`. [How it works](#backup-on-several-remotes).
- **Remote: peek (`peek`), inspect (`i`) and restore (`restore`)**:
  - AES-256-CBC random access to `.tar.enc` on the remote (HTTP Range on a local `rclone`, with `rclone cat` as a fallback): instant reading ($O(1)$) through the embedded PAX index or a sparse search of `tar` headers, a local cache of indexes on disk (no passwords in it), remote entries added to the selection (`+`/`s` in Peek) and extraction by folder/file/glob (`--only`).
  - **Continuous reading**: what is read in sequence (the whole container, an episode, what the player plays) comes in a single request, which fills the link on Google Drive: 57 MB/s, against 17–19 MB/s in 8 MiB blocks, four at a time (measured in 12/2026). If the connection drops, it goes on from where it stopped.
  - **Quick to open**: one `rclone` reads the index and then the files, and a container that is as its folder last showed it isn't checked again before it is read. On Google Drive, restoring or playing with a command begins after 3–4 s, and the player has its first bytes about 1.5 s after `P` (measured in 12/2026).
  - **New containers from old ones**: files that follow each other in a container are also read with a single request when you send them on to another one (`s` in Remote, `stream "remote:…"`). An album takes about a quarter of the time.
  - **Small files that lie far apart**: covers between the songs, for example, are asked for eight at a time when you restore them or send them on, instead of waiting a second or more for each. The 69 pictures of a container with soundtracks came in 16 s instead of 68.
  - Restoring again, even the whole container, skips the files that the destination already has with the same size; `--force` downloads them all. A file only gets its final name once it is complete (until then it is a `.part`).
  - **Inspecting remote video (`i` in `6 Remote`/Peek/Selection and `anicli inspect`)**: reads the video/audio/subtitle metadata and gives a quality score without downloading the whole container, for `remote:<file.tar.enc>|<entry>` as for files that aren't encrypted on the remote (`gdrive:...`).
- **Optional FFmpeg re-encode and remote staging (`--reencode`, `--temp-remote`)**:
  - Optional transcoding (H.265/CRF, set with `--vcodec`, `--crf`, `--preset`, `--acodec`, `ffmpeg_skip_same_codec`, `ffmpeg_skip_codecs`, `--force-reencode`) in downloads, streams, uploads, restores and torrents, reading remote/.tar.enc/torrent entries over local HTTP Range (`--http-input`), with `--temp-remote` for staging large batches.
  - The `ultrafast`…`placebo` presets work for any encoder: they become SVT-AV1's numbers (`medium` = 8), NVENC's `p1`–`p7`, QSV's names and AMF's `speed`/`balanced`/`quality`; a preset of the encoder itself (e.g. `p5`, `6`) goes as it is. `--crf` becomes the constant quality control of hardware encoders (`-cq` in NVENC, `-global_quality` in QSV, QP in VA-API and AMF). With libx265, the threads limit the size of x265's pool (`pools`), and MP4 text subtitles (`mov_text`) become SubRip in the `.mkv`.
  - A re-encode only stays if it is worth it: a video that is already compressed at a low bitrate may come out larger (and always loses quality). If the re-encode isn't at least 5% smaller than the original, the `.mkv` gets the original video copied as it is (audio and subtitles follow the settings). `--force-reencode` keeps the re-encode anyway.
  - Audio (`--acodec`) is decided track by track. Copied as they are: a track that is already in the target codec (with `ffmpeg_skip_same_codec`), a lossy track when the target is lossless (e.g. AAC → FLAC), or a lossy track whose bitrate wouldn't get at least 5% smaller (e.g. E-AC3 5.1 at 224k → Opus, which uses 320k for 5.1; the `-b:a` of the extra arguments counts). If the video is skipped and all the tracks would be copied, the file stays as it came. With the video copied, if the conversion makes the file larger (tracks whose bitrate Matroska doesn't tell), the original audio stays. In `libopus`, 5.1 tracks from AC3/E-AC3/DTS (and other layouts that it refuses) become the closest layout that it takes, instead of failing. `--force-reencode` converts all the tracks.
- **Merge video, audio and subtitles from different files (`anicli mux` / `M` key)**:
  - Takes the video of one source, the dub of another and the subtitles of a third, and writes one `.mkv` per episode, **without re-encoding** (the tracks are copied with FFmpeg). Each source can be of any kind: Anitsu, World Cloud, Nyaa, AnimeTosho, `.tar.enc` entries, local folders (loose `.ass`/`.srt` too) and `rclone` remotes.
  - `mux download` saves to any folder (`-o`); `mux stream` sends straight to Drive as `.tar.enc`. Episodes are matched by season and number, and what has no match is listed instead of guessed.
  - **Automatic sync**: the delay of each episode is measured by comparing the audio of the sources with that of the video (even a dub against the original), and an episode with a different cut is put in step [part by part](#episodes-cut-differently), the one case in which its audio is encoded again.
  - **Presets** keep which tracks to take from each source; `dual` comes ready (Japanese audio of the video, Portuguese of the other source and the subtitles of both), and in the TUI all that is left is to choose the two items.
- **Compare sources (`anicli compare` / `F` key)**: shows what each version of an anime offers (video, audio, subtitles, episodes, size and score), reading one episode of each, torrents included. It also finds other versions on Nyaa and AnimeTosho and suggests what to merge with `mux`. [How it works](#comparing-sources).
- **Backup status (`anicli backup` / `D` key)**: compares what the `.tar.enc` hold with your MyAnimeList list and shows what you completed and didn't store, the seasons and episodes that are missing, what is stored twice, alike or in another version, and what has a [clearly better release](#upgrades). What is in the backup gets a `☁` in Browse, in the Catalog, in the search and in the MAL tab. [How it works](#backup-status).
- **Second copy of the backup (`anicli backup copy` / `C` key in `6 Remote`)**: copies the containers to an external disk or another service, beginning with the anime you rated highest, and checks each one on its way. You can stop and go on another day. `anicli backup check` reads what is stored and tells what is damaged, down to the episode and the minute. [How it works](#second-copy-of-the-backup).
- **Catalog by genre and studio (`f` in `3 Catalog` / `anicli catalog`)**: picks anime by genre, studio, type, year and score, and tells what each one is about (`I`, in any tab). [How it works](#choosing-from-the-catalog).
- **MyAnimeList integration (`anicli mal` / `[4] MAL` tab)**:
  - OAuth2 PKCE + matching in several layers between your MAL list, alternative titles, Jikan's franchise relations (sequels, films, OVAs, specials) and the index of folders of the cloud (`cloud_folders.json`); with filters by status (`a`/`p`/`C`/`h`/`x`/`t`), order (`S`), an Anitsu/Local filter (`o`/`O`), export (`E`) and editing (`m` / `anicli mal update`).
- **Inspection and size (`anicli inspect` / `anicli size`)**:
  - Reads MKV/MP4 over HTTP Range (`ffprobe` + a native MKV/EBML parser in Go) and shows codecs, tracks, bit depth/HDR and a `0–100` score (`S`–`F`), and adds up sizes (Anitsu/Local/Remote/Nyaa) with a `.tar.enc` estimate (`z`).
- **Covers (`cover.jpg`) and OST (`--ost`)**: keeps the folder structure (LCA or `=> destination`), gets the cover of the anime, that of [each season](#cover-of-each-season) and that of [each album of the OST](#cover-of-each-album) that came without a picture, and optionally includes OST tracks/folders in `<Anime>/OST/*` — or `<Anime>/<Season>/OST/*` for multi-season anime, by season number or date/year (`--ost` / `include_ost`). Each album keeps a folder of its own there. The cloud only lists 60 folders a minute, and the OST of one anime may have more (that of Angel Beats! has 76): aniCLI then waits and shows how many seconds are left, up to a minute. If the cloud still doesn't answer, a warning says so. What it listed is kept (see *The list of an OST* below), so the next time takes a second or two. Where the cloud has the OSTs of several anime in one folder, such as `Fate Stay Night (+ Zero + Prototype)`, only those of the anime itself come. A film and a series of the same title (`Fate/stay night: Unlimited Blade Works`, of 2010 and 2014) are told apart by the files: with numbered episodes it is the series, which gives the folder of a torrent or merge its name, the cover and the OST. [Merges](#merging-tracks-of-different-files-mux) can take it along too.
  - **FLAC or MP3** (`ost_format`, *Format of the OST* in `9 Settings`): the cloud has many albums twice, as FLAC and, in a folder `MP3`, as MP3. By default both come. With `flac` or `mp3`, a song that is there in both only comes in that format; `--ost-format flac` says it for one command, and brings the OST along by itself. In `9 Settings`, Enter goes through *All there are*, *FLAC, if in both* and *MP3, if in both*, and the windows say it where the OST is marked (*Download OST in FLAC*).
    - What is there in a single format always comes, whichever you chose. It is looked at song by song, by title, or else by track numbers and sizes, as a folder `MP3` isn't always a copy: those of the radio shows of Angel Beats! have other episodes than the FLACs next to them. The TV size of a song, or its instrumental, only counts as there if the other format has that too. When in doubt, a song comes.
    - Other lossless formats (WAV, APE...) count as FLAC, and other lossy ones (M4A, OGG...) as MP3. Pictures come from the folder that is left out too, unless the album has the same one elsewhere.
    - **Two MP3 versions**: some albums have `MP3` and, in it, `MP3/Versão 02`, the same songs from somebody else. With `flac` or `mp3` only one comes: the one with more songs, or else the one with larger files (often 320 kbps, where the other has less), or the first if they are about as large. Where the names of the two have nothing in common, the FLACs of the album tell whether they are the same. The files stay in the folder that the cloud has them in. If each has a song that the other lacks, such as an instrumental in one and the TV size in the other, both come. So do several versions as FLAC, and everything with `all`.
    - It goes for the OST that comes along with an anime, not for OST folders that you choose yourself, nor for what is in a container already. A container that has the other format keeps it, and gets the songs in the new one as well.
  - **The list of an OST** is kept on this device (`osts` in the cache folder), as is that of all the OSTs. For two hours the cloud isn't asked for any of its folders; after that, only for the first and for those whose date is another one since. A song put deep inside an album that was listed already may take up to a week to be noticed. If a song is gone or was replaced meanwhile, the transfer stops there, the list is thrown away, and the queue tries again with a new one.
- **Covers on the screen (TUI)**: shows the cover of the anime in focus in the **Details** panel, in a card beside the title on narrow screens (9:20; 7 to 12 lines, by the height — gone with less than 22 lines) and enlarged with `V` (`↑↓` or the mouse wheel go through them like a gallery; tapping the cover opens it too). Each cell is sampled at 8×8 and drawn with the block that represents it best — quadrants (`▘▚▌`) or eighths (`▂▅▎▊`) — in the two closest colours, in true color or 256 colours: outlines are precise to 1/8 of a cell, which matters a lot in fonts with tall cells. Works in any terminal with colours, Termux, tmux and SSH included. If the terminal's font draws those blocks with gaps, use `9 Settings` › *How covers are drawn* › Compatible (`cover_half_blocks`, only half blocks `▀`).
  - **Covers as pictures**: in terminals that draw images, the cover shows as a real picture, at the resolution of the screen, from the large poster (MAL 424×600 and AniList 460×647, twice the usual; other origins as they are). As it opens, aniCLI asks the terminal what it supports (takes milliseconds) and picks Kitty (kitty, Ghostty), iTerm2 (iTerm2, WezTerm, Termux with image support) or Sixel (foot, Konsole, Windows Terminal, xterm `-ti vt340`); without support, covers stay in blocks. While the picture is made (~30–130 ms), the cover shows in blocks. It is only drawn again on the lines that the screen rewrites (e.g. as the list beside it scrolls), together with them, in a synchronized update on terminals that have it. In `9 Settings` › *Covers as pictures* (`cover_graphics`): Automatic, Off (always blocks), or force `sixel`/`iterm2`/`kitty`.
  - **Termux**: image support (Sixel and iTerm2) got into Termux's code after 0.118.3 ([termux-app#2973](https://github.com/termux/termux-app/pull/2973)) and hasn't come out in a version on F-Droid/GitHub Releases yet; until then Termux shows covers in blocks. With a build that has it, it is found by itself. Inside tmux/screen covers stay in blocks: they don't pass images on to the terminal.
  - **Where the cover comes from**: the catalog's picture (Browse, Search, Catalog), MAL's `main_picture`, a `cover`/`folder`/`poster`/`capa` `.jpg`/`.png` in the local folder (up to two levels above the episode) or, for `.tar.enc`/folders of the Remote tab, Nyaa torrents and local folders without a cover, the name matched with the catalog (the panel shows which anime was recognised).
  - **Cover of each season**: the catalog only has the anime's cover (that of the first season). For the folders of the others (in Browse, Local and Remote) and the `S2`, `3rd Season`… releases of Nyaa and AnimeTosho, aniCLI asks AniList's public API, without a login, which are the sequels of that anime: only its MAL number is sent, one request does for all the seasons, and the answer is kept for 14 days. What AniList doesn't know (extras, some special editions) shows the anime's cover.
    - <a id="cover-of-each-season"></a>When downloading, sending, restoring with covers or merging tracks (`mux`), each season folder gets its own (`cover.jpg` or `cover.png`, as AniList has it), besides the anime's, which stays in its folder. A folder that has a cover (`cover.jpg`, `.png` or `.webp`, yours or the releaser's) keeps it — only `v`, which gets just the covers, and `--force` replace it; a season that AniList doesn't know goes without, instead of getting another's.
    - In a container that is already on the remote, the covers that are missing (those of albums too) go along with the next upload of episodes: alone, they would make one more [part](#containers-in-parts) (`--if-exists replace` sends everything again, with them).
  - <a id="cover-of-each-album"></a>**Cover of each album of the OST**: many of the cloud's albums come without any picture (those of Re:Zero, for example), and players have nothing to show. When downloading, sending or restoring with covers, each folder of songs without a picture gets a `cover.jpg`, from the first of these that has one:
    1. a picture of the front that is close by, in the same album (`folder.jpg` next to `CD1` or `MP3`, `Scans/Front.jpg`). Two-page spreads won't do;
    2. the cover of that album in Apple's store (iTunes), without an account: only the names of the anime, the album and the artist are sent, and nothing about folders of yours that aniCLI doesn't recognise as those of an anime. aniCLI only uses it when name, artist, date and number of songs leave no doubt. About half of the albums are there (fewer of the old ones), and the answer is kept for 180 days (14 when the store doesn't have it);
    3. that of its season, or of the anime.
    - A folder that already has a picture, or songs with one inside, stays as it is.
    - In a player that plays over the network, the cover goes [inside the song](#cover-inside-songs), also when the folder has none.
    - **What you already downloaded**: `v` on the anime's folder (or just on that of the OST) in `7 Local`, or `anicli covers "local:<folder>"`, puts the covers next to the songs. So does downloading or restoring again.
    - The store takes some 20 questions a minute. So as not to delay a transfer, the search stops after 45 s per anime (3 min in all); with `v`, after 3 min per anime. The albums that are left get the cover of the season or anime, and that is noted inside the file: `v` (or `anicli covers`) looks for their own again, from where the search stopped, and replaces it if it finds one.
    - On the screen, OST folders and their songs (Browse, Search, Local and Remote) show the cover of the anime or season, and [that of the album itself](#album-cover-on-the-screen) when it has one (in Search, only that of the anime).
  - <a id="album-cover-on-the-screen"></a>**The album's own cover on the screen**: in Browse and Remote, an album that came with a picture shows it: the one in its folder, or close by (`Scans/Front.jpg`, the album's folder next to `CD1`, or that of the first disc). Without any, the anime's stays; Apple's store isn't asked for this.
    - **Inside a container**: when peeking (`p`) into a folder with albums, the cover of the one under the cursor shows above the list, with the album's name and how many songs it has. `V` enlarges it, and `↑↓` go through the items. In folders with episodes only, and with less than 30 lines (the phone's keyboard open), the list keeps all the room.
    - In Browse, the anime's cover shows while aniCLI looks into the album's folder, and only once the cursor rests on it for 0.3 s, as the cloud refuses who asks too much. Those that were shown stay in the cache for 30 days.
  - **Termux's font**: Termux draws the blocks with its own font (`~/.termux/font.ttf`), and fonts with a large line gap (e.g. MesloLGL) draw them shorter than the line: each cell gets a strip above and another below that only show the background colour — striped, blurry covers. aniCLI measures the font (its metrics and the outline of `█`) and the real height of the cell, and picks blocks and colours knowing about those strips. Termux's default font doesn't have the problem; fonts whose blocks take the whole line still give the best result.
  - They load in the background only once the cursor stops (~90 ms), reuse the disk cache of `cover.jpg` and keep 32 covers in memory. Turn them off in `9 Settings` › *Show covers* (`show_covers`).
- **Encrypted sync of the app (`anicli sync` / `Y` in `5 Lists`)**:
  - Syncs settings, saved lists, sessions (Anitsu/MAL), [what you watched](#continue-watching), the [releases you wait for](#awaited-releases) and the [statistics](#statistics), encrypted with AES-256-CBC, through `rclone` (`merge`, `push`, `pull`, `status`, `--conflict`, `sync_remote`). After the first one by hand, [it happens by itself](#automatic-sync).
- **Optimized downloads, lists, passwords and benchmarks (`anicli bench`)**:
  - Multi-connection HTTP Range with `WriteAt` straight to `.part`, an idle watchdog (`25s`), a sliding speed window (`30s`), time and average; support for `ANICLI_PASSWORD`, `--password-stdin`, `--ask-password`, `anicli config set-password` (`0600`), a `benchmarks/` suite and `--live` calibration.

## Language

aniCLI speaks English. For Portuguese, change *Language* in `9 Settings` (it applies at once), or:

```bash
anicli config set language pt      # or en
ANICLI_LANG=pt anicli              # only this time; it wins over the setting
```

- Each device has its own setting: the sync doesn't carry it.
- Commands, their options and the names of settings are the same in both languages. So is what is on your remotes: Anitsu's folders (`Letra A`…) and your containers keep their names.
- Confirmations take `y` or `n`; in Portuguese, `s` ("sim") too.
- The library's own folders are named in the language in use, and open by the other language's names too, so what an app has saved keeps working.
- Messages that were saved, such as why a transfer failed, stay in the language they were written in.

## Quick start

```bash
# Open the interactive interface (TUI)
./anicli

# Sign in to Anitsu (Discord OAuth + manual fallback)
./anicli login
./anicli status

# Set the default remote path and the default password (0600 file)
./anicli config set default_remote gdrive:Animes
./anicli config set-password
./anicli config show
./anicli config reset                  # default threads/buffers/chunk again

# Browse and search (local catalog with alternative titles + Anitsu + World Cloud without a login)
./anicli ls "Animes/Letra R/Re-Zero"
./anicli ls worldsub:
./anicli search "re:zero"
./anicli catalog --genre comedy --genre romance --score 8 --sort score
./anicli catalog --studio ghibli --synopsis                     # a part of the name is enough; --genres and --studios list them all
./anicli catalog info frieren                                   # synopsis, genres, studio, year and score
./anicli catalog --worldsub --refresh

# Download or stream straight from World Cloud, without an Anitsu login
./anicli download "https://cloud.worldsub.workers.dev/0:/Seitokai%20ni%20mo%20Ana%20wa%20Aru!%20%5BTV%5D/"
./anicli stream "worldsub:/0:/Seitokai ni mo Ana wa Aru! [TV]"

# Inspect video (Anitsu, local, remote .tar.enc or rclone) without downloading the whole file
./anicli inspect "Animes/Letra R/Re-Zero"
./anicli inspect "Animes/Letra R/Re-Zero/ep01.mkv" --json
./anicli inspect "remote:gdrive:Animes/Letra N/NGNL.tar.enc|Extras/NCOP.mkv"
./anicli inspect nyaa:1234567                                   # torrent: only the pieces of one episode's header

# Compare versions of an anime and choose what to merge
./anicli compare "Animes/Letra F/Frieren" nyaa:1234567 tosho:686871
./anicli compare "Animes/Letra F/Frieren" --search              # also compares the best of Nyaa/AnimeTosho
./anicli compare --query "Sousou no Frieren" --top 0            # only lists the releases that were found

# Backup status: what is missing of the MAL list, incomplete, repeated or in two versions
./anicli backup
./anicli backup --missing --status watching
./anicli backup --status all --json
./anicli backup upgrades                                        # what has a clearly better release, by SeaDex; --refresh, --json

# Second copy of the backup, on an external disk or another service; what is there already is skipped
./anicli config set second_copy /mnt/d/Anime                    # or "D:\Anime", or other:Anime
./anicli backup copy                                            # everything: the anime you rated highest first
./anicli backup copy Frieren.tar.enc "Letra S"                  # only these
./anicli backup check Frieren.tar.enc                           # reads to the end and tells whether it is whole
./anicli backup check --second --again                          # reads the second copy again
./anicli backup check ~/Downloads/Show                          # looks through videos of this device for damage

# Watch in an external player (mpv/VLC/IINA; on Termux, Android's video app) with seeking and a playlist
./anicli play "Animes/Letra F/Frieren"                          # a folder becomes a playlist (natural order)
./anicli play --start 5 "Animes/Letra F/Frieren"                # begins at the 5th episode
./anicli play ~/Downloads/Anitsu/Frieren                        # local files
./anicli play "remote:gdrive:Animes/Letra F/Frieren.tar.enc|Frieren/Season 1"  # straight from the .tar.enc
./anicli play gdrive:Videos/Movies                              # rclone remote without encryption
./anicli play nyaa:1234567                                      # torrent downloaded on demand
./anicli play "tosho:686871|Season 1/ep01.mkv"                  # AnimeTosho release
./anicli play --lan --url-only -l queue                         # only URLs/playlist, for a TV/phone on the network
./anicli play --ip tailscale0 "Animes/Letra F/Frieren"          # URLs with Tailscale's IP (IP or interface; implies --lan)
./anicli config set player_share_ip tailscale0                  # fixes the IP of the URLs on the network (auto = default route)
./anicli config set player_cmd "mpv --fs"                       # auto | none | android | a command with {url}
./anicli config set player_first false                          # transfers don't slow down any more while the player waits for data
./anicli config set song_covers false                           # songs go to the player as they are, without the album's cover inside
./anicli config set ost_format flac                             # of the albums that the cloud has as FLAC and as MP3 (all | flac | mp3)
./anicli config set sound false                                 # no sound when a transfer ends
./anicli config set auto_sync false                             # sync only when you ask
./anicli config set release_checks false                        # look for releases only when you ask

# Wait for the BD of a season or a film, and know when it is out
./anicli releases add mushoku tensei 3                          # looks the name up on AniList; also mal:59193 or the MAL link
./anicli releases                                               # the list: what is out, and what there is for now of the others
./anicli releases show 1                                        # all the releases of the 1st of the list, and how to download each
./anicli releases check                                         # looks now; only writes if there is news (good for cron)
./anicli releases suggest                                       # what to wait for, by what the backup lacks; `suggest add 1 3-5` waits

# Statistics: the MAL list, your tastes, what you watched, the backup and the transfers
./anicli stats                                                  # the summary
./anicli stats tastes                                           # or list, watched, backup, transfers, all; --json for other programs

# Library (SMB and WebDAV) for the phone/TV: the cloud, the backup (.tar.enc opened), lists and downloads
./anicli library                                                # shows the address, port, user and password for the app
./anicli library --ip tailscale0                                # Tailscale's address (IP or interface)
./anicli config set library_enabled true                        # turns on together with the TUI

# Add up the size of videos/folders/lists on the cloud (without downloading files)
./anicli size "Animes/Letra R/Re-Zero"
./anicli size --list queue

# MyAnimeList integration (OAuth2 PKCE — create a free Client ID at myanimelist.net/apiconfig)
./anicli mal login
./anicli mal status
./anicli mal list --status plan_to_watch --available-only
./anicli mal list --refresh            # updates the Jikan catalog and the index of the cloud's folders
./anicli mal export my-ptw --status plan_to_watch
./anicli mal stream --status plan_to_watch --per-entry   # run it again later: only what is missing is sent
./anicli mal update "Re:Zero" --status watching --episodes 12 --score 9

# Local download (keeps the base folder + cover.jpg; --ost includes the OST; --reencode converts with FFmpeg)
./anicli download "Animes/Letra R/Re-Zero"
./anicli download --ost --reencode "Animes/Letra R/Re-Zero"
./anicli download --ost-format flac "Animes/Letra R/Re-Zero"     # the OST too, without the MP3s of songs that are there as FLAC
./anicli download --what-fits "Animes/Letra R/Re-Zero"   # if not all of it fits, brings the files that do

# Encrypted stream to Google Drive without using the disk (.tar.enc with Name_of_the_Anime by default)
ANICLI_PASSWORD="your-password" ./anicli stream "Animes/Letra R/Re-Zero"
./anicli stream --container MyBackup "Animes/Letra R/Re-Zero"
./anicli stream "Animes/Letra R/Re-Zero" --if-exists replace   # default: add, sends only what the container lacks

# Upload local folders/files to .tar.enc, and mixed sources with a layout of your own (=>, --mkdir, --rename, --wrap)
./anicli upload ./LocalAnime
./anicli stream "Animes/Letra N/[Anitsu] No Game No Life" "remote:gdrive:Animes/Letra N/NGNL_Extras.tar.enc|Extras => [Anitsu] No Game No Life/Extras"
./anicli stream "Animes/Letra N/No Game No Life" --rename "No Game No Life=NGNL" --mkdir "NGNL/Notes" --wrap "NGNL_Collection"

# Merge video, dub and subtitles from different sources, without re-encoding (needs FFmpeg)
./anicli mux download --video nyaa:1234567 --audio "Animes/Letra F/Frieren" --audio-lang por --subs tosho:686871 --subs-lang por -o ~/Videos
./anicli mux stream   --video nyaa:1234567 --audio "Animes/Letra F/Frieren" --audio-lang por -r gdrive:Animes
./anicli mux download --video ~/Videos/Frieren --subs ~/Subtitles/Frieren --subs-delay -500 --keep-subs   # loose subtitles, 0.5 s earlier
./anicli mux download --video nyaa:1234567 --audio ~/Dub/PT --audio ~/Dub/EN --subs nyaa:7654321 --subs-track 1,3   # two dubs, and two subtitles of one source
./anicli mux download --preset dual --video nyaa:1234567 --subs nyaa:7654321       # jpn audio of the video + por of the other source, subtitles of both
./anicli mux download --video nyaa:1234567 --audio "remote:gdrive:Letra F/Frieren.tar.enc" --dry-run     # only checks the matches and the tracks
./anicli mux download --video nyaa:1234567 --audio ~/Dub --match "E07.5 => Recap"                          # an episode that the names don't match
./anicli mux stream --video nyaa:1234567 --subs nyaa:7654321 --ost -r gdrive:Animes                       # with the anime's soundtrack

# Nyaa: search, peek, download or stream straight to .tar.enc
./anicli nyaa search "frieren"
./anicli nyaa peek 1234567
./anicli nyaa download -i "Extras/" 1234567
./anicli nyaa stream --stage-first 1234567

# AnimeTosho: search (aid:<n> = AniDB anime), peek, download or stream
./anicli tosho search "frieren" --sort seeders
./anicli tosho search "aid:17617" --sort size-d --json
./anicli tosho peek 686871                                     # or the link https://animetosho.net/view/686871
./anicli tosho download -i "Extras/" 686871
./anicli tosho stream tosho:686871 tosho:683481
./anicli download "tosho:686871|Season 1"                       # tosho: targets work in download/stream/play/size/lists

# Sync lists, settings and sessions (encrypted, through rclone); the first one turns the automatic one on
./anicli sync status
./anicli sync merge --conflict merge

# Give the backup more room with another rclone remote (another account, another service)
./anicli remotes                                  # lists them with the free space of each
./anicli remotes create gdrive2 --client-secret ~/Downloads   # signs in to a Google Drive
./anicli remotes add gdrive2:Animes
./anicli remotes default gdrive2:Animes           # new anime go to this one from now on
./anicli remotes rm gdrive2:Animes                # leaves the backup; its files stay there

# Move an anime (with all its parts) or a folder to another remote of the backup
./anicli remote move Frieren.tar.enc --to gdrive2
./anicli remote move "Letra S" --to gdrive2:Animes --no-trash   # deletes the originals for good, once the copy is checked

# Join a container that is in parts into a single file (needs the password)
./anicli remote join Frieren.tar.enc
./anicli remote join Frieren.tar.enc --to gdrive2 --no-trash    # leaves the new file on another remote and deletes the old ones for good

# Move, rename and delete what is inside a container, without sending its files again
./anicli remote edit Frieren.tar.enc --move "Frieren/S1 => Frieren/Season 1"
./anicli remote edit Frieren.tar.enc --move "*NCOP* => Frieren/Extras/" --delete "Frieren/Samples" --dry-run
./anicli remote edit Frieren.tar.enc --undo                     # takes back the last change
./anicli remote edit Frieren.tar.enc --fix-names --dry-run      # the names of today for what was merged before

# Delete containers, with all their parts: it says what is nowhere else, and asks
./anicli remote delete Frieren.tar.enc --dry-run
./anicli remote delete "gdrive2:Animes/Frieren.tar.enc"

# List, peek, get covers/OST and restore .tar.enc files of the remote
./anicli remote ls
./anicli remote peek Re-Zero.tar.enc
./anicli remote restore Re-Zero.tar.enc --only "Re-Zero/Season 2" --ost --out ./restored
./anicli remote restore Re-Zero.tar.enc --out ./restored
./anicli remote extras Re-Zero.tar.enc "gdrive:Animes/Letra N/No Game No Life"
./anicli remote ost Re-Zero.tar.enc

# Create and use download lists
./anicli list create queue "Animes/Letra R/Re-Zero" "Animes/0-9/86 Eighty-Six"
./anicli download --list queue
./anicli stream --list queue             # 1 combined container
./anicli stream --list queue --per-entry # 1 container per anime of the list

# Get covers only (Anitsu, World Cloud, Nyaa, local or remote .tar.enc / rclone)
./anicli covers --list queue
./anicli covers "remote:gdrive:Animes/Letra N/No_Game_No_Life.tar.enc" "gdrive:Animes/Letra T/Tenki no Ko"
./anicli covers "local:$HOME/Downloads/Re-Zero"   # also gives covers to the OST albums that are there

# Inspect/extract a local or remote container (.tar.enc) with decrypt
./anicli decrypt Re-Zero.tar.enc --list
./anicli decrypt Re-Zero.tar.enc --only "Re-Zero/Season 2" --out ./restored
./anicli decrypt Re-Zero.tar.enc --out ./restored
# Or straight from Google Drive through a pipe:
rclone cat gdrive:Animes/Re-Zero.tar.enc | ANICLI_PASSWORD="your-password" ./anicli decrypt - --out ./restored
# Or with OpenSSL + standard tar on any machine:
openssl enc -d -aes-256-cbc -pbkdf2 -in Re-Zero.tar.enc | tar -xf -
```

## TUI: main shortcuts

| Key | Action |
|---|---|
| `1`–`9` / `Tab` | Switch tabs (`Browse`, `Search`, `Catalog`, `MAL`, `Lists`, `Remote`, `Local`, `Transfers`, `Settings`) |
| `↑↓` / `j k` / `PgUp PgDn` | Move the cursor / scroll lists and windows |
| `Enter` / `→` / `Bksp` / `←` | Enter the folder (or open in Browse / Peek in Nyaa) / go back, with the cursor on the folder you left |
| `Space` / `a` / `c` / `e` | Mark the item (Anitsu/Remote/Local) / mark all / clear the selection / Selection Manager |
| `o` / `O` | Open the exact place of the folder/file in Browse (or filter/find in the `MAL` tab) |
| `/` or `Ctrl+F` / `f` | Global search (catalog + cloud) / filter the current list or folder (`f`). In `Catalog`, `/` filters by name, and `f` by genre, studio, year, score… (see [below](#choosing-from-the-catalog)) |
| `N` / `t` *(Search)* | Search torrents on Nyaa (`p`/`Enter` peeks at the files; `+`/`s` in Peek adds/sends) |
| `A` / `Ctrl+S` *(Search)* | Search AnimeTosho (`Ctrl+S` goes through Anitsu → Nyaa → AnimeTosho; `t` goes back to Anitsu and opens the last torrent site again); in the list: `K` sorts, `a` lists all the releases of the anime (AniDB), `]`/`[` change the page, `r` asks again without the cache |
| `U` / `7` | Open the `Local` tab to browse and pick local files/folders |
| `i` / `I` / `z` | Inspect video + score (Anitsu, Remote, Peek and Selection) / all of the item in focus, with the anime's synopsis (`I`) / size (`z`) |
| `V` | See the cover of the anime or album in focus enlarged, also when peeking into a container (`↑↓`/mouse wheel: previous/next; `Esc` or `V` closes) |
| `Ctrl+T` *(S)* · `c` *(check of a merge)* | Send to the container that [has the anime under another name](#there-under-another-name); again for the next one, and back |
| `L` / `Tab` *(Selection)* · `Ctrl+L` *(D/S)* | Layout editor, as a tree (`n` new folder, `r` rename, `m` move, `u` one level up, `W` wrap, `R` restore) |
| `n` / `R` *(Local/Remote)* | Create a folder / rename a file or folder on the local disk or the rclone remote. A name that is taken is refused, so nothing is replaced (see [how to put a container into another](#one-container-into-another)) |
| `u` *(Local/Remote)* | Update the listing. It also updates by itself when a transfer ends; `Local`, moreover, whenever you come back to the tab |
| `x` *(Local/Remote)* | Delete the marked ones, or the one in focus: shows what is lost first, and asks (see [below](#deleting)) |
| `m` *(Remote)* | Move the marked ones, or the one in focus, to another remote of the backup (see [below](#moving-to-another-remote)) |
| `J` *(Remote)* | Join each container that is in parts into a single file: the marked ones, or the one in focus (see [below](#joining-into-a-single-file)) |
| `m` / `x` / `Z` / `J` *(Peek of a container)* | Move or rename / delete the marked files and folders, or the one in focus / undo the last change / join the container (see [below](#moving-and-deleting-inside-a-container)) |
| `C` *(Remote)* | Copy the marked ones, or the one in focus, to the second copy of the backup, or only check whether they are whole (see [below](#second-copy-of-the-backup)) |
| `m` | Edit the MAL entry, or move/rename the destination (`=>`) in the Selection (`Tab`/`↑↓` suggests) |
| `a`/`p`/`C`/`h`/`x`/`t` *(MAL)* | Filter the MAL list (Watching, Planned, Completed, On hold, Dropped, All) · `S` sorts · `E` exports |
| `d` / `s` / `S` / `v` / `w` | Download (opens the cover/OST/FFmpeg options) / `.tar.enc` stream (`S` options) / get just the covers, those of the [OST's albums](#cover-of-each-album) too / save a list |
| `s` / `S` *(Lists)* | Send the list to one container / to [one for each anime](#several-anime-at-once) |
| `Y` / `y` *(Lists/Login)* | Encrypted sync of the app (lists, settings, sessions, what you watched and the awaited releases, through rclone) |
| `W` *(Login)* / `Enter` | Enter World Cloud (public, no login) / sign in with Discord OAuth |
| `o` *(Remote)* | Remotes of the backup: see the free space, add, remove, choose the default one and open the [trash](#trash) (`e`), to restore or empty it |
| `p` / `i` / `r` / `v` / `O` / `g` *(Remote)* | Peek into a `.tar.enc` / inspect / restore (with covers & OST) / get the cover / get cover+OST / change the folder |
| `P` | **Watch** in the external player: on an episode, plays from it on (with the next ones of the folder); also folders, the selection, lists, Catalog, MAL, Nyaa, Remote and Peek (`.tar.enc`/torrent). In the ▶ window: `Enter` plays from here, `o` just this one, `y`/`Y` copies the URL/playlist, `I` all the URLs, `x` stops, `Esc` leaves it in the background |
| `p` / `x` / `u` / `c` / `Enter` *(Transfers)* | Pause-resume / cancel (or stop playing ▶) / move up the queue / clear the finished ones / open the ▶ window again |
| `r` *(Transfers)* | Try again a transfer that failed, or resume one that was left from last time (see [below](#a-queue-that-survives-closing)) |
| `B` | **Library** on the phone/TV (SMB or WebDAV): `Enter` turns it on/off, `y` copies the URL, `i` changes the IP, `n` the password, `a` turns it on together with aniCLI (see [below](#library-on-the-phone-and-tv)) |
| `b` | Mark the episode in focus as watched, or those marked with `Space`; again, unmarks. Works in `Browse`, `Search`, `Remote` and `Local`, inside a container or torrent and in the ▶ window (see [below](#continue-watching)) |
| `W` | **Continue watching**: what you are watching, here or on the phone. `Enter` plays the next episode (or goes on with the one you stopped), `b` marks the next one as watched, `u` goes back one, `m` updates MAL with what you finished, `n` leaves MAL as it is, `x` takes the anime off the list (see [below](#continue-watching)) |
| `L` | **Awaited releases**: what you are waiting to come out on BD. `a` adds (the seasons and films of the anime in focus, or any other by name), `Enter` shows what is out, `e` changes what will do, `t` marks it as yours, `x` takes it off the list, `r` looks now, `s` shows the suggestions (see [below](#awaited-releases)) |
| `H` | **Statistics**: `←→` changes the page (summary, list, tastes, watched, backup, transfers), `↑↓` scrolls (see [below](#statistics)) |
| `M` | **Join tracks** (`mux`): video from one item, audio and subtitles from others. `M` opens the window with the item in focus (or the marked ones, in Peek too) in hand and `Enter` gives it a role; the sources stay there while you look for the next one in another tab, and the preset (`←→` on the first line) picks the tracks (see [below](#merging-tracks-of-different-files-mux)) |
| `F` | **Compare sources**: video, audio, subtitles, size and score of the marked items, or of the one in focus with what Nyaa and AnimeTosho have; `Enter` takes the choice to `mux` (see [below](#comparing-sources)) |
| `D` | **Backup**: what is missing of your MAL list, what is incomplete, what is repeated and what has no second copy. `←→` changes the section, `Tab` the MAL status, `Space` marks, `s` sends just what is missing, `d` downloads, `F` compares, `f` searches Nyaa, `x` deletes a repeated one, `r` reads again. **Upgrades** shows what has a clearly better release, and `Enter` compares yours with it (see [below](#backup-status)) |
| `Ctrl+P` / `:` | Command palette: fuzzy search for any action of the current tab, any global one or a change of tab |
| `?` / `Esc` / `q` | Full help (made from the shortcuts, the current tab first), or in a window all of its keys, where the edge says `? More` / clear the filter or close the window / quit (asks first if a transfer is going on) |

What can't be undone — quitting with a transfer going on, signing out, deleting a list and cancelling a running transfer — opens a confirmation (`Y` confirms, `N`/`Esc` goes back; the safe button has the focus). On screens from 72 columns on, a **Details** panel on the right shows the item in focus (cover, size, path, progress, scores) and the tab's actions.

**Mouse and touch.** Tap a tab, a line, a MAL pill, a hint in the footer, the selection counter or the cover (opens enlarged); a double tap on a line opens or activates it. Sliding the finger, or the wheel, goes through the lines, or scrolls where there is only text. The same in the windows:

- **Lists** (the contents of a `.tar.enc` or a torrent, the selection and its layout, the backup window, comparing, the tracker of releases, `P`, *Continue watching*, the filters, the remotes and their trash, the commands of `Ctrl+P`): a tap focuses a line, two do what `Enter` does there, or `Space` in lists where things are marked. In the contents of a container, one on the folder's path at the top goes back.
- **Forms** (download, upload, restore, sync, merge, a new Google Drive…): a tap goes to a field, two change it, as `Space` and the arrows do. They never start anything: only the key at the edge, or a button, does.
- **Keys and buttons**: the keys at the edge of a window, and those written inside, work with one tap, and so do buttons, the names of sections and of the MAL statuses. In `‹ name ›` the `‹` goes back and the rest goes on.
- **All the keys of a window**: where some aren't on the screen, as on a phone, the edge has **`? More`**. It lists every key that does something there, for what is in focus, and what each does: tap a line, or press the key. `? Back` and `Esc` return to the window as it was. For the keys of a tab, open the commands: `? Help` in the footer, and then `Ctrl+P Commands`.
- **Safe from a finger that slips**: a tap that comes right after another that opened, closed or changed a window does nothing, and a double tap on a button counts once. What the keyboard does without asking and can't be undone asks first when it was tapped: taking an anime off the MAL list, ending the playback, deleting a preset, emptying the selection and undoing all the folders of its layout.

## Choosing from the catalog

Anitsu's catalog comes with what MyAnimeList says of each anime: genres, studio, type, year, score and synopsis.

- **Choosing**: `f` in `3 Catalog` opens the filter window. Go into *Genre* or *Studio* and type to find what you want; the genres include themes (School, Isekai, Time Travel) and audiences (Shounen, Josei). Marking several genres asks for all of them; several studios, types or years, for any. The number beside each option tells how many anime are left with it. You can combine it with `/` (name) and with the letters, and change the order to score, year or popularity. `Esc` in the list clears the filter.
- **What it is about**: `I`, in any tab, shows the synopsis of the anime in focus, even if the item is an episode, a container of the backup or a torrent. On wide screens, its beginning shows in the **Details** panel.
- **In the terminal**: `anicli catalog --genre … --studio … --type … --year … --score … --sort …`, with `--synopsis` to read the synopses, and `anicli catalog info <anime>` for just one.
- **What is missing**: about 3% of the anime came without a genre, and a genre filter doesn't show them. World Cloud tells none of this: aniCLI uses the data of the same anime in Anitsu's catalog, and those that aren't there (about a quarter) go without.

## Playing in external players

- **How it works**: `P` (TUI) or `anicli play` resolves the targets, starts a server at `127.0.0.1` (a random port or `player_port`) with a random token in all the URLs and opens the player. Folders and selections become an M3U playlist in natural order; without videos, it plays the audio (OST). The player can go forward, back and jump as it likes: each seek becomes an HTTP Range request answered straight from the source.
- **Switching subtitles/audio without stalling**: players based on mpv (mpv, mpv-android, mpvEx, mpvRex, IINA) throw away their buffer at each change of track and read again from a second before the current point, up to 150 MiB behind what they had read. The session keeps the last ~192 MiB served from each remote source (Anitsu, World Cloud, `rclone`, `.tar.enc`) in RAM, so that comes from memory at once, and what is left goes on from the source. Requests to Anitsu/World Cloud use HTTP/2: the connection survives the player hanging up and calling again, and each seek starts in ~0.3 s instead of 1–2 s. None of this goes to the disk; the memory is freed when it stops.
- **With transfers going on**: while the player waits for data (as it starts, as it jumps or when the network can't do both), downloads, uploads, torrents, merges and whatever else is in the `8 Transfers` tab go slowly, and each says `Slowly: the player waits for data`. When the player has enough, they use the whole network again. If they aren't why it waits (a slow server, a torrent with few seeds), aniCLI notices and lets them go on. This is for what plays in the same aniCLI: the `P` key and the network library. What a merge or a comparison reads isn't playing, and nothing goes slowly for it. To turn it off: `9 Settings` › *Player first* (`player_first`).
- <a id="cover-inside-songs"></a>**Cover inside songs**: over the network, the player gets one song at a time and doesn't see the `cover.jpg` in its folder. So aniCLI puts the album's cover inside the songs (MP3 and FLAC) that have no picture, as it sends them: with `P`, with `anicli play` and through the [library](#library-on-the-phone-and-tv). The files, on the device and on the clouds, stay as they are.
  - The cover is the picture in the song's folder, or close by (`Scans/Front.jpg`, the album's folder next to `CD1`). Without any, it is the album's in Apple's store or, failing that, that of the season or anime, by the same rules as [Cover of each album](#cover-of-each-album).
  - Only the first song of an album waits for the cover, for up to 3 s. If the album's takes longer, it plays with the anime's, and the next ones already come with the right one.
  - So that the first one hardly ever waits, the search begins before it plays:
    - Through the library, as soon as the app opens the album's folder. In a torrent, only after something of it was played, as opening a folder doesn't make it download.
    - With `P` and `anicli play`, as soon as the server is ready, for the album that the player will begin with (in the ▶ window, the one under the cursor). While an album plays, it is the turn of the next one in the queue.
    - Only for the last album: if you go on to another without playing anything, the search for the previous one stops.
  - To the player, each MP3 or FLAC is 240 KB larger, with or without a cover: that is its place.
  - To turn it off: `9 Settings` › *Cover inside songs* (`song_covers`).
- **Sources**: Anitsu/World Cloud (Range, with the cookie/session inside the process), local (`sendfile`), `rclone` (a single process, which serves all the folders), `.tar.enc` (decrypts just the blocks that are asked for; needs the password, from `ANICLI_PASSWORD`, `default_password` or `--ask-password`) and Nyaa (first the pieces that the player reads, the rest of the episode in the background while it plays, and the cache is deleted when it stops).
- **Jumping in a torrent**: what the peers were still to send from the old point is cancelled, and what comes after the new point arrives first. The rest of the episode downloads again about two seconds later. A torrent is made of pieces of up to 16 MiB, and the player doesn't wait for the beginning of the piece where it landed, neither when jumping nor when opening an episode that begins in the middle of one (common in season packs).
- **Players**: an empty/`auto` `player_cmd` looks for `mpv`, `vlc`, `celluloid`, `haruna`, `smplayer`… (macOS: `mpv`, `iina`, `vlc`; Windows: `mpv`, `vlc`). On Termux it uses a `VIEW` intent that gives the **playlist** to the app you choose (VLC, mpv-android, mpvEx etc.), announced as a video, so that Android offers the same players as for an episode (and not music apps). If the app can't open playlists (it gets the playlist and asks for no episode in 10 s), aniCLI opens just the episode, and goes on like that in this session; `Enter` in the ▶ window opens another. `none` only shows/copies the URLs; a command of your own gets `{url}` (the playlist when there are several items), `{mime}` and `{title}`.
- **TV/phone on the network**: `--lan` or `player_bind lan` (`Enter` in `9 Settings` switches it) opens the server to the local network and shows the URLs with the device's IP, plus a simple page (`/<token>/`) for TV browsers. Otherwise, only the device itself has access.
- **Which IP goes in the link**: that of the default route, unless you say otherwise. When the TV/phone comes through another network (Tailscale, Wi-Fi with a VPN on, a WSL or Docker bridge), `i` in the ▶ window goes through this device's IPs and `y`/`Y` copy the URL/playlist with the chosen one; `I` lists them all. The choice is kept (`player_share_ip`, also in `9 Settings` › *IP of the link*) and goes for the next sessions; if the IP changes (DHCP), it follows the same interface. In the CLI: `--ip <IP|interface>`. It isn't synced between devices.
- **Termux**: for long sessions with the video app on the screen, run `termux-wake-lock` first, so that Android doesn't suspend Termux.

## Library on the phone and TV

`P` sends a video to the player; the library does the opposite: the app on the phone or TV chooses. Turn it on with `B` in the TUI (or `anicli library`) and add a connection in the app just once: the address, port and password don't change.

In mpvRex: **Network** › **Add connection**, protocol **SMB**, and copy the fields of the window:

| Field | Value |
| --- | --- |
| Host address/IP | the IP that is shown (`i` changes it, e.g. to Tailscale's) |
| Port | `8730` (instead of the `445` that the app suggests) |
| Path | `anicli` |
| Username | `anicli` |
| Password | the one in the window |

Leave **Anonymous access** unmarked.

- **SMB or WebDAV**: both work on the same port, with the same path, user and password. In mpvRex, use **SMB**: only there does the app queue the other episodes of the folder, with next, previous and the following one starting by itself (over WebDAV it plays one file and goes back to the list). WebDAV is for apps without SMB, or that don't let you change its port.
- **What shows**: `Anitsu` (with a login), `World Cloud`, `Backup` (the `default_remote` and the other [remotes of the backup](#backup-on-several-remotes), together), `Lists` and `Downloads`. A `.tar.enc` shows as a folder, with all its [parts](#containers-in-parts) together, and only the stretches that are asked for are downloaded and decrypted.
- **Songs**: those of the OST arrive with the [album's cover inside](#cover-inside-songs), even those that have no picture.
- **Torrents of the lists**: they are folders like the others, in `Continue watching` too. Opening the list only reads what is in each. The torrent starts downloading when the app opens a file, and the episode only comes whole once it starts playing: the thumbnails that some apps make cost a few MB.
  - It takes longer to start than from the cloud, as someone with the file has to be found first. If the app gives up, open it again.
  - What was downloaded stays in the temporary folder (`temp_dir`), by the rules of [when it doesn't fit on the disk](#when-it-doesnt-fit-on-the-disk), and is deleted 5 min after nobody reads it any more. Up to 3 torrents stay open: the next one, or a lack of room, closes the one that has been idle the longest.
  - A torrent that takes long to tell what it has stays off the list; open the folder again to see whether it arrived. If it is gone, the library's window says so.
- **Two passwords**: the one the app asks for (`library_password`) is made the first time, only with letters and numbers that are easy to type. That of the containers is still the usual one (`default_password`, `ANICLI_PASSWORD` or `--ask-password`), stays in aniCLI and never goes to the app.
- **Security**: read-only (nothing can be deleted or sent through it), always with a password. The connection isn't encrypted, so use it on networks of yours: Wi-Fi at home or Tailscale.
- **Names**: `#`, `?`, `%`, `+` and `\` show as `＃`, `？`, `％`, `＋` and `＼`, as some apps can't open addresses with them. The files aren't renamed.
- **Up-to-date folders**: the cloud is read again every 10 min, the backup every 1 min, and lists and downloads at once. If a folder doesn't open, the library's window shows why; if it takes too long and the app gives up, open it again: the reading goes on in the background. Opening `World Cloud` for the first time takes about 10 s.
- **Keeping it on**: that of the TUI turns off as it closes. To keep it on, leave `anicli library` running (`tmux`, a service…). Only one per port; `library_port` changes the port. None of this is synced between devices.

## Continue watching

aniCLI notes what you watch: with `P` in the TUI, with `anicli play` and through the [library](#library-on-the-phone-and-tv) on the phone or TV.

- **Where it shows**: `W` in any tab opens the window, the most recent first. In the library, the **Continue watching** folder has one folder per anime. It begins at the next episode, or at the one you stopped, with its subtitles, and goes on with the others of the folder. In the terminal, `anicli continue` shows the list, and `anicli continue play 2` plays the second item from where it stopped.
- **How it knows how far you got**: by what the player reads of the file. The length comes from the video itself (MKV and MP4) or, failing that, from the pace of the reading. An episode counts as watched once you are past 85% of it and saw at least half. It also counts when the player goes on to the next one of the folder after 60%. Jumping to the end doesn't count, nor do the first 45 s (that is what apps read to make thumbnails). The position that is shown is an estimate: players read a little ahead. Over SMB, the app closes the file when you stop, so aniCLI knows where that was. Over WebDAV and with the links of `P`, once the player has read the file to the end it tells nothing more: aniCLI takes it that it played to the end, unless the next episode of the folder opens before that.
- **Marking by hand**: saw an episode elsewhere? In the lists, `b` marks the one in focus as watched, or those marked with `Space`, and `b` again unmarks. It works for the files of a container or torrent too (`Enter` on it), and in the ▶ window. Watched ones have a ✓ in place of the icon, including those you watched to the end. The ✓ is the file's: it shows on the same file in Browse, in the backup and on the disk, but not on another release of the episode. In the `W` window, `b` marks the next episode without opening the folder, and `u` goes back one, for when you fell asleep and aniCLI counted it as watched. What you mark can go to MAL too. Unmarking doesn't lower the count there.
- **MyAnimeList**: with the TUI open, a notice tells when an episode ends, and `W` › `m` updates the entry. What you watched with the TUI closed (on the phone, with `anicli library`) waits in the window, and `m` confirms it all at once. In the terminal: `anicli continue mal` asks anime by anime (`--yes` updates without asking). It only raises the count, never lowers it, and doesn't touch completed entries. With several seasons in a folder, the episode goes to the right season by its number (`S2`, `2nd Season`) or by continuous numbering. When there is no telling which entry an episode is of, it is left out.
- **On more than one device**: the sync ([automatic](#automatic-sync), or with `Y` in `5 Lists` and `anicli sync`) takes what you watched from one to the other, and you go on in one with what you began in the other. Nothing is overwritten, not even with `--force`: what each device has is added to that of the others, and for each episode what happened last is what counts (watching a bit more, marking, unmarking). What one already told MAL the others don't ask again. *Push* only sends, *Pull* only brings. What was watched from a folder on another device's disk goes on here from the same folder in your downloads or, without it, from Anitsu; when it is in neither, the window says "not here". To leave it out: unmark *What you watched* in the sync window, or `--no-watched`. Update aniCLI on all of them: a version older than this one neither reads nor sends what you watched.
- **Where it is kept**: in `watch.json`, in aniCLI's data folder.

## Awaited releases

The BD of a season, or of a film, may take months to come out. `L` in any tab opens the list of what you are waiting for, and aniCLI looks for you.

- **Putting it on the list**: `L` and `a` show the seasons and films of the anime in focus, beginning with the newest that has aired, and `Enter` picks one. For another anime, type its name. You can also wait for what hasn't aired yet. In the terminal: `anicli releases add classroom of the elite 4`, or `mal:59708`.
- **Suggestions**: `s` in the window compares the backup with your MAL list and suggests what it only has from WEB, TV or DVD, and what ended in the last 2 years and isn't in it. The highest scores come first, and what you dropped is left out. `Space` marks, `a` marks all, `Enter` waits for the BD of the marked ones (or of the one in focus) and `x` doesn't suggest it any more, on any device (if you change your mind, put it on the list by name). In the terminal: `anicli releases suggest`, with `add 1 3-5` or `rm 2`. What an episode was made from is what its name or that of its folder says: if it doesn't say, it isn't suggested. The backup is as it was read last, in `D`.
- **What counts as released**: a BD with all the episodes, with subtitles in English or Portuguese. The rest shows under *Won't do*, with the reason: only volume 1, disc (BDMV), no subtitles, in another language. Cinema recordings never show, nor do weekly episodes.
- **Seasons in parts** (*Dr. Stone: Science Future*, *Part 2* and *Part 3*): each part is an item, as on MyAnimeList. Who waits for the third isn't told of a BD that only has the first ones; one that has the whole season counts for all.
- **Changing what will do** (`e`, or `anicli releases set`): *WEB* also takes a complete version that isn't from BD. The second option takes discs, and also what has no subtitles or is in another language. And *Only if it has* asks for words in the title: `dual 1080p -remux` wants two audios in 1080p and no remux.
- **What SeaDex recommends**: [SeaDex](#upgrades) is asked too, by the number of the anime, so its releases count even when no search finds their names. What it says shows on the release and in the notice: `★ SeaDex: Best, Deband recommended` ([what each word means](#seadex-tags)). One that it says is *broken* counts as released, with that warning, and the one that takes its place is news again. An *incomplete* one waits under *Won't do*. What you asked for in *Changing what will do* holds for these releases like for any other.
- **When it looks**: as aniCLI opens and every 6 hours while it is open; for what hasn't aired yet, once a day. `r` looks right away. When something is out, a notice and a sound tell you, and the top of the screen shows **Out** until you open the window. To look only with `r`: *Look for releases* in `9 Settings`, or `anicli config set release_checks false`. Each device has its own setting.
- **Better than what you have**: at the same times, aniCLI also looks whether [SeaDex](#upgrades) got a release that is clearly better than what is in your backup, and tells you in the same way. The top of the screen shows **Better** until you open the *Upgrades* section of `D`.
- **With aniCLI closed**: `anicli releases check` looks once, for both, and only writes if there is news. It is made for `cron`, or for Termux's scheduler (`termux-job-scheduler`), where the notice comes as a [notification](#sound-when-done).
- **What is out**: `Enter` lists the releases, the best first (SeaDex's best, the others that it has, then those with the most seeders; what it says is broken comes last). From there, `Enter` shows the files, `d` downloads, `s` sends, `P` plays, `F` compares and `w` saves to a list. Downloading, sending or merging (`mux`) the whole release marks the anime as yours, and it isn't looked for any more. `t` does that by hand, and undoes it.
- **How it recognises them**: by the title, and on AnimeTosho also by the anime's AniDB number. aniCLI finds that number in two public tables (`arm.haglund.dev` and `api.ani.zip`), and the seasons on AniList. Only the name or number of the anime is sent, to SeaDex too, without a login.
- **On more than one device**: the [sync](#automatic-sync) takes the list from one to the other, and what you already saw in one isn't news in the other. To leave it out: unmark *Awaited releases* in the sync window, or `--no-releases`. Update aniCLI on all of them: a version older than this one neither reads nor sends the list.
- **Where it is kept**: in `releases.json`, in aniCLI's data folder.

## Statistics

`H` in any tab, or `anicli stats`, shows in numbers what you watch, keep and transfer. There are six pages:

- **Summary**: a bit of each one.
- **List**: your MyAnimeList list. How many anime in each status, your scores beside everybody's average, types, eras, what took the most time and how many hours are left of what you watch or plan to watch.
- **Tastes**: the genres and studios you watch most, those of your highest scores, and what you liked more, or less, than others did.
- **Watched**: what you watched with aniCLI. A calendar with the hours of each day, the days in a row, the anime that took the most hours.
- **Backup**: how much of what you completed is in it, the largest anime, the quality, the codec, who released them and when they arrived.
- **Transfers**: what was downloaded and sent, how fast, what was moved and checked, and how much space the re-encodes saved.

What counts, and how:

- **Since when**: transfers count from this version of aniCLI on; earlier ones don't show. What you watched before shows by what [*Continue watching*](#continue-watching) knows, on the last day you watched each episode.
- **Downloaded and sent**: downloaded is what came to stay. What only passes through the device on its way to the backup counts just as sent. What was already on the disk doesn't count, nor does what you watch straight from the internet. What was lost and went again counts again.
- **The fastest** is the highest average speed of a whole transfer, of at least 100 MiB.
- **Watched**: an episode counts when it is watched to the end, and the hours are those that played. What you only marked as watched (`b`) counts as an episode, but without hours or a day.
- **Backup**: as it was read last; `D` or `anicli backup` read it again. Quality, codec and group are what the names of the files and folders say.
- **On more than one device**: the [sync](#automatic-sync) adds up everyone's numbers. As they change all the time, they don't cause a sync: they go along with the next one. To leave them out: unmark *Statistics* in the sync window, or `--no-stats`. Update aniCLI on all of them: a version older than this one counts nothing.
- **Where they are kept**: in `stats.json`, in aniCLI's data folder. They are just numbers, by day and by device: what was downloaded or watched isn't there.

## A queue that survives closing

Each download, stream, restore, move to another remote and upload of covers/OST is kept until it ends. The merges of `mux` are the exception: those stop as you close.

- **As it opens again**: if a transfer was left halfway, aniCLI asks whether to resume them. **Resume** puts them all in the queue, in the same order. **Later** leaves them in the `8 Transfers` tab, where `r` resumes one and `x` discards it. Nothing starts using the network without you asking.
- **From where it stopped**: what was done is skipped. Files that were downloaded whole stay, those halfway go on from where they stopped, and a stream only sends what the container doesn't have yet (see [containers in parts](#containers-in-parts)).
- **Trying again**: what fails because of the network or the remote (a dropped connection, a timeout, a passing error of Drive or `rclone`) is tried again by itself, after 1, 5 and 15 min. A wrong password, a file that doesn't exist and a full disk or Drive aren't (see [what to do](#when-it-doesnt-fit-on-the-disk)). The `8 Transfers` tab shows when the next try is, and `r` tries right away. What failed stays in the list, and in the queue after closing, until you try again (`r`), discard it (`x`) or clear it (`c`).
- **Passwords**: they are never kept. On resuming, the usual one is used (`ANICLI_PASSWORD` or `default_password`). If the transfer was sent with a password typed just then, aniCLI asks for it again.
- **Without the TUI**: `anicli queue` lists what was left, and `anicli queue run` runs everything in a common terminal (tmux, Termux, a server), with the same retries. `anicli queue rm 2` takes one out, and `rm all` all of them. Each transfer only runs in one aniCLI at a time: those of an open TUI stay with it.
- **Where it is kept**: in `queue.json`, in aniCLI's data folder. It isn't synced between devices.

## Automatic sync

After the first sync done by hand on a device (`Y` in `5 Lists`, or `anicli sync`), the next ones happen by themselves, and your lists, settings, [what you watched](#continue-watching) and the [releases you wait for](#awaited-releases) are the same on all of them.

- **When**: as aniCLI opens, a minute or two after the last change, when you come back after some 10 min without touching it, and as it closes, if something changed. Closing waits for the sync, which takes a few seconds: `Enter` (*Close now*) doesn't wait, and what is left goes next time. `anicli play`, `continue`, `library`, `releases` and `stats` sync too.
- **What goes**: the same as in the last sync done by hand, so what you unmarked there still stays out. The sessions (Anitsu/MAL) only go with `Y`: they are renewed with a code that works once, and devices that exchanged them by themselves would all end up signed out.
- **How it merges**: as in *Merge*. What changes on one device changes on the others, which includes deleting a list. If two changed the same list, it gets the items of both; if they changed the same setting, that of whoever changed it last is what counts.
- **Password**: the default one (`ANICLI_PASSWORD` or `anicli config set-password`). Without it the automatic sync doesn't happen, as there is nobody to ask.
- **Starting over on a device**: after `anicli config reset --all`, or after deleting its settings, the automatic sync only comes back with one done by hand. That way the default values don't go to the other devices, and that sync brings their settings back.
- **To turn it off**: *Automatic sync* in `9 Settings`, or `anicli config set auto_sync false`. Each device has its own setting. The same line tells when the last one was, or what it lacks to happen.

## Sound when done

A transfer that ends, or that fails and won't be tried again by itself, plays the terminal's sound. Those you cancel don't. It goes for the `8 Transfers` tab and for the commands that transfer (`download`, `stream`, `upload`, `queue run`…).

- **On Android (Termux)**: Termux only sounds or vibrates while it is on the screen. For the notice to come with it in the background, install the [Termux:API](https://f-droid.org/packages/com.termux.api/) app and its command (`pkg install termux-api`): aniCLI then sends a notification with a sound, which says what ended. Without them it is the terminal's sound, which in Termux comes as a vibration; to hear a beep, put `bell-character = beep` in `~/.termux/termux.properties`.
- **On Windows**: neither sound nor notification, under WSL too. If you use WSL's aniCLI over SSH, from the phone for example, the sound only comes there, even with the same `tmux` session open on the PC.
- **To turn it off**: **Sound when done** in `9 Settings`, or `anicli config set sound false`. Each device has its own setting.

## When it doesn't fit on the disk

Before a download, a restore or a merge saved to a folder, aniCLI adds up what is still to be written and sees whether it fits on the destination disk. What is there already doesn't count, nor does the part of a file that was already downloaded.

- **In the TUI**, the window says whether it fits before you confirm:
  - **Download** (`d`): it adds up the size of the folders right then. If maybe not all of it fits, `Enter` brings what does, in whole files and in order.
  - **Restore** (`r` in the `6 Remote` tab): if only a part fits, it says how many files come, and `Enter` brings those.
  - **Merge** (`M`), at the "Check the matches" step: if it doesn't fit, it doesn't start. `Space` takes episodes out.
- **When the window doesn't know yet** (a container that wasn't opened, a sum that didn't end), the transfer checks as soon as it reads the list of files. If it doesn't fit, it stops without writing anything and stays in the `8 Transfers` tab: `r` brings what fits, and `x` discards it. After making room, `r` again brings the rest.
- **On the command line**, without room for everything nothing comes. `--what-fits` brings what fits, in `download`, `remote restore`, `decrypt`, `nyaa download`, `tosho download`, `mal download` and `queue run`.
- **During the transfer**, the disk is looked at again from time to time. If another program filled it, it stops before the disk is full. What is complete already stays.
- **While watching a torrent**, the episodes stay in the temporary folder (`temp_dir`) while the ▶ window is open or in the background. If the next one doesn't fit, aniCLI deletes those you left behind, beginning with the oldest; going back to one downloads it again. Who sent the episode usually hangs up once you have all of it, and aniCLI calls the same peers again. If another program fills the disk in the middle of an episode, only the stretch that plays comes. With less than 256 MiB free nothing more is downloaded: what arrived plays, and the rest comes when there is room again.
- **A file larger than the disk plays too** (an 80 GB film, for example): only the stretch around the point where you are stays on the disk, and what was played is deleted, the oldest first. Going back a little costs nothing; going back a lot, or watching again, downloads again. 512 MiB free are enough. With less it doesn't open, and the ▶ window, the `8 Transfers` tab and the footer say why. The more room there is, the more is ready ahead. If two devices watch at the same time, the room is shared between them. In a Windows folder (`/mnt/c`), which can't free parts of a file, it has to fit whole.
- **Under WSL**, Linux's disk is a file inside Windows, and Linux says that it has room even with `C:` full. aniCLI looks at both, and leaves a reserve on Windows (2 GiB, or less if there is little already), also when you save straight to a folder of that `C:`: with no room at all, Windows freezes and Linux's disk stops. That file grows, but doesn't shrink by itself: what you delete on Linux is used by it again, and only goes back to Windows if you compact the disk.
- **With a re-encode**, nobody knows beforehand how much each video will take: the first ones that are ready tell what to expect of the others. If maybe not all of it fits, the transfer warns (⚠ in the `8 Transfers` tab, `Warning:` on the command line) and goes on. A video that can't possibly fit doesn't start, and what is ready stays. Videos that the codec rules leave as they are count whole, but only when their turn comes. Under WSL, the re-encode and the merge stop when only the Windows reserve is left.
- **In an upload with a re-encode or a merge**, all the episodes are made ready in the temporary folder before the upload starts, as the container declares its size right at the beginning. aniCLI checks that folder and the remote before the first episode, between one and the next and during the re-encode:
  - When it is clear that it won't fit, it stops right then, without sending anything, instead of finding that out hours later. In a re-encode, "clear" is not fitting even at half of the expected size; before that it only warns.
  - If the room is missing here, `temp_remote` (`--temp-remote`) keeps each finished episode on the remote, and `temp_dir` (`--temp-dir`) uses another disk.
  - The upload window (`s`) shows the most that the temporary files can take. That of the merge, at "Check the matches", looks at the remote too, as `mux stream --dry-run` does.

## Comparing sources

`F` in the TUI, or `anicli compare` with two or more sources, shows side by side what each version has. The header of **one episode** of each is read (one near the middle that is about as big as most: some last twice as long, and would pass for another edition); of a torrent, only the pieces it needs are downloaded, and nothing stays on the disk.

- **What shows**: the `inspect` score (★ on the highest), how many episodes and how many minutes long (`10 of 12 ep, 24 min` when some are missing and the season's total is known), codec, resolution and bits of the video, average size per video, and the languages of audio and subtitles (`por ×2` is two tracks).
- **What to compare (TUI)**: the marked items, from any tab, torrents included. With a single item, `F` also looks for the anime on Nyaa and AnimeTosho, and `Enter` puts a release that was found into the comparison. `f` changes the search. When the item says which seasons it has, by its title, folders or files (`Seasons 1-2`), releases of those seasons are asked for too, and those that have only others go to the end of the list. A season in the text you type counts instead. First come [those that SeaDex recommends](#seadex-in-compare), then the complete ones, then the loose episodes (just one per release, which isn't one of the long ones when there are others), those with more seeders first. The hyphens that folders have where the name has `/` or `:` (`Fate-stay night`) are left out of the search, as with them Nyaa finds almost nothing.
- <a id="seadex-in-compare"></a>**What SeaDex recommends**: [SeaDex](#upgrades) is asked about the very season you are comparing, by its number, and its releases come first in the list, also those that the search by name doesn't find. They stay there when you change the search with `f`, and also show when several items are compared. The season comes from the folders and files, so nothing shows for an anime that isn't in the catalog.
  - <a id="seadex-tags"></a>**What it says of each**, in the list and on the source: *Best* or *Alt* (another good one), *dual audio*, and its warnings: *broken*, *incomplete*, *Deband required* or *recommended* ([what that is](#deband)), *a special out of place*, and *VFR*, *4:4:4*, *HDR* or *Dolby Vision*, which some players don't take well. A source is recognised by its files, so what you have downloaded, or in the backup, shows it too, as long as the files kept their names.
  - With several seasons, each release says which one it is for. Up to 8 seasons are asked about.
  - When SeaDex's best needs an account on a tracker, a line says so.
- **A folder with several releases**: the folder of an anime, a container or a torrent may have more than one release, in one season or in many. aniCLI tells them apart by the names of folders and files.
  - Of a **single season**, all its releases are compared right away (up to 6; with more, the list below opens).
  - Of **several seasons**, a list opens with the releases of each, how many episodes they have and their size. `Space` marks (on the name of a season, all of its releases), `A` marks all or none and `Enter` compares the marked ones. The list opens with none marked, on the name of the first season that has more than one release. With none marked, `Enter` compares the one in focus, which on the name of a season is all of its releases.
  - **To know them before choosing**: `o` (or `→`) opens the release in focus and shows its files, and `i` reads one of its episodes and shows the full inspection. On the name of a season, `o` shows the files of all its releases. Comparing a release that `i` read doesn't read it again.
  - The same release marked in several seasons counts as **one source**, with all their episodes. `mux`, `d`, `s` and `P` then take the folders of all of them.
  - `e` on a source opens the list again, to change the choice; also to compare just one season of a release that has several (the source then shows `e Seasons (2)` instead of `e Releases (7)`).
  - With more than one item to compare, the list doesn't open by itself: the source shows `7 releases in 4 seasons`, and `Enter` on it chooses. Sources with other seasons of the same folder show `≠ Other episodes than 1`. They aren't merged with each other, but [complete each other](#sources-that-complete-each-other).
- **Different editions**: if the length of the episodes doesn't match that of the first source (a Director's Cut joins two episodes in one, for example), the source shows `≠ Another edition`, goes without the ★ and stays out of the suggestion. The ★ and the suggested `mux` are only between sources of the same edition.
- **From the result to `mux`**: aniCLI already marks the best video, which is SeaDex's *Best* if it is among the sources, then an *Alt*, and only then the one with the highest score (what SeaDex says is broken or incomplete goes by the score too). When it lacks them, the Portuguese audio and subtitles of another source are marked as well. `v`, `a` and `l` change that, and `Enter` opens the `mux` window filled in.
- <a id="sources-that-complete-each-other"></a>**Sources that complete each other**: when the release with the best video has more than the source of the subtitles or audio, those come from several sources. E.g. `91 Days`, whose special (13) has a folder of its own on Anitsu, with a release that has 01 to 13: compare the episodes, the special and that release, and all 13 get subtitles.
  - **The video too**: a release may have its episodes and its OVA in two torrents. The video then comes from both, as long as no better source has those episodes and the other source has something for them. E.g. `Elfen Lied`: the episodes and the OVA of BlackRose, with the subtitles of a folder that has all 14. It becomes a single merge, in one folder, also when they were downloaded before.
  - **A season in each torrent**: a release may not say which season it is (`Dr. STONE - Stone Wars - 01`). When another source has the seasons numbered, aniCLI [tells it by that one](#a-season-that-isnt-stated), and the video of both seasons goes into the merge.
  - The card of each source says how much it gives: `✓ Mux: subtitles from here (12 of 13 ep)`. Without the count, it gives them all, or the names don't tell.
  - `v`, `a` and `l` do the same by hand: on a source with other episodes, it adds to the one marked; with some of the same, it takes its place. Again on a marked one takes the mark off.
  - What is still without a match can be [matched by hand](#matching-by-hand) before merging.
- **What a release has inside**: `o` (or `→`) opens the source in focus, or a release that was found, in the window that the contents of a torrent have: subtitles, fonts and extras show too. There you go into folders, inspect (`i`), watch (`P`), mark as watched (`b`), download (`d`), send (`s`), add to the selection (`+`) or take files to `mux` (`M`). `Esc` returns to the comparison as it was. Of a release of several seasons it shows the folders of all of them, and only its own files. A release inside a container opens in the [contents of the container](#containers-in-parts), at its folder.
  - For folders of the cloud, what the comparison listed is used again, instead of asking for it; `u` lists it anew.
  - Files of a remote that aren't in a `.tar.enc` can be watched, inspected and merged from there, but not downloaded, sent or added to the selection.
- **Other keys**: `d` and `s` download or stream just the source in focus, `i` shows the full inspection, `x` takes one out and `r` reads again the one that failed.
- **In the background**: `Esc` closes the window without stopping the reading, and `F` on the same item shows it again. What was read isn't read again in the same session. A torrent with nobody to send it gives up after 3 minutes.
- **In the CLI**: a folder with several releases counts as a source for each of them, with all of its seasons; to compare just some, give their own folders. In terminals of 120 columns or more a table comes out, with a source per line; in narrower ones, a block per source. At the end comes the suggested `anicli mux` command. `--search` looks for the name of the first source, and for its seasons as in the TUI, `--query` for the given text, both with what SeaDex recommends first, `--top` says how many of those found to compare, and `--json` is for scripts.
- **Inspecting a torrent**: `i` in Nyaa, in AnimeTosho or on a file in Peek, and `anicli inspect nyaa:…`/`tosho:…`/magnet.

## Backup status

`D` in the TUI (in any tab), or `anicli backup`, answers three questions: what you completed and isn't on Drive, what is there only in part and what is there twice. Looking changes nothing on the remote; only `x` deletes, and asks first.

- **How it knows**: it reads the index of each `.tar.enc` on all the remotes of the backup, without downloading the videos, and recognises the anime and the season by the folders and files inside. The container's name doesn't matter (`TNK.tar.enc` will do). Your list comes from MyAnimeList.
- **Sections** (`←→`): **Missing** (by your score, highest first), **Incomplete** (`✗` a missing season, `…` missing episodes, `?` a folder that couldn't be recognised), **In the backup**, **Repeated**, **Upgrades** (what has a [clearly better release](#upgrades)), **2nd copy** (what is [still to be copied](#second-copy-of-the-backup) elsewhere) and **Not read** (another password, an incomplete file). With little height, as with the phone's keyboard open, only the current section stays at the top, with the MAL status beside it, and `? More` lists the keys.
- **Repeated** has two groups: the identical copies, with the space they take for nothing, and the seasons stored in different versions, with the episodes, size and release of each. `F` compares the versions (video, audio, subtitles and score). `✗ Without it, you lose…` warns when a container has something that isn't in another. `Space` marks what you think of deleting, and the warnings then count on that. `x` deletes.
- **Of which list** (`Tab`): Completed, Watching, Planned or All. In the CLI, `--status`.
- **Getting what is missing**: `s` sends and `d` downloads just the seasons that are missing, when the anime has a folder for each on Anitsu; with several marked (`Space`), all at once. If a part of the anime already is in a container of its own, the upload window comes with that container and that remote. What isn't on Anitsu is looked for on Nyaa with `f`.
- **The marks**: `☁` is what is in the backup, and `☁½` what is in it in part: some episode is missing, or some season that you already watched or began. Inside the anime's folder, each season has its own. In World Cloud, whose folders don't have the MAL number, it goes by the title. The marks show as aniCLI opens, with what was read last time, and change after each upload.
- **How long it takes**: the first time, some seconds per container; after that, only the new and the changed ones are read. `Esc` closes the window and the reading goes on. Containers of the first versions, without an index, are gone through file by file and may take several minutes the first time; if you leave midway, the reading goes on from where it stopped. While a container isn't read, what is in it shows as if it were missing, and the window says so; the rest already shows recognised.
- **Limits**: editions without an entry of their own on AniList (a Director's Cut, for example) show as `?` instead of counting as the season. Only the anime's number goes to AniList.
- **In the CLI**: `--missing` shows only what is missing and what is incomplete, `--refresh` reads all the containers again and `--json` is for scripts.

### Upgrades

The **Upgrades** section of `D`, or `anicli backup upgrades`, shows the seasons and films of the backup that have a clearly better release on [SeaDex](https://seadex.moe), a list of the best releases of each anime kept by people who compare them. The ones you rated highest come first.

- **What clearly better is**: the picture is larger (720p, and there is 1080p); yours is from DVD, TV or WEB, and there is a BD; or yours was compressed a lot (less than what `anicli inspect` takes for good) and the other has at least 1.5 times the quality. What is only different, or larger without looking better, isn't listed: most of what isn't SeaDex's choice is fine as it is, and the line at the top counts it.
- **How it knows**: by the names and sizes of the files and the length of an episode. Where the names don't say the picture's size or the codec, and that could change the verdict, the start of one episode is read from the container: about 0.2 MiB for each season, once, also if the container is moved later. Meanwhile the list already shows what the names tell. Of several versions of a season in the backup, the best one counts.
- **Each release** says its picture, codec and total size. ★ is SeaDex's best, and *Alt* another that it has. Below it comes what to know before taking it, such as something broken, episodes with a smaller picture than the rest, or SeaDex's [other tags](#seadex-tags). Those that need an account on a tracker aren't listed.
- **To be sure**: `Enter` (or `F`) [compares](#comparing-sources) yours with up to three of them, reading an episode of each. From there you download, send or merge. SeaDex looks at the picture and at the English subtitles, not at Portuguese ones: to keep yours, [merge](#merging-tracks-of-different-files-mux) the picture of the new one with your audio and subtitles, and send it to the same container: it [takes the place](#merges-that-upgrade) of the old episodes.
- **Other keys**: `c` opens the container and `f` searches Nyaa for the season.
- **What is new**: when SeaDex gets a clearly better release for a season in your backup, a notice and a sound tell you once. The top of the screen shows **Better** until you open `D`, which then begins with this section: the new ones come first, marked *new*. What SeaDex already had when aniCLI first looked at a season isn't news, nor is what you are waiting for in [Awaited releases](#awaited-releases), which tells you by itself, or what you took off that list. It comes up a few times a year, not every week.
- **When it looks**: as aniCLI opens and every 6 hours while it is open, or with `anicli releases check` when it is closed. It goes by the backup as it was read last, and opens nothing in it unless a new release depends on what the names don't say. To turn it off: *Look for releases* in `9 Settings`, or `anicli config set release_checks false`. Then only opening the section looks.
- **Requests**: SeaDex and AniList are only sent the numbers of the anime. SeaDex is also sent the hash of each torrent that you download, send or merge, for [the note in its folder](#deband). The answers are kept for 3 days, so something new may take that long to show. `r` there, or `--refresh` in the CLI, asks SeaDex again.
- **On more than one device**: the [sync](#automatic-sync) of the awaited releases also takes what you already saw, so that it isn't news on the others.
- **Limits**: what you dropped is left out, and so is what isn't on SeaDex or wasn't recognised. A file that can't be read goes by its name, and what the name doesn't say counts for yours.

## Merging tracks of different files (`mux`)

- **In the TUI (`M` key)**: go to the item with the picture, `M` and `Enter`; `Esc`, go to the one with the audio (in any tab), `M` and `Enter`; the same for the subtitles. The `mux VA` badge at the top shows what was chosen. `v`/`a`/`l` put the item straight into video/audio/subtitles. Repeat to add sources to the same role. On each source, `Enter` again gives the item back, `x` takes the last one out, `+` types a target and, with several marked, `←→` picks just one. Fill in the languages, delay and output (`save to a folder` or `send .tar.enc`) and press `Enter`: the check runs in the background (`Esc` hides it, `x` cancels) and shows the matches, with the tracks of each episode, warnings and what was left out. The match in focus has the names of its files whole; on a narrow screen only their folders are shortened. `Space` takes an episode out, `a` all of them, `m` [matches by hand](#matching-by-hand) and `t` opens the list of tracks of all the sources, where `Space` puts in or takes out each one in all the episodes and `d` marks the default (★); `Enter` puts the merge into the Transfers queue. With the window empty, `r` brings back the last sources (what was already merged is skipped).
- **Presets**: they keep what to take from the sources (languages, what to keep of the video, default track, one or two sources), never the sources. `dual` comes ready: `jpn` audio of the video (default) + `por` of the other source, and all the subtitles of both (default `por`), with a single source for audio and subtitles.
  - **In the TUI**: on the window's first line, `←→` changes the preset, and the last one used comes back by itself the next times. With `dual`, the whole way is `M` `Enter` on the video, `Esc`, `M` `Enter` on the other item and `Enter` to check and to merge. `Space` opens its options to adjust them (the `*` in the name shows that it changed), `s` saves it with the name you type and `x` deletes a saved one.
  - **In the CLI**: `--preset dual`; the other options win over it (`--preset dual --audio-default por`). `anicli mux presets` lists them, `presets save <name>` creates or changes one (e.g. `anicli mux presets save dual --audio-default por` makes Portuguese the default) and `presets rm <name>` deletes it, or gives the original `dual` back. They go along in the sync (`anicli sync`).
  - **What is missing doesn't stop it**: if the other source doesn't have the language you asked for, or only has subtitles, the episode comes out with what there is. If it has nothing of what was asked for, it isn't merged.
- <a id="what-the-check-warns-of"></a>**What the check warns of**: a `⚠` is something to look into: the video lacks the audio that was to stay (`The merged file won't have audio in jpn`), the sync couldn't be measured, or the lengths differ. What only tells how it was done is grey, with `·` (`Note` in the CLI).
  - **No dub**: most anime have none, so when no episode has it, a single grey line says so above the list: `no audio in por to add: the video's own stays`. If only some lack it, there may be something wrong with their files, and that line is a `⚠` with their numbers: `22 of 24 episodes have audio in por to add. Missing in: S01E05, S01E09`. The episode in focus says what it has instead.
- **Sources**: `--video` gives the picture, the chapters and the names of the files; `--audio` and `--subs` say where the other tracks come from (without one of them, those of the video itself stay). They all take any `anicli` target; `--subs` also takes loose `.ass`, `.ssa`, `.srt`, `.vtt` and `.sup`, several per episode (the language comes from the name, e.g. `ep01.pt-BR.srt`). The fonts of the subtitles go along, and old subtitles in Windows-1252 become UTF-8.
- **Several sources**: repeat `--audio` and `--subs` and each source adds its tracks to the same episode (e.g. a Portuguese dub from one folder and an English one from another, subtitles from two groups). A source without a certain episode only causes a warning, as long as another has it. Loose files of the same folder count as a single source, unless they are of the same episode. Nameless tracks in the same language get the group's name, so that they can be told apart in the player.
- **Matches**: whole folders and torrents are matched by season and episode (`S01E05`, `1x05`, ` - 05v2`, `Episódio 05`, `NCOP1`, `OVA 2`…). A single video and a single source match even with different names. It all shows on the screen before the merge; what was left without a match, or with two possible files within one source, is listed with the reason. The seasons may be numbered in another way on each side: 13 without a season, `S01E13` and `S02E01` are the same episode when the first season has 12, and so is `01` in a folder of the second one. aniCLI only goes by that when the episodes of both sides tell how long the season before was; otherwise they are left without a match. OVAs, specials and films that have no number, or another one in each release, match when they have the same title (`Sunny Day`), however each release writes the name of the anime. Shorts of another name in the same folder (`91 Daze 01` next to `91 Days - 01`) don't count as the episode of that number. Creditless openings and endings, menus and trailers of a release usually have no match, and that is fine.
- <a id="the-only-special"></a>**The only special of each side**: an OVA that is `S00E01` in one release may be `10.5` in another, or just `OVA`. When each side has a single one, they go together, and the check compares their audio, also in the middle, as a `10.5` is often a recap instead. If it is different, both are left out and the reason says so: [match them by hand](#matching-by-hand) if you know that they are the same. Where there is no audio to compare (loose subtitles, a fixed delay), they go together with a warning. With more than one special on a side, a film among them or several seasons, nothing is guessed.
- <a id="a-season-that-isnt-stated"></a>**A season that isn't stated**: `Dr. STONE - Stone Wars - 01` doesn't say that it is of the second season. When the other side has more than one season, its title tells it, if it is that of a single one there, or else the number of episodes, if only one season has as many (11, next to one of 24). With the plain name of the anime it can only be the first. The check then compares the audio: if most of the episodes are different, they are left out, and the reason says so. Where there is no audio to compare, they go together with a warning. When two seasons are as long, or there are fewer than 5 episodes, the number tells nothing: [match them by hand](#matching-by-hand).
- <a id="matching-by-hand"></a>**Matching by hand**: for what the names don't tell, or tell wrong.
  - **In the TUI**: at "Check the matches", `m` on any episode or left out file lists what it can go with, folder by folder, beginning at the likeliest; on what was left out, a second tap or `Space` opens it too. `Enter` matches them and goes on to the next video without a match. When the files of both folders go on in the same way (13 with 01, 14 with 02…), `a` matches this one and all of those. `x` takes back what was matched by hand.
  - **Checking them**: what was matched by hand has a `?`, and `Enter` first reads only those, with their tracks and sync; `Enter` again merges. They stay when you go back to the sources and check again.
  - **In the CLI**: `--match "video => file"` (repeatable), each side given by its episode (`E13`) or by a part of its name. If that fits several files, the command lists them and stops. `--dry-run` shows the names.
  - **Folders with several releases**: with more than one file for each episode, aniCLI doesn't guess which one you want. Match one episode with the release you prefer and press `a`: the others of that release follow. In the CLI, give the folder of that release instead.
- **Languages**: `--audio-lang por,jpn` / `--subs-lang por` pick the tracks, the first as the default. `--keep-audio` / `--keep-subs` keep those of the video too, after the new ones; with languages, just those (`--keep-audio=jpn`). `--audio-default jpn` / `--subs-default por` say which language comes first and plays by default; a track with signs only (forced) never goes ahead of the full one.
- **Tracks one by one**: `--dry-run` numbers the tracks of all the sources, and `--audio-track` / `--subs-track` (repeatable, instead of `--audio-lang` / `--subs-lang`) pick them by number (`--subs-track 1,3`) or by words of the language and name (`--subs-track "por signs"`; it goes for those of the video itself when no source has the track), the first as the default. It goes for all the episodes; those without the track get a warning.
- **Sync, measured by the audio**: at the check, each episode compares the audio of the other sources with that of the video at three points (at 10%, 50% and 90%) and applies the delay that it finds, per episode. It uses the Japanese of both sides when there is one; otherwise, another language in common, or a dub against the original, which match by the music and effects. The check lists the delay of each episode ("Sync (measured by the audio)", or `≈` in the TUI). Where nothing matches within 10 s of the expected delay, it looks further, as a release may begin with 15 s of sponsors. If the points don't agree, the cuts are different, and the episode is put in step [part by part](#episodes-cut-differently). If nothing matches (audios too different, or a video without audio), the episode goes in without a delay, with a warning. Loose subtitles (`.ass`/`.srt`) have no audio to compare. Measuring reads some 40 s of each source per point, about 2.5 s per episode for local files, and more for those cut differently.
- <a id="what-couldnt-be-read"></a>**What couldn't be read**: a slow torrent is waited for at the check for as long as something comes, up to 15 min for each thing that is read of it. After 3 min with nothing, it is given up. What failed for lack of time is tried once more at the end, one episode at a time, unless the source gave nothing at all.
  - **What is still missing** has a `✗` and the reason, such as `it took too long: nothing came for 3 min (swarm: 0 seeders · 2 peers)`. If only the audio didn't come in time to measure the sync, the episode can be merged, but without a delay: the `⚠` says so.
  - **Trying again**: `r` at "Check the matches" reads only those again. What you marked and matched stays. In the CLI, run the command again.
  - **How much comes**: until the merge starts, a torrent only brings what the check reads and a little ahead of it. The rest of each episode comes when it is merged.
  - <a id="damaged-copies-in-a-torrent"></a>**Damaged copies in a torrent**: some seeders have a damaged copy and don't know it. What they send only shows as wrong once the whole piece is there and can be checked, so a merge waits for that, both at the check and when it writes the file. The wrong data is thrown away and comes again from somebody else. With large pieces (16 MiB), a slow torrent takes a little longer to show its tracks. Playing, inspecting and **Compare sources** don't wait, to show something sooner: if one of them shows a track twice, or none, try again. Episodes that were merged before aniCLI did this may have such damage in them: [`anicli backup check`](#checking-what-is-stored) finds it.
- **Fixed delay**: `--audio-delay` / `--subs-delay` (in the TUI, the `Delay (ms)` field, which is `auto` when empty) shift by milliseconds (negative is earlier), with one value for all the sources or one per source, in order (`--audio-delay 0,250`), instead of the measured one. `0` turns the measuring off without shifting.
- **Destination**: `mux download` uses the same layout as `download` (`=> destination` works too) and never replaces a source: if the file already is one of them, it saves next to it as `name [mux].mkv`. Episodes that were already merged are skipped (`--force`, or "Do merged ones again" in the TUI, does them again).
- **Sending**: `mux stream` has to know the exact size before it starts, so it merges all the episodes first: have temporary room for the batch, or use `--temp-remote gdrive:.anicli-tmp` to keep just one at a time on the disk. The room here and on the remote are [checked before and at each episode](#when-it-doesnt-fit-on-the-disk). If an episode fails, nothing is sent. In the TUI, those that can't be merged show at the check and stay out of the upload. If the container already exists on the remote, the episodes it has aren't merged again, and only the missing ones are added.
- <a id="merges-that-upgrade"></a>**In place of the old episodes**: when the container that is there has another version of an episode that you merge, the new one takes its place, and everything else stays: other seasons, films, openings, specials and the OST. That is what `upgrade` does, the default of `If it exists` (`--if-exists`) for merges.
  - **What goes**: the files of the container that the episode is made from, and the other versions of the same episode. aniCLI recognises them by the anime, the season (through the catalog and AniList) and the number, whatever the folder and the release are called, also when one of them goes on counting from the season before, or is named with dots (`Elfen.Lied.S01E05.1080p…`). The old version may be on another remote of the backup than the new one, and an episode made from a copy of the container counts as made from it. What it isn't sure of stays, and so do anime that the catalog doesn't have. Openings, specials and other extras are never taken out. A folder where only a cover would be left goes with its episodes.
  - **Before it starts**: the check says how many old versions go and how large they are (`↻`), and the episode in focus says which. Episodes that you take out with `Space` leave theirs alone. In the CLI, `--dry-run` lists them, if it has the password without asking for it (saved, in `ANICLI_PASSWORD` or with `--ask-password`).
  - **Changing your mind**: the old ones are only taken out after the new ones arrived and were checked, and they stay on the remote until the container is [joined](#joining-into-a-single-file). Until then `Z` in the container's contents, or `anicli remote edit <container> --undo`, brings them [back](#moving-and-deleting-inside-a-container). Joining is what frees their space.
  - **If it can't be done**, such as when the connection drops after the upload, both versions are there and a warning says so. The same merge again sends nothing and takes the old ones out. That also goes for a container where an earlier version of aniCLI left both.
  - <a id="the-old-version-elsewhere"></a>**If the old version is in another container too**, on any remote of the backup, the merge leaves it alone and says where it is when it ends. In `8 Transfers`, `Enter` on the merge opens the window that [deletes](#deleting) it, which asks first. If that container has something else that would be lost with it, nothing is offered: `Enter` goes to it in `6 Remote`, where you can [delete only the old files](#moving-and-deleting-inside-a-container). In the CLI, the last lines say where it is and give the command that deletes it.
    - Only what the merge took out, or was made from, counts as the old version. Other releases of the same season show in `D`. Nor are the tracks compared: if the old one has a dub that you left out of the merge, it goes with it.
    - It needs a backup that was read before (`D`, or `anicli backup`), of which only what is new is read then.
    - What took the place of what is kept in `replaced.json`, in aniCLI's data folder, by the names and sizes of the files. So `D` and the windows that delete know that a `10.5` is stored as `S00E01`, for example. It isn't synced between devices.
  - **To keep both**, choose `add`. `replace` replaces the whole container, with all it has.
  - **If the container has another name**, the check says which one has the anime, and `c` [sends the merge there](#there-under-another-name).
- **OST**: with *Include the OST* in the window, or `--ost`, the soundtrack of the anime goes along too, in `<Anime>/OST` or in that of the season, as in [`download`](#features). It comes from Anitsu, wherever the episodes come from, so it needs a login there. *Include the OST* begins as in the settings (`include_ost`, off at first).
  - **FLAC or MP3**: it comes in the [format of the settings](#features) (`ost_format`), or in that of `--ost-format`, and the check says how much stays out because of it, the worse of [two MP3 versions](#features) included.
  - **What it says before**: the check shows how many files go and how large they are (`♪` in the window), or that none was found, and they count for the room. If the cloud didn't answer, it says that instead, and the merge asks again as it starts.
  - **When saving**: the songs come after the episodes, and those that are in the folder already aren't downloaded again. If some don't come, a warning says so and the episodes stay.
  - **When sending**: they go straight from the cloud into the container, without passing through the disk. Those that it has already don't go again, and if only songs are missing, only they are added: that is also a way to give an OST to a container without one.
  - **Covers**: with *Include covers*, the albums get [theirs](#cover-of-each-album) too.
- <a id="names-of-the-files"></a>**Names of the files**: they come from the video, without what is no longer true after the merge. The group's tag gives way to yours (`Tag in the name` in the TUI, which remembers it, `--tag Me` or `anicli config set mux_tag Me`; without a tag, the group's just goes), `v2` goes away, `[Dual-Audio]`/`[Multi-Audio]` follows the audio languages that the file really has, what the name says of the audio [is put right](#audio-in-names), and the checksum, when the name has one, is worked out again. E.g. `[OZR] Kage - S01E01 (v2) (BD 1080p) [Dual-Audio] [DF94E169].mkv` with just the Japanese audio becomes `[Me] Kage - S01E01 (BD 1080p) [1A2B3C4D].mkv` (at the check, `[CRC32]` marks its place). The release's folders follow the same rules: `Kage S01 (v2) (BD 1080p) [Dual-Audio] [OZR]` becomes `Kage S01 (BD 1080p) [Me]`, and keeps `[Dual-Audio]` if some episode has both audios. The anime's folder, those of the seasons and what you choose with `=> destination` stay as they are.
  - <a id="audio-in-names"></a>**The audio in the name** is what the merged file has:

    | The release says | The merge has | The name says |
    |---|---|---|
    | `FLACx2` | just one of the two | `FLAC` |
    | `OPUS-AAC` | just the Opus | `OPUS` |
    | `Opus2.0` | AAC from another source | `AAC2.0` |
    | `FLAC` | the FLAC, and an AAC dub from another source | `FLAC AAC` |

    - It is written as the release does: with the channels if it tells them, and nothing at all if it says nothing of the audio. A track of the video that the release doesn't mention, such as a commentary, stays unmentioned.
    - The folder of the release says what its episodes have, all together.
    - Audio that is [encoded again](#episodes-cut-differently) counts as what it becomes.
    - **What was merged before** names told the audio isn't merged again, and its season goes on under the names that it has. So an episode that is there under the release's own words counts as merged, even if you now choose other audio: *Do merged ones again* (`--force`) redoes it in a folder.
  - <a id="names-with-dots"></a>**Releases named with dots** get names like all the others, so that the seasons of an anime look alike and are together in a list: `Dr.STONE.S01E01.1080p.BluRay.Opus2.0.x265-FLE.mkv` becomes `[Me] Dr. Stone - S01E01 (1080p BluRay Opus2.0 x265).mkv`, and its folder `[Me] Dr. Stone S01 (1080p BluRay Opus2.0 x265)`. The title is written as in the anime's folder, if there is one.
  - **What was merged before** with dots in its name isn't merged again, and a season that was begun that way goes on that way. A container keeps the names that it has: `N` in its contents [gives it those of today](#names-of-earlier-merges).
- **Order inside the file**: each source is read by an FFmpeg of its own and `anicli` interleaves the tracks by time, so that each subtitle is next to the scene where it shows. (FFmpeg alone delays one of the sources when the other has a subtitle with long silences, such as one of signs; the player lists the subtitle, but doesn't show it.)
- **Download**: audio and subtitles are interleaved with the picture inside the original file, so each source is read whole, even when only its audio is wanted. If a source drops midway, the episode is tried once more and, if it fails again, discarded, instead of coming out with its audio cut.

### Episodes cut differently

A TV version may lack an opening, or have a scene or a sponsor card that the BD doesn't. No single delay fits such an episode, so the check looks for each change of sync and the merge follows them.

- **What it does**: what the other source has more is cut out, from its audio and its subtitles. Where it lacks something, the video's own audio plays, so that the scene isn't silent; there are no subtitles of that source there. Example: `same as the video, +90.04 s from 04:16 on` is a source without the 90 s of the opening.
- **The audio is encoded again**, as it is put together from pieces: as Opus (96 kb/s per channel), or as FLAC if it was lossless. The check shows it (`audio por AAC → Opus`). All else is copied: the picture, the subtitles, the video's own tracks and the audio of the other episodes.
- **How exact it is**: the delay of each part is right to some milliseconds. Releases of one cut may still differ by a frame (42 ms) here and there. Where the delays lie within 80 ms of each other, the one in the middle is used all through: it is at most 40 ms off anywhere, too little to notice, and the audio is copied as it is. The place of a change is found by comparing all the sound around it: to some hundredths of a second between two versions of the same audio, and to about a quarter of a second under a dub.
- **What it takes**: the check of such an episode takes longer, some 10 s for local files and two or three minutes from the cloud or a torrent, as it reads more of both.
- **When it can't**: an episode at another speed (PAL), with more than 12 changes, or with over 3 minutes of other sound around one of them (another episode with the same opening and ending) is left out with the reason. In the TUI it shows unmarked (`Space` marks it); in the command, `--different-cuts` includes it. In both cases, it goes in with the delay of the beginning. Two changes that undo each other between two of the three points (5 s more, and 5 s less some minutes later) aren't noticed, unless something else differs.
- **Not wanted**: `Space` takes the episode out in the TUI. A fixed delay (`0` too) turns the measuring off, and then nothing is encoded again.

## Containers in parts

A file on Drive can't grow: sending a new episode used to replace the whole container with one that had just it. Now, when the container already exists, the upload compares what is in it with what you asked for and sends just the difference, in a file next to it:

```
Letra F/Frieren.tar.enc          ← the first upload, untouched
Letra F/Frieren.part2.tar.enc    ← what was added later
```

| `--if-exists` | In the TUI (`If it exists`) | What it does |
|---|---|---|
| `upgrade` (default of merges, and only for them) | upgrade | Like `add`, and the [old versions of the same episodes](#merges-that-upgrade) are taken out of the container |
| `add` (default of all other uploads) | add | Sends the files that are missing and those with another size; when reading, the newest copy is what counts. If nothing is missing, nothing is sent |
| `replace` | replace | Sends everything over it and deletes the old parts. What was only in the container is lost: the TUI asks first, the CLI doesn't |
| `skip` (`--skip-existing`) | skip | Sends nothing if the container exists |

### Before sending

The upload window (`s`) looks up by itself what is already on the remote and shows below what the upload will do:

```
Exists already on gdrive:
Letra F/Frieren.tar.enc
4 of 28 files go, 5.2 GiB. 1 is there with another
size
```

- "New container" where you expected one that exists is usually another name: the window [offers the one that has the anime](#there-under-another-name), or you can fix what you typed before sending.
- The text follows your choices: the container's name, destination, password, OST, re-encode, [one container per anime](#several-anime-at-once) and `If it exists`. With "replace", it says how many files are only there and will be lost; with "skip", how many are missing.
- It also says if the container doesn't open with the password, and if what is missing doesn't fit on the remote.
- There is no need to wait: `Enter` starts the upload at any moment, and it checks everything again on its own.
- Covers aren't counted. With a re-encode, the size is the most it can be ("up to"), as it is only known afterwards.
- On small screens the text gets shorter so that the options fit; on the window's last option it shows whole.
- Nothing is downloaded for this, just the lists of files. A magnet link that aniCLI never opened needs someone in the torrent to tell what it has.

### The name of a container

One container has all the seasons of an anime, so it is called after the anime. The box shows the name that it gets by itself, in the upload window and in the merge window (`M`, with `Output: send .tar.enc`):

```
Container (automatic): → edits it
> Dr._Stone
```

- **To choose another**, type it. When you clear the box, the automatic one is back.
- **To change a part of it**, press `→` in the empty box, or tap the name twice: it goes into the box, with the cursor at its end. While you change nothing, it still counts as the automatic one.
- **What it comes from**: the folders and names of what you send, without the season, the group and the quality: `[Me] Show S03 (BD 1080p)` gives `Show`. The names of releases are looked up in the catalog too, also with the words of the title in another order: `When They Cry Higurashi S03` gives `Higurashi_no_Naku_Koro_Ni`, so that its seasons don't go to a container each. Folders like `Season 1` or `Extras` go by the anime's folder above them.
- **What stays as it is**: the names of Anitsu's own folders, and those that say nothing of a release, such as one that you made. If nothing tells the anime, the name is that of the folder.
- **Containers that you have** under the names that earlier versions gave them (`Show_S03_[BD].tar.enc`) are found, and what is new is added to them. The box shows that name as soon as it was looked up.
- **When it shows later**: of a torrent, once its release is known. With [one container per anime](#several-anime-at-once), no single name is shown.
- **In the CLI**: `stream`, `upload`, `nyaa stream`, `tosho stream` and `mux stream` name it the same way, and `--container` chooses another.

### Several anime at once

When what you send is of more than one anime, the upload window has a choice at its end:

```
[✓] One container per anime (3)

3 containers: 2 new and 1 that exists already
All 40 files go, 52.1 GiB
```

- **What is of one anime goes together**: its seasons, episodes and films, and what comes from different places: Anitsu, World Cloud, torrents, the disk and other containers.
- **All in one**: `Space` on that line, or two taps, puts everything in a single container. So does typing a name for the container, as a name is only for one.
- **What it starts with**: one per anime for what you marked in the tabs and in `D`. In `5 Lists`, `s` starts with all in one and `S` with one per anime. After you change the layout of what is marked, it starts with all in one, as that layout is of a single container. So does what you pick while comparing sources, in the awaited releases and inside a torrent.
- **How it knows**: by the folders and names, and by the catalog when they are written in different ways. For a torrent, it is the name of the release: if that isn't known yet, two of the same anime are put together as soon as the window has looked them up.
- **What doesn't tell its anime**, such as a folder called `Extras`, goes with the others if they are all of one anime, or else by itself.
- **The name of each container** is [that of the anime](#the-name-of-a-container), also for loose episodes and folders like `Movie`.
- **"Replace" and "skip"** are only about what was there before the upload: if two of the uploads that you started together turn out to go to one container, the second adds to it.
- **In the CLI**: `stream --per-entry` does the same, and `mal stream` makes one per anime unless `--per-entry=false`. `upload --per-entry` makes one for each argument, whatever it is of.

### There under another name

An upload goes by the name of the container. If yours is `TNK.tar.enc` and the folder is called `Tenki no Ko`, it would make a second one. So, whenever a new container would be made, aniCLI looks for the anime in those that you have:

```
New container on gdrive:
Letra T/Tenki_no_Ko.tar.enc
1 file goes, 9.8 GiB
! The backup has this anime already,
in gdrive:Animes/Letra T/TNK.tar.enc
Ctrl+T Send there
```

- **In the upload window (`s`)**: `Ctrl+T`, or a tap on that line, fills in the name of that container, and its remote if need be, and shows what the upload does there. Again, it goes to the next container that has the anime, if there is one, and then back to what was there before. Nothing changes until you press it.
- **With [one container per anime](#several-anime-at-once)**, it says how many of the new ones the backup has already, and `Ctrl+T` sends all of those to where they are.
- **In a merge that is sent (`M`)**: "Check the matches" says the same, and `c` goes there. The episodes then [take the place of the old ones](#merges-that-upgrade), which can't happen in a container of their own. What you marked stays, and nothing is read again but the container. If the episodes come from a container, that one is the first to be offered.
- **In the CLI**: `stream`, `upload`, `mal stream`, `nyaa stream`, `tosho stream` and `mux stream` (with `--dry-run` too) say in which container the anime is, as they are about to make a new one, and which `--container` (and `--remote`) sends it there. They don't stop for it.
- **Which comes first**: the containers with the same season or film, then those with no other anime, then those with the most videos.
- **How it knows**: by the catalog, the folders and the names of the files, as in [Backup status](#backup-status), and only by what was read of the backup so far: `D`, or `anicli backup`, reads what is new. All that it asks for is the list of the folder, to see that the container is still there.
- **What it doesn't do**: it offers nothing for an upload of several anime in one container, nor for files whose names don't tell which anime they are of. A container without videos, or that couldn't be read, isn't offered, nor is the one that the files come from, except in merges. Two containers that you have already of one anime stay two.

### How it works

- It goes for `stream`, `upload`, `mal stream`, `nyaa stream`, `tosho stream`, `mux stream` and for the TUI. Containers sent by old versions (names with spaces, outside the letter's folder) are recognised where they are.
- `remote ls`, `peek`, `restore`, `play`, `inspect` and the Remote tab show and read the parts as one container. Renaming takes the parts along. Each part is a complete `.tar.enc` too: with `openssl`, extract them one by one, in order.
- The comparison is by path and size. With a re-encode on, just by path, as the size changes.
- All the parts use the same password. If the container doesn't open with the given password, or is incomplete, nothing is sent.
- If Drive doesn't answer, the upload stops with an error, instead of supposing that the container doesn't exist.
- A damaged part is told and left out; the rest is still readable, and what it had counts as missing again.
- If the first file is gone and only the parts are left, the next upload puts the first of them in its place. Without that, the old episodes of the parts would hide those you sent later.

### One container into another

A special that was sent to a container of its own can go into that of its anime without being sent again: rename it (`R` in the Remote tab) to the next part of the other, as `Frieren.part2.tar.enc`. If you type `Frieren.tar.enc`, and it exists, nothing is renamed, and the message says which part is free. Both need the same password. What they have at the same path shows once, as the part has it.

### Joining into a single file

`J` in the Remote tab, or `anicli remote join`, makes a single file of the parts of a container, with all that they have. What was replaced by a newer copy doesn't go along, so it may get smaller. There is no need to join to watch or restore: it is for tidying the folder and freeing the space of old copies.

- **The data it uses**: the whole container is downloaded and sent again by the device that runs aniCLI, without using its disk. The exception is when the newest part already has everything: then the others are deleted, and nothing is sent.
- **The space**: the new file has to fit beside the old ones, which are only deleted at the end. With more than one remote in the backup, `←→` (`--to` in the CLI) picks where it goes; that way you can join what is on a full account, and the parts may be on different remotes.
- **Nothing is lost on the way**: the new file is sent under another name and checked (size, MD5 when the service tells it, and the list of files), and only then takes the place of the old ones. If the network drops or you cancel before that, the container stays as it was. If it stops during the exchange, the container is still whole, and joining again finishes it without sending it once more.
- **The old ones** go to Google Drive's trash, which still takes space until it is [emptied](#trash). `t` (`--no-trash` in the CLI) deletes them for good, always after checking the new file.
- **It needs the password**, as everything is decrypted and encrypted again in memory. A part that doesn't open with it, or is incomplete, stays as it is, and the transfer says so.
- **While it joins**, you can watch: what is playing goes on in the new file, after a pause of a few seconds at the exchange. An upload to the same anime waits its turn.

## Moving and deleting inside a container

Open a container in `6 Remote` (`Enter` or `p`). In the list of what it has:

| Key | What it does |
|---|---|
| `m` | Moves or renames the marked files and folders, or the one in focus. A single one shows its whole path, to be corrected; several ask for the folder to put them in. `Tab`/`↑↓`, or a tap, goes through the folders that are there; one that doesn't exist is made |
| `x` | Deletes them. It asks first, and says whether the videos are anywhere else in the backup |
| `N` | Gives what was merged by earlier versions [the names of today](#names-of-earlier-merges) |
| `Z` | Undoes the last change, and then the one before it |
| `J` | [Joins the container](#joining-into-a-single-file), which frees the space of what was deleted |

In the command line, it is `anicli remote edit`, with `--move "from => to"`, `--delete`, `--undo` and `--fix-names`; `--dry-run` shows what would happen. In there, a destination that ends in `/` is a folder to put things in, and `*` and `?` stand for anything in the names of files.

- **Nothing is sent again**: the container stays as it is, and what changed is written down in a file of some KB beside it (`Frieren.part2.tar.enc`). It takes a few seconds, whatever the size of the container.
- **The space of what was deleted** is only freed by joining, as a file on Drive can't be cut. The window says how much that is. Joining also makes the changes final: from then on there is nothing to undo.
- **Everything goes by the new places**: peeking, playing, restoring, the library, the second copy and the uploads that take from the container. What pointed to the old place still finds the file: a saved list, the queue, a comparison, and the mark of a watched episode.
- **A later upload** to the same container knows the files that were moved, and doesn't send them again. What was deleted counts as missing: if you send the whole anime again, it comes back.
- **What it refuses**: to put a file over another one, to delete everything (`x` in `6 Remote` deletes the container itself) or what is playing, to change a container that has a damaged part, and one that another device changed since you opened it.
- **On a full account**, the small file goes to another remote of the backup.
- **Outside of aniCLI**, or with a version from before 12/2026, the container shows as it was before the changes until it is joined.

### Names of earlier merges

What was merged by earlier versions keeps the name that it got then: with the dots of the release, or telling of audio that was left out (`FLACx2` with a single track). `N` in the contents of the container, or `anicli remote edit <container> --fix-names`, gives all of it the names that [merges get today](#names-of-the-files). A line above the list offers it where there are names with dots.

- **How it goes**: aniCLI reads how each merged file begins, to know its audio, which takes some seconds. Then it shows the new names of the folders and of some files, and asks once (`--dry-run` lists all of them, and `--yes` doesn't ask). It is one change like the others above: nothing is sent again, and `Z` or `--undo` takes all of it back until you join the container.
- **Which files**: those with your tag (`mux_tag`) where a release has its group: `[Me] Show - 01.mkv`, `Show - 01 [Me].mkv` or `Show.S01E01-Me.mkv`. The releases of others, extras and songs stay as they are. What was merged under another tag is found with `--tag Another`, only in the command line, and what was merged without a tag can't be told from the rest.
- **What changes**: only what merges change today. The checksum in the name stays, as the file is the same, and so do the folder of the anime and those of its seasons. Subtitles beside an episode, under its name, go along with it.
- **Audio from other releases**: the file doesn't say which track came from where. A language that the name doesn't tell of counts as added by the merge, and its codec goes into the name: `[1080p Opus]` with an added dub in AAC becomes `[1080p Opus AAC]`.
- **When it stops**: if one of the files can't be read, nothing is renamed, and it says which. A file or folder whose new name is already taken by another one keeps its own.

## Checked uploads

A container damaged on its way would open normally, and the damage would only show on the day you needed it. So everything that is sent is checked as soon as it arrives: containers and parts, the episodes that wait in `--temp-remote` and the sync's package.

- **How**: the MD5 of what left here is compared with that of what Google Drive received, without downloading anything back. When they are equal, the `8 Transfers` tab and the CLI say "MD5 checked".
- **If it arrived damaged**: the bad copy goes to the trash and it is sent again right away, once, without re-encoding or merging everything again. In a torrent that is sent directly, what already went isn't on the disk any more: the transfer stops, and the queue starts it over in 1 minute. If it happens twice in a row, the transfer stops with an error and nothing is left in its place, so as not to count as a backup. If the bad copy can't be deleted, the error says which file you have to delete.
- **`rclone`'s version**: 1.76 and newer already compare while sending, and the check takes no time at all. Older ones don't: aniCLI then does it at the end, in a few seconds. If the service doesn't answer at that moment, the upload counts, with a warning.
- **Other services**: those that don't tell the MD5 get whatever check `rclone` has for them (another kind of sum, or just the size), and the message doesn't show. With `--ignore-checksum` in `rclone`'s flags, nothing is checked.

## Deleting

`x` deletes in the Remote tab (containers, with their parts, or whole folders), in the Local tab and in the Repeated section of `D`. It goes for the marked ones or, without any, for the one in focus. Files inside a container are [another matter](#moving-and-deleting-inside-a-container).

- **Before asking**, the window shows what goes away and what is lost. `✗` is what is nowhere else in the backup, `✓` is what is still there (and where), and `!` is what you may miss, such as openings and songs. With several marked, they are considered all together: two copies don't vouch for each other. The copies it relies on are checked on the remote at that moment, as another device may have deleted one.
- **On Google Drive**, it goes to the trash: for 30 days you can [restore it](#trash), but until then it still takes space. `t` changes to deleting for good, which frees the space right away. Other services may have no trash, and the window says so. `crypt` and `alias` remotes on top of Drive use its trash too.
- **In the command line**, `anicli remote delete` does it for containers, not for folders. It says the same as the window and asks. `--dry-run` only says it, `--yes` doesn't ask, and `--no-trash` deletes for good.
- **On the device** there is no trash. The window compares the videos with the backup, so that you know whether they are stored.
- **What it doesn't delete**: the backup's folder, the downloads folder, your home folder, aniCLI's own folders, mounted disks and any folder with one of these inside. Nor does it delete what a transfer or the player is using, or what changed after the window opened.
- **What it warns of**: that the library opened it a short while ago (someone may be watching on the phone), that the transfer queue still needs it and, on the device, that it is outside the downloads folder.

### Trash

What goes to Google Drive's trash still takes space for 30 days. To restore something, or to free the space sooner, open `o` in the Remote tab and press `e` on the remote.

- **What is in it**: the window reads the containers that are in the trash and compares them with the backup: `✗` are those with episodes that aren't in the backup, `✓` those equal to what is in it, or another version. What isn't aniCLI's shows apart. An old container, without an index, may take minutes to be read, only the first time.
- **Restoring** (`R`): the container in focus (`↑↓`), or those you marked with `Space`, go back to where they were. First, the window tells if another part of the same container is left behind, if there already is another file in its place, or if the whole folder was deleted: then it comes back with all it had.
- **Deleting just some** (`X`): only what you chose goes away for good, and the rest of the trash stays. `A` marks all the `✓`, which the backup already has.
- **Emptying** (`Y`; `S` in Portuguese) is for the whole account: what you deleted on the website or with another program goes too. In a shared drive, only what was deleted from the backup's folder. There is no way back, so it asks twice. If something new arrives there with the window open, nothing is deleted, and it asks you to look again.
- **The space** is freed little by little by Google, from minutes to some days.

## Backup on several remotes

When the space of a remote runs out, put another one into the backup, with `anicli remotes add gdrive2:Animes`, with `o` in the Remote tab or in `9 Settings` › *Other backup remotes*. The folder is created at the first upload. With a single remote, nothing changes. If the remote doesn't exist yet, [aniCLI makes it](#a-new-google-drive) for a Google Drive; those of other services come from `rclone config`.

- **Choosing instead of typing**: wherever aniCLI asks for a remote, it shows those that `rclone` has. In the window of the remotes (`a`) and in `9 Settings`, `↑↓` go through the list. In the destination of an upload or a merge, and in the sync window, `←→` do. What was chosen can still be changed there, such as the folder. A new *default remote* in the settings takes the place of the old one, which then leaves the backup; the window says so before you save. In the CLI, `anicli remotes` lists them, and the name alone is enough: `anicli remotes add gdrive2`.
- **Read together**: the Remote tab, the library, `remote ls`, `peek`, `restore` and `play` show the folders of all as if they were one. In the Remote tab, what isn't just on the default one has the remote's name (`g2`, `gdrive+g2`). `remote ls gdrive2:Animes`, or with `--remote`, lists just that one.
- **Where an upload goes**: a new anime goes to the default remote (★). What is missing of an anime that is already in the backup goes to where it got its last part. `--remote`, or `←→` on the destination of the upload window, picks another for that upload only. After the remotes of the backup come the others that `rclone` has; what goes to these isn't part of the backup, and the window says so.
- **Split anime**: the [parts](#containers-in-parts) of a container may be on different remotes and open as one. If two remotes already had the same container, the two also count as one. `--if-exists replace` leaves just the new one and deletes the old parts on all the remotes.
- **Space**: an upload that doesn't fit stops before it starts and says what solves it: emptying the trash, if that is enough, or the other remotes where it fits. With a re-encode, that only shows after the [first episodes](#when-it-doesnt-fit-on-the-disk). A service that doesn't tell its space gets the upload without this check. A remote over its limit, such as an account that lost its paid plan, takes no upload at all: the list of remotes says so, and how much of it is in the [trash](#trash) (`e`).
- **A remote that is down**: the others still show and open, with a warning. Sending doesn't work: without seeing them all, there is no telling what the backup already has. If it isn't coming back, take it out with `anicli remotes rm`.
- **Renaming** keeps each file on the remote where it is. To take an anime from one to another, [move it](#moving-to-another-remote).
- **Sync**: the list of remotes is synced; the access to them isn't, and has to be set up on each device. aniCLI marks the remotes that the `rclone` of the device doesn't know, and `n` (or `anicli remotes create`) [signs in](#a-new-google-drive) to them, with the same names. Your Google client goes along, so there is no need to look for it again. Changing the default one doesn't change where the sync is.

### A new Google Drive

`n` in the window of the remotes (`o` in the Remote tab), or `anicli remotes create`, signs in to a Google account, makes its remote in `rclone` and puts it into the backup, without `rclone config`. The first remote becomes the default one.

- **Signing in**: the browser opens at Google. Choose the account that the files are to go to and allow the access. aniCLI sees the rest by itself.
- **With the browser on another device** (over SSH, for instance): open the link there (`c` copies it). The page at the end doesn't open, which is expected: copy its address and paste it into aniCLI.
- **Google client**: Google wants to know which program asks. `rclone` has a client of its own, but everybody shares it and Google slows it down. With yours, aniCLI needs its `client_secret.json` only once: say where the file is, in which folder, or paste what is in it. It is kept in the settings (`google_client`) for the next remotes and goes along in the [sync](#automatic-sync). `←→` also offers the clients of the remotes that you already have and a `client_secret.json` in the downloads folder.
- **Nothing is left halfway**: `rclone` only gets the remote after Google gave the access, and a name that is taken is refused, so that no other remote loses its access.
- **At the end**, aniCLI asks the new remote for its space. It says so if the Google Drive API is off, or if the account is the same as that of another remote, whose space wouldn't add up.

To make your own client, which is free:

1. At [console.cloud.google.com](https://console.cloud.google.com/), create a project and turn on the **Google Drive API** in it.
2. In **Google Auth Platform**, fill in the name of the app and choose *External* as the audience. Then **publish the app**: while it is in testing, Google ends each access after 7 days. It needs no verification for your own use. When you sign in, Google warns that it didn't verify the app: go on through *Advanced*.
3. In **Clients**, create one of the type **Desktop app** and download its JSON file. Google only shows the secret at that moment.

### Moving to another remote

`m` in the Remote tab, or `anicli remote move`, takes containers (with all their parts) or folders to the same place on another remote of the backup. It is for making room on a full account, and for putting the parts of a split anime on the same remote (to make a single file of them, [join them](#joining-into-a-single-file)).

- **Before it starts**, the window shows how much goes, how much free space each remote has and whether it fits. `←→` picks the remote.
- **Nothing goes missing on the way**: each file is copied, the copy is checked, and only then is the original deleted. If there already was a copy there, from a move that stopped, its MD5 is compared first too: if it is another, nothing is deleted. If the network drops or you cancel, the anime is still whole and opens as before, even if its parts ended up on different remotes. On trying again, the files that already went don't go again; the one that was midway starts over.
- **The originals** go to Google Drive's trash, which still takes space until it is [emptied](#trash). `t` (`--no-trash` in the CLI) deletes them for good, always after checking the copy.
- **The data it uses**: between two accounts, the data passes through the device that runs aniCLI. 20 GiB are 20 downloaded and 20 sent. If both are on Google Drive and the destination account can see the backup's folder (share it at drive.google.com, as a viewer), Google copies directly. During the move, the transfer says which of the two ways it is going. Between folders of the same account, it is instant.
- **While it moves**, you can watch: what is playing is read from the new place from then on. An upload to the same anime waits its turn, and deleting or renaming is for later.
- **It doesn't need the password**: the files go as they are, encrypted.
- **Google's limit**: each account takes some 750 GiB of uploads a day. When it gets there, the transfer stops and says so. The next day, `r` in the `8 Transfers` tab goes on.

## Second copy of the backup

If the backup's account is lost, everything goes with it. `C` in the Remote tab, or `anicli backup copy`, copies the containers to a second place: an external disk, or another `rclone` service. The folders and files are the same as in the backup, so you can peek, play and restore from there too.

- **Where it is**: in *Second copy of the backup*, in `9 Settings`, or with `anicli config set second_copy`. It can be a folder (`/mnt/d/Anime`; under WSL, also `D:\Anime`) or a folder of a remote (`other:Anime`). It isn't a part of the backup: it only gets what you copy there, and each device has its own.
- **What is still to be copied**: the **2nd copy** section of the `D` window shows what isn't there yet, beginning with the anime you rated highest on MyAnimeList. `Space` marks, `c` copies the marked ones, `C` copies them all and `o` opens the second copy in the Remote tab. In the CLI, `anicli backup copy` without saying which also copies them all, in that order.
- **Stopping and going on**: what is already there is skipped. On a disk, a container that was left halfway goes on from where it stopped, even days later; on a remote, just that one starts over. Copying everything may take days, so the other transfers go first, and the copy goes on after them.
- **Each one is checked on its way**: the container is opened and read to its end. If a file is missing or cut, the transfer says which, while you can still do something about it. The MD5 of what arrived is compared with what the service says it has. What goes to a disk is read back from it, as old disks and cables fail without a word.
- **Nothing is lost there**: what you delete from the backup stays in the second copy. If a container changed in the backup, the new one only takes the place of the old one once it is copied and checked, and only if the old one has nothing more. If it has, or if there is no telling, it stays, and the transfer says why; `t` in the window (`--replace` in the CLI) replaces it anyway. A damaged container is copied when there is no other there, as it may be all that is left of it, but never takes the place of another.
- **From one Google Drive to another**: when the destination account can see the backup's folder, Google copies directly, without using your connection. But then nobody looks inside the container. `p` in the window (`--check` in the CLI) has everything pass through the device, to check it. If `v` later finds one of these copies damaged, the next one reads the original, as it may be the one that is like that.
- **The space**: the window shows how much goes and whether it fits. What doesn't fit is left out, the transfer says what that was, and the others go on.
- **Disks**:
  - A disk that is off isn't taken for an empty one. If the second copy was there and the folder has nothing, the copy stops and asks whether the disk is on. If you did empty it, `C` and `Enter` (`--anew` in the CLI) copy everything again.
  - FAT32 disks don't take files of more than 4 GiB, which nearly all the containers are. On exFAT or NTFS, they fit.
  - Under WSL, a disk connected after Linux started doesn't show by itself. The error has the command that mounts it.
- **If you need it one day**: to use the second copy as the backup, clear `second_copy` and put the folder into [Other backup remotes](#backup-on-several-remotes). From then on it is a remote like the others, and `m` [takes what is in it](#moving-to-another-remote) to a new account.

### Checking what is stored

`v` in the `C` window, or `anicli backup check`, reads containers to their end without keeping anything, and tells which are damaged and what they lack. From Google Drive, this downloads the whole container.

- **What was already checked** and didn't change is skipped, which includes everything that passed through the device in a copy. So checking the whole backup (`anicli backup check`) can be done little by little. `--again` reads those too, beginning with what was read the longest ago. In the window, `v` reads again when all that you marked was already checked, and it says how long ago.
- **The second copy**: `v` in the **2nd copy** section, or `anicli backup check --second --again`, reads all that is there and compares it with the backup, or with what it was when it was copied, if the original isn't there any more. Idle disks go bad little by little, so it is worth repeating now and then. What is damaged goes back to the list of what is still to be copied.
- **Episodes that were damaged before they were sent**: a container can be whole and have a broken episode in it, for example one that was merged from torrents before aniCLI waited for their checksums. While a container is read, by a check or on its way to the second copy, aniCLI also looks through each MKV and WebM, and names the episode, the time and the track: `Show - 05.mkv: damaged at 12:31: video, audio jpn`. It finds pictures with stretches of zeros in them, FLAC that doesn't match its own checksum, moments without sound or picture, tracks that are there twice, damaged fonts, and an episode without the original audio, or without subtitles, when the others of its folder have them. That the dub is missing isn't damage.
  - The container counts as whole, and is copied like any other, as another copy of it would be the same. Merge the episode again, or download it: once the new one takes its place, nothing more is said of the old one.
  - What was found stays in the **2nd copy** section of `D`, in the `C` window and in `anicli backup` (`damaged_videos` in `--json`). Containers that were checked before aniCLI looked at this are read again by the next check.
  - It works on this device too: `anicli backup check ~/Downloads/Show`, or a single `./episode.mkv`. These are read each time.
  - What it can't tell: AAC, AC-3 or Opus sound and subtitles that arrived changed but not missing, a picture that is wrong in a valid way, and sound that is missing at the very beginning or end.
- **What is damaged** shows with `✗` in the **2nd copy** section and at the end of `anicli backup`, until it is replaced.

## Benchmarks

```bash
# Quick offline benchmark through the CLI
./anicli bench --size-mb 32

# Live benchmark (Anitsu + Google Drive, deletes its temporary file by itself)
./anicli bench --live --file "Animes/Letra R/Re-Zero/ep01.mkv" --remote gdrive:Animes --apply

# Benchmark of the rclone upload only, with a sample of your choice
./anicli bench --live --skip-offline --upload-mb 64 --remote gdrive:Animes

# Detailed Go microbenchmarks
go test -run='^$' -bench=. -benchmem ./benchmarks/...

# Covers in the TUI: decoding + reducing a poster and drawing it in half blocks/blocks,
# and encoding it as a picture (BenchmarkGraphic*: Sixel, iTerm2 and Kitty, panel and V viewer)
go test -run='^$' -bench=. -benchmem ./internal/termimg/
```

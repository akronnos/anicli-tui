# Ideas

What aniCLI could still get. In Claude Code, `/next 90` starts on one of these and `/next <description>` on a new one.

- An idea keeps its number for good. A new one gets the highest number in this file plus one.
- What gets built moves to [Done](#done), and what was looked at and dropped to [Set aside](#set-aside), with the reason.
- It goes to GitHub with the code: no names of remotes, accounts or people.

Suggested next: **137**, then **78** and **146**, both small, then **99**.

## Backup and uploads

- **121 · Make one container of two.** An anime may be in two containers with different names, from before the upload window offered the one that is there. `J` joins only the parts of one: it could take the other in, and say what both have. By hand it works since 154: rename one to the next part of the other.
- **155 · Rename offers the free part.** When the name typed in `R` is that of another container, the message names the part that is free, but it has to be typed. The box could stay open with it.
- **156 · Say what the trash has of a container.** When a container is in the trash with episodes that the one of the same name lacks, as after a rename or a deletion on the website, only the window of the trash tells. `6 Remote` or `D` could.
- **113 · Uploads that keep the new folders.** After a folder of a container was renamed, new episodes sent from the cloud still go to the folder with the old name. They could follow the others.
- **114 · Don't send again what was deleted.** An upload of the whole anime brings back what was deleted inside its container. The upload window could say so, and offer to leave it out.
- **78 · Name the new containers.** With several containers, the upload window only counts the new ones; it should say which they are. It matters more now that marked anime go apart by themselves.
- **3 · `--dry-run` for `download` and `stream`.** Only `mux` and the sync have it. For uploads it is small, as `queue.PreviewUploads` already knows what would be sent.
- **49 · Free space in the upload window.** Always show how much the remote has free, and not only whether the upload fits.
- **19 · `--stage-first` skips what is there.** Files of a torrent that the container already has are downloaded first and only then compared.
- **138 · Send new containers in parts.** A first upload that is cut off leaves nothing on the remote and starts over. Sent as parts of whole files, in today's format, sending it again continues at the first missing one. After 137.
  - Parts of about 10 GiB: at 20 MiB/s, at most some 8 minutes are sent again, and a container of 57 GiB is 6 files, about as many as are opened at once. A single file larger than that still starts over.
  - Takes in **48**: when the temporary disk can't hold all the episodes of a re-encode or merge, make and send a few at a time.
  - A container that was only half sent shows and plays, marked as unfinished, and `skip` doesn't take it for complete. Still open: where the mark is kept, as other devices have to see it.
  - `replace` deletes the old container only once every new part has arrived.
- **13 · An index for old containers.** Those without one inside take minutes to be listed the first time.
- **30 · Say how a move will go.** Tell before it starts whether Google can copy directly between the two accounts, instead of finding out by trying.
- **45 · The trash in the CLI.** List, restore, delete and empty, as the window of `o` does.
- **94 · Second copy by itself.** Send what is new in the backup to the second place after each upload.
- **118 · `upgrade` for other uploads.** Only merges take the place of the old versions of their episodes. A better release that is sent as it is (`s`) still goes in beside the old one, or in place of the whole container.
- **99 · Choose a release when sending or downloading.** `s` and `d` on a folder with several releases of each season take them all. The list that **Compare sources** has could ask which.
- **95 · Mark damaged containers in the lists.** A container that a check found cut or damaged shows it only in the **2nd copy** section and in `anicli backup`, not in `6 Remote`.
- **147 · `[Deband]` on what is already there.** Only what is downloaded, sent or merged from now on gets the note. The backup's files tell which releases they are, so their folders could get it too, with a rename inside the container.
- **97 · A move keeps what was checked.** After a move, the container counts as never checked at its new place.
- **136 · Releases of several seasons in the backup.** A release that has its seasons in folders inside its own (`Dr. Stone (Seasons 1-2)/Dr. Stone S1`) isn't recognised: the backup window shows it with `?`, and a merge doesn't take the place of its episodes.
- **83 · Languages in the backup window.** The start of an episode that Upgrades reads also tells its audio and subtitle languages, so `D` could list the seasons without Portuguese subtitles.
- **81 · "Mine is fine" in Upgrades.** A key to stop listing a season.

- **112 · Choose the format of the OST in the window.** The windows say in what format the OST comes, but only `9 Settings` and `--ost-format` change it.
- **125 · Two versions in one container.** **Repeated** compares containers with each other, so an episode that one of them has twice isn't listed there. It could show them, and take the worse ones out without merging again.
- **127 · The space in a merge's `--dry-run`.** It counts every episode, also those that the container has already, and may say that a merge doesn't fit when nothing would be merged. The merge itself counts right.
- **128 · What the old version has and the new one doesn't.** When an old copy is deleted after a merge, or takes second place in `D`, nobody compares the tracks: a dub or subtitles that only it has would go unnoticed. The window that deletes could say so.
- **129 · Know on every device what a merge replaced.** It is kept only where the merge ran, so another device may still warn that an old copy has an episode that is nowhere else. The sync could take it along.
- **115 · Take out of a container what it has twice.** Those sent before a format was chosen for the OST have albums as FLAC and as MP3, or two MP3 versions, some of them over a GB of it. The contents of a container could mark what isn't needed, to delete it from there.

## Restores and queue

- **33 · Continue a file from the middle.** A restore that is repeated skips the files that are whole, but starts the unfinished one over.
- **79 · Find a container by its bare name sooner.** `restore Show.tar.enc` starts an `rclone` for each place it looks in; through the shared one it would take about 2.3 s less.
- **80 · Many small loose files at a time.** Files in a plain folder of a remote are asked for one by one; those of a container already come eight at a time. Not measured yet.
- **17 · Add to the queue from the CLI.** `download` and `stream` run at once; an option would leave them in the saved queue.
- **18 · Show how much was done.** When aniCLI offers to resume the queue, tell how far each transfer was.
- **92 · Keep the phone awake.** Hold Termux's `termux-wake-lock` while something is transferred.
- **131 · Transfer loose files of a remote.** What is on a remote without being in a `.tar.enc` can be watched, inspected, compared and merged, but not downloaded, sent or added to the selection.

## Playing and torrents

- **20 · Resume in the middle of an episode.** `P` opens the episode at its beginning. mpv's `--start` would apply to every item of the playlist, so it needs another way.
- **146 · Deband by itself in mpv.** `P` could start mpv with the filter on for what is in a folder with `[Deband]`, or for a torrent that SeaDex says needs it, instead of leaving it to the `b` key.
- **23 · Data-saving mode for torrents.** Download only a little ahead of what plays, for mobile data. `HeadersOnly`, made for comparing, is most of it.
- **96 · Ask other peers sooner.** When a peer falls silent while the player waits, ask the others after about 5 s.
- **39 · Delete watched episodes under WSL.** Do it as you go, even with room left, because the file that holds Linux's disk never shrinks.
- **41 · `player_first` between two aniCLIs.** Transfers only slow down for what plays in the same aniCLI.
- **66 · Playlists for mpvEx.** The library's folders as playlists, without `P`. An earlier attempt at supporting mpvEx was thrown away, so ask before building this.

## Merging and comparing

- **144 · SeaDex's notes and pictures.** Each entry says why a release was chosen and links pictures that compare them. A key on a release in Compare sources could show the text and open the pictures.
- **145 · A season whose name is that of another.** The catalog has one number per anime, and for some it is that of the second season (`Gochuumon wa Usagi desu ka??`). Compare sources now tells them apart by the year, or shows both; the backup window and Upgrades still take a folder with the plain name for that season.
- **148 · `compare --json` with a search.** The list of what was found is printed before the JSON, which a script can't read. Tiny.
- **158 · Damaged seeders outside merges.** Since 157 merges only use what was checked. Inspecting, Compare sources and playing still take what comes at once, so with a damaged copy in the swarm they may show a track twice or none, or play a broken moment. Waiting for whole pieces costs up to some 30 MiB more per source when they have 16 MiB. Cheaper: wait only in torrents where a piece already failed its check, or check in the background and read again if it did.
- **162 · Merge a damaged episode again.** The check names damaged episodes, but merging them again starts from nothing: find the releases, open Compare sources, pick. A key on such an episode in `D` could open the comparison of its anime with only those episodes chosen, and the new file would take the place of the old one.
- **164 · The same subtitles from two sources.** A merge that keeps the subtitles of both sources often gets the same ones twice, under two names (`English [Full]` and `Full Subtitles / English`). The check could compare them and leave one out.
- **166 · The same episode with other audio.** A merge that is there already under the release's own audio name counts as done, even if other tracks are chosen now, and only `--force` or `replace` does it again. The check could compare the tracks and say what would change.
- **167 · The names of earlier merges on the device.** `N` puts them right in a container (165). Folders in `7 Local` and downloads that a player's folder has keep the old ones. There, renaming can't be undone with a key, so it would need a list of what was renamed.
- **168 · Merges without a tag, or with another.** `N` only knows merged files by `mux_tag`, and `--tag` is only in the command line. The file could say that aniCLI merged it (a tag in the Matroska header, written from now on), so that any merge is known, whatever its name.
- **25 · Check the sync of merged files.** Measure how far apart the tracks of a file are, or those of two releases, without merging.
- **27 · Loose episodes as one source.** Take the twelve torrents of a weekly release as one source, to compare, download or merge.
- **28 · Remember comparisons.** Keep what was read of each source, so that opening `F` again is instant.
- **100 · Show the matches of a merge sooner.** The check measures the sync of every episode before it shows any, which takes minutes for a long season in the cloud.
- **120 · An OVA of another length.** Compare sources takes an OVA in a torrent of its own for another edition when it is much shorter or longer than the episodes, and doesn't suggest it. Marking it with `v` works.
- **135 · Video of only one season of a release.** In Compare sources, when the best video is of the second season and the first is only in releases of both, the suggested merge has just the second. It could take the first from one of those, without its second.
- **98 · A single long episode.** When the only source is one loose episode of double length, the other releases still look like another edition.

## Awaited releases

- **56 · Offer the container that is there.** When a BD that was awaited is sent, suggest the anime's existing container.
- **57 · Await from the backup window.** A key in `D` that puts an older missing anime on the list of awaited releases.
- **58 · Refused suggestions.** A list of them, to bring one back. Today it has to be added by name.

## Covers

- **44 · Each season's cover with `v`.** Getting only the covers gives the anime's, and not one to each season.
- **59 · Look again for album covers.** By itself, now and then, for albums that got the anime's cover because none of their own was found.
- **60 · The front of a booklet scan.** Take the front half of a double page when an album has only scans.
- **62 · `v` on a season's folder.** In `7 Local`, it finds no cover for a folder called `Season 1`.
- **65 · The folder's own cover.** Use its `cover.jpg` when the device has no catalog yet.
- **69 · Wide album pictures for players.** They get the store's square one instead. Tiny: 3 of 95 pictures looked at.

## Interface

- **93 · Genre filter in the MAL tab.** The one the catalog has.
- **101 · The commands with one tap.** Touch reaches the keys of a tab through `? Help` and then `Ctrl+P Commands`; the footer could have the commands themselves.
- **102 · Edges that only name what works.** With the root of the layout in focus, or a container filtered down to nothing, the edge of the window still names keys that do nothing there. Tiny.
- **76 · Source in the heading of the selection.** Show `[Rem]` and the like once per folder instead of in each row. Tiny.
- **6 · From AniGUI.** Favorites, shuffle, skip the opening, a CBZ reader and the Discord status. Each is an idea of its own.
- **132 · Shortened names that keep the episode.** On a narrow screen, an episode with a subtitle file next to it is shown as `…FLAC].mkv` and `…FLAC].srt`: told apart from each other, but without saying which episode it is.
- **161 · Look for damage from the Local tab.** `anicli backup check` takes videos and folders of the device, but in the interface `C` is only for containers. A key in `7 Local` could look through what is marked, for example before it is uploaded.
- **163 · A page is a page.** `PgDn` moves a window by 8 lines. On a low screen, where a confirmation shows two or three lines above its buttons, it jumps over what was in between. Tiny.

## Tests

- **137 · Check every push on GitHub.** Tests only run when somebody runs them, and nothing proves that containers of earlier versions still open.
  - On each push: `go vet`, all the tests with `-race`, the fuzz tests for 30 seconds each, and builds for Android, Linux, Windows and macOS. Once a week: longer fuzzing and `govulncheck`. No releases.
  - Small containers made with the code of each stage of the format, and one made with plain `tar` and `openssl`, which every later version has to read.
  - Fuzz tests for what reads bytes from outside: targets, containers and the SMB server.
  - A missing `ffmpeg` or `rclone` skips a test on a device, and fails it on GitHub. A test that fails is run once more: if it passes then, so does the push, but the test is named.
  - `/next` looks at the last run before it starts on an idea, and a failure is fixed first.
  - Work goes on in `main`, brought up to date once: GitHub runs weekly checks only from there.
  - Two bugs to fix along the way: `upload --stage-first` is accepted and does nothing (with a test that finds such options), and the target `/#x` is lost when a list is read back.
  - Still open: how long it takes there, and which tests are unreliable. The first run tells.

## Set aside

- **5 · Follow a Nyaa or AnimeTosho search.** Few anime of the catalog are airing, and it was declined.
- **63 · Covers in `.m4a`, `.ogg`, `.opus` and `.wav` while they play.** No songs in these formats were found.
- **68 · An album's own cover in the search.** The search never lists albums, only anime.
- **139 · A new container format, in slices encrypted with age.** 138 gives most of what it does for uploads without a second format to keep for good, and `openssl` goes on being enough for recovery. What is given up: restores that notice damage, which only `backup check` does, and a password that is harder to guess.
- **140 · rclone built into aniCLI.** It would save about 0.3 s per jump (estimated), as one `rclone` is already shared, and make the program 23 MB larger.
- **141 · One description of a file for transfers and for playing.** It rewrites downloads, uploads and restores, which work, and shows nothing new. What would be noticed of it is 131.
- **142 · A state of its own for each tab and window.** It touches the whole interface and shows nothing new.

## Done

What each one does is in the [guide](guide.md), and how it was made in `git log`.

- **1** a sound when a transfer ends or fails
- **2** transfers slow down while something plays
- **4** delete in the Remote and Local tabs
- **7** filters and synopsis in the catalog
- **8** seasons kept in two releases, in the backup window
- **9** Upgrades: backups clearly worse than the best release
- **10** move an anime between remotes
- **11** redo one episode of a container with other tracks: merge it, and it takes the place of the old one (see 117)
- **12** join the parts of a container
- **14** each season's own cover in its folder
- **15** what an upload would do, before it starts
- **16** re-encodes and merges stop when they won't fit
- **21** mark an episode as watched by hand
- **22** watch progress in the sync
- **24** torrents of saved lists in the library
- **26** merge a different cut part by part
- **29** faster restores
- **31** containers open sooner
- **32** small files of a container, eight at a time
- **34** check that a transfer fits before it starts
- **35** restore or delete a single container of the trash
- **36** check the disk while a torrent plays
- **38** play torrents larger than the free disk
- **40** faster jumps in torrents
- **42** neighbouring files of a container in one request
- **43** check the MD5 of every upload
- **46** automatic sync
- **47** names break between words
- **50** read a whole container and tell whether it is damaged
- **51** call the peers of a torrent again
- **52** notice dead torrent connections
- **53** second copy of the backup
- **54** suggestions of what to await
- **55** tell when a better release than the backup's comes out
- **61** albums show their own cover
- **64** look for an album's cover as its folder is opened in the library
- **67** the same for `P` and its queue
- **70** no repeated name under the row in focus
- **71** shortened names that can be told apart
- **72** the same in `P` and in the selection
- **73** no folder line while filtering a container
- **74** the folder under each name of the selection
- **75** the folder once, above its files
- **77** an upload or merge that would make a new container offers the one that has the anime under another name
- **82** Upgrades reads an episode where names don't tell
- **84** make a Google Drive remote from aniCLI
- **85** take the client from `client_secret.json`
- **86** choose remotes from a list
- **87** take the OST along in a merge
- **88** move, rename and delete files and folders inside a container, without sending it again
- **89** taps in every window
- **90** every key of a window by touch, with `? More`
- **91** Compare sources: long episodes, names with hyphens, and choosing among the releases of a folder
- **101** a film and a series of one title, told apart by the files
- **103** Compare sources: the list of releases opens with none marked
- **104** match the files of a merge by hand
- **105** Compare sources: episodes and specials of different sources go into one merge
- **106** a frame more or less isn't a different cut: the audio stays as it is
- **107** a merge isn't taken for a player: transfers no longer go slowly for it, and it goes slowly for players
- **108** the OST of an anime with many albums: aniCLI waits for the cloud, which lists 60 folders a minute, and no longer keeps a list of OSTs that is missing most of them
- **109** choose the format of an OST: of the songs that the cloud has as FLAC and as MP3, only one comes
- **110** the list of an OST is kept: the next check of a merge or upload doesn't ask the cloud for all its folders again
- **111** of two MP3 versions of an album only the better one comes, once a format is chosen for the OST
- **116** two MP3 versions with nothing in common in their names are told to be the same by the FLACs of the album
- **117** a merge that is sent to a container that is there takes the place of the old versions of its episodes, and of nothing else; it can be undone
- **119** Compare sources: the video of a merge comes from two torrents, one with the episodes and one with the OVA, and an OVA goes with the one that another release calls `10.5`
- **122** what is marked of several anime goes to one container for each, with its seasons and episodes together; the same for lists, where "replace" kept only the last season and "skip" left it out
- **124** a merge takes the place of the old episodes also when a release is named with dots (`Elfen.Lied.S01E05…`) or is made from a copy on another remote, and Upgrades no longer lists what was upgraded that way
- **126** a merge says which other containers still have the old version, and `Enter` on it offers to delete those that have nothing else; `anicli remote delete`
- **130** Compare sources: open a release to see its files, and inspect one before choosing it
- **133** Compare sources and `mux`: a release that doesn't say which season it is (`Dr. STONE - Stone Wars`) is told by the other sources, and the video of a merge comes from a torrent for each season
- **134** Compare sources: the search asks for the seasons that the item has, and puts those of other seasons last
- **143** what SeaDex recommends comes first in Compare sources, counts in Awaited releases and is the suggested picture of a merge, with its tags; a release that needs deband gets `[Deband]` on its folder
- **149** a merge's check waits for a slow torrent as long as something comes, says why an episode couldn't be read, and `r` reads only those again; meanwhile torrents bring only what is read
- **123** a container is called after its anime, also when what is sent is a season, a release or loose episodes, or when the release has another title; those with the old names are still found
- **150** the box of the container shows the name that it gets by itself, in the upload and merge windows
- **151** merges of releases named with dots get names like the others (`[Me] Dr. Stone - S01E01 (1080p …)`)
- **154** renaming never replaces what is there, on a remote or on the disk, and tells how to put one container into another
- **157** a merge doesn't take what a damaged copy in a torrent sends: tracks no longer go missing at the check (`has no audio track`, for a file that has one), nor does wrong data get into the merged file
- **160** the check of a merge keeps its `⚠` for what may be wrong: a dub that nobody has is one grey line above the list, and a merged file that would go without the original audio says so
- **159** the check of what is stored also names the episodes that were damaged before they were sent, such as those merged from torrents before 157, with the time and the track; `anicli backup check` takes videos and folders of the device too
- **152** the name of a merged file, and of its folder, says the audio that it has: `FLACx2` becomes `FLAC` with one of the two, and a dub in AAC adds `AAC`
- **153** `→` puts the automatic name of the container into its box, to change a part of it, in the upload and merge windows
- **165** `N` in the contents of a container, or `anicli remote edit --fix-names`, gives what earlier versions merged the names that merges get today, in one change that can be undone; a merge finds what was renamed in a container, and so does the backup when it looks for copies

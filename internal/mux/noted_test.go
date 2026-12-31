package mux

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/crypto"
	"anicli-tui/internal/nyaa"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/player"
	"anicli-tui/internal/seadex"
	"anicli-tui/internal/seadex/seadextest"
	"anicli-tui/internal/transfer"
)

const debandHash = "00000000000000000000000000000000000000aa"

// notedPlan merges two episodes of a release that SeaDex says to deband, and a
// film of another that it doesn't.
func notedPlan(t *testing.T) *Plan {
	t.Helper()
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	seadextest.Serve(t, seadex.Entry{AniList: 1, Releases: []seadex.Release{{Group: "OZR", Best: true, Hash: debandHash, Tags: []string{"Deband Recommended"}}}})
	const release = "Show S01 (BD 1080p) [OZR]"
	var files []*file
	for _, name := range []string{"[OZR] Show - 01 [ABCDEF12].mkv", "[OZR] Show - 02 [ABCDEF13].mkv"} {
		files = append(files, &file{item: player.Item{Name: name, Path: release + "/" + name, Release: release, Hash: debandHash, Source: player.SourceTorrent}})
	}
	files = append(files, &file{item: player.Item{Name: "[B] Other (BD).mkv", Path: "[B] Other (BD).mkv", Release: "[B] Other (BD).mkv", Hash: strings.Repeat("0", 40), Source: player.SourceTorrent}})
	p := &Plan{opts: Options{Tag: "Me"}}
	p.askSeaDex(t.Context(), files)
	p.place(files, paths.ParseTarget("nyaa:1"))
	for _, f := range files {
		p.Jobs = append(p.Jobs, &Job{pair: pair{video: f}, tracks: []foundTrack{{kind: transfer.MuxAudio, lang: "jpn"}, {kind: transfer.MuxAudio, lang: "por"}}})
	}
	p.rename()
	if len(p.Warnings) > 0 {
		t.Fatalf("%q", p.Warnings)
	}
	return p
}

const (
	noted = "Show S01/Show S01 (BD 1080p) [Dual-Audio] [Me] [Deband]/"
	bare  = "Show S01/Show S01 (BD 1080p) [Dual-Audio] [Me]/"
	ep1   = "[Me] Show - 01 [Dual-Audio] [CRC32].mkv"
	ep2   = "[Me] Show - 02 [Dual-Audio] [CRC32].mkv"
)

func relsOf(p *Plan) (out []string) {
	for _, j := range p.Jobs {
		out = append(out, j.Rel)
	}
	return out
}

func TestMergeOfAReleaseToDeband(t *testing.T) {
	p := notedPlan(t)
	if got := relsOf(p); got[0] != noted+ep1 || got[1] != noted+ep2 || strings.Contains(got[2], "Deband") {
		t.Fatalf("%q", got)
	}
	if p.Jobs[0].former[0] != bare+ep1 || len(p.Jobs[2].names()) != 1 {
		t.Errorf("without the note: %q, %q", p.Jobs[0].former[0], p.Jobs[2].names())
	}

	// Without an answer there is no note, and a warning.
	t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
	seadextest.Serve(t).Fail(true)
	other := &Plan{}
	other.askSeaDex(t.Context(), []*file{p.Jobs[0].pair.video})
	if len(other.Warnings) != 1 || len(other.deband) != 0 {
		t.Errorf("warnings %q, %v", other.Warnings, other.deband)
	}
}

// Merges made before the note existed are found, and the rest goes to them.
func TestMergeGoesOnWhereItWas(t *testing.T) {
	sealed := func(rel string) string { return strings.Replace(rel, crcMark, "[12345678]", 1) }
	for name, c := range map[string]struct{ there, want, earlier string }{
		"nothing is there": {"Show S01/x.mkv", noted, ""},
		"without the note": {sealed(bare + ep1), bare, sealed(bare + ep1)},
		"with the note":    {sealed(noted + ep1), noted, sealed(noted + ep1)},
	} {
		// In a container.
		p := notedPlan(t)
		idx := &archive.ArchiveIndex{Entries: []crypto.TarEntryMeta{{Path: c.there, Size: 5}}}
		if got := p.Jobs[0].UploadedAs(idx); got != c.earlier {
			t.Errorf("%s: uploaded as %q, want %q", name, got, c.earlier)
		}
		if got := p.Jobs[1].UploadedAs(idx); got != "" {
			t.Errorf("%s: the second was uploaded as %q", name, got)
		}
		p.settle(func(rel string) bool {
			return slices.ContainsFunc(idx.Entries, func(e crypto.TarEntryMeta) bool { return isResult(e.Path, rel) })
		})
		if got := relsOf(p); got[0] != c.want+ep1 || got[1] != c.want+ep2 {
			t.Errorf("%s: goes to %q, want %q", name, got, c.want)
		}
		if got := p.Jobs[0].UploadedAs(idx); got != c.earlier {
			t.Errorf("%s: then uploaded as %q, want %q", name, got, c.earlier)
		}

		// In a folder.
		p = notedPlan(t)
		dir := t.TempDir()
		at := paths.LocalPath(dir, c.there)
		if err := os.MkdirAll(filepath.Dir(at), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(at, []byte("12345"), 0o644); err != nil {
			t.Fatal(err)
		}
		p.Jobs[0].pair.video.item.Size = 99
		want := ""
		if c.earlier != "" {
			want = paths.LocalPath(dir, c.earlier)
		}
		if _, earlier := p.Jobs[0].destination(dir); earlier != want {
			t.Errorf("%s: found %q, want %q", name, earlier, want)
		}
	}
}

func TestReleaseGroupOfANotedFolder(t *testing.T) {
	for name, want := range map[string]string{
		"[uba] Love, Chunibyo S2 (BD 1080p) [Deband]": "uba",
		"Show S01 (BD 1080p) [OZR] [Deband]":          "OZR",
		"Show.S01.1080p.BluRay.x264-Grp [Deband]":     "Grp",
	} {
		if got := ReleaseGroup(name); got != want {
			t.Errorf("%q is by %q, want %q", name, got, want)
		}
	}
	if got := mergedName("[OZR] Show S01 (BD 1080p) [Deband]", "Me", 2, true); got != "[Me] Show S01 (BD 1080p) [Dual-Audio] [Deband]" {
		t.Errorf("a folder that has the note becomes %q", got)
	}
}

// seeded has a folder be shared by a peer on this device, and gives its torrent
// and how to reach it.
func seeded(t *testing.T, folder string) (file, hash string, reach player.ResolveOptions) {
	t.Helper()
	info := metainfo.Info{PieceLength: 256 << 10}
	if err := info.BuildFromFilePath(folder); err != nil {
		t.Fatal(err)
	}
	raw, err := bencode.Marshal(info)
	if err != nil {
		t.Fatal(err)
	}
	mi := metainfo.MetaInfo{InfoBytes: raw}
	var buf strings.Builder
	if err := mi.Write(&buf); err != nil {
		t.Fatal(err)
	}
	file, hash = write(t, filepath.Join(t.TempDir(), "release.torrent"), buf.String()), mi.HashInfoBytes().HexString()
	base := t.TempDir()
	at := filepath.Join(base, hash, filepath.Base(folder))
	if err := os.MkdirAll(at, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.CopyFS(at, os.DirFS(folder)); err != nil {
		t.Fatal(err)
	}
	seeder, err := nyaa.NewSession(base, nyaa.SessionOptions{SeedRatio: -1, DisableTrackers: true, DisableDHT: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { seeder.Close(false) })
	st, err := seeder.Client.AddTorrent(&mi)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.VerifyDataContext(t.Context()); err != nil {
		t.Fatal(err)
	}
	return file, hash, player.ResolveOptions{TempDir: t.TempDir(), TorrentPeers: seeder.PeerInfo(), DisableTorrentNet: true}
}

// A whole merge with the picture of a torrent: SeaDex is asked, and what was
// merged before it was goes on in its folder.
func TestMergeWithATorrentToDeband(t *testing.T) {
	const release, before, after = "[OZR] Show S01 (BD 1080p)", "Show S01/[Me] Show S01 (BD 1080p)", "Show S01/[Me] Show S01 (BD 1080p) [Deband]"
	dir := t.TempDir()
	for _, ep := range []string{"01", "02"} {
		makeVideo(t, filepath.Join(dir, release, "[OZR] Show - "+ep+" (BD 1080p).mkv"), "4"+ep, "jpn")
		write(t, filepath.Join(dir, "subs", "ep"+ep+".por.srt"), strings.ReplaceAll(srt, "%", ep))
	}
	file, hash, reach := seeded(t, filepath.Join(dir, release))
	known := seadex.Entry{AniList: 1, Releases: []seadex.Release{{Group: "OZR", Hash: hash, Tags: []string{"Deband Required"}}}}
	plan := func(entries ...seadex.Entry) *Plan {
		t.Helper()
		t.Setenv("ANICLI_CACHE_DIR", t.TempDir())
		seadextest.Serve(t, entries...)
		p := prepared(t, t.Context(), Options{Video: []string{"nyaa:" + file}, Subs: TrackSource{Targets: []string{filepath.Join(dir, "subs")}}, Tag: "Me", Resolve: reach})
		if len(p.Jobs) != 2 {
			t.Fatalf("%+v", p.Pairs())
		}
		return p
	}
	save := func(to string, skipped int, want string, p *Plan) {
		t.Helper()
		res, err := p.Download(t.Context(), DownloadOptions{DestDir: to})
		p.Close()
		if err != nil || len(res.Failed) > 0 || len(res.Skipped) != skipped {
			t.Fatalf("%+v, %v", res, err)
		}
		found, _ := filepath.Glob(filepath.Join(to, "Show S01", "*", "*.mkv"))
		for _, f := range found {
			if got, _ := filepath.Rel(to, filepath.Dir(f)); filepath.ToSlash(got) != want {
				t.Errorf("merged into %q, want %q", got, want)
			}
		}
		if len(found) != 2 {
			t.Errorf("%q", found)
		}
	}
	save(t.TempDir(), 0, after, plan(known))
	to := t.TempDir()
	save(to, 0, before, plan())
	last, _ := filepath.Glob(filepath.Join(to, "Show S01", "*", "* - 02*"))
	if len(last) != 1 {
		t.Fatalf("%q", last)
	}
	if err := os.Remove(last[0]); err != nil { // in this test's own folder
		t.Fatal(err)
	}
	save(to, 1, before, plan(known))

	rclone, err := exec.LookPath("rclone")
	if err != nil {
		t.Skip("rclone not found")
	}
	remote := t.TempDir()
	send := func(p *Plan, only int) transfer.StreamResult {
		t.Helper()
		if only > 0 {
			p.Jobs = p.Jobs[:only]
		}
		res, err := p.Stream(t.Context(), StreamOptions{StreamOptions: transfer.StreamOptions{RemoteDir: remote, Password: "pw", RcloneBin: rclone}})
		p.Close()
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	first := send(plan(), 1)
	send(plan(known), 0)
	idx, err := archive.Peek(t.Context(), first.RemoteTarget, archive.PeekOptions{Password: "pw", RcloneBin: rclone})
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range idx.Entries {
		if player.IsVideo(e.Path) {
			if n++; filepath.ToSlash(filepath.Dir(e.Path)) != before {
				t.Errorf("sent as %q", e.Path)
			}
		}
	}
	if n != 2 {
		t.Errorf("%d videos in the container", n)
	}
}

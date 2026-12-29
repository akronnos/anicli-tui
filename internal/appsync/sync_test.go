package appsync_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"anicli-tui/internal/appsync"
	"anicli-tui/internal/auth"
	"anicli-tui/internal/config"
	"anicli-tui/internal/crypto"
	"anicli-tui/internal/lists"
	"anicli-tui/internal/mal"
)

func useDeviceDirs(t *testing.T, root string) {
	t.Helper()
	t.Setenv("ANICLI_CONFIG_DIR", filepath.Join(root, "config"))
	t.Setenv("ANICLI_DATA_DIR", filepath.Join(root, "data"))
	t.Setenv("ANICLI_CACHE_DIR", filepath.Join(root, "cache"))
}

func TestResolveSyncTarget(t *testing.T) {
	s := config.DefaultSettings()
	s.DefaultRemote = "gdrive:Animes"

	target, dir, err := appsync.ResolveSyncTarget(s, "")
	if err != nil {
		t.Fatalf("ResolveSyncTarget auto: %v", err)
	}
	if target != "gdrive:Animes/.anicli/anicli-sync.tar.enc" || dir != "gdrive:Animes/.anicli" {
		t.Fatalf("got (%q, %q), want .anicli under DefaultRemote", target, dir)
	}

	s.SyncRemote = "gdrive:AnitsuSync"
	target, dir, err = appsync.ResolveSyncTarget(s, "")
	if err != nil {
		t.Fatalf("ResolveSyncTarget explicit: %v", err)
	}
	if target != "gdrive:AnitsuSync/anicli-sync.tar.enc" || dir != "gdrive:AnitsuSync" {
		t.Fatalf("got (%q, %q), want gdrive:AnitsuSync/anicli-sync.tar.enc", target, dir)
	}

	// Setting SyncRemote equal to DefaultRemote still isolates into .anicli/
	s.SyncRemote = "gdrive:Animes"
	target, dir, err = appsync.ResolveSyncTarget(s, "")
	if err != nil {
		t.Fatalf("ResolveSyncTarget same-as-default: %v", err)
	}
	if target != "gdrive:Animes/.anicli/anicli-sync.tar.enc" {
		t.Fatalf("expected nesting in .anicli when sync_remote == default_remote, got %q", target)
	}

	target, _, err = appsync.ResolveSyncTarget(config.DefaultSettings(), ":local:/tmp/sync/custom.tar.enc")
	if err != nil || target != ":local:/tmp/sync/custom.tar.enc" {
		t.Fatalf("explicit archive target failed: (%q, %v)", target, err)
	}

	if _, _, err := appsync.ResolveSyncTarget(config.DefaultSettings(), ""); err == nil {
		t.Fatal("expected error when neither sync_remote nor default_remote is configured")
	}
}

func TestEncodeDecodeBundleEncryptionAndWrongPassword(t *testing.T) {
	p := appsync.ToPortableSettings(config.Settings{
		DefaultRemote:   "gdrive:Animes",
		DefaultPassword: "vault-password",
		IncludeOST:      true,
		MALClientSecret: "super-secret-oauth",
	})
	b := appsync.Bundle{
		Meta: appsync.BundleMeta{
			Version:   1,
			UpdatedAt: time.Now().UTC().Truncate(time.Second),
			Host:      "pc-alpha",
		},
		Settings: &p,
		Lists: map[string][]byte{
			"lists/to_watch.txt": []byte("Animes/Letra R/Re-Zero\n"),
		},
		Sessions: map[string][]byte{
			"sessions/session.json": []byte("{\"access_token\":\"tok-123\"}\n"),
		},
	}

	cipher, err := appsync.EncodeBundle(b, "sync-secret-pass")
	if err != nil {
		t.Fatalf("EncodeBundle failed: %v", err)
	}
	if !crypto.VerifyMagic(cipher) {
		t.Fatalf("expected OpenSSL Salted__ header on encrypted sync payload")
	}
	for _, secret := range [][]byte{
		[]byte("vault-password"),
		[]byte("super-secret-oauth"),
		[]byte("tok-123"),
		[]byte("to_watch.txt"),
		[]byte("Re-Zero"),
	} {
		if bytes.Contains(cipher, secret) {
			t.Fatalf("encrypted sync payload leaked plaintext %q", secret)
		}
	}

	if _, err := appsync.DecodeBundle(cipher, "wrong-password"); !errors.Is(err, crypto.ErrInvalidPadding) {
		t.Fatalf("expected ErrInvalidPadding on wrong password, got %v", err)
	}

	dec, err := appsync.DecodeBundle(cipher, "sync-secret-pass")
	if err != nil {
		t.Fatalf("DecodeBundle failed: %v", err)
	}
	if dec.Meta.Host != "pc-alpha" || dec.Settings == nil || !dec.Settings.IncludeOST || dec.Settings.MALClientSecret != "super-secret-oauth" {
		t.Fatalf("decoded bundle mismatch: %+v", dec)
	}
	if got := string(dec.Lists["lists/to_watch.txt"]); got != "Animes/Letra R/Re-Zero\n" {
		t.Fatalf("decoded list = %q", got)
	}
	if got := string(dec.Sessions["sessions/session.json"]); !strings.Contains(got, "tok-123") {
		t.Fatalf("decoded session = %q", got)
	}
}

func TestTwoDeviceSyncWorkflowViaRcloneLocal(t *testing.T) {
	rcloneBin, err := exec.LookPath("rclone")
	if err != nil {
		t.Skip("rclone not installed")
	}

	remoteRoot := t.TempDir()
	remoteSpec := ":local:" + remoteRoot
	devA := t.TempDir()
	devB := t.TempDir()

	const syncPass = "shared-sync-pass-2026"

	// 1. Device A creates settings, lists, Anitsu session, MAL token, and pushes via rclone.
	useDeviceDirs(t, devA)
	sA := config.DefaultSettings()
	sA.DownloadDir = filepath.Join(devA, "AnimesLocal")
	sA.TempDir = filepath.Join(devA, "TempWork")
	sA.FFmpegBin = "/usr/local/bin/ffmpeg-custom"
	sA.RcloneBin = rcloneBin
	sA.DefaultRemote = remoteSpec
	sA.DefaultPassword = syncPass
	sA.IncludeOST = true
	sA.FFmpegCRF = 20
	sA.FFmpegSkipCodecs = []string{"av1", "av2"}
	sA.MALClientID = "mal-client-id"
	sA.MALClientSecret = "mal-client-secret"
	sA.GoogleClientID, sA.GoogleClientSecret = "google-id", "google-secret"
	if err := config.Save(sA); err != nil {
		t.Fatal(err)
	}
	if _, err := lists.Save("watchlist", []string{"Animes/Letra R/Re-Zero", "Animes/Letra F/Frieren"}); err != nil {
		t.Fatal(err)
	}
	if _, err := lists.Save("temp_remove", []string{"Animes/Letra B/Bleach"}); err != nil {
		t.Fatal(err)
	}
	if err := auth.SaveSession(auth.Session{"access_token": "anitsu-a", "expires_at": int64(2000)}); err != nil {
		t.Fatal(err)
	}
	if err := mal.SaveToken(mal.Token{AccessToken: "mal-a", ExpiresAt: 3000, Username: "akron"}); err != nil {
		t.Fatal(err)
	}

	pushRep, err := appsync.Run(context.Background(), appsync.Options{
		Mode:            appsync.ModePush,
		Password:        syncPass,
		IncludeSettings: true,
		IncludeLists:    true,
		IncludeSessions: true,
	})
	if err != nil {
		t.Fatalf("Device A push failed: %v", err)
	}
	if !pushRep.Pushed || pushRep.RemoteTarget != remoteSpec+"/.anicli/anicli-sync.tar.enc" {
		t.Fatalf("unexpected push report: %+v", pushRep)
	}
	rawArchive, err := os.ReadFile(filepath.Join(remoteRoot, ".anicli", "anicli-sync.tar.enc"))
	if err != nil || !crypto.VerifyMagic(rawArchive) {
		t.Fatalf("expected encrypted .tar.enc at .anicli/ on remote: err=%v len=%d", err, len(rawArchive))
	}

	// 2. Fresh Device B pulls using `--remote` override while keeping its own DownloadDir/FFmpegBin/TempDir.
	useDeviceDirs(t, devB)
	sB := config.DefaultSettings()
	sB.DownloadDir = filepath.Join(devB, "NVMeDownloads")
	sB.TempDir = filepath.Join(devB, "NVMeTmp")
	sB.FFmpegBin = "ffmpeg-b"
	sB.RcloneBin = rcloneBin
	if err := config.Save(sB); err != nil {
		t.Fatal(err)
	}

	pullRep, err := appsync.Run(context.Background(), appsync.Options{
		Mode:            appsync.ModePull,
		RemoteOverride:  remoteSpec,
		Password:        syncPass,
		IncludeSettings: true,
		IncludeLists:    true,
		IncludeSessions: true,
	})
	if err != nil {
		t.Fatalf("Device B fresh pull failed: %v", err)
	}
	if !pullRep.Pulled {
		t.Fatalf("expected Pulled=true on Device B: %+v", pullRep)
	}
	loadedB, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if loadedB.DownloadDir != filepath.Join(devB, "NVMeDownloads") ||
		loadedB.TempDir != filepath.Join(devB, "NVMeTmp") ||
		loadedB.FFmpegBin != "ffmpeg-b" {
		t.Fatalf("expected Device B machine-local paths preserved, got %+v", loadedB)
	}
	if !loadedB.IncludeOST || loadedB.FFmpegCRF != 20 || loadedB.MALClientSecret != "mal-client-secret" || loadedB.GoogleClientID != "google-id" || loadedB.GoogleClientSecret != "google-secret" {
		t.Fatalf("expected Device B portable settings + secrets synced, got %+v", loadedB)
	}
	if len(loadedB.FFmpegSkipCodecs) != 2 || loadedB.FFmpegSkipCodecs[0] != "AV1" || loadedB.FFmpegSkipCodecs[1] != "AV2" {
		t.Fatalf("expected FFmpegSkipCodecs synced, got %+v", loadedB.FFmpegSkipCodecs)
	}
	sessB, err := auth.LoadSession()
	if err != nil || sessB["access_token"] != "anitsu-a" {
		t.Fatalf("expected Anitsu session restored on Device B, got %+v (%v)", sessB, err)
	}
	malTokB, err := mal.LoadToken()
	if err != nil || malTokB.AccessToken != "mal-a" {
		t.Fatalf("expected MAL token restored on Device B, got %+v (%v)", malTokB, err)
	}

	// 3. Device B edits watchlist (+Dandadan), changes Threads=12, deletes temp_remove, and merges.
	if _, _, err := lists.Add("watchlist", []string{"Animes/Letra D/Dandadan"}); err != nil {
		t.Fatal(err)
	}
	if err := lists.Delete("temp_remove"); err != nil {
		t.Fatal(err)
	}
	loadedB.Threads = 12
	if err := config.Save(loadedB); err != nil {
		t.Fatal(err)
	}
	_, err = appsync.Run(context.Background(), appsync.Options{
		Mode:            appsync.ModeMerge,
		Password:        syncPass,
		IncludeSettings: true,
		IncludeLists:    true,
		IncludeSessions: true,
	})
	if err != nil {
		t.Fatalf("Device B merge failed: %v", err)
	}

	// 4. Simultaneously on Device A (before pulling B's updates):
	//    Device A adds another anime to watchlist (+Solo Leveling), changes Concurrency=6, refreshes session token!
	useDeviceDirs(t, devA)
	if _, _, err := lists.Add("watchlist", []string{"Animes/Letra S/Solo Leveling"}); err != nil {
		t.Fatal(err)
	}
	sA.Concurrency = 6
	if err := config.Save(sA); err != nil {
		t.Fatal(err)
	}
	if err := auth.SaveSession(auth.Session{"access_token": "anitsu-a-refreshed", "expires_at": int64(9999)}); err != nil {
		t.Fatal(err)
	}

	// Guard: plain Push without --force must refuse when remote drifted!
	if _, err := appsync.Run(context.Background(), appsync.Options{
		Mode:            appsync.ModePush,
		Password:        syncPass,
		IncludeSettings: true,
		IncludeLists:    true,
		IncludeSessions: true,
	}); err == nil {
		t.Fatal("expected non-force Push on drifted remote to be rejected")
	}

	// Now run 3-way Merge on Device A!
	mergeRepA, err := appsync.Run(context.Background(), appsync.Options{
		Mode:            appsync.ModeMerge,
		Password:        syncPass,
		IncludeSettings: true,
		IncludeLists:    true,
		IncludeSessions: true,
	})
	if err != nil {
		t.Fatalf("Device A 3-way merge failed: %v", err)
	}
	if !mergeRepA.Pulled || !mergeRepA.Pushed {
		t.Fatalf("expected bidirectional merge (Pulled & Pushed), got %+v", mergeRepA)
	}

	// Check Device A received B's Threads=12, deleted temp_remove, AND kept its Concurrency=6 + refreshed token!
	finalA, _ := config.Load()
	if finalA.Threads != 12 || finalA.Concurrency != 6 || finalA.DownloadDir != filepath.Join(devA, "AnimesLocal") {
		t.Fatalf("unexpected field-merged settings on Device A: %+v", finalA)
	}
	watchA, _ := lists.Load("watchlist")
	if len(watchA) != 4 {
		t.Fatalf("expected 4 union-merged anime entries on watchlist (Re-Zero, Frieren, Solo Leveling, Dandadan), got %+v", watchA)
	}
	if _, err := os.Stat(lists.ResolvePath("temp_remove")); !os.IsNotExist(err) {
		t.Fatalf("expected temp_remove deletion to propagate to Device A, stat err=%v", err)
	}

	// 5. Device B syncs once more and receives Solo Leveling, Concurrency=6, and refreshed session!
	useDeviceDirs(t, devB)
	if _, err := appsync.Run(context.Background(), appsync.Options{
		Mode:            appsync.ModeMerge,
		Password:        syncPass,
		IncludeSettings: true,
		IncludeLists:    true,
		IncludeSessions: true,
	}); err != nil {
		t.Fatalf("Device B follow-up merge failed: %v", err)
	}
	finalB, _ := config.Load()
	if finalB.Threads != 12 || finalB.Concurrency != 6 || finalB.DownloadDir != filepath.Join(devB, "NVMeDownloads") {
		t.Fatalf("unexpected final settings on Device B: %+v", finalB)
	}
	watchB, _ := lists.Load("watchlist")
	if len(watchB) != 4 {
		t.Fatalf("expected 4 items on Device B watchlist, got %+v", watchB)
	}
	sessFinalB, _ := auth.LoadSession()
	if sessFinalB["access_token"] != "anitsu-a-refreshed" {
		t.Fatalf("expected newer session token propagated to Device B, got %+v", sessFinalB)
	}
}

func TestConflictKeepBothCreatesCopyWithoutLosingEntries(t *testing.T) {
	remoteDir := t.TempDir()
	devA := t.TempDir()
	devB := t.TempDir()
	const pass = "keep-both-pass"

	useDeviceDirs(t, devA)
	sA := config.DefaultSettings()
	sA.SyncRemote = remoteDir
	_ = config.Save(sA)
	_, _ = lists.Save("favorites", []string{"Animes/Letra F/Frieren"})
	if _, err := appsync.Run(context.Background(), appsync.Options{
		Mode:            appsync.ModePush,
		Password:        pass,
		IncludeSettings: true,
		IncludeLists:    true,
	}); err != nil {
		t.Fatal(err)
	}

	useDeviceDirs(t, devB)
	sB := config.DefaultSettings()
	sB.SyncRemote = remoteDir
	_ = config.Save(sB)
	_, _ = lists.Save("favorites", []string{"Animes/Letra D/Dandadan"})
	rep, err := appsync.Run(context.Background(), appsync.Options{
		Mode:            appsync.ModeMerge,
		Conflict:        appsync.ConflictKeepBoth,
		Password:        pass,
		IncludeSettings: true,
		IncludeLists:    true,
	})
	if err != nil {
		t.Fatalf("keep-both merge failed: %v", err)
	}
	if rep.Conflicts == 0 {
		t.Fatalf("expected conflict recorded in report: %+v", rep)
	}
	saved, err := lists.ListSaved()
	if err != nil || len(saved) != 2 {
		t.Fatalf("expected 2 saved lists (original + conflict copy), got %+v (%v)", saved, err)
	}
}

// A merge against a target whose bundle went missing (deleted or moved on the
// remote) must not read it as "every item was deleted remotely": that wiped
// every unchanged local list and both saved sessions, then uploaded an empty
// bundle. The local data has to stay and be pushed back up.
func TestMergeWithMissingRemoteBundleKeepsAndRepushesLocalData(t *testing.T) {
	remoteDir := t.TempDir()
	useDeviceDirs(t, t.TempDir())
	const pass = "missing-bundle-pass"

	s := config.DefaultSettings()
	s.SyncRemote = remoteDir
	if err := config.Save(s); err != nil {
		t.Fatal(err)
	}
	if _, err := lists.Save("watchlist", []string{"Animes/Letra F/Frieren"}); err != nil {
		t.Fatal(err)
	}
	if err := auth.SaveSession(auth.Session{"access_token": "anitsu-tok", "expires_at": int64(4102444800)}); err != nil {
		t.Fatal(err)
	}
	if err := mal.SaveToken(mal.Token{AccessToken: "mal-tok", ExpiresAt: 4102444800, Username: "akron"}); err != nil {
		t.Fatal(err)
	}

	opts := appsync.DefaultOptions()
	opts.Password = pass
	first, err := appsync.Run(context.Background(), opts)
	if err != nil {
		t.Fatalf("first merge: %v", err)
	}
	if !first.Pushed {
		t.Fatalf("first merge did not create the remote bundle: %+v", first)
	}
	if err := os.Remove(first.RemoteTarget); err != nil {
		t.Fatalf("remove remote bundle: %v", err)
	}

	rep, err := appsync.Run(context.Background(), opts)
	if err != nil {
		t.Fatalf("merge after the remote bundle vanished: %v", err)
	}
	for _, it := range rep.Items {
		if it.Action == appsync.ActionDeleteLocal || it.Action == appsync.ActionDeleteRemote {
			t.Errorf("plan has %s for %s although only the remote bundle went missing", it.Action, it.Key)
		}
	}

	if _, err := os.Stat(filepath.Join(config.ListsDir(), "watchlist.txt")); err != nil {
		t.Errorf("local list deleted: %v", err)
	}
	if _, err := os.Stat(config.SessionPath()); err != nil {
		t.Errorf("Anitsu session deleted: %v", err)
	}
	if _, err := os.Stat(config.MALSessionPath()); err != nil {
		t.Errorf("MAL session deleted: %v", err)
	}

	raw, err := os.ReadFile(rep.RemoteTarget)
	if err != nil {
		t.Fatalf("remote bundle not re-created: %v", err)
	}
	b, err := appsync.DecodeBundle(raw, pass)
	if err != nil {
		t.Fatalf("decode re-created bundle: %v", err)
	}
	if _, ok := b.Lists["lists/watchlist.txt"]; !ok {
		t.Errorf("re-created bundle lacks the local list: %v", sortedKeys(b.Lists))
	}
	for _, k := range []string{"sessions/session.json", "sessions/mal_session.json"} {
		if _, ok := b.Sessions[k]; !ok {
			t.Errorf("re-created bundle lacks %s: %v", k, sortedKeys(b.Sessions))
		}
	}
}

func sortedKeys(m map[string][]byte) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func TestMuxPresetsAreSynced(t *testing.T) {
	saved := config.MuxPreset{Name: "mine", SameSource: true, Audio: config.MuxTracks{Langs: []string{"por"}, Keep: true, KeepLangs: []string{"jpn"}, Default: "jpn"}}
	p := appsync.ToPortableSettings(config.Settings{MuxPresets: []config.MuxPreset{saved}, MuxPreset: "mine", MuxTag: "[EU]"}.Clamped())
	enc, err := appsync.EncodeBundle(appsync.Bundle{Settings: &p}, "password")
	if err != nil {
		t.Fatal(err)
	}
	dec, err := appsync.DecodeBundle(enc, "password")
	if err != nil {
		t.Fatal(err)
	}
	got := appsync.ApplyPortableSettings(config.Settings{}, *dec.Settings)
	if len(got.MuxPresets) != 1 || got.MuxPresets[0].Name != "mine" || !got.MuxPresets[0].Equal(saved) || got.MuxPreset != "mine" || got.MuxTag != "EU" {
		t.Fatalf("on the other device: %+v, %q", got.MuxPresets, got.MuxPreset)
	}
	// Removing the last one there removes it here; a version that knows no
	// presets does not.
	if after := appsync.ApplyPortableSettings(got, appsync.ToPortableSettings(config.Settings{})); len(after.MuxPresets) != 0 || after.MuxPreset != "" {
		t.Errorf("after removing: %+v, %q", after.MuxPresets, after.MuxPreset)
	}
	if after := appsync.ApplyPortableSettings(got, appsync.PortableSettings{}); len(after.MuxPresets) != 1 || after.MuxPreset != "mine" {
		t.Errorf("after an older version synced: %+v, %q", after.MuxPresets, after.MuxPreset)
	}
}

// The library's port, password and switch belong to one device's network.
func TestLibrarySettingsStayOnTheDevice(t *testing.T) {
	raw, err := appsync.ToPortableSettings(config.Settings{LibraryEnabled: true, LibraryPort: 9999, LibraryPassword: "abcd-efgh"}.Clamped()).MarshalCanonical()
	if err != nil || strings.Contains(string(raw), "library") || strings.Contains(string(raw), "abcd-efgh") {
		t.Errorf("synced: %v\n%s", err, raw)
	}
	here := config.Settings{LibraryEnabled: true, LibraryPort: 9999, LibraryPassword: "abcd-efgh"}.Clamped()
	got := appsync.ApplyPortableSettings(here, appsync.ToPortableSettings(config.DefaultSettings()))
	if !got.LibraryEnabled || got.LibraryPort != 9999 || got.LibraryPassword != "abcd-efgh" {
		t.Errorf("a sync changed them: %v %d %q", got.LibraryEnabled, got.LibraryPort, got.LibraryPassword)
	}
}

func TestTheFormatOfTheOSTIsSynced(t *testing.T) {
	flac := config.Settings{OSTFormat: config.OSTFLAC}
	if got := appsync.ApplyPortableSettings(config.Settings{}, appsync.ToPortableSettings(flac)); got.OSTFormat != config.OSTFLAC {
		t.Errorf("on the other device: %q", got.OSTFormat)
	}
	if got := appsync.ApplyPortableSettings(flac, appsync.ToPortableSettings(config.Settings{})); got.OSTFormat != "" {
		t.Errorf("back to all: %q", got.OSTFormat)
	}
	if got := appsync.ApplyPortableSettings(flac, appsync.PortableSettings{}); got.OSTFormat != config.OSTFLAC {
		t.Errorf("an older version made it %q", got.OSTFormat)
	}
}

func TestExtraRemotesAreSynced(t *testing.T) {
	p := appsync.ToPortableSettings(config.Settings{DefaultRemote: "gdrive:A", ExtraRemotes: []string{"g2:A"}}.Clamped())
	got := appsync.ApplyPortableSettings(config.Settings{DefaultRemote: "gdrive:A"}, p)
	if len(got.ExtraRemotes) != 1 || got.ExtraRemotes[0] != "g2:A" {
		t.Fatalf("on the other device: %q", got.ExtraRemotes)
	}
	p.ExtraRemotes = nil // from a version that knows a single remote
	if after := appsync.ApplyPortableSettings(got, p); len(after.ExtraRemotes) != 1 {
		t.Error("an older version took them away")
	}
	if after := appsync.ApplyPortableSettings(got, appsync.ToPortableSettings(config.Settings{DefaultRemote: "gdrive:A"})); len(after.ExtraRemotes) != 0 {
		t.Errorf("after removing: %q", after.ExtraRemotes)
	}
}

package nyaa

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/metainfo"

	"anicli-tui/internal/config"
)

// Torrent metadata fetched from peers (for a magnet, or when a site's
// .torrent link fails) is kept by infohash: in memory, and as a .torrent
// file in the cache dir. The download after a peek, a search fallback
// followed by the engine, or playback followed by a download then add the
// torrent at once instead of waiting on the swarm again (up to 45 s each).
// The infohash is the hash of the info dict, so a cached copy can't be
// wrong: it is checked again on every load.
const (
	swarmMetaMemMax   = 64
	swarmMetaDiskAge  = 30 * 24 * time.Hour
	swarmMetaDiskDir  = "torrents"
	swarmMetaMaxBytes = 16 << 20
)

var swarmMeta = struct {
	sync.Mutex
	byHash map[string][]byte
	order  []string
}{byHash: make(map[string][]byte)}

func swarmMetaDir() string {
	return filepath.Join(config.CacheDir(), swarmMetaDiskDir)
}

// rememberSwarmMeta keeps the metadata of t, which must have its info, and
// returns it as .torrent bytes.
func rememberSwarmMeta(t *torrent.Torrent) []byte {
	if t == nil || t.Info() == nil {
		return nil
	}
	mi := t.Metainfo()
	var buf bytes.Buffer
	if err := mi.Write(&buf); err != nil {
		return nil
	}
	raw := buf.Bytes()
	ih := strings.ToLower(t.InfoHash().HexString())

	swarmMeta.Lock()
	if _, ok := swarmMeta.byHash[ih]; !ok {
		swarmMeta.order = append(swarmMeta.order, ih)
		if len(swarmMeta.order) > swarmMetaMemMax {
			delete(swarmMeta.byHash, swarmMeta.order[0])
			swarmMeta.order = swarmMeta.order[1:]
		}
	}
	swarmMeta.byHash[ih] = raw
	swarmMeta.Unlock()

	dir := swarmMetaDir()
	if err := os.MkdirAll(dir, 0o755); err == nil {
		pruneSwarmMetaDir(dir, time.Now())
		if tmp, terr := os.CreateTemp(dir, ih+".*.tmp"); terr == nil {
			_, werr := tmp.Write(raw)
			cerr := tmp.Close()
			if werr == nil && cerr == nil {
				_ = os.Rename(tmp.Name(), filepath.Join(dir, ih+".torrent"))
			} else {
				_ = os.Remove(tmp.Name())
			}
		}
	}
	return raw
}

// cachedSwarmMeta returns the kept metadata of a torrent, or nil.
func cachedSwarmMeta(infoHash string) (*metainfo.MetaInfo, []byte) {
	ih := strings.ToLower(strings.TrimSpace(infoHash))
	if len(ih) != 40 {
		return nil, nil
	}
	swarmMeta.Lock()
	raw := swarmMeta.byHash[ih]
	swarmMeta.Unlock()
	if raw == nil {
		path := filepath.Join(swarmMetaDir(), ih+".torrent")
		if st, err := os.Stat(path); err != nil || st.Size() > swarmMetaMaxBytes {
			return nil, nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, nil
		}
		raw = data
	}
	mi, err := metainfo.Load(bytes.NewReader(raw))
	if err != nil || !strings.EqualFold(mi.HashInfoBytes().HexString(), ih) {
		return nil, nil
	}
	return mi, raw
}

// knownMagnet describes the torrent of a magnet from what an earlier peek or
// session got from its swarm.
func knownMagnet(spec SourceSpec, rawSource string) (TorrentMeta, *metainfo.MetaInfo, bool) {
	mi, raw := cachedSwarmMeta(ExtractInfoHash(spec.Magnet))
	if mi == nil {
		return TorrentMeta{}, nil, false
	}
	m, err := metaFromTorrentBytes(raw, rawSource, "")
	m.Magnet = spec.Magnet
	return m, mi, err == nil
}

// withMagnetTrackers adds the trackers of a magnet link to mi.
func withMagnetTrackers(mi *metainfo.MetaInfo, magnetURI string) {
	m, err := metainfo.ParseMagnetUri(magnetURI)
	if err != nil || len(m.Trackers) == 0 {
		return
	}
	seen := make(map[string]bool)
	for _, tier := range mi.UpvertedAnnounceList() {
		for _, tr := range tier {
			seen[tr] = true
		}
	}
	list := mi.UpvertedAnnounceList()
	for _, tr := range m.Trackers {
		if tr = strings.TrimSpace(tr); tr != "" && !seen[tr] {
			seen[tr] = true
			list = append(list, []string{tr})
		}
	}
	mi.AnnounceList = list
}

func pruneSwarmMetaDir(dir string, now time.Time) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if info, ierr := e.Info(); ierr == nil && now.Sub(info.ModTime()) > swarmMetaDiskAge {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

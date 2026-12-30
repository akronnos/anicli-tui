package seadex

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"anicli-tui/internal/config"
	"anicli-tui/internal/i18n"
)

// SeaDex is also asked about single torrents, as they are taken, by their
// hashes: nothing else tells what to know of one that was found elsewhere.

const (
	torrentsAtOnce = 25              // SeaDex refuses questions of more than some 2,000 letters
	soon           = 6 * time.Second // a transfer is waiting
	toldFor        = 3 * 24 * time.Hour
	silentFor      = time.Minute
)

// told is what is kept of a torrent between runs.
type told struct {
	Says *Says     `json:"says,omitempty"` // nil: SeaDex doesn't have it
	At   time.Time `json:"at"`
}

var torrents struct {
	sync.Mutex
	silent time.Time // when SeaDex didn't answer last
	at     string    // and where that was
}

func torrentsPath() string { return filepath.Join(config.CacheDir(), "seadex_torrents.json") }

// Torrents tells what SeaDex says of the torrents with those hashes, by the hash
// in small letters. Those that it doesn't have are left out. What was known
// before counts when it doesn't answer, and with an error there are some that
// nothing is known of.
func Torrents(ctx context.Context, hashes []string) (map[string]Says, error) {
	torrents.Lock() // for the file, and so that nothing is asked for twice
	defer torrents.Unlock()
	known := make(map[string]told)
	if raw, err := os.ReadFile(torrentsPath()); err != nil || json.Unmarshal(raw, &known) != nil {
		known = make(map[string]told)
	}
	now := time.Now()
	old := func(t told) bool { return now.Sub(t.At) > toldFor || t.At.After(now) }
	var all, ask []string
	for _, h := range hashes {
		if h = strings.ToLower(h); !isHash(h) || slices.Contains(all, h) {
			continue
		}
		all = append(all, h)
		if old(known[h]) {
			ask = append(ask, h)
		}
	}
	err := learnOf(ctx, ask, known, now)
	out := make(map[string]Says)
	missing := false
	for _, h := range all {
		t, ok := known[h]
		if missing = missing || !ok; t.Says != nil {
			out[h] = *t.Says
		}
	}
	if !missing {
		err = nil
	}
	return out, err
}

// errSilent is for who asks again right after SeaDex didn't answer.
var errSilent = i18n.Error("SeaDex didn't answer a moment ago")

// learnOf asks about hashes and notes in known what comes back.
func learnOf(ctx context.Context, hashes []string, known map[string]told, now time.Time) error {
	if len(hashes) == 0 {
		return nil
	}
	if torrents.at == URL && now.Sub(torrents.silent) < silentFor {
		return errSilent
	}
	ctx, cancel := context.WithTimeout(ctx, soon)
	defer cancel()
	var err error
	for some := range slices.Chunk(hashes, torrentsAtOnce) {
		var found map[string]*Says
		if found, err = findTorrents(ctx, some); err != nil {
			if !errors.Is(err, context.Canceled) {
				torrents.silent, torrents.at = now, URL
			}
			break
		}
		for _, h := range some {
			known[h] = told{found[h], now}
		}
	}
	for h, t := range known { // what nobody took again for a year
		if err == nil && now.Sub(t.At) > 365*24*time.Hour {
			delete(known, h)
		}
	}
	if raw, err := json.Marshal(known); err == nil {
		_ = config.WriteFileSecure(torrentsPath(), raw)
	}
	return err
}

func findTorrents(ctx context.Context, hashes []string) (map[string]*Says, error) {
	which := make([]string, len(hashes))
	for i, h := range hashes {
		which[i] = `infoHash="` + h + `"`
	}
	var got struct {
		Items []torrent `json:"items"`
	}
	// One of several seasons is there once for each.
	err := ask(ctx, "torrents", url.Values{"fields": {"infoHash,isBest,dualAudio,tags"}, "perPage": {strconv.Itoa(8 * torrentsAtOnce)}, "filter": {strings.Join(which, "||")}}, &got)
	if err != nil {
		return nil, err
	}
	out := make(map[string]*Says)
	for _, t := range got.Items {
		h := strings.ToLower(t.Hash)
		s := out[h]
		if s == nil {
			s = &Says{}
			out[h] = s
		}
		s.Best, s.Dual = s.Best || t.Best, s.Dual || t.Dual
		for _, tag := range t.Tags {
			if !slices.Contains(s.Tags, tag) {
				s.Tags = append(s.Tags, tag)
			}
		}
	}
	return out, nil
}

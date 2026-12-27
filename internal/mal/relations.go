package mal

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"sort"
	"sync"
	"time"

	"anicli-tui/internal/config"
	"anicli-tui/internal/i18n"
)

const (
	relationsCacheTTL        = 14 * 24 * time.Hour
	relationsCacheSchema     = 1
	maxRelationsBatchDefault = 30
)

// RelatedAnime represents a related anime edge returned by MAL API v2
// (`/anime/{id}?fields=related_anime`).
type RelatedAnime struct {
	MALID        int64  `json:"id"`
	Title        string `json:"title"`
	RelationType string `json:"relation_type"`
}

type cachedRelationEntry struct {
	UpdatedAt int64          `json:"updated_at"`
	Relations []RelatedAnime `json:"relations"`
}

type relationsCacheFile struct {
	Version int                           `json:"version"`
	Entries map[int64]cachedRelationEntry `json:"entries"`
}

// GetAnimeRelations fetches direct franchise relations (`related_anime`) for a
// given MAL ID via MAL API v2.
func (c *Client) GetAnimeRelations(ctx context.Context, malID int64) ([]RelatedAnime, error) {
	if c == nil {
		return nil, ErrNoSession
	}
	if malID <= 0 {
		return nil, i18n.Error("invalid MAL ID")
	}
	endpoint := fmt.Sprintf("%s/anime/%d?fields=related_anime", c.apiBase, malID)
	raw, err := c.doRequest(ctx, http.MethodGet, endpoint, "")
	if err != nil {
		return nil, err
	}
	var payload struct {
		ID           int64 `json:"id"`
		RelatedAnime []struct {
			Node struct {
				ID    int64  `json:"id"`
				Title string `json:"title"`
			} `json:"node"`
			RelationType string `json:"relation_type"`
		} `json:"related_anime"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, i18n.Errorf("decode MAL relations #%d: %w", malID, err)
	}
	out := make([]RelatedAnime, 0, len(payload.RelatedAnime))
	for _, r := range payload.RelatedAnime {
		if r.Node.ID <= 0 {
			continue
		}
		out = append(out, RelatedAnime{
			MALID:        r.Node.ID,
			Title:        r.Node.Title,
			RelationType: r.RelationType,
		})
	}
	return out, nil
}

// LoadRelationsCache loads cached MAL ID -> []RelatedAnime mappings from disk,
// filtering out expired entries.
func LoadRelationsCache() map[int64][]RelatedAnime {
	raw, err := os.ReadFile(config.MALRelationsCachePath())
	if err != nil {
		return nil
	}
	var cf relationsCacheFile
	if err := json.Unmarshal(raw, &cf); err != nil || cf.Version != relationsCacheSchema || len(cf.Entries) == 0 {
		return nil
	}
	now := time.Now()
	out := make(map[int64][]RelatedAnime, len(cf.Entries))
	for id, ent := range cf.Entries {
		if id <= 0 || len(ent.Relations) == 0 {
			continue
		}
		if ent.UpdatedAt > 0 && now.Sub(time.Unix(ent.UpdatedAt, 0)) > relationsCacheTTL {
			continue
		}
		out[id] = ent.Relations
	}
	return out
}

func loadRawRelationsCacheFile() relationsCacheFile {
	raw, err := os.ReadFile(config.MALRelationsCachePath())
	if err == nil {
		var cf relationsCacheFile
		if jerr := json.Unmarshal(raw, &cf); jerr == nil && cf.Version == relationsCacheSchema && cf.Entries != nil {
			return cf
		}
	}
	return relationsCacheFile{
		Version: relationsCacheSchema,
		Entries: make(map[int64]cachedRelationEntry),
	}
}

// SaveRelationsCache merges updates into the persisted MAL relation cache.
func SaveRelationsCache(updates map[int64][]RelatedAnime) error {
	if len(updates) == 0 {
		return nil
	}
	cf := loadRawRelationsCacheFile()
	nowUnix := time.Now().Unix()
	for id, rels := range updates {
		if id <= 0 {
			continue
		}
		cf.Entries[id] = cachedRelationEntry{
			UpdatedAt: nowUnix,
			Relations: rels,
		}
	}
	data, err := json.Marshal(cf)
	if err != nil {
		return err
	}
	return config.WriteFileSecure(config.MALRelationsCachePath(), data)
}

// ResolveMissingRelations fetches MAL `related_anime` edges for currently
// unmatched anime (prioritizing watching and plan_to_watch lists), reusing and
// updating the persistent on-disk relation cache.
func ResolveMissingRelations(
	ctx context.Context,
	client *Client,
	matched []MatchedAnime,
	maxFetch int,
) (map[int64][]RelatedAnime, bool) {
	if maxFetch <= 0 {
		maxFetch = maxRelationsBatchDefault
	}
	rawCache := loadRawRelationsCacheFile()
	now := time.Now()

	merged := make(map[int64][]RelatedAnime, len(rawCache.Entries))
	for id, ent := range rawCache.Entries {
		if id <= 0 {
			continue
		}
		if ent.UpdatedAt > 0 && now.Sub(time.Unix(ent.UpdatedAt, 0)) <= relationsCacheTTL {
			merged[id] = ent.Relations
		}
	}
	if client == nil {
		return merged, false
	}

	var todo []UserAnimeItem
	seenID := make(map[int64]struct{}, len(matched))
	for _, m := range matched {
		if m.AvailableInAnitsu() || m.Item.Node.ID <= 0 {
			continue
		}
		id := m.Item.Node.ID
		if _, dup := seenID[id]; dup {
			continue
		}
		seenID[id] = struct{}{}
		if _, cached := merged[id]; cached {
			continue
		}
		todo = append(todo, m.Item)
	}
	if len(todo) == 0 {
		return merged, false
	}

	// Prioritize active watching & plan_to_watch entries so active sequels/specials resolve first.
	statusWeight := func(st string) int {
		switch st {
		case StatusWatching:
			return 0
		case StatusPlanToWatch:
			return 1
		case StatusOnHold:
			return 2
		case StatusCompleted:
			return 3
		default:
			return 4
		}
	}
	sort.SliceStable(todo, func(i, j int) bool {
		return statusWeight(todo[i].ListStatus.Status) < statusWeight(todo[j].ListStatus.Status)
	})
	if len(todo) > maxFetch {
		todo = todo[:maxFetch]
	}

	var (
		mu      sync.Mutex
		updates = make(map[int64][]RelatedAnime, len(todo))
		sem     = make(chan struct{}, 3)
		wg      sync.WaitGroup
	)
	for _, it := range todo {
		if ctx.Err() != nil {
			break
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(id int64) {
			defer wg.Done()
			defer func() { <-sem }()
			rctx, cancel := context.WithTimeout(ctx, 8*time.Second)
			rels, err := client.GetAnimeRelations(rctx, id)
			cancel()
			if err != nil {
				return
			}
			mu.Lock()
			merged[id] = rels
			updates[id] = rels
			mu.Unlock()
		}(it.Node.ID)
	}
	wg.Wait()

	if len(updates) == 0 {
		return merged, false
	}
	_ = SaveRelationsCache(updates)
	return merged, true
}

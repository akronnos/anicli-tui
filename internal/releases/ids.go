package releases

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// AnimeTosho files releases by the number an anime has on AniDB, so that a
// season's are found whatever they are called. Two public tables tell that
// number from the one it has elsewhere; nothing else is sent to them.
var (
	ArmURL    = "https://arm.haglund.dev/api/v2/ids"
	AniZipURL = "https://api.ani.zip/mappings"
)

const idsTimeout = 20 * time.Second

// ids is what the tables know of an anime.
type ids struct {
	AniDB  int64
	Season int // the one it is on TheTVDB; 0: none, or untold
}

// lookupIDs asks for the numbers of an anime. An anime that neither table
// has gives none, and no error.
func lookupIDs(ctx context.Context, hc *http.Client, a *Anime) (ids, error) {
	source, zip, id := "myanimelist", "mal_id", a.MAL
	if id == 0 {
		source, zip, id = "anilist", "anilist_id", a.AniList
	}
	if id == 0 {
		return ids{}, nil
	}
	n := strconv.FormatInt(id, 10)

	var arm struct {
		AniDB  int64 `json:"anidb"`
		Season int   `json:"thetvdb-season"`
	}
	err := getJSON(ctx, hc, ArmURL+"?"+url.Values{"source": {source}, "id": {n}}.Encode(), &arm)
	out := ids{AniDB: arm.AniDB, Season: arm.Season}
	if out.AniDB > 0 || ctx.Err() != nil {
		return out, ctx.Err()
	}
	var second struct {
		Mappings struct {
			AniDB int64 `json:"anidb_id"`
		} `json:"mappings"`
	}
	zipErr := getJSON(ctx, hc, AniZipURL+"?"+url.Values{zip: {n}}.Encode(), &second)
	if out.AniDB = second.Mappings.AniDB; out.AniDB > 0 || err == nil || zipErr == nil {
		return out, nil
	}
	return out, errors.Join(err, zipErr)
}

// getJSON reads what a table answers into out. One that doesn't have the
// anime says so with a 404, which leaves out as it is.
func getJSON(ctx context.Context, hc *http.Client, address string, out any) error {
	if hc == nil {
		hc = http.DefaultClient
	}
	ctx, cancel := context.WithTimeout(ctx, idsTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return nil
	case resp.StatusCode != http.StatusOK:
		return fmt.Errorf("HTTP %d (%s)", resp.StatusCode, address)
	case err != nil:
		return err
	}
	return json.Unmarshal(body, out)
}

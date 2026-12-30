// Package seadex asks SeaDex which releases of an anime are the best. People
// who compare them keep that list, by AniList's numbers. It needs no account,
// and only those numbers are sent, or the hash of a torrent that is taken.
package seadex

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"anicli-tui/internal/paths"
)

// URL is where SeaDex is.
var URL = "https://seadex.moe"

const (
	askAtOnce = 40 // anime in one request, so that its address isn't too long
	timeout   = 30 * time.Second
)

// Entry is what SeaDex says of an anime: a season, a film.
type Entry struct {
	AniList  int64     `json:"anilist"`
	Releases []Release `json:"releases,omitempty"`
}

// Release is a torrent that SeaDex recommends.
type Release struct {
	Group   string   `json:"group"`
	Best    bool     `json:"best,omitempty"` // else it is what to take when the best won't do
	Dual    bool     `json:"dual,omitempty"` // Japanese and English audio
	Tracker string   `json:"tracker"`
	URL     string   `json:"url,omitempty"`
	Hash    string   `json:"hash,omitempty"` // "" on trackers that ask for an account
	Tags    []string `json:"tags,omitempty"` // "Broken", "Incomplete", "YUV444P"…
	Files   []File   `json:"files,omitempty"`
}

// File is one of a release.
type File struct {
	Name string `json:"name"` // with its folders
	Size int64  `json:"size"`
}

// Target is what the rest of anicli calls the release, or "" when only those
// with an account can have it.
func (r Release) Target() string {
	switch {
	case r.Hash == "":
		return ""
	case r.Tracker == "Nyaa" && strings.HasPrefix(r.URL, "https://nyaa.si/view/"):
		return paths.FormatNyaaTarget(r.URL, "")
	}
	return paths.FormatNyaaTarget(r.Hash, "")
}

// fields is all that is asked for: there is much more.
const fields = "alID,expand.trs.releaseGroup,expand.trs.isBest,expand.trs.dualAudio,expand.trs.tracker,expand.trs.url,expand.trs.infoHash,expand.trs.tags,expand.trs.files"

// Find asks about the anime with those AniList numbers. Those that SeaDex
// doesn't have are left out. What was found before an error is returned along
// with it.
func Find(ctx context.Context, ids []int64) (map[int64]Entry, error) {
	out := make(map[int64]Entry, len(ids))
	for some := range slices.Chunk(ids, askAtOnce) {
		if err := find(ctx, some, out); err != nil {
			return out, fmt.Errorf("SeaDex: %w", err)
		}
	}
	return out, nil
}

func find(ctx context.Context, ids []int64, out map[int64]Entry) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	which := make([]string, len(ids))
	for i, id := range ids {
		which[i] = "alID=" + strconv.FormatInt(id, 10)
	}
	var got struct {
		Items []struct {
			ID     int64 `json:"alID"`
			Expand struct {
				Torrents []torrent `json:"trs"`
			} `json:"expand"`
		} `json:"items"`
	}
	err := ask(ctx, "entries", url.Values{"expand": {"trs"}, "fields": {fields}, "perPage": {strconv.Itoa(2 * askAtOnce)}, "filter": {"(" + strings.Join(which, "||") + ")"}}, &got)
	if err != nil {
		return err
	}
	for _, it := range got.Items {
		e := Entry{AniList: it.ID}
		for _, t := range it.Expand.Torrents {
			r := Release{Group: t.Group, Best: t.Best, Dual: t.Dual, Tracker: t.Tracker, URL: t.URL, Tags: t.Tags}
			if isHash(t.Hash) {
				r.Hash = t.Hash
			}
			for _, f := range t.Files {
				r.Files = append(r.Files, File(f))
			}
			e.Releases = append(e.Releases, r)
		}
		out[it.ID] = e
	}
	return nil
}

// torrent is one as SeaDex tells of it.
type torrent struct {
	Group   string   `json:"releaseGroup"`
	Best    bool     `json:"isBest"`
	Dual    bool     `json:"dualAudio"`
	Tracker string   `json:"tracker"`
	URL     string   `json:"url"`
	Hash    string   `json:"infoHash"`
	Tags    []string `json:"tags"`
	Files   []struct {
		Name string `json:"name"`
		Size int64  `json:"length"`
	} `json:"files"`
}

// HTTPError is what SeaDex answered instead.
type HTTPError struct{ Code int }

func (e *HTTPError) Error() string { return fmt.Sprintf("HTTP %d", e.Code) }

// ask reads what SeaDex answers about its entries or its torrents into got.
func ask(ctx context.Context, what string, q url.Values, got any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, URL+"/api/collections/"+what+"/records?"+q.Encode(), nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		if e, ok := err.(*url.Error); ok {
			err = e.Err // the address is long, and says nothing
		}
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return &HTTPError{resp.StatusCode}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return err
	}
	return json.Unmarshal(body, got)
}

// isHash reports whether s tells a torrent. Of private trackers it says
// "<redacted>".
func isHash(s string) bool {
	return len(s) == 40 && strings.Trim(strings.ToLower(s), "0123456789abcdef") == ""
}

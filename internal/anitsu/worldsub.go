package anitsu

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"sync"

	"anicli-tui/internal/paths"
)

// DefaultWorldsubBase is the public Google Drive Index endpoint used by World Cloud.
const DefaultWorldsubBase = "https://cloud.worldsub.workers.dev"

type gdiListRequest struct {
	ID        string `json:"id"`
	Type      string `json:"type"`
	Password  string `json:"password"`
	PageToken string `json:"page_token"`
	PageIndex int    `json:"page_index"`
}

type gdiSearchRequest struct {
	Query     string `json:"q"`
	PageToken string `json:"page_token"`
	PageIndex int    `json:"page_index"`
}

type gdiListResponse struct {
	NextPageToken *string `json:"nextPageToken"`
	CurPageIndex  int     `json:"curPageIndex"`
	Error         *struct {
		Message string `json:"message"`
	} `json:"error,omitempty"`
	Data struct {
		Files []gdiFile `json:"files"`
	} `json:"data"`
}

type gdiFile struct {
	ID            string          `json:"id"` // encrypted by the index; what /0:id2path takes
	Name          string          `json:"name"`
	MimeType      string          `json:"mimeType"`
	Size          json.RawMessage `json:"size"`
	ModifiedTime  string          `json:"modifiedTime"`
	FileExtension string          `json:"fileExtension"`
}

func isWorldsubHost(rawURL string) bool {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Host == "" {
		return false
	}
	return strings.Contains(strings.ToLower(u.Hostname()), "worldsub")
}

func (c *Client) worldsubTarget(remotePath string) (string, bool) {
	if paths.IsWorldsubTarget(remotePath) {
		return paths.NormalizeWorldsubTarget(remotePath), true
	}
	if isWorldsubHost(c.base) || c.publicGDI {
		trimmed := strings.Trim(strings.TrimSpace(remotePath), "/")
		if trimmed == "" {
			return paths.WorldsubTargetPrefix + "/0:", true
		}
		return paths.NormalizeWorldsubTarget(paths.WorldsubTargetPrefix + "/" + trimmed), true
	}
	return "", false
}

func (c *Client) worldsubEndpoint(rawTarget string) string {
	c.mu.RLock()
	override := c.worldsubBase
	c.mu.RUnlock()
	if override != "" {
		return override
	}
	if paths.IsWorldsubURL(rawTarget) {
		if u, err := url.Parse(strings.TrimSpace(rawTarget)); err == nil && u.Scheme != "" && u.Host != "" {
			return u.Scheme + "://" + u.Host
		}
	}
	if isWorldsubHost(c.base) {
		return c.base
	}
	return DefaultWorldsubBase
}

func buildWorldsubURL(endpointBase, normTarget string, trailingSlash bool) string {
	drv, rel, ok := paths.SplitWorldsubPath(normTarget)
	if !ok || drv == "" {
		drv = "0:"
	}
	var segs []string
	if rel != "" {
		for _, seg := range strings.Split(rel, "/") {
			if seg == "" {
				continue
			}
			segs = append(segs, url.PathEscape(seg))
		}
	}
	p := "/" + drv
	if len(segs) > 0 {
		p += "/" + strings.Join(segs, "/")
	}
	if trailingSlash {
		p += "/"
	}
	return strings.TrimRight(endpointBase, "/") + p
}

func parseFlexibleInt64(raw json.RawMessage) int64 {
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "null" {
		return 0
	}
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		var unq string
		if json.Unmarshal(raw, &unq) == nil {
			s = strings.TrimSpace(unq)
		} else {
			s = strings.Trim(s, `"`)
		}
	}
	if s == "" {
		return 0
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return 0
	}
	return n
}

func (c *Client) doWorldsubRaw(ctx context.Context, hc *http.Client, maxAttempts int, makeReq func() (*http.Request, error)) (*http.Response, error) {
	if hc == nil {
		hc = c.apiHTTP
	}
	var lastErr error
	for attempt := 0; attempt < maxAttempts; attempt++ {
		req, err := makeReq()
		if err != nil {
			return nil, err
		}
		if req.Header.Get("User-Agent") == "" {
			req.Header.Set("User-Agent", UserAgent)
		}
		resp, err := hc.Do(req)
		if err != nil {
			lastErr = err
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			sleepBackoff(ctx, attempt, 0)
			continue
		}
		if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusRequestTimeout || resp.StatusCode >= 500 {
			retryAfter := parseRetryAfter(resp.Header.Get("Retry-After"))
			lastErr = readStatusError(resp)
			sleepBackoff(ctx, attempt, retryAfter)
			continue
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return nil, readStatusError(resp)
		}
		return resp, nil
	}
	if lastErr == nil {
		lastErr = errors.New("falha ao consultar World Cloud")
	}
	return nil, lastErr
}

func (c *Client) listWorldsub(ctx context.Context, target string) (*DirectoryListing, error) {
	norm := paths.NormalizeWorldsubTarget(target)
	if norm == paths.WorldsubTargetPrefix {
		return &DirectoryListing{
			Path: norm,
			Files: []FileInfo{{
				Name:        "0:",
				IsDirectory: true,
			}},
		}, nil
	}

	endpointURL := buildWorldsubURL(c.worldsubEndpoint(target), norm, true)
	var (
		allFiles  []FileInfo
		pageToken string
		pageIndex int
	)

	const maxPages = 100
	for page := 0; page < maxPages; page++ {
		payload, err := json.Marshal(gdiListRequest{
			Type:      "folder",
			PageToken: pageToken,
			PageIndex: pageIndex,
		})
		if err != nil {
			return nil, err
		}

		resp, err := c.doWorldsubRaw(ctx, c.apiHTTP, 4, func() (*http.Request, error) {
			req, rerr := http.NewRequestWithContext(ctx, http.MethodPost, endpointURL, bytes.NewReader(payload))
			if rerr != nil {
				return nil, rerr
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept", "application/json")
			return req, nil
		})
		if err != nil {
			return nil, err
		}

		body, rerr := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
		_ = resp.Body.Close()
		if rerr != nil {
			return nil, rerr
		}
		trimmed := bytes.TrimSpace(body)
		if len(trimmed) == 0 || trimmed[0] != '{' {
			return nil, fmt.Errorf("world cloud não retornou listagem de pasta (%q)", truncateBodySnippet(trimmed))
		}

		var gl gdiListResponse
		if err := json.Unmarshal(trimmed, &gl); err != nil {
			return nil, fmt.Errorf("decodificar listagem World Cloud: %w", err)
		}
		if gl.Error != nil && strings.TrimSpace(gl.Error.Message) != "" {
			return nil, fmt.Errorf("world cloud: %s", gl.Error.Message)
		}

		for _, f := range gl.Data.Files {
			if f.Name == "" {
				continue
			}
			isDir := strings.EqualFold(f.MimeType, "application/vnd.google-apps.folder")
			var ext *string
			if e := strings.TrimSpace(f.FileExtension); e != "" {
				ext = &e
			}
			allFiles = append(allFiles, FileInfo{
				Name:        f.Name,
				IsDirectory: isDir,
				Size:        parseFlexibleInt64(f.Size),
				Modified:    f.ModifiedTime,
				Extension:   ext,
			})
		}

		if gl.NextPageToken == nil || strings.TrimSpace(*gl.NextPageToken) == "" {
			break
		}
		pageToken = strings.TrimSpace(*gl.NextPageToken)
		pageIndex++
	}

	return &DirectoryListing{
		Path:  norm,
		Files: allFiles,
	}, nil
}

func (c *Client) searchWorldsub(ctx context.Context, query string) (*SearchResponse, error) {
	q := strings.TrimSpace(query)
	if q == "" {
		return &SearchResponse{Query: query}, nil
	}
	payload, err := json.Marshal(gdiSearchRequest{
		Query:     q,
		PageToken: "",
		PageIndex: 0,
	})
	if err != nil {
		return nil, err
	}
	endpoint := strings.TrimRight(c.worldsubEndpoint(""), "/")
	searchURL := endpoint + "/0:search"
	resp, err := c.doWorldsubRaw(ctx, c.apiHTTP, 4, func() (*http.Request, error) {
		req, rerr := http.NewRequestWithContext(ctx, http.MethodPost, searchURL, bytes.NewReader(payload))
		if rerr != nil {
			return nil, rerr
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json")
		return req, nil
	})
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	body, rerr := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if rerr != nil {
		return nil, rerr
	}
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return &SearchResponse{Query: query}, nil
	}
	var gl gdiListResponse
	if err := json.Unmarshal(trimmed, &gl); err != nil {
		return nil, fmt.Errorf("decodificar busca World Cloud: %w", err)
	}
	results := make([]SearchResult, 0, len(gl.Data.Files))
	ids := make([]string, 0, len(gl.Data.Files))
	for _, f := range gl.Data.Files {
		if f.Name == "" {
			continue
		}
		kind := "arquivo"
		if strings.EqualFold(f.MimeType, "application/vnd.google-apps.folder") {
			kind = "pasta"
		}
		results = append(results, SearchResult{
			Name: f.Name,
			// Right only for items at the drive root; replaced below with
			// where the index says the item is.
			Path: paths.JoinRemote(paths.WorldsubTargetPrefix+"/0:", f.Name),
			Kind: kind,
		})
		ids = append(ids, f.ID)
	}
	c.resolveWorldsubSearchPaths(ctx, endpoint, results, ids)
	return &SearchResponse{
		Query:   query,
		Results: results,
	}, nil
}

// worldsubID2PathWorkers bounds the concurrent /0:id2path lookups of a search.
const worldsubID2PathWorkers = 8

// resolveWorldsubSearchPaths sets each hit's path to where the item really is.
// The index's search returns names and ids only, so, like its own web app,
// ask /0:id2path for each hit. A hit the index cannot place keeps its
// drive-root guess.
func (c *Client) resolveWorldsubSearchPaths(ctx context.Context, endpoint string, results []SearchResult, ids []string) {
	sem := make(chan struct{}, worldsubID2PathWorkers)
	var wg sync.WaitGroup
	for i := range results {
		if strings.TrimSpace(ids[i]) == "" {
			continue
		}
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				return
			}
			defer func() { <-sem }()
			if target, err := c.worldsubID2Path(ctx, endpoint, ids[i]); err == nil {
				results[i].Path = target
			}
		}(i)
	}
	wg.Wait()
}

// worldsubID2Path asks the index where the item with the given (encrypted) id
// is, and returns that as a "worldsub:/<drive>/<path>" target.
func (c *Client) worldsubID2Path(ctx context.Context, endpoint, id string) (string, error) {
	payload, err := json.Marshal(struct {
		ID string `json:"id"`
	}{ID: id})
	if err != nil {
		return "", err
	}
	resp, err := c.doWorldsubRaw(ctx, c.apiHTTP, 2, func() (*http.Request, error) {
		req, rerr := http.NewRequestWithContext(ctx, http.MethodPost, endpoint+"/0:id2path", bytes.NewReader(payload))
		if rerr != nil {
			return nil, rerr
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json")
		return req, nil
	})
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var out struct {
		Path string `json:"path"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&out); err != nil {
		return "", fmt.Errorf("decodificar id2path do World Cloud: %w", err)
	}
	return worldsubTargetFromIndexPath(out.Path)
}

// worldsubTargetFromIndexPath converts a path as the index writes it, with
// each name URI-encoded and folders ending in "/" (e.g. "/0:/Letra%20N/Show/"),
// into a target such as "worldsub:/0:/Letra N/Show".
func worldsubTargetFromIndexPath(indexPath string) (string, error) {
	drive, rest, _ := strings.Cut(strings.TrimLeft(strings.TrimSpace(indexPath), "/"), "/")
	if len(drive) != 2 || drive[0] < '0' || drive[0] > '9' || drive[1] != ':' {
		return "", fmt.Errorf("caminho inválido do World Cloud: %q", indexPath)
	}
	var names []string
	for _, seg := range strings.Split(rest, "/") {
		if seg == "" {
			continue
		}
		name, err := url.PathUnescape(seg)
		if err != nil || name == "" {
			return "", fmt.Errorf("caminho inválido do World Cloud: %q", indexPath)
		}
		names = append(names, name)
	}
	if len(names) == 0 {
		return "", fmt.Errorf("caminho do World Cloud sem item: %q", indexPath)
	}
	return paths.WorldsubTargetPrefix + "/" + drive + "/" + strings.Join(names, "/"), nil
}

func (c *Client) probeWorldsub(ctx context.Context, target string) (ProbeResult, error) {
	norm := paths.NormalizeWorldsubTarget(target)
	_, rel, _ := paths.SplitWorldsubPath(norm)
	if rel == "" {
		return ProbeResult{}, errors.New("caminho raiz do World Cloud é uma pasta, não um arquivo")
	}

	fileURL := buildWorldsubURL(c.worldsubEndpoint(target), norm, false)
	resp, err := c.doWorldsubRaw(ctx, c.apiHTTP, 4, func() (*http.Request, error) {
		req, rerr := http.NewRequestWithContext(ctx, http.MethodGet, fileURL, nil)
		if rerr != nil {
			return nil, rerr
		}
		req.Header.Set("Range", "bytes=0-0")
		return req, nil
	})
	if err != nil {
		return ProbeResult{}, err
	}
	_, _ = io.CopyN(io.Discard, resp.Body, 64)
	_ = resp.Body.Close()

	if isHTMLContentType(resp.Header.Get("Content-Type")) {
		return ProbeResult{}, fmt.Errorf("o caminho %q é uma pasta protegida no World Cloud, não um arquivo", path.Base(rel))
	}
	if resp.StatusCode == http.StatusPartialContent {
		total, ok := ParseContentRangeTotal(resp.Header.Get("Content-Range"))
		if !ok {
			return ProbeResult{}, errors.New("resposta 206 sem Content-Range válido")
		}
		return ProbeResult{Total: total, Partial: true}, nil
	}
	if resp.ContentLength >= 0 {
		return ProbeResult{Total: resp.ContentLength, Partial: false}, nil
	}
	if total, ok := ParseContentRangeTotal(resp.Header.Get("Content-Range")); ok {
		return ProbeResult{Total: total, Partial: false}, nil
	}
	return ProbeResult{}, errors.New("não foi possível determinar o tamanho do arquivo no World Cloud")
}

func (c *Client) openDownloadWorldsub(ctx context.Context, hc *http.Client, target string, start, end int64) (*http.Response, error) {
	norm := paths.NormalizeWorldsubTarget(target)
	_, rel, _ := paths.SplitWorldsubPath(norm)
	if rel == "" {
		return nil, errors.New("não é possível baixar a pasta raiz do World Cloud como arquivo")
	}

	fileURL := buildWorldsubURL(c.worldsubEndpoint(target), norm, false)
	resp, err := c.doWorldsubRaw(ctx, hc, 8, func() (*http.Request, error) {
		req, rerr := http.NewRequestWithContext(ctx, http.MethodGet, fileURL, nil)
		if rerr != nil {
			return nil, rerr
		}
		if end >= start && start >= 0 {
			req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", start, end))
		} else if start > 0 {
			req.Header.Set("Range", fmt.Sprintf("bytes=%d-", start))
		}
		return req, nil
	})
	if err != nil {
		return nil, err
	}
	if isHTMLContentType(resp.Header.Get("Content-Type")) {
		_ = resp.Body.Close()
		return nil, fmt.Errorf("World Cloud retornou página HTML em vez do arquivo %q", path.Base(rel))
	}
	return resp, nil
}

func isHTMLContentType(ct string) bool {
	return strings.Contains(strings.ToLower(ct), "text/html")
}

func truncateBodySnippet(b []byte) string {
	s := strings.TrimSpace(string(b))
	if len(s) > 40 {
		return s[:40] + "…"
	}
	return s
}

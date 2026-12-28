package anitsu

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"anicli-tui/internal/config"
	"anicli-tui/internal/i18n"
)

// The OST of one anime may have more folders than the cloud lists in a minute,
// and seldom changes. So what is in them is kept on this device, and only the
// first is asked for again. It tells the date of each folder in it, which is
// another one once something was put there or taken away. Those of the folders
// over that one stay, so nothing is kept for long.
const (
	keptUnasked = 2 * time.Hour      // of the first folder, like the list of all the OSTs
	keptAtMost  = 7 * 24 * time.Hour // of the others
	keptVersion = 1
)

// ErrChanged is of a file of a kept list that isn't on the cloud as it was. Who
// asks for the folder again is told what is there now.
var ErrChanged = i18n.Error("it changed on the cloud since its folder was listed")

// Stamp is another one once something was put in the folder f, or taken away.
// It is "" if the cloud doesn't tell.
func (f FileInfo) Stamp() string {
	if f.Modified == "" {
		return ""
	}
	return f.Modified + " " + strconv.FormatInt(f.Size, 10)
}

type keptFolder struct {
	Asked time.Time  `json:"asked"`
	Stamp string     `json:"stamp,omitempty"`
	Files []FileInfo `json:"files"`
}

// keptList is what is kept of root and the folders in it.
type keptList struct {
	client *Client
	root   string
	path   string // its file

	mu      sync.Mutex
	folders map[string]keptFolder
	asked   map[string]bool // now
}

type keptFile struct {
	Version int                   `json:"version"`
	Folders map[string]keptFolder `json:"folders"`
}

func (c *Client) keptList(root string) *keptList {
	sum := sha256.Sum256([]byte(c.base + "\n" + root))
	k := &keptList{
		client: c,
		root:   root,
		path:   filepath.Join(config.OSTListsCacheDir(), hex.EncodeToString(sum[:8])+".json"),
		asked:  make(map[string]bool),
	}
	var was keptFile
	if raw, err := os.ReadFile(k.path); err == nil && json.Unmarshal(raw, &was) == nil && was.Version == keptVersion {
		k.folders = was.Folders
	}
	if k.folders == nil {
		k.folders = make(map[string]keptFolder)
	}
	for dir, f := range k.folders {
		if age := time.Since(f.Asked); age < 0 || age >= keptAtMost {
			delete(k.folders, dir)
		}
	}
	return k
}

// list lists dir, which the folder that it is in has as as.
func (k *keptList) list(ctx context.Context, dir string, as FileInfo) (*DirectoryListing, error) {
	k.mu.Lock()
	was, ok := k.folders[dir]
	k.mu.Unlock()
	if dir == k.root {
		ok = ok && time.Since(was.Asked) < keptUnasked
	} else {
		ok = ok && was.Stamp != "" && was.Stamp == as.Stamp()
	}
	if ok {
		return &DirectoryListing{Path: dir, Files: was.Files}, nil
	}
	l, err := k.client.List(ctx, dir)
	if err != nil {
		return nil, err
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	k.folders[dir] = keptFolder{Asked: time.Now(), Stamp: as.Stamp(), Files: l.Files}
	k.asked[dir] = true
	return l, nil
}

// save keeps what was asked for, also if that isn't all: the next one goes on
// from there. Lists that nobody asked for in a long time are of no use any more.
func (k *keptList) save() {
	k.mu.Lock()
	defer k.mu.Unlock()
	if len(k.asked) == 0 {
		return
	}
	raw, err := json.Marshal(keptFile{Version: keptVersion, Folders: k.folders})
	if err != nil || config.WriteFileSecure(k.path, raw) != nil {
		return
	}
	lists, _ := os.ReadDir(filepath.Dir(k.path))
	for _, l := range lists {
		if info, err := l.Info(); err == nil && path.Ext(l.Name()) == ".json" && time.Since(info.ModTime()) > keptAtMost {
			_ = os.Remove(filepath.Join(filepath.Dir(k.path), l.Name()))
		}
	}
}

// ResolveKept is ResolveTargets for a folder that seldom changes, whose list is
// kept on this device. takes tells what of it is of interest, and may be nil.
func (c *Client) ResolveKept(ctx context.Context, folder string, takes func(FileInfo) bool, onSeen func(count int)) ([]RemoteFile, error) {
	folder = strings.Trim(folder, "/")
	k := c.keptList(folder)
	defer k.save()
	top, err := k.list(ctx, folder, FileInfo{})
	if isAnswer(err) { // it may be a file
		return c.ResolveTargets(ctx, []string{folder}, onSeen)
	}
	if err != nil {
		return nil, err
	}
	if takes != nil {
		some := &DirectoryListing{Path: top.Path}
		for _, f := range top.Files {
			if takes(f) {
				some.Files = append(some.Files, f)
			}
		}
		top = some
	}
	files, err := c.scan(ctx, folder, top, k.list, onSeen)
	if err != nil {
		return nil, i18n.Errorf("map folder %q: %w", folder, err)
	}
	c.probeSizes(ctx, files)
	c.kept.expect(files, k)
	return files, nil
}

// keptSongs are the files that a kept list told of, for who gets them to notice
// when the cloud has them no more, or has others in their place.
type keptSongs struct {
	mu    sync.RWMutex
	sizes map[string]int64
	lists map[string]string // the file of the list that each is on
}

func (s *keptSongs) expect(files []RemoteFile, k *keptList) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sizes == nil {
		s.sizes, s.lists = make(map[string]int64), make(map[string]string)
	}
	for _, f := range files {
		if k.asked[path.Dir(f.RemotePath)] {
			delete(s.sizes, f.RemotePath)
			delete(s.lists, f.RemotePath)
			continue
		}
		s.sizes[f.RemotePath], s.lists[f.RemotePath] = f.Size, k.path
	}
}

// changed tells if resp, to who asked for the content of remotePath, shows that
// the list it is on is out of date. That list isn't used again.
func (s *keptSongs) changed(remotePath string, resp *http.Response) error {
	remotePath = strings.Trim(remotePath, "/")
	s.mu.RLock()
	size, ok := s.sizes[remotePath]
	list := s.lists[remotePath]
	s.mu.RUnlock()
	if !ok {
		return nil
	}
	now := int64(-1)
	switch resp.StatusCode {
	case http.StatusNotFound, http.StatusBadRequest, http.StatusRequestedRangeNotSatisfiable:
	case http.StatusPartialContent:
		if now, ok = ParseContentRangeTotal(resp.Header.Get("Content-Range")); !ok {
			return nil
		}
	case http.StatusOK:
		if now = resp.ContentLength; now < 0 {
			return nil
		}
	default:
		return nil
	}
	if now == size {
		return nil
	}
	_ = os.Remove(list)
	return fmt.Errorf("%s: %w", path.Base(remotePath), ErrChanged)
}

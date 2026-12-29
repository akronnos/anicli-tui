// Package player streams media from every aniCLI source (Anitsu Cloud,
// World Cloud, local files, rclone remotes, encrypted .tar.enc containers
// and Nyaa torrents) to external video players over a tokenized local HTTP
// server with full Range (seek) support and M3U playlists.
package player

import (
	"mime"
	"path"
	"strings"
)

var videoTypes = map[string]string{
	".mkv":  "video/x-matroska",
	".mk3d": "video/x-matroska",
	".mp4":  "video/mp4",
	".m4v":  "video/mp4",
	".webm": "video/webm",
	".avi":  "video/x-msvideo",
	".mov":  "video/quicktime",
	".ts":   "video/mp2t",
	".m2ts": "video/mp2t",
	".mts":  "video/mp2t",
	".mpg":  "video/mpeg",
	".mpeg": "video/mpeg",
	".flv":  "video/x-flv",
	".wmv":  "video/x-ms-wmv",
	".ogm":  "video/ogg",
	".ogv":  "video/ogg",
}

var audioTypes = map[string]string{
	".flac": "audio/flac",
	".mp3":  "audio/mpeg",
	".m4a":  "audio/mp4",
	".aac":  "audio/aac",
	".ogg":  "audio/ogg",
	".opus": "audio/ogg",
	".wav":  "audio/wav",
	".wv":   "audio/x-wavpack",
	".ape":  "audio/x-ape",
	".mka":  "audio/x-matroska",
	".tta":  "audio/x-tta",
	".ac3":  "audio/ac3",
	".dts":  "audio/vnd.dts",
}

func extOf(name string) string {
	return strings.ToLower(path.Ext(strings.ReplaceAll(name, "\\", "/")))
}

// IsVideo reports whether name has a video container extension.
func IsVideo(name string) bool {
	_, ok := videoTypes[extOf(name)]
	return ok
}

// IsAudio reports whether name has an audio file extension.
func IsAudio(name string) bool {
	_, ok := audioTypes[extOf(name)]
	return ok
}

// IsMedia reports whether name is a playable video or audio file.
func IsMedia(name string) bool { return IsVideo(name) || IsAudio(name) }

// MIMEType returns the media type for name. Serving it explicitly keeps
// net/http from sniffing (an extra read plus a seek back per request) and
// lets Android pick a video app for the intent.
func MIMEType(name string) string {
	ext := extOf(name)
	if t, ok := videoTypes[ext]; ok {
		return t
	}
	if t, ok := audioTypes[ext]; ok {
		return t
	}
	if t := mime.TypeByExtension(ext); strings.HasPrefix(t, "image/") {
		return t
	}
	return "application/octet-stream"
}

// pickMedia returns the indexes of names to play: videos when there are
// any, otherwise audio tracks (so an OST folder plays as a music playlist).
func pickMedia(names []string) []int {
	var vids, auds []int
	for i, n := range names {
		switch {
		case IsVideo(n):
			vids = append(vids, i)
		case IsAudio(n):
			auds = append(auds, i)
		}
	}
	if len(vids) > 0 {
		return vids
	}
	return auds
}

// relTitles strips the longest directory prefix shared by all slash paths
// so lists read "Season 1/ep01.mkv" instead of the full remote path. A lone
// path yields its base name.
func relTitles(ps []string) []string {
	out := make([]string, len(ps))
	if len(ps) == 0 {
		return out
	}
	segs := make([][]string, len(ps))
	for i, p := range ps {
		segs[i] = strings.Split(strings.Trim(strings.ReplaceAll(p, "\\", "/"), "/"), "/")
	}
	if len(ps) == 1 {
		out[0] = segs[0][len(segs[0])-1]
		return out
	}
	common := len(segs[0]) - 1
	for _, s := range segs[1:] {
		n := 0
		for n < common && n < len(s)-1 && strings.EqualFold(s[n], segs[0][n]) {
			n++
		}
		common = n
	}
	for i, s := range segs {
		out[i] = strings.Join(s[common:], "/")
	}
	return out
}

// FocusIndex returns the index of the item whose origin best matches focus
// (a remote path, local path, or archive/torrent target), comparing path
// segments from the end so differing prefixes ("local:", torrent release
// folders, archive specs) still match. The file name must match; -1 when
// nothing does.
func FocusIndex(items []Item, focus string) int {
	fs := originSegments(focus)
	if len(fs) == 0 {
		return -1
	}
	best, bestN := -1, 0
	for i, it := range items {
		if it.Origin == focus {
			return i
		}
		for _, at := range []string{it.Origin, it.Was} { // it may have been moved since
			os := originSegments(at)
			n := 0
			for n < len(fs) && n < len(os) && strings.EqualFold(fs[len(fs)-1-n], os[len(os)-1-n]) {
				n++
			}
			if n > bestN {
				best, bestN = i, n
			}
		}
	}
	return best
}

func originSegments(s string) []string {
	s = strings.NewReplacer("\\", "/", "|", "/").Replace(strings.TrimSpace(s))
	var out []string
	for _, p := range strings.Split(s, "/") {
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

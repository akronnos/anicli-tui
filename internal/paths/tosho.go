package paths

import (
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

// ToshoTargetPrefix marks an AnimeTosho release in selections, lists and CLI
// arguments: "tosho:<id>[|<path inside the torrent>]". The release is still
// a torrent (TargetNyaa): AnimeTosho only supplies its search and .torrent.
const ToshoTargetPrefix = "tosho:"

const toshoAltPrefix = "animetosho:"

var (
	reToshoID       = regexp.MustCompile(`^\d{1,12}$`)
	reToshoViewID   = regexp.MustCompile(`^/view/(\d{1,12})/?$`)
	reToshoDownload = regexp.MustCompile(`^/download/(\d{1,12})(?:/torrent)?/?$`)
)

// ToshoSource is a parsed reference to an AnimeTosho release.
type ToshoSource struct {
	// ID is the AnimeTosho NEW (animetosho.net) release ID; 0 when only a
	// legacy slug link is known ("…/view/<slug>.n<nyaa id>"), which the
	// site resolves to an ID on request.
	ID int64
	// Link is the legacy slug link, set only when ID is 0.
	Link string
}

// Canonical returns the source spec stored in targets: "tosho:<id>", or
// "tosho:<link>" for a legacy link that still needs resolving.
func (s ToshoSource) Canonical() string {
	if s.ID > 0 {
		return ToshoTargetPrefix + strconv.FormatInt(s.ID, 10)
	}
	return ToshoTargetPrefix + s.Link
}

// ToshoViewURL is the release page of an AnimeTosho NEW release.
func ToshoViewURL(id int64) string {
	return "https://animetosho.net/view/" + strconv.FormatInt(id, 10)
}

// Label is a short human name for the release when its title is unknown.
func (s ToshoSource) Label() string {
	if s.ID > 0 {
		return "AnimeTosho #" + strconv.FormatInt(s.ID, 10)
	}
	if u, err := url.Parse(s.Link); err == nil {
		if base := strings.TrimSpace(strings.TrimSuffix(u.Path, "/")); base != "" {
			if i := strings.LastIndexByte(base, '/'); i >= 0 {
				base = base[i+1:]
			}
			if base != "" {
				return base
			}
		}
	}
	return s.Link
}

// hasToshoPrefix reports whether raw starts with "tosho:" or "animetosho:"
// (any case) and returns what follows it.
func hasToshoPrefix(raw string) (rest string, ok bool) {
	low := strings.ToLower(raw)
	for _, p := range []string{ToshoTargetPrefix, toshoAltPrefix} {
		if strings.HasPrefix(low, p) {
			return raw[len(p):], true
		}
	}
	return "", false
}

// HasToshoPrefix reports whether raw is written as an AnimeTosho target
// ("tosho:…" or "animetosho:…"), valid or not.
func HasToshoPrefix(raw string) bool {
	_, ok := hasToshoPrefix(strings.TrimSpace(raw))
	return ok
}

// isToshoHost reports whether host serves AnimeTosho pages. animetosho.org
// is the legacy site; its links are only usable through animetosho.net,
// which redirects them to the new IDs.
func isToshoHost(host string) (legacy, ok bool) {
	h := strings.TrimPrefix(strings.ToLower(host), "www.")
	switch h {
	case "animetosho.net", "feed.animetosho.net":
		return false, true
	case "animetosho.org", "feed.animetosho.org":
		return true, true
	}
	return false, false
}

// ParseToshoSource recognizes an AnimeTosho release reference without any
// network access:
//   - "tosho:<id>" / "animetosho:<id>"
//   - https://animetosho.net/view/<id>
//   - https://animetosho.net/download/<id>/torrent
//   - https://feed.animetosho.net/json?show=torrent&id=<id>
//   - legacy slug links (animetosho.org or .net "/view/<slug>.n<nyaa id>"),
//     returned with ID 0 for the site to resolve.
//
// Either prefix may also wrap one of these links ("tosho:https://…").
func ParseToshoSource(raw string) (ToshoSource, bool) {
	s := strings.TrimSpace(raw)
	if rest, ok := hasToshoPrefix(s); ok {
		s = strings.TrimSpace(rest)
		if reToshoID.MatchString(s) {
			if id, err := strconv.ParseInt(s, 10, 64); err == nil && id > 0 {
				return ToshoSource{ID: id}, true
			}
			return ToshoSource{}, false
		}
	}
	low := strings.ToLower(s)
	if !strings.HasPrefix(low, "https://") && !strings.HasPrefix(low, "http://") {
		return ToshoSource{}, false
	}
	u, err := url.Parse(s)
	if err != nil {
		return ToshoSource{}, false
	}
	legacy, ok := isToshoHost(u.Hostname())
	if !ok {
		return ToshoSource{}, false
	}
	p := u.EscapedPath()
	if !legacy {
		if m := reToshoViewID.FindStringSubmatch(p); m != nil {
			return toshoIDSource(m[1])
		}
		if m := reToshoDownload.FindStringSubmatch(p); m != nil {
			return toshoIDSource(m[1])
		}
		if strings.TrimSuffix(p, "/") == "/json" && u.Query().Get("show") == "torrent" {
			if id := strings.TrimSpace(u.Query().Get("id")); reToshoID.MatchString(id) {
				return toshoIDSource(id)
			}
		}
	}
	if strings.HasPrefix(p, "/view/") && len(strings.Trim(p[len("/view/"):], "/")) > 0 {
		link := (&url.URL{Scheme: "https", Host: strings.ToLower(u.Host), Path: u.Path, RawPath: u.RawPath}).String()
		return ToshoSource{Link: link}, true
	}
	return ToshoSource{}, false
}

func toshoIDSource(digits string) (ToshoSource, bool) {
	id, err := strconv.ParseInt(digits, 10, 64)
	if err != nil || id <= 0 {
		return ToshoSource{}, false
	}
	return ToshoSource{ID: id}, true
}

// IsToshoSource reports whether raw names an AnimeTosho release.
func IsToshoSource(raw string) bool {
	_, ok := ParseToshoSource(raw)
	return ok
}

// FormatToshoTarget encodes an AnimeTosho release and an optional path inside
// its torrent. It returns "" when source is not an AnimeTosho reference.
func FormatToshoTarget(source, innerPath string) string {
	ts, ok := ParseToshoSource(source)
	if !ok {
		return ""
	}
	inner := strings.Trim(strings.ReplaceAll(innerPath, "\\", "/"), "/")
	encoded := escapePipeSpec(ts.Canonical())
	if inner != "" {
		encoded += "|" + inner
	}
	return encoded
}

// IsToshoTorrent reports whether a torrent source comes from AnimeTosho: one
// of its releases, or a .torrent URL on one of its hosts (storage.…).
func IsToshoTorrent(source string) bool {
	s := strings.TrimSpace(source)
	if HasToshoPrefix(s) || IsToshoSource(s) {
		return true
	}
	low := strings.ToLower(s)
	if !strings.HasPrefix(low, "https://") && !strings.HasPrefix(low, "http://") {
		return false
	}
	u, err := url.Parse(s)
	if err != nil {
		return false
	}
	h := strings.ToLower(u.Hostname())
	for _, d := range []string{"animetosho.net", "animetosho.org"} {
		if h == d || strings.HasSuffix(h, "."+d) {
			return true
		}
	}
	return false
}

// TorrentSourceBadge is the selection badge of a torrent target's source:
// "[Tosho]" for AnimeTosho, "[Nyaa]" for everything else (Nyaa IDs and
// links, magnets, other .torrent files).
func TorrentSourceBadge(source string) string {
	if IsToshoTorrent(source) {
		return "[Tosho]"
	}
	return "[Nyaa]"
}

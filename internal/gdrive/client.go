// Package gdrive makes rclone remotes of Google Drive: it signs in with rclone
// and keeps what Google wants to know of who asks.
package gdrive

import (
	"cmp"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"anicli-tui/internal/config"
	"anicli-tui/internal/host"
	"anicli-tui/internal/i18n"
)

// Client is an OAuth client ID of Google, and its secret. A blank one stands
// for rclone's own, which everybody shares.
type Client struct{ ID, Secret string }

// idEnd is what Google ends them with.
const idEnd = ".apps.googleusercontent.com"

// Name is its ID without the ending that they all have.
func (c Client) Name() string { return strings.TrimSuffix(c.ID, idEnd) }

// Short is enough of its ID to tell it from others.
func (c Client) Short() string {
	id := c.Name()
	if number, rest, ok := strings.Cut(id, "-"); ok && len(rest) > 6 {
		return number + "-" + rest[:6] + "…"
	}
	return id
}

// ParseClient reads the file that Google gives for a client, which it calls
// client_secret_<ID>.json.
func ParseClient(data []byte) (Client, error) {
	type client struct {
		ID        string   `json:"client_id"`
		Secret    string   `json:"client_secret"`
		Redirects []string `json:"redirect_uris"`
	}
	var file struct {
		client
		Type      string  `json:"type"`
		Installed *client `json:"installed"`
		Web       *client `json:"web"`
	}
	if err := json.Unmarshal(data, &file); err != nil {
		return Client{}, i18n.Error("that isn't the client_secret.json that Google gives")
	}
	got := file.client
	switch {
	case file.Type == "service_account":
		return Client{}, i18n.Error("that is the key of a service account: make an OAuth client ID, of the type Desktop app, and use its file")
	case file.Installed != nil:
		got = *file.Installed
	case file.Web != nil:
		got = *file.Web
		if !slices.Contains(got.Redirects, returnTo) {
			return Client{}, i18n.Errorf("that client is of the type Web, and Google wouldn't return to rclone: make one of the type Desktop app, or let it return to %s and download the file again", returnTo)
		}
	}
	c := Client{strings.TrimSpace(got.ID), strings.TrimSpace(got.Secret)}
	switch {
	case c.ID == "":
		return Client{}, i18n.Error("that isn't the client_secret.json that Google gives")
	case c.Secret == "":
		return Client{}, i18n.Error("that file has no secret, which Google only gives when it is made: add a secret to the client at Google, and download the file then")
	}
	return c, nil
}

// ReadClient takes a client as it is typed or pasted: the path of its file, or
// of the folder that has it, what the file has, or the ID and the secret.
func ReadClient(typed string) (Client, error) {
	typed = strings.TrimSpace(typed)
	if strings.HasPrefix(typed, "{") {
		return ParseClient([]byte(typed))
	}
	if words := strings.Fields(typed); len(words) > 0 && strings.HasSuffix(words[0], idEnd) {
		if len(words) != 2 {
			return Client{}, i18n.Error("type the client ID and its secret, with a space between them")
		}
		return Client{words[0], words[1]}, nil
	}
	p := config.TypedPath(typed)
	if p == "" {
		return Client{}, i18n.Error("say where client_secret.json is, or paste what it has")
	}
	info, err := os.Stat(p)
	if err == nil && info.IsDir() {
		found := clientsIn(p)
		if len(found) == 0 {
			return Client{}, i18n.Errorf("%s has no client_secret.json", p)
		}
		p = found[0].File
	}
	data, err := readFile(p)
	if err != nil {
		return Client{}, err
	}
	return ParseClient(data)
}

// readFile reads as much as a client's file can have.
func readFile(p string) ([]byte, error) {
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, 64<<10))
}

// Known is a client that this device has, and where it is from.
type Known struct {
	Client
	Remote string // it is that of this remote
	File   string // or it is in this file
}

// clientsIn are those whose files are in dir, the newest first.
func clientsIn(dir string) (out []Known) {
	files, _ := filepath.Glob(filepath.Join(dir, "client_secret*.json"))
	at := make(map[string]int64)
	for _, f := range files {
		data, err := readFile(f)
		if err != nil {
			continue
		}
		c, err := ParseClient(data)
		if info, serr := os.Stat(f); err == nil && serr == nil {
			at[f] = info.ModTime().UnixNano()
			out = append(out, Known{Client: c, File: f})
		}
	}
	slices.SortStableFunc(out, func(a, b Known) int { return cmp.Compare(at[b.File], at[a.File]) })
	return out
}

// Downloaded are the clients whose files are where browsers of this device
// save what they download, or in dirs.
func Downloaded(dirs ...string) (out []Known) {
	if home, err := os.UserHomeDir(); err == nil {
		dirs = append(dirs, filepath.Join(home, "Downloads"), filepath.Join(home, "storage", "downloads"))
	}
	if d := os.Getenv("XDG_DOWNLOAD_DIR"); d != "" {
		dirs = append(dirs, d)
	}
	if host.WSL() {
		windows, _ := filepath.Glob(WindowsUsers + "/*/Downloads")
		dirs = append(dirs, windows...)
	}
	for _, dir := range dirs {
		if dir != "" {
			out = append(out, clientsIn(dir)...)
		}
	}
	return Distinct(out)
}

// WindowsUsers has the folders of the users of Windows under WSL. Tests
// replace it.
var WindowsUsers = "/mnt/c/Users"

// Distinct leaves each client once, where it is first.
func Distinct(all []Known) (out []Known) {
	for _, k := range all {
		if !slices.ContainsFunc(out, func(o Known) bool { return o.Client == k.Client }) {
			out = append(out, k)
		}
	}
	return out
}

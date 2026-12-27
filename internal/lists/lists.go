package lists

import (
	"bufio"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"anicli-tui/internal/config"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/paths"
)

type SavedList struct {
	Name     string
	Path     string
	Count    int
	Modified time.Time
}

// ResolvePath resolves either a literal file path or a saved list name in
// config.ListsDir().
func ResolvePath(nameOrPath string) string {
	s := strings.TrimSpace(nameOrPath)
	if s == "" {
		return ""
	}
	if strings.ContainsRune(s, filepath.Separator) || strings.ContainsRune(s, '/') {
		return s
	}
	if _, err := os.Stat(s); err == nil {
		return s
	}
	if strings.HasSuffix(strings.ToLower(s), ".txt") || strings.HasSuffix(strings.ToLower(s), ".list") {
		candidate := filepath.Join(config.ListsDir(), s)
		if _, err := os.Stat(candidate); err == nil {
			return candidate
		}
		return s
	}
	return filepath.Join(config.ListsDir(), paths.SafeName(s)+".txt")
}

// Load reads a plain-text download list (one target per line, `#` comments,
// blank lines ignored), preserving order and removing exact duplicates.
func Load(filePath string) ([]string, error) {
	return loadFromExactPath(ResolvePath(filePath))
}

func loadFromExactPath(resolved string) ([]string, error) {
	f, err := os.Open(resolved)
	if err != nil {
		return nil, i18n.Errorf("open list %s: %w", resolved, err)
	}
	defer f.Close()

	items, err := ParseReader(f)
	if err != nil {
		return nil, i18n.Errorf("read list file %s: %w", resolved, err)
	}
	return items, nil
}

// ParseReader parses plain-text target entries from r, preserving order and
// removing comments, blank lines, and exact duplicates.
func ParseReader(r io.Reader) ([]string, error) {
	seen := make(map[string]struct{})
	var items []string
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		item := paths.NormalizeTargetLine(sc.Text())
		if item == "" {
			continue
		}
		if _, dup := seen[item]; dup {
			continue
		}
		seen[item] = struct{}{}
		items = append(items, item)
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return items, nil
}

// ParseBytes parses plain-text target entries from data using ParseReader.
func ParseBytes(data []byte) ([]string, error) {
	return ParseReader(strings.NewReader(string(data)))
}

// FormatBytes formats normalized list items into canonical UTF-8 file contents.
func FormatBytes(items []string) ([]byte, int) {
	return formatListContent(i18n.T("# aniCLI download list (one path per line; takes local: and remote: too)"), items)
}

func formatListContent(header string, items []string) ([]byte, int) {
	var b strings.Builder
	b.WriteString(header)
	if !strings.HasSuffix(header, "\n") {
		b.WriteByte('\n')
	}
	seen := make(map[string]struct{}, len(items))
	count := 0
	for _, it := range items {
		norm := paths.NormalizeTargetLine(it)
		if norm == "" {
			continue
		}
		if _, dup := seen[norm]; dup {
			continue
		}
		seen[norm] = struct{}{}
		b.WriteString(norm)
		b.WriteByte('\n')
		count++
	}
	return []byte(b.String()), count
}

// Save writes a plain-text download list atomically.
func Save(filePath string, items []string) (string, error) {
	resolved := ResolvePath(filePath)
	data, _ := formatListContent(i18n.T("# aniCLI download list (one path per line; takes local: and remote: too)"), items)
	if err := config.WriteFileSecure(resolved, data); err != nil {
		return "", err
	}
	return resolved, nil
}

// Import loads entries from an external plain-text file and saves or merges
// them into config.ListsDir().
func Import(srcPath, destName string, merge bool) (string, int, error) {
	src := paths.ExpandLocalPath(srcPath)
	if src == "" {
		return "", 0, i18n.Errorf("enter the list file to import")
	}
	items, err := loadFromExactPath(src)
	if err != nil {
		return "", 0, err
	}
	if len(items) == 0 {
		return "", 0, i18n.Errorf("%s has no valid items", src)
	}

	name := strings.TrimSpace(destName)
	if name == "" {
		base := filepath.Base(src)
		ext := filepath.Ext(base)
		name = strings.TrimSuffix(base, ext)
	}
	var targetPath string
	if strings.ContainsRune(name, filepath.Separator) || strings.ContainsRune(name, '/') {
		targetPath = paths.ExpandLocalPath(name)
	} else {
		clean := name
		if strings.HasSuffix(strings.ToLower(clean), ".txt") || strings.HasSuffix(strings.ToLower(clean), ".list") {
			clean = strings.TrimSuffix(clean, filepath.Ext(clean))
		}
		safe := paths.SafeName(clean)
		if safe == "" {
			safe = i18n.T("list##file")
		}
		targetPath = filepath.Join(config.ListsDir(), safe+".txt")
	}

	if merge {
		return Add(targetPath, items)
	}
	savedPath, err := Save(targetPath, items)
	if err != nil {
		return "", 0, err
	}
	return savedPath, len(items), nil
}

// Export writes a saved list to an external plain-text file (0644 atomic write).
// If destPath points to a directory, <list>.txt is created inside it.
func Export(nameOrPath, destPath string) (string, int, error) {
	items, err := Load(nameOrPath)
	if err != nil {
		return "", 0, err
	}
	dest := paths.ExpandLocalPath(destPath)
	if dest == "" {
		return "", 0, i18n.Errorf("enter the file or folder to export to")
	}
	baseName := strings.TrimSpace(nameOrPath)
	baseName = strings.TrimSuffix(filepath.Base(baseName), filepath.Ext(baseName))
	if baseName == "" || baseName == "." {
		baseName = i18n.T("list##file")
	}
	if strings.HasSuffix(dest, "/") || strings.HasSuffix(dest, string(filepath.Separator)) {
		dest = filepath.Join(dest, paths.SafeName(baseName)+".txt")
	} else if info, serr := os.Stat(dest); serr == nil && info.IsDir() {
		dest = filepath.Join(dest, paths.SafeName(baseName)+".txt")
	}

	dir := filepath.Dir(dest)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", 0, i18n.Errorf("create directory %s: %w", dir, err)
	}
	data, count := formatListContent(i18n.T("# List exported by aniCLI (Anitsu / local: / remote:)"), items)
	tmp, err := os.CreateTemp(dir, ".export-*")
	if err != nil {
		return "", 0, i18n.Errorf("create temporary file: %w", err)
	}
	tmpName := tmp.Name()
	if err := tmp.Chmod(0o644); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return "", 0, err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return "", 0, err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return "", 0, err
	}
	if err := os.Rename(tmpName, dest); err != nil {
		_ = os.Remove(tmpName)
		return "", 0, err
	}
	return dest, count, nil
}

// ExportToWriter streams a saved list in plain-text format to w.
func ExportToWriter(nameOrPath string, w io.Writer) (int, error) {
	items, err := Load(nameOrPath)
	if err != nil {
		return 0, err
	}
	data, count := formatListContent(i18n.T("# List exported by aniCLI (Anitsu / local: / remote:)"), items)
	if _, err := w.Write(data); err != nil {
		return 0, err
	}
	return count, nil
}

func Add(filePath string, entries []string) (string, int, error) {
	resolved := ResolvePath(filePath)
	existing, err := Load(resolved)
	if err != nil && !os.IsNotExist(err) {
		// If file doesn't exist yet, start empty.
		if _, statErr := os.Stat(resolved); statErr != nil {
			existing = nil
		} else {
			return "", 0, err
		}
	}
	combined := append(existing, entries...)
	savedPath, err := Save(resolved, combined)
	if err != nil {
		return "", 0, err
	}
	reloaded, _ := Load(savedPath)
	return savedPath, len(reloaded), nil
}

func Remove(filePath string, targets []string) (int, error) {
	resolved := ResolvePath(filePath)
	existing, err := Load(resolved)
	if err != nil {
		return 0, err
	}
	drop := make(map[string]struct{}, len(targets))
	for _, t := range targets {
		if norm := paths.NormalizeTargetLine(t); norm != "" {
			drop[norm] = struct{}{}
		}
	}
	kept := make([]string, 0, len(existing))
	removed := 0
	for _, it := range existing {
		if _, ok := drop[it]; ok {
			removed++
			continue
		}
		kept = append(kept, it)
	}
	if _, err := Save(resolved, kept); err != nil {
		return 0, err
	}
	return removed, nil
}

func Delete(filePath string) error {
	resolved := ResolvePath(filePath)
	return os.Remove(resolved)
}

func ListSaved() ([]SavedList, error) {
	dir := config.ListsDir()
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []SavedList
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		full := filepath.Join(dir, name)
		info, err := e.Info()
		if err != nil {
			continue
		}
		items, _ := Load(full)
		display := strings.TrimSuffix(name, filepath.Ext(name))
		out = append(out, SavedList{
			Name:     display,
			Path:     full,
			Count:    len(items),
			Modified: info.ModTime(),
		})
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].Modified.After(out[j].Modified)
	})
	return out, nil
}

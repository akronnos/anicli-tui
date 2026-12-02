package lists

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"anicli-tui/internal/config"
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

// Load reads a plain-text download list (one remote path per line, `#` comments,
// blank lines ignored), preserving order and removing exact duplicates.
func Load(filePath string) ([]string, error) {
	resolved := ResolvePath(filePath)
	f, err := os.Open(resolved)
	if err != nil {
		return nil, fmt.Errorf("abrir lista %s: %w", resolved, err)
	}
	defer f.Close()

	seen := make(map[string]struct{})
	var items []string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		line := strings.TrimRight(sc.Text(), "\r\n")
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		// Keep any meaningful trailing space on Anitsu folder names unless the whole
		// line was indented, while trimming leading spaces and slashes.
		item := strings.TrimLeft(line, " \t/")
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
		return nil, fmt.Errorf("ler lista %s: %w", resolved, err)
	}
	return items, nil
}

// Save writes a plain-text download list atomically.
func Save(filePath string, items []string) (string, error) {
	resolved := ResolvePath(filePath)
	var b strings.Builder
	b.WriteString("# Lista de downloads aniCLI (um caminho remoto por linha)\n")
	seen := make(map[string]struct{}, len(items))
	for _, it := range items {
		it = strings.TrimLeft(strings.TrimRight(it, "\r\n"), " \t/")
		if it == "" || strings.HasPrefix(it, "#") {
			continue
		}
		if _, dup := seen[it]; dup {
			continue
		}
		seen[it] = struct{}{}
		b.WriteString(it)
		b.WriteByte('\n')
	}
	if err := config.WriteFileSecure(resolved, []byte(b.String())); err != nil {
		return "", err
	}
	return resolved, nil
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
		drop[strings.TrimLeft(strings.TrimRight(t, "\r\n"), " \t/")] = struct{}{}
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

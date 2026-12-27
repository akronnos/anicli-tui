package paths

import (
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"anicli-tui/internal/i18n"
)

// LayoutNode represents one row in the hierarchical container / download folder tree.
type LayoutNode struct {
	Depth        int
	IsRoot       bool
	IsFolder     bool
	IsEmptyDir   bool
	IsCustom     bool
	FolderPath   string // slash-separated relative path inside container/output root
	Name         string
	Badge        string // [Anitsu], [World], [Rem], [Local], [Nyaa], [Tosho], [Folder]
	RawTarget    string // populated on leaf targets and empty mkdir: folders
	Detail       string
	DestOverride string
}

// LayoutTree represents the full planned folder structure for a set of targets.
type LayoutTree struct {
	Nodes         []LayoutNode
	Folders       []string // sorted unique relative folder paths in the tree
	CommonRoot    string
	ContainerName string
	Bucket        string
	CustomCount   int
}

func looksLikeLayoutFilePath(p string) bool {
	ext := strings.ToLower(path.Ext(strings.TrimSpace(p)))
	switch ext {
	case ".mkv", ".mp4", ".m4v", ".avi", ".webm", ".mov", ".ts", ".m2ts", ".mpg", ".mpeg", ".wmv", ".flv", ".ogm",
		".flac", ".mp3", ".aac", ".m4a", ".opus", ".ogg", ".wav", ".ac3", ".dts", ".mka",
		".srt", ".ass", ".ssa", ".vtt", ".sub", ".idx", ".sup", ".pgs",
		".jpg", ".jpeg", ".png", ".webp", ".gif", ".bmp", ".svg",
		".nfo", ".txt", ".md", ".xml", ".json", ".sfv", ".md5", ".sha256",
		".zip", ".rar", ".7z", ".tar", ".gz", ".xz", ".bz2", ".enc",
		".cbz", ".cbr", ".pdf", ".epub", ".ttf", ".otf", ".ttc":
		return true
	}
	return false
}

// TargetSourceOnly returns rawTarget without any "=> dest" override, along with
// its display leaf name and whether it represents a single file rather than a folder.
func TargetSourceOnly(rawTarget string) (srcOnly, leaf string, isFile bool) {
	pt := ParseTarget(rawTarget)
	switch pt.Kind {
	case TargetDir:
		dp := CleanDestOverride(pt.DirPath)
		return FormatDirTarget(dp), path.Base(dp), false
	case TargetLocal:
		clean := filepath.Clean(pt.LocalPath)
		srcOnly = FormatLocalTarget(clean)
		leaf = strings.TrimSpace(filepath.Base(clean))
		if info, err := os.Stat(clean); err == nil {
			isFile = !info.IsDir()
		} else {
			isFile = looksLikeLayoutFilePath(leaf)
		}
	case TargetRemotePartial:
		srcOnly = FormatRemotePartialTarget(pt.RemoteArchive, pt.InnerPath)
		if pt.InnerPath != "" {
			leaf = path.Base(pt.InnerPath)
			isFile = !strings.ContainsAny(pt.InnerPath, "*?[") && looksLikeLayoutFilePath(leaf)
		} else {
			base := path.Base(strings.TrimRight(strings.ReplaceAll(pt.RemoteArchive, "\\", "/"), "/"))
			leaf = strings.TrimSuffix(strings.TrimSuffix(base, ".enc"), ".tar")
		}
	case TargetNyaa:
		srcOnly = FormatNyaaTarget(pt.NyaaSource, pt.InnerPath)
		if pt.InnerPath != "" {
			leaf = path.Base(pt.InnerPath)
			isFile = !strings.ContainsAny(pt.InnerPath, "*?[") && looksLikeLayoutFilePath(leaf)
		} else {
			leaf = SafeName(formatNyaaSourceLabel(pt.NyaaSource))
		}
	default:
		srcOnly = pt.AnitsuPath
		trimmed := strings.TrimRight(pt.AnitsuPath, "/")
		if trimmed != "" {
			leaf = path.Base(trimmed)
			isFile = looksLikeLayoutFilePath(leaf)
		}
	}
	if leaf == "." || leaf == "/" {
		leaf = ""
	}
	return srcOnly, leaf, isFile
}

// TargetContainerPath returns the clean source spec (without "=> dest"),
// the resulting relative path inside the container / download folder, and
// whether that target places a single file or a directory tree.
func TargetContainerPath(rawTarget string) (srcOnly, containerRel string, isFile bool) {
	pt := ParseTarget(rawTarget)
	srcOnly, leaf, isFile := TargetSourceOnly(rawTarget)
	if pt.Kind == TargetDir {
		return srcOnly, CleanDestOverride(pt.DirPath), false
	}
	if pt.DestOverride != "" {
		dest := CleanDestOverride(pt.DestOverride)
		if isFile {
			srcExt := strings.ToLower(path.Ext(leaf))
			destExt := strings.ToLower(path.Ext(dest))
			if srcExt != "" && destExt != "" && strings.EqualFold(srcExt, destExt) {
				return srcOnly, dest, true
			}
			if leaf != "" {
				return srcOnly, sanitizeSlashPath(path.Join(dest, leaf)), true
			}
		}
		return srcOnly, dest, false
	}

	switch pt.Kind {
	case TargetAnitsu:
		trimmed := strings.Trim(strings.ReplaceAll(pt.AnitsuPath, "\\", "/"), "/")
		if trimmed == "" {
			return srcOnly, "", isFile
		}
		if isFile {
			plan := BuildPlan([]PlannedItem{{RemotePath: trimmed}})
			if len(plan.Items) > 0 {
				return srcOnly, cleanSlashRel(plan.Items[0].RelPath), true
			}
			return srcOnly, SafeName(leaf), true
		}
		plan := BuildPlan([]PlannedItem{{RemotePath: trimmed + "/__layout_probe"}})
		if len(plan.Items) > 0 {
			dir := path.Dir(plan.Items[0].RelPath)
			if dir != "." && dir != "/" {
				return srcOnly, cleanSlashRel(dir), false
			}
		}
		return srcOnly, SafeName(leaf), false
	case TargetRemotePartial:
		if pt.InnerPath != "" {
			clean := sanitizeSlashPath(pt.InnerPath)
			if strings.ContainsAny(pt.InnerPath, "*?[") {
				clean = sanitizeSlashPath(path.Dir(pt.InnerPath))
				if clean == "." {
					clean = ""
				}
			}
			return srcOnly, clean, isFile
		}
		return srcOnly, SafeName(leaf), false
	case TargetNyaa:
		if pt.InnerPath != "" {
			return srcOnly, sanitizeSlashPath(pt.InnerPath), isFile
		}
		return srcOnly, SafeName(leaf), false
	case TargetLocal:
		return srcOnly, SafeName(leaf), isFile
	}
	return srcOnly, SafeName(leaf), isFile
}

// SetTargetDest rewrites rawTarget with newDest as its "=> dest" override (or
// removes the override when newDest is empty). For TargetDir entries, an empty
// newDest drops the entry (returns "").
func SetTargetDest(rawTarget, newDest string) string {
	pt := ParseTarget(rawTarget)
	clean := CleanDestOverride(newDest)
	if pt.Kind == TargetDir {
		return FormatDirTarget(clean)
	}
	srcOnly, _, _ := TargetSourceOnly(rawTarget)
	if srcOnly == "" {
		return ""
	}
	if clean == "" {
		return srcOnly
	}
	return srcOnly + " => " + clean
}

// TargetDirPath returns the directory component inside the container where rawTarget lands.
func TargetDirPath(rawTarget string) string {
	_, rel, isFile := TargetContainerPath(rawTarget)
	if !isFile {
		return rel
	}
	dir := path.Dir(rel)
	if dir == "." || dir == "/" {
		return ""
	}
	return dir
}

// DeduplicateTargets keeps sorted unique normalized target strings.
func DeduplicateTargets(targets []string) []string {
	seen := make(map[string]struct{}, len(targets))
	out := make([]string, 0, len(targets))
	for _, t := range targets {
		norm := NormalizeTargetLine(t)
		if norm == "" {
			continue
		}
		if _, dup := seen[norm]; dup {
			continue
		}
		seen[norm] = struct{}{}
		out = append(out, norm)
	}
	sort.Slice(out, func(i, j int) bool { return NaturalCompare(out[i], out[j]) < 0 })
	return out
}

// LayoutPruneRedundantDirs drops explicit "mkdir:X" entries only when real content
// items already live at or directly beneath folder X.
func LayoutPruneRedundantDirs(targets []string) []string {
	contentDirs := make([]string, 0, len(targets))
	for _, raw := range targets {
		pt := ParseTarget(raw)
		if pt.Kind == TargetDir {
			continue
		}
		dir := TargetDirPath(raw)
		if dir != "" {
			contentDirs = append(contentDirs, dir)
		}
	}
	out := make([]string, 0, len(targets))
	for _, raw := range targets {
		pt := ParseTarget(raw)
		if pt.Kind != TargetDir {
			out = append(out, raw)
			continue
		}
		covered := false
		dl := strings.ToLower(pt.DirPath)
		for _, cd := range contentDirs {
			cl := strings.ToLower(cd)
			if cl == dl || strings.HasPrefix(cl, dl+"/") {
				covered = true
				break
			}
		}
		if !covered && pt.DirPath != "" {
			out = append(out, FormatDirTarget(pt.DirPath))
		}
	}
	return DeduplicateTargets(out)
}

// LayoutCreateFolder adds a new custom folder (relative to root) to the layout.
func LayoutCreateFolder(targets []string, folderPath string) ([]string, string) {
	clean := CleanDestOverride(folderPath)
	if clean == "" {
		return DeduplicateTargets(targets), ""
	}
	dirTarget := FormatDirTarget(clean)
	next := append([]string(nil), targets...)
	hasAlready := false
	cleanLow := strings.ToLower(clean)
	for _, raw := range next {
		pt := ParseTarget(raw)
		if pt.Kind == TargetDir && strings.EqualFold(pt.DirPath, clean) {
			hasAlready = true
			break
		}
		if pt.Kind != TargetDir {
			cd := strings.ToLower(TargetDirPath(raw))
			if cd == cleanLow || strings.HasPrefix(cd, cleanLow+"/") {
				hasAlready = true
				break
			}
		}
	}
	if !hasAlready {
		next = append(next, dirTarget)
	}
	return DeduplicateTargets(next), clean
}

// ResolveFolderRename computes the destination path when renaming oldFolder to newNameOrPath.
// When newNameOrPath has no slash separators, only the leaf folder name is replaced cleanly.
func ResolveFolderRename(oldFolder, newNameOrPath string) string {
	oldClean := CleanDestOverride(oldFolder)
	trimmedNew := strings.TrimSpace(strings.ReplaceAll(newNameOrPath, "\\", "/"))
	trimmedNew = strings.Trim(trimmedNew, "/")
	if trimmedNew == "" {
		return ""
	}
	if !strings.ContainsRune(trimmedNew, '/') {
		leaf := SafeName(trimmedNew)
		if leaf == "" {
			return ""
		}
		if oldClean == "" {
			return leaf
		}
		parent := path.Dir(oldClean)
		if parent == "." || parent == "/" {
			return leaf
		}
		return CleanDestOverride(path.Join(parent, leaf))
	}
	return CleanDestOverride(trimmedNew)
}

// LayoutRenameFolder renames oldFolder (across all nested content targets and empty folders)
// to newNameOrPath (either a new leaf folder name or full path with '/').
func LayoutRenameFolder(targets []string, oldFolder, newNameOrPath string) ([]string, int) {
	oldClean := CleanDestOverride(oldFolder)
	if oldClean == "" {
		return DeduplicateTargets(targets), 0
	}
	targetNew := ResolveFolderRename(oldClean, newNameOrPath)
	if targetNew == "" || strings.EqualFold(oldClean, targetNew) && oldClean == targetNew {
		return DeduplicateTargets(targets), 0
	}

	oldLow := strings.ToLower(oldClean)
	changed := 0
	out := make([]string, 0, len(targets))
	for _, raw := range targets {
		pt := ParseTarget(raw)
		if pt.Kind == TargetDir {
			cur := pt.DirPath
			curLow := strings.ToLower(cur)
			if curLow == oldLow {
				out = append(out, FormatDirTarget(targetNew))
				changed++
			} else if strings.HasPrefix(curLow, oldLow+"/") {
				out = append(out, FormatDirTarget(targetNew+cur[len(oldClean):]))
				changed++
			} else {
				out = append(out, raw)
			}
			continue
		}

		srcOnly, containerRel, isFile := TargetContainerPath(raw)
		curDir := containerRel
		fileBase := ""
		if isFile {
			curDir = path.Dir(containerRel)
			if curDir == "." || curDir == "/" {
				curDir = ""
			}
			fileBase = path.Base(containerRel)
		}
		curLow := strings.ToLower(curDir)
		var nextDir string
		if curLow == oldLow {
			nextDir = targetNew
		} else if strings.HasPrefix(curLow, oldLow+"/") {
			nextDir = targetNew + curDir[len(oldClean):]
		} else {
			out = append(out, raw)
			continue
		}

		changed++
		if isFile && fileBase != "" {
			_, srcLeaf, _ := TargetSourceOnly(raw)
			if strings.EqualFold(fileBase, srcLeaf) && fileBase == srcLeaf {
				out = append(out, SetTargetDest(srcOnly, nextDir))
			} else {
				out = append(out, SetTargetDest(srcOnly, path.Join(nextDir, fileBase)))
			}
		} else {
			out = append(out, SetTargetDest(srcOnly, nextDir))
		}
	}
	return LayoutPruneRedundantDirs(out), changed
}

// LayoutUnwrapFolder lifts all items inside folderPath one directory level up
// (removing the folderPath directory segment from nested targets).
func LayoutUnwrapFolder(targets []string, folderPath string) ([]string, int) {
	oldClean := CleanDestOverride(folderPath)
	if oldClean == "" {
		return DeduplicateTargets(targets), 0
	}
	parent := path.Dir(oldClean)
	if parent == "." || parent == "/" {
		parent = ""
	}
	oldLow := strings.ToLower(oldClean)
	changed := 0
	out := make([]string, 0, len(targets))

	liftRel := func(rel string) (string, bool) {
		relLow := strings.ToLower(rel)
		if relLow == oldLow {
			if parent == "" {
				return "", false
			}
			return parent, true
		}
		if strings.HasPrefix(relLow, oldLow+"/") {
			suffix := strings.TrimLeft(rel[len(oldClean):], "/")
			if parent == "" {
				return suffix, true
			}
			return CleanDestOverride(path.Join(parent, suffix)), true
		}
		return rel, false
	}

	for _, raw := range targets {
		pt := ParseTarget(raw)
		if pt.Kind == TargetDir {
			if nextDir, ok := liftRel(pt.DirPath); ok {
				changed++
				if nextDir != "" {
					out = append(out, FormatDirTarget(nextDir))
				}
			} else {
				out = append(out, raw)
			}
			continue
		}

		srcOnly, containerRel, isFile := TargetContainerPath(raw)
		if isFile {
			curDir := path.Dir(containerRel)
			if curDir == "." || curDir == "/" {
				curDir = ""
			}
			nextDir, ok := liftRel(curDir)
			if !ok {
				out = append(out, raw)
				continue
			}
			changed++
			fileBase := path.Base(containerRel)
			_, srcLeaf, _ := TargetSourceOnly(raw)
			if nextDir == "" {
				if fileBase == srcLeaf {
					// Already defaults to container root unless default target path was nested.
					_, defRel, _ := TargetContainerPath(srcOnly)
					if defRel == fileBase {
						out = append(out, srcOnly)
					} else {
						out = append(out, SetTargetDest(srcOnly, fileBase))
					}
				} else {
					out = append(out, SetTargetDest(srcOnly, fileBase))
				}
			} else if fileBase == srcLeaf {
				out = append(out, SetTargetDest(srcOnly, nextDir))
			} else {
				out = append(out, SetTargetDest(srcOnly, path.Join(nextDir, fileBase)))
			}
			continue
		}

		if nextDir, ok := liftRel(containerRel); ok {
			changed++
			if nextDir == "" {
				out = append(out, srcOnly)
			} else {
				out = append(out, SetTargetDest(srcOnly, nextDir))
			}
		} else {
			out = append(out, raw)
		}
	}
	return LayoutPruneRedundantDirs(out), changed
}

// LayoutWrapAll nests every target cleanly under wrapperFolder (without double
// wrapping items that already start with wrapperFolder + "/").
func LayoutWrapAll(targets []string, wrapperFolder string) ([]string, int) {
	wrap := CleanDestOverride(wrapperFolder)
	if wrap == "" {
		return DeduplicateTargets(targets), 0
	}
	wrapLow := strings.ToLower(wrap)
	changed := 0
	out := make([]string, 0, len(targets))
	for _, raw := range targets {
		pt := ParseTarget(raw)
		if pt.Kind == TargetDir {
			cur := pt.DirPath
			curLow := strings.ToLower(cur)
			if curLow == wrapLow || strings.HasPrefix(curLow, wrapLow+"/") {
				out = append(out, raw)
				continue
			}
			out = append(out, FormatDirTarget(path.Join(wrap, cur)))
			changed++
			continue
		}

		srcOnly, containerRel, isFile := TargetContainerPath(raw)
		if containerRel == "" {
			out = append(out, SetTargetDest(srcOnly, wrap))
			changed++
			continue
		}
		relLow := strings.ToLower(containerRel)
		if relLow == wrapLow || strings.HasPrefix(relLow, wrapLow+"/") {
			out = append(out, raw)
			continue
		}
		if isFile {
			_, srcLeaf, _ := TargetSourceOnly(raw)
			fileDir := path.Dir(containerRel)
			fileBase := path.Base(containerRel)
			if fileDir == "." || fileDir == "/" {
				fileDir = ""
			}
			nextDir := wrap
			if fileDir != "" {
				nextDir = path.Join(wrap, fileDir)
			}
			if fileBase == srcLeaf {
				out = append(out, SetTargetDest(srcOnly, nextDir))
			} else {
				out = append(out, SetTargetDest(srcOnly, path.Join(nextDir, fileBase)))
			}
			changed++
			continue
		}
		out = append(out, SetTargetDest(srcOnly, path.Join(wrap, containerRel)))
		changed++
	}
	return LayoutPruneRedundantDirs(out), changed
}

// LayoutResetFolder clears custom "=> dest" overrides for targets inside folderPath
// (or all targets when folderPath == "").
func LayoutResetFolder(targets []string, folderPath string) ([]string, int) {
	targetClean := CleanDestOverride(folderPath)
	targetLow := strings.ToLower(targetClean)
	changed := 0
	out := make([]string, 0, len(targets))
	for _, raw := range targets {
		pt := ParseTarget(raw)
		if targetClean == "" {
			if pt.Kind == TargetDir {
				changed++
				continue
			}
			if pt.DestOverride != "" {
				srcOnly, _, _ := TargetSourceOnly(raw)
				out = append(out, srcOnly)
				changed++
			} else {
				out = append(out, raw)
			}
			continue
		}

		if pt.Kind == TargetDir {
			curLow := strings.ToLower(pt.DirPath)
			if curLow == targetLow || strings.HasPrefix(curLow, targetLow+"/") {
				changed++
				continue
			}
			out = append(out, raw)
			continue
		}

		if pt.DestOverride == "" {
			out = append(out, raw)
			continue
		}
		curDir := strings.ToLower(TargetDirPath(raw))
		if curDir == targetLow || strings.HasPrefix(curDir, targetLow+"/") {
			srcOnly, _, _ := TargetSourceOnly(raw)
			out = append(out, srcOnly)
			changed++
		} else {
			out = append(out, raw)
		}
	}
	return DeduplicateTargets(out), changed
}

// BuildLayoutTree computes the hierarchical folder/item tree preview for selected targets.
func BuildLayoutTree(targets []string) LayoutTree {
	tree := LayoutTree{
		Nodes: []LayoutNode{{
			Depth:    0,
			IsRoot:   true,
			IsFolder: true,
			Name:     i18n.T("Root of the Container / Output"),
		}},
	}
	if len(targets) == 0 {
		return tree
	}

	type dirEntry struct {
		path       string
		children   map[string]*dirEntry
		items      []LayoutNode
		isEmptyDir bool
		rawDir     string
	}
	root := &dirEntry{children: make(map[string]*dirEntry)}
	ensureDir := func(relDir string) *dirEntry {
		cur := root
		if relDir == "" {
			return cur
		}
		var built []string
		for _, seg := range strings.Split(relDir, "/") {
			if seg == "" {
				continue
			}
			built = append(built, seg)
			child, ok := cur.children[seg]
			if !ok {
				child = &dirEntry{
					path:     strings.Join(built, "/"),
					children: make(map[string]*dirEntry),
				}
				cur.children[seg] = child
			}
			cur = child
		}
		return cur
	}

	customCount := 0
	var planItems []PlannedItem
	for _, raw := range targets {
		pt := ParseTarget(raw)
		badge, label, detail := FormatTargetDisplay(raw)
		if badge == "[Anitsu]" && strings.HasPrefix(label, "[Anitsu] ") {
			label = strings.TrimPrefix(label, "[Anitsu] ")
		}
		_, containerRel, isFile := TargetContainerPath(raw)
		if pt.Kind == TargetDir {
			customCount++
			d := ensureDir(pt.DirPath)
			d.isEmptyDir = true
			d.rawDir = raw
			if pt.DirPath != "" {
				planItems = append(planItems, PlannedItem{RelPath: pt.DirPath, IsDir: true, PreserveRelPath: true})
			}
			continue
		}
		if pt.DestOverride != "" {
			customCount++
		}
		dirPath := containerRel
		if isFile {
			dirPath = path.Dir(containerRel)
			if dirPath == "." || dirPath == "/" {
				dirPath = ""
			}
			planItems = append(planItems, PlannedItem{RelPath: containerRel, PreserveRelPath: true})
		} else if containerRel != "" {
			planItems = append(planItems, PlannedItem{RelPath: path.Join(containerRel, "__item"), PreserveRelPath: true})
		}

		parentNode := ensureDir(dirPath)
		leafName := label
		if isFile && containerRel != "" {
			leafName = path.Base(containerRel)
		} else if dirPath == "" && label != "" {
			leafName = label
		} else if containerRel != "" && len(parentNode.items) == 0 && len(parentNode.children) == 0 && dirPath == containerRel {
			leafName = label
		}
		parentNode.items = append(parentNode.items, LayoutNode{
			IsCustom:     pt.DestOverride != "",
			FolderPath:   dirPath,
			Name:         leafName,
			Badge:        badge,
			RawTarget:    raw,
			Detail:       detail,
			DestOverride: pt.DestOverride,
		})
	}

	var walk func(d *dirEntry, depth int)
	walk = func(d *dirEntry, depth int) {
		childNames := make([]string, 0, len(d.children))
		for k := range d.children {
			childNames = append(childNames, k)
		}
		sort.Slice(childNames, func(i, j int) bool { return NaturalCompare(childNames[i], childNames[j]) < 0 })

		for _, cname := range childNames {
			child := d.children[cname]
			tree.Folders = append(tree.Folders, child.path)
			isCustomFolder := child.isEmptyDir
			for _, it := range child.items {
				if it.IsCustom {
					isCustomFolder = true
					break
				}
			}
			onlyEmpty := child.isEmptyDir && len(child.items) == 0 && len(child.children) == 0
			tree.Nodes = append(tree.Nodes, LayoutNode{
				Depth:      depth,
				IsFolder:   true,
				IsEmptyDir: onlyEmpty,
				IsCustom:   isCustomFolder,
				FolderPath: child.path,
				Name:       cname,
				Badge:      condEmptyDirBadge(onlyEmpty),
				RawTarget:  child.rawDir,
			})
			walk(child, depth+1)
		}

		sort.Slice(d.items, func(i, j int) bool {
			return NaturalCompare(d.items[i].Name, d.items[j].Name) < 0
		})
		for _, it := range d.items {
			it.Depth = depth
			tree.Nodes = append(tree.Nodes, it)
		}
	}
	walk(root, 1)

	tree.CustomCount = customCount
	tree.CommonRoot = commonTopLayoutRoot(targets)
	if tree.CommonRoot != "" {
		tree.ContainerName = SafeName(strings.Join(strings.Fields(tree.CommonRoot), "_")) + ".tar.enc"
		tree.Bucket = AnitsuBucketForName(tree.ContainerName)
	} else if len(targets) > 1 {
		tree.ContainerName = "Selecao-Combinada.tar.enc"
		tree.Bucket = AnitsuBucketForName(tree.ContainerName)
	}
	return tree
}

func commonTopLayoutRoot(targets []string) string {
	var top string
	for _, raw := range targets {
		_, rel, _ := TargetContainerPath(raw)
		if rel == "" {
			return ""
		}
		seg := rel
		if idx := strings.IndexByte(rel, '/'); idx >= 0 {
			seg = rel[:idx]
		}
		if seg == "" || IsBucketFolderName(seg) {
			return ""
		}
		if top == "" {
			top = seg
		} else if !strings.EqualFold(top, seg) {
			return ""
		}
	}
	return top
}

func condEmptyDirBadge(empty bool) string {
	if empty {
		return i18n.T("[Folder]")
	}
	return ""
}

// ParseRenameSpec parses a CLI "--rename old=new" rule cleanly on the first '='.
func ParseRenameSpec(spec string) (oldFolder, newName string, err error) {
	idx := strings.IndexByte(spec, '=')
	if idx <= 0 || idx >= len(spec)-1 {
		return "", "", i18n.Errorf("invalid format in --rename %q (use: old_folder=new_name)", spec)
	}
	oldFolder = CleanDestOverride(spec[:idx])
	newName = strings.TrimSpace(spec[idx+1:])
	if oldFolder == "" || newName == "" {
		return "", "", i18n.Errorf("invalid format in --rename %q (use: old_folder=new_name)", spec)
	}
	return oldFolder, newName, nil
}

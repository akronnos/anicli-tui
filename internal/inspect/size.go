package inspect

import (
	"context"
	"path"
	"sort"
	"strings"

	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/crypto"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/paths"
)

type FolderSizeEntry struct {
	Name       string `json:"name"`
	Path       string `json:"path"`
	Files      int    `json:"files"`
	Videos     int    `json:"videos"`
	TotalBytes int64  `json:"total_bytes"`
}

type SizeSummary struct {
	Targets       []string          `json:"targets"`
	TotalFiles    int               `json:"total_files"`
	VideoFiles    int               `json:"video_files"`
	TotalBytes    int64             `json:"total_bytes"`
	VideoBytes    int64             `json:"video_bytes"`
	AvgVideoBytes int64             `json:"avg_video_bytes"`
	MinVideoBytes int64             `json:"min_video_bytes"`
	MaxVideoBytes int64             `json:"max_video_bytes"`
	EstimatedTar  int64             `json:"estimated_tar_enc_bytes"`
	Subfolders    []FolderSizeEntry `json:"subfolders,omitempty"`
}

// ComputeSize resolves targets in parallel on Anitsu Cloud (metadata only, zero
// media downloaded) and builds a detailed video/file size breakdown.
func ComputeSize(ctx context.Context, client *anitsu.Client, targets []string, onSeen func(int)) (SizeSummary, error) {
	files, err := client.ResolveTargets(ctx, targets, onSeen)
	if err != nil {
		return SizeSummary{}, err
	}
	return SummarizeFiles(targets, files), nil
}

// SummarizeFiles aggregates size stats from already-resolved RemoteFiles.
func SummarizeFiles(targets []string, files []anitsu.RemoteFile) SizeSummary {
	sum := SizeSummary{
		Targets:    append([]string(nil), targets...),
		TotalFiles: len(files),
	}
	if len(files) == 0 {
		return sum
	}

	byDir := make(map[string]*FolderSizeEntry)
	var estTar int64 = 1024

	for _, f := range files {
		sz := f.Size
		if sz < 0 {
			sz = 0
		}
		sum.TotalBytes += sz
		// Approximate tar entry overhead (512-byte header + 512-aligned payload)
		estTar += 512 + ((sz+511)/512)*512

		isVid := IsVideoFilename(f.RemotePath)
		if isVid {
			sum.VideoFiles++
			sum.VideoBytes += sz
			if sum.MinVideoBytes == 0 || sz < sum.MinVideoBytes {
				sum.MinVideoBytes = sz
			}
			if sz > sum.MaxVideoBytes {
				sum.MaxVideoBytes = sz
			}
		}

		dir := path.Dir(strings.Trim(f.RemotePath, "/"))
		if dir == "." {
			dir = ""
		}
		fe, ok := byDir[dir]
		if !ok {
			name := path.Base(dir)
			if dir == "" {
				name = i18n.T("(root)")
			}
			fe = &FolderSizeEntry{Name: name, Path: dir}
			byDir[dir] = fe
		}
		fe.Files++
		if isVid {
			fe.Videos++
		}
		fe.TotalBytes += sz
	}

	if sum.VideoFiles > 0 {
		sum.AvgVideoBytes = sum.VideoBytes / int64(sum.VideoFiles)
	}
	sum.EstimatedTar = crypto.EncryptedSize(estTar)

	subs := make([]FolderSizeEntry, 0, len(byDir))
	for _, fe := range byDir {
		subs = append(subs, *fe)
	}
	sort.Slice(subs, func(i, j int) bool {
		return paths.NaturalCompare(subs[i].Path, subs[j].Path) < 0
	})
	sum.Subfolders = subs
	return sum
}

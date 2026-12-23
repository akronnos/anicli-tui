package player

import (
	"path/filepath"
	"strings"

	"anicli-tui/internal/paths"
)

// These tell which file it is, for lists of files that nobody opened. Resolve
// makes its items with them too, so what is known of a file that was played
// is also found for that file in a list. They can't be read.

// CloudFile is the file at p on Anitsu Cloud or World Cloud.
func CloudFile(p string, size int64) Item {
	return Item{Name: lastSegment(p), Size: size, Origin: p, Source: SourceAnitsu, Path: p}
}

// LocalFile is the file at p, an absolute path on this device.
func LocalFile(p string, size int64) Item {
	return Item{Name: filepath.Base(p), Size: size, Origin: p, Source: SourceLocal, Path: filepath.ToSlash(p)}
}

// RemoteFile is the file at p on an rclone remote, outside of any container.
func RemoteFile(p string, size int64) Item {
	return Item{Name: lastSegment(p), Size: size, Origin: p, Source: SourceRclone, Path: p}
}

// ContainerFile is the entry of a .tar.enc container.
func ContainerFile(container, entry string, size int64) Item {
	return Item{
		Name:   lastSegment(entry),
		Size:   size,
		Origin: paths.FormatRemotePartialTarget(container, entry),
		Source: SourceArchive,
		Path:   entry,
	}
}

// TorrentFile is the file at p, the torrent's folder included, in the torrent
// src called title.
func TorrentFile(src, title, p string, size int64) Item {
	return Item{
		Name:    lastSegment(p),
		Size:    size,
		Origin:  paths.FormatNyaaTarget(src, strings.TrimPrefix(p, title+"/")),
		Source:  SourceTorrent,
		Path:    p,
		Release: title,
	}
}

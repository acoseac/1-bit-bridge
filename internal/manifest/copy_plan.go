package manifest

import (
	"context"
	"fmt"
	"io"
	"path/filepath"

	"github.com/acoseac/1-bit-bridge/internal/fsutil"
)

// What a plan of a copy (internal/cloudcopy, backlog B2023) asks of the scanner
// and of its index. It lists the library's folders itself, and takes in them
// what the scan takes, by the scan's own rules and no second copy of them.

// PassesOver reports whether the scan of the library root root leaves out abs,
// which is it or lies below it: a folder that is the bridge's data directory or
// that ShouldSkipDir names, which the root itself never is, and of the files the
// bridge's own converted copies. It goes by the names and asks no disk.
func (s *Scanner) PassesOver(root, abs string, isDir bool) bool {
	if !isDir {
		return isVariantSidecarName(filepath.Base(abs))
	}
	return s.dataDir.Names(root, abs) || abs != root && ShouldSkipDir(filepath.Base(abs))
}

// FolderCover is the path of the picture that the scan takes for the cover of
// the songs in dir: the first of the folder's candidates that is a file of a
// cover's size and starts as a picture does or, where a disc's folder has none,
// the one of the folder above it (applyFolderArtwork); "" is none. It decodes
// nothing, so it may name one that is broken further on, where the scan takes
// the next; and it names one that cannot be read, for the caller to say so. It
// fails where a folder cannot be listed.
func (s *Scanner) FolderCover(dir string) (string, error) {
	roots := map[string]struct{}{}
	for _, root := range s.Roots() {
		roots[filepath.Clean(root)] = struct{}{}
	}
	cover, err := s.coverIn(dir)
	if parent, climbs := discArtParent(dir, &ExtractContext{LibraryRootDirs: roots}); climbs && cover == "" && err == nil {
		return s.coverIn(parent)
	}
	return cover, err
}

func (s *Scanner) coverIn(dir string) (string, error) {
	l := &sidecarListing{}
	l.fill(dir, func(p string) error { return s.dataDir.Check(p, s.Roots()) })
	if !l.listed {
		return "", errFolderNotListed
	}
	for _, name := range l.artNames {
		full := filepath.Join(dir, name)
		f, info, err := fsutil.OpenAsFile(full)
		if err != nil {
			if folderArtReadIncomplete(err) {
				return full, nil
			}
			continue
		}
		head, err := io.ReadAll(io.LimitReader(f, int64(len(pngMagic))))
		_ = f.Close()
		if info.Size() <= maxArtworkBytes && (err != nil || looksLikeLocalArtCandidate(head)) {
			return full, nil
		}
	}
	return "", nil
}

// IsDiscFolder reports whether a folder called name is one disc of an album in the
// folder above it (isDiscFolderName).
func IsDiscFolder(name string) bool { return isDiscFolderName(name) }

// LocalTrack is the index's row for a file on this bridge's own disks: its
// library path and the size it was read at, and the same of the correction file
// that belongs to its stream, "" and 0 for none (Track.Correction).
type LocalTrack struct {
	Path           string
	Size           int64
	Correction     string
	CorrectionSize int64
}

const localTracksAfterSQL = `
	SELECT t.path, t.size, COALESCE(json_extract(t.tags_json, '$.correction.path'), ''),
	       COALESCE(json_extract(t.tags_json, '$.correction.size'), 0)
	  FROM tracks t
	 WHERE t.path > ? AND t.path < ?
	   AND NOT EXISTS (SELECT 1 FROM upnp_track_routing r WHERE r.source_path = t.path)
	 ORDER BY t.path
	 LIMIT ?`

// LocalTracksAfter is the next limit rows below folder, a library path without
// a slash at its end and "" for the whole library, in the order of their paths,
// past the path after, "" for the first: a row for every file that lies on this
// bridge's own disks, a hidden duplicate's too, and none for a track that is
// routed through it. Fewer than limit are the last.
func (s *Store) LocalTracksAfter(ctx context.Context, folder, after string, limit int) ([]LocalTrack, error) {
	var end any = []byte{0} // past every path: a blob sorts after every text
	if folder != "" {
		after, end = max(after, folder+"/"), folder+"0" // the byte after the slash
	}
	rows, err := s.db.QueryContext(ctx, localTracksAfterSQL, after, end, limit)
	if err != nil {
		return nil, fmt.Errorf("local tracks after: %w", err)
	}
	defer rows.Close()
	var out []LocalTrack
	for rows.Next() {
		var t LocalTrack
		if err := rows.Scan(&t.Path, &t.Size, &t.Correction, &t.CorrectionSize); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

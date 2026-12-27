package manifest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/atomicwrite"
	"github.com/acoseac/1-bit-bridge/internal/fsutil"
)

// maxCoverFileBytes bounds the read of a cover's file. The console stores a JPEG
// of at most 600 pixels a side, which is far smaller.
const maxCoverFileBytes = 16 << 20

// ErrCoverNotRecorded says that a cover's file was written and the database took
// no row for it, so the cover before it was put back.
var ErrCoverNotRecorded = errors.New("manifest: the cover was not recorded")

// lockCovers takes coverMu, which a change of a cover holds across its file and
// its row. Where a test asks (coverLockWaits), it says first that it has to wait.
func (s *Store) lockCovers() {
	if waits := s.coverLockWaits; waits != nil {
		if s.coverMu.TryLock() {
			return
		}
		waits()
	}
	s.coverMu.Lock()
}

// PutPlaylistCover makes data, a JPEG whose SHA-256 in hex is hash, the cover of
// (scope, key) under dataDir, its file and its row together. The cover it
// replaces is somebody's own picture and this is its only copy, so on an error
// both are what they were, and a file it cannot read first, which it could not
// put back, is never written over.
//
// It changes nothing once ctx is over by the time it holds the lock. From there on
// ctx stops nothing: a request that ends after the file is written has its cover.
func (s *Store) PutPlaylistCover(ctx context.Context, dataDir, scope, key string, data []byte, hash string) error {
	s.lockCovers()
	defer s.coverMu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.replaceCover(context.WithoutCancel(ctx), dataDir,
		PlaylistCover{Scope: scope, Key: key, ImageHash: hash, Ext: "jpg"}, data)
}

// CopyPlaylistCover gives (toScope, toKey) the cover of (fromScope, fromKey), its
// bytes and the hash its row names, as PutPlaylistCover gives one, and changes
// nothing where there is none to copy. It does not stop when ctx ends: what the
// copy is for, a smart mix's saved playlist, is there by then.
func (s *Store) CopyPlaylistCover(ctx context.Context, dataDir, fromScope, fromKey, toScope, toKey string) error {
	ctx = context.WithoutCancel(ctx)
	s.lockCovers()
	defer s.coverMu.Unlock()
	c, ok, err := s.GetPlaylistCover(ctx, fromScope, fromKey)
	if err != nil || !ok {
		return err
	}
	data, there, err := readCoverFile(PlaylistCoverPath(dataDir, c.Scope, c.Key, c.Ext))
	if err == nil && !there {
		err = fs.ErrNotExist
	}
	if err != nil {
		return fmt.Errorf("read the cover to copy: %w", err)
	}
	c.Scope, c.Key = toScope, toKey
	return s.replaceCover(ctx, dataDir, c, data)
}

// RemovePlaylistCover removes the cover of (scope, key), its row and then its
// file, and changes nothing where it has no row, or once ctx is over by the time
// it holds the lock. A file that cannot be removed is a warning and no error:
// without its row nothing advertises it, and the next cover replaces it.
func (s *Store) RemovePlaylistCover(ctx context.Context, dataDir, scope, key string) error {
	s.lockCovers()
	defer s.coverMu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	_, ext, ok, err := s.DeletePlaylistCover(context.WithoutCancel(ctx), scope, key)
	if err != nil || !ok {
		return err
	}
	if err := os.Remove(PlaylistCoverPath(dataDir, scope, key, ext)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		logger.Warn("the file of a cover that was removed is still there", "scope", scope, "err", err)
	}
	return nil
}

// replaceCover writes data as c's file and then records c, and puts back what
// was there when either fails. Its caller holds coverMu and hands it a ctx that
// does not end.
func (s *Store) replaceCover(ctx context.Context, dataDir string, c PlaylistCover, data []byte) error {
	path := PlaylistCoverPath(dataDir, c.Scope, c.Key, c.Ext)
	old, had, err := readCoverFile(path)
	if err != nil {
		return fmt.Errorf("read the cover there now, which a failure would put back: %w", err)
	}
	err = atomicwrite.WriteBytes(path, data, ".cover-")
	if err == nil && s.afterCoverWrite != nil {
		err = s.afterCoverWrite()
	}
	if err == nil {
		c.UpdatedAt = s.now().UnixNano()
		if err = s.SetPlaylistCover(ctx, c); err == nil {
			return nil
		}
		err = fmt.Errorf("%w: %w", ErrCoverNotRecorded, err)
	}
	if rerr := restoreCover(path, old, had); rerr != nil {
		logger.Error("a cover could not be put back after a change that failed: the cover on disk and its record may differ",
			"scope", c.Scope, "key", c.Key, "err", rerr)
	}
	return err
}

// restoreCover makes the file at path what it was before a change that failed:
// old, or no file where there was none (had false). One that is still that, a
// write having failed before its rename, is left alone.
func restoreCover(path string, old []byte, had bool) error {
	now, there, err := readCoverFile(path)
	if err == nil && there == had && bytes.Equal(now, old) {
		return nil
	}
	if had {
		return atomicwrite.WriteBytes(path, old, ".cover-")
	}
	if err := os.Remove(path); !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// readCoverFile is ReadPlaylistCoverFile for a change of a cover, to which none
// there is no error: there is false.
func readCoverFile(path string) (data []byte, there bool, err error) {
	data, _, err = ReadPlaylistCoverFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	return data, err == nil, err
}

// ReadPlaylistCoverFile reads the cover's file at path whole, and its time, both of
// the one file it opened, whatever replaces it meanwhile. What is no file, and one
// of more than maxCoverFileBytes, is an error.
func ReadPlaylistCoverFile(path string) (data []byte, modTime time.Time, err error) {
	f, info, err := fsutil.OpenAsFile(path)
	if err != nil {
		return nil, time.Time{}, err
	}
	defer f.Close()
	data, err = io.ReadAll(io.LimitReader(f, maxCoverFileBytes+1))
	if err == nil && len(data) > maxCoverFileBytes {
		err = fmt.Errorf("the file is over %d bytes", maxCoverFileBytes)
	}
	return data, info.ModTime(), err
}

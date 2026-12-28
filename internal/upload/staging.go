package upload

import "io"

// This file is where upload.stagingDir's part of the package goes (backlog
// B1946). It holds what its tests compile against, and no more: nothing uses
// any of it yet.

// WithStagingDir names the folder new sessions are to be staged in.
func WithStagingDir(dir string) Option { return func(m *Manager) { m.stagingDir = dir } }

// WithSameVolume overrides the check of whether the staging folder and a
// library root share a disk.
func WithSameVolume(fn func(a, b string) (bool, error)) Option {
	return func(m *Manager) { m.oneVolume = fn }
}

// PrepareStaging is to make the folder upload.stagingDir names and prove that
// it takes files.
func PrepareStaging(dir string) error { return nil }

// copyFile is the file a commit is to copy into. A test wraps it to fail or to
// hold a copy half way.
type copyFile interface {
	io.WriteCloser
	Sync() error
}

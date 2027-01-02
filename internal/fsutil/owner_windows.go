//go:build windows

package fsutil

import "os"

// keepOwner does nothing on Windows: a file created in a directory takes
// that directory's ACL, so a staged file already belongs where its
// replacement does.
func keepOwner(*os.File, string) error { return nil }

// keepOwnerOf does nothing on Windows, as keepOwner does.
func keepOwnerOf(string, string) error { return nil }

// dirForRoot answers dir as it was given, and yes, on Windows, which has no
// root. See the POSIX version.
func dirForRoot(dir string) (string, bool) { return dir, true }

// mkdirAll is os.MkdirAll on Windows, where a directory takes its
// parent's ACL. See the POSIX version.
func mkdirAll(path string, perm os.FileMode, _ dirOwnerPolicy, _ string) error {
	return os.MkdirAll(path, perm)
}

// mkdir is os.Mkdir on Windows. See the POSIX version.
func mkdir(path string, perm os.FileMode, _ dirOwnerPolicy, _ string, _ bool) error {
	return os.Mkdir(path, perm)
}

// mkdirIn is r.Mkdir on Windows. See the POSIX version.
func mkdirIn(r *os.Root, name string, perm os.FileMode) error {
	return r.Mkdir(name, perm)
}

// keepOwnerIn does nothing on Windows, as keepOwner does.
func keepOwnerIn(*os.Root, *os.File, string) error { return nil }

// precreate does nothing on Windows, where whatever a writer creates takes
// its directory's ACL. See the POSIX version.
func precreate(string, os.FileMode, string) error { return nil }

// SimulateRootForTest is a no-op on Windows, where these helpers change no
// owner; a test that uses it skips there. See the POSIX version.
func SimulateRootForTest(int, int) (changes func() []OwnerChange, restore func()) {
	return func() []OwnerChange { return nil }, func() {}
}

// SimulateRootRefusingForTest is a no-op on Windows, as SimulateRootForTest
// is. See the POSIX version.
func SimulateRootRefusingForTest(int, int, func(string) bool, error) (restore func()) {
	return func() {}
}

// SimulateRootOwnersForTest is a no-op on Windows, as SimulateRootForTest
// is. See the POSIX version.
func SimulateRootOwnersForTest(func(string) (int, int)) (changes func() []OwnerChange, restore func()) {
	return func() []OwnerChange { return nil }, func() {}
}

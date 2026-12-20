package engine

import "os"

// Binding is the file an occurrence opened, for the local history (B1041):
// the path the library index stores, empty where untrusted, and its stat.
type Binding struct {
	Path string
	File os.FileInfo
}

// Same reports whether o is b's file by path, identity, size and mtime, never
// by path alone; an unknown file is the same as none, itself included.
func (b Binding) Same(o Binding) bool {
	return b.Path != "" && b.Path == o.Path && os.SameFile(b.File, o.File) &&
		b.File.Size() == o.File.Size() && b.File.ModTime().Equal(o.File.ModTime())
}

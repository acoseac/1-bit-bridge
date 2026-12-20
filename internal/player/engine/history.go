package engine

import (
	"os"
	"time"
)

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

// Heard is a history sample (B1041): Frames of the occurrence's own content
// heard in its session, a high-water from zero that leaves its From out, at
// RateHz, as measured at Measured, and the file its open bound.
type Heard struct {
	Occurrence OccurrenceID
	Frames     int64
	RateHz     int
	Measured   time.Time
	Binding    Binding
}

// HistoryEvents is an Events that takes history samples (B1041), an addition
// as DetailsEvents is: an occurrence's in play order, after its Audible and
// before the next's, the last before its session's fault, Finished or
// release acknowledgement.
type HistoryEvents interface {
	Heard(s SessionID, h Heard)
}

//go:build !linux

package directmedia

import "os"

// A host other than Linux reads neither the state's trust nor a peer's
// credentials (the plan's §4.9): its state is untrusted, the marker read as
// migrated, no policy taken and the library hold unknown.

type stateDir struct{}

func (*stateDir) close() {}

func openStateDir(judge, string) (*stateDir, *problem) {
	return nil, trustProblem(ReasonStateDir, ElementDirectory)
}

func (*stateDir) entry(judge, string, string) (*os.File, fileID, *problem) {
	return nil, fileID{}, trustProblem(ReasonStateDir, ElementDirectory)
}

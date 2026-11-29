//go:build !linux

package directmedia

import (
	"context"
	"errors"
	"net/http"
	"testing"
)

// TestTheSignerCannotRunOffLinux: a host that reads no peer's credentials
// sends nothing to a signer, and its state is untrusted.
func TestTheSignerCannotRunOffLinux(t *testing.T) {
	_, err := (&Signer{Socket: "signer.sock"}).Do(context.Background(), http.MethodGet, "/v1/health", nil, nil)
	var e *Error
	if !errors.As(err, &e) || e.Failure != FailCannotRun {
		t.Errorf("the transport answers %v, want cannot_run", err)
	}
	s := New(Config{StateDir: "/run/dm/state", DirectMedia: true}).Poll()
	if s.Marker.State != StateUntrusted || s.Marker.Reason != ReasonStateDir || s.Hold.State != HoldUnknown {
		t.Errorf("the state reads %+v and the hold %s, want untrusted and unknown", s.Marker, s.Hold.State)
	}
}

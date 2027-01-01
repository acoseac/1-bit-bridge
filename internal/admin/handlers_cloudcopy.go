package admin

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/acoseac/1-bit-bridge/internal/cloudcopy"
)

// The console's routes for this bridge's sign-in to 1-bit Cloud (backlog
// B2023). internal/cloudcopy holds the sign-in, its file and the words; what a
// route answers is its Status, which has no secret in it. Every one asks as the
// console: a sign-in can belong to a paired phone as well, whose code the job keeps
// from here.

// cloudCopy is the sign-in a route asks, nil once the route is refused. The
// home-network socket asks for no password, so every route of the sign-in, of the
// plan and of the copy is refused there, whatever the state: a visitor could sign
// this bridge in to an account of their own, and the owner's music would go to it.
func (s *Server) cloudCopy(w http.ResponseWriter, r *http.Request) *cloudcopy.Job {
	switch {
	case onLANSocket(r):
		writeError(w, http.StatusForbidden, "cloud_copy_not_here",
			"the console asks for no password on its home-network address, so it offers neither the sign-in to 1-bit Cloud nor a copy there: open it on the bridge's own computer")
	case s.deps.CloudCopy == nil:
		writeError(w, http.StatusNotFound, "cloud_copy_disabled", cloudShutWords(s.deps.CloudCopyShut))
	default:
		return s.deps.CloudCopy
	}
	return nil
}

// apiCloudCopyStatus handles GET /api/cloud-copy/status: what this bridge knows
// itself, so it waits for nothing.
func (s *Server) apiCloudCopyStatus(w http.ResponseWriter, r *http.Request) {
	if job := s.cloudCopy(w, r); job != nil {
		writeJSON(w, http.StatusOK, job.Status(cloudcopy.Console()))
	}
}

// apiCloudCopyStands handles POST /api/cloud-copy/stands, which the page sends when it is
// opened or shown again: the bridge asks 1-bit Cloud whether a sign-in that is here still
// stands, and the answer is its status after that. It is a POST since, alone among the looks
// here, it has somebody else asked.
func (s *Server) apiCloudCopyStands(w http.ResponseWriter, r *http.Request) {
	job := s.cloudCopy(w, r)
	if job == nil || !decodeCloudCopyBody(w, r, &struct{}{}) {
		return
	}
	st, err := job.Stands(r.Context(), cloudcopy.Console())
	if err != nil {
		writeCloudCopy(w, st, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

// apiCloudCopySignIn handles POST /api/cloud-copy/sign-in, which takes no
// member: the owner's account calls this bridge by its library's name.
func (s *Server) apiCloudCopySignIn(w http.ResponseWriter, r *http.Request) {
	job := s.cloudCopy(w, r)
	if job == nil || !decodeCloudCopyBody(w, r, &struct{}{}) {
		return
	}
	st, err := job.SignIn(cloudcopy.Console(), s.deps.CfgHolder.Load().LibraryName)
	writeCloudCopy(w, st, err)
}

// apiCloudCopySignOut handles POST /api/cloud-copy/sign-out. {"forget": true}
// is a press of its own, for a sign-out that 1-bit Cloud does not confirm.
func (s *Server) apiCloudCopySignOut(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Forget bool `json:"forget"`
	}
	job := s.cloudCopy(w, r)
	if job == nil || !decodeCloudCopyBody(w, r, &body) {
		return
	}
	st, err := job.SignOut(r.Context(), cloudcopy.Console(), body.Forget)
	writeCloudCopy(w, st, err)
}

// decodeCloudCopyBody reads a press's body into v: none, or one JSON object
// with no member the press does not take. It refuses any other in one fixed
// sentence, since the error of a body that breaks off can name both ends of
// the connection.
func decodeCloudCopyBody(w http.ResponseWriter, r *http.Request, v any) bool {
	if r.ContentLength == 0 {
		return true
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, adminMaxBodyBytes))
	dec.DisallowUnknownFields()
	if dec.Decode(v) == nil && errors.Is(dec.Decode(new(json.RawMessage)), io.EOF) {
		return true
	}
	writeError(w, http.StatusBadRequest, errCodeBadJSON, "a body here is one JSON object, with nothing in it that this route does not take")
	return false
}

// writeCloudCopy answers a press: 200 once the bridge is signed out, 202 while
// something is left to do, and what refused it otherwise.
func writeCloudCopy(w http.ResponseWriter, st cloudcopy.Status, err error) {
	switch {
	case errors.Is(err, cloudcopy.ErrTaken):
		writeError(w, http.StatusConflict, "cloud_copy_taken",
			"this bridge is signed in already, or has a sign-in that is not over yet: sign out first")
	case errors.Is(err, cloudcopy.ErrNotEnding):
		writeError(w, http.StatusConflict, "cloud_copy_not_ending",
			"only a sign-out that is under way can be forgotten: sign out first")
	case err != nil: // cloudcopy.ErrUnavailable
		writeError(w, http.StatusServiceUnavailable, "cloud_copy_unavailable", st.Message+" "+st.Next)
	case st.State == cloudcopy.StateSignedOut:
		writeJSON(w, http.StatusOK, st)
	default:
		writeJSON(w, http.StatusAccepted, st)
	}
}

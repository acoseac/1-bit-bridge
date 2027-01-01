package admin

import (
	"net/http"

	"github.com/acoseac/1-bit-bridge/internal/cloudcopy"
)

// The console's routes for the copy to 1-bit Cloud (backlog B2023) that the plan
// shows: a press starts the copy of one plan, and others pause it, resume it and end
// it. internal/cloudcopy copies, and has the words for it.

// apiCloudCopyCopy handles GET /api/cloud-copy/copy: what this bridge knows itself, so
// it waits for neither the library nor a disk of the music.
func (s *Server) apiCloudCopyCopy(w http.ResponseWriter, r *http.Request) {
	if job := s.cloudCopy(w, r); job != nil {
		writeJSON(w, http.StatusOK, job.CopyStatus())
	}
}

// apiCloudCopyCopyFiles handles GET /api/cloud-copy/copy/files: a part of the files
// that the same became of, in the copy of the plan that the request names, after the
// next of the part before.
func (s *Server) apiCloudCopyCopyFiles(w http.ResponseWriter, r *http.Request) {
	job := s.cloudCopy(w, r)
	if job == nil {
		return
	}
	q := safeQuery(r)
	if !listsAPlan(w, q) {
		return
	}
	page, err := job.CopyFiles(r.Context(), q.Get("plan"), cloudcopy.Outcome(q.Get("outcome")), q.Get("after"))
	if err != nil {
		refuseCopy(w, r, job, err)
		return
	}
	writeJSON(w, http.StatusOK, page)
}

// apiCloudCopyStart handles POST /api/cloud-copy/copy. The plan is named by its own
// id, so a press on a page that shows an earlier one starts nothing.
func (s *Server) apiCloudCopyStart(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Plan string `json:"plan"`
	}
	job := s.cloudCopy(w, r)
	if job == nil || !decodeCloudCopyBody(w, r, &body) {
		return
	}
	if body.Plan == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "name the plan to copy, by the id that it has in GET /api/cloud-copy/plan")
		return
	}
	answerCopy(w, r, job, http.StatusAccepted, job.StartCopy(r.Context(), s.copyHere(), body.Plan))
}

// apiCloudCopyPause handles POST /api/cloud-copy/copy/pause. Where no copy is under way
// it changes nothing.
func (s *Server) apiCloudCopyPause(w http.ResponseWriter, r *http.Request) {
	job := s.cloudCopy(w, r)
	if job != nil && decodeCloudCopyBody(w, r, &struct{}{}) {
		answerCopy(w, r, job, http.StatusOK, job.PauseCopy(r.Context()))
	}
}

// apiCloudCopyResume handles POST /api/cloud-copy/copy/resume, for a copy that is
// paused, whatever paused it.
func (s *Server) apiCloudCopyResume(w http.ResponseWriter, r *http.Request) {
	job := s.cloudCopy(w, r)
	if job != nil && decodeCloudCopyBody(w, r, &struct{}{}) {
		answerCopy(w, r, job, http.StatusAccepted, job.ResumeCopy(r.Context(), s.copyHere()))
	}
}

// apiCloudCopyCancel handles POST /api/cloud-copy/copy/cancel. Where no copy is left to
// end it changes nothing.
func (s *Server) apiCloudCopyCancel(w http.ResponseWriter, r *http.Request) {
	job := s.cloudCopy(w, r)
	if job != nil && decodeCloudCopyBody(w, r, &struct{}{}) {
		answerCopy(w, r, job, http.StatusOK, job.CancelCopy(r.Context()))
	}
}

// answerCopy answers a press on the copy: what refused it, or the copy as it is now,
// with status, and with 202 while the disk does not have a pause or a cancel yet.
func answerCopy(w http.ResponseWriter, r *http.Request, job *cloudcopy.Job, status int, err error) {
	if err != nil {
		refuseCopy(w, r, job, err)
		return
	}
	st := job.CopyStatus()
	if st.State == cloudcopy.CopyPausing || st.State == cloudcopy.CopyCancelling {
		status = http.StatusAccepted
	}
	writeJSON(w, status, st)
}

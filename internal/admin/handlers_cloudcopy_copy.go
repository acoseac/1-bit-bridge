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
	job := s.cloudCopy(w, r)
	if job == nil {
		return
	}
	st, err := job.CopyStatus(cloudcopy.Console())
	if err != nil {
		refuseCopy(w, r, job, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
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
	page, err := job.CopyFiles(r.Context(), cloudcopy.Console(), q.Get("plan"), cloudcopy.Outcome(q.Get("outcome")), q.Get("after"))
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
		writeError(w, http.StatusBadRequest, "bad_request", "say what to copy, by the id that it has in GET /api/cloud-copy/plan")
		return
	}
	answerCopy(w, r, job, http.StatusAccepted, job.StartCopy(r.Context(), cloudcopy.Console(), s.copyHere(), body.Plan))
}

// apiCloudCopyPause handles POST /api/cloud-copy/copy/pause. Where the copy is not under
// way it changes nothing.
func (s *Server) apiCloudCopyPause(w http.ResponseWriter, r *http.Request) {
	s.pressCopy(w, r, http.StatusOK, func(job *cloudcopy.Job, of cloudcopy.CopyName) error {
		return job.PauseCopy(r.Context(), cloudcopy.Console(), of)
	})
}

// apiCloudCopyResume handles POST /api/cloud-copy/copy/resume, for a copy that is
// paused, whatever paused it.
func (s *Server) apiCloudCopyResume(w http.ResponseWriter, r *http.Request) {
	s.pressCopy(w, r, http.StatusAccepted, func(job *cloudcopy.Job, of cloudcopy.CopyName) error {
		return job.ResumeCopy(r.Context(), cloudcopy.Console(), s.copyHere(), of)
	})
}

// apiCloudCopyCancel handles POST /api/cloud-copy/copy/cancel. Where the copy has ended it
// changes nothing.
func (s *Server) apiCloudCopyCancel(w http.ResponseWriter, r *http.Request) {
	s.pressCopy(w, r, http.StatusOK, func(job *cloudcopy.Job, of cloudcopy.CopyName) error {
		return job.CancelCopy(r.Context(), cloudcopy.Console(), of)
	})
}

// pressCopy handles a press on the copy that its body names, as the page that was pressed
// has it drawn: by then it can be another one that is here.
func (s *Server) pressCopy(w http.ResponseWriter, r *http.Request, status int, press func(*cloudcopy.Job, cloudcopy.CopyName) error) {
	var of cloudcopy.CopyName
	job := s.cloudCopy(w, r)
	if job == nil || !decodeCloudCopyBody(w, r, &of) {
		return
	}
	if of.Plan == "" || of.Began.IsZero() {
		writeError(w, http.StatusBadRequest, "bad_request", "name the copy by the planId and the startedAt that GET /api/cloud-copy/copy gives")
		return
	}
	answerCopy(w, r, job, status, press(job, of))
}

// answerCopy answers a press on the copy: what refused it, or the copy as it is now,
// with status, and with 202 while the disk does not have a pause or a cancel yet.
func answerCopy(w http.ResponseWriter, r *http.Request, job *cloudcopy.Job, status int, err error) {
	var st cloudcopy.CopyStatus
	if err == nil {
		st, err = job.CopyStatus(cloudcopy.Console())
	}
	if err != nil {
		refuseCopy(w, r, job, err)
		return
	}
	if st.State == cloudcopy.CopyPausing || st.State == cloudcopy.CopyCancelling {
		status = http.StatusAccepted
	}
	writeJSON(w, status, st)
}

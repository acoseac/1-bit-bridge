package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/auth"
	"github.com/acoseac/1-bit-bridge/internal/fsutil"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
	"github.com/acoseac/1-bit-bridge/internal/upload"
	"github.com/acoseac/1-bit-bridge/internal/uploadhttp"
)

// This file is what a bridge answers another bridge that sends it music
// (backlog B2023, the setting upload.receiver). internal/upload's Receiver does
// the work; PROTOCOL.md describes every route, state and code.

const (
	// uploadsWriteDeadline is boundedRouteWriteDeadline for the routes that may
	// count a whole library, or sync the folders of a thousand files, before
	// they answer.
	uploadsWriteDeadline = 15 * time.Minute

	// uploadsMaxBodyBytes takes a check of uploadsMaxAsked of the longest paths
	// (1,024 bytes), every byte of them written as a JSON escape of six.
	uploadsMaxBodyBytes = 8 << 20

	uploadsMaxAsked = 1000

	// uploadsMaxDeclared bounds what a create's list can take of the memory.
	// How many files a session holds is the upload manager's to say.
	uploadsMaxDeclared = 100_000
)

// UploadReceiving is what serve hands the routes below /v1/uploads while
// upload.receiver is on.
type UploadReceiving struct {
	// Manager is the console's own. A second one would have locks, holds and a
	// count of the library of its own.
	Manager *upload.Manager
	// Stopping ends as the bridge begins to stop, and ends every commit.
	Stopping context.Context
	// Scan has the folders of root looked at that a commit brought files into.
	// It returns at once.
	Scan func(root string, dirs []string)
}

// WithUploadTokens names the sign-ins of the bridges that may send music here.
// Without them every token is unknown below /v1/uploads.
func (s *Server) WithUploadTokens(tokens *auth.UploadStore) *Server {
	s.uploadTokens = tokens
	return s
}

// ReceiveUploads opens the routes below /v1/uploads, which answer 404 until
// then: this server is built, and can serve, before the upload manager is.
func (s *Server) ReceiveUploads(in UploadReceiving) { s.receiving.Store(&in) }

// DrainUploads waits for the commits under way, which Stopping has told to end,
// and lets none begin after it. Serve calls it once, before it closes what they
// write to: a commit outlives its request, so no server's shutdown waits for it.
func (s *Server) DrainUploads() { s.uploadCommits.Lock() }

func (s *Server) receivesUploads() bool { return !s.demoMode && s.receiving.Load() != nil }

// uploadAuthed is authed for the routes below /v1/uploads. It takes a token of
// the upload store alone, never a paired device's, and writes down nothing of
// the caller. A bridge that receives nothing says so once the token was checked.
func (s *Server) uploadAuthed(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		raw := extractBearer(r)
		if raw == "" {
			writeError(w, http.StatusUnauthorized, "unauthorized", "missing bearer token")
			return
		}
		tok, err := auth.UploadToken{}, auth.ErrNotFound
		if s.uploadTokens != nil {
			tok, err = s.uploadTokens.Check(raw)
		}
		switch {
		case errors.Is(err, auth.ErrNotFound):
			writeError(w, http.StatusUnauthorized, "unauthorized", "invalid bearer token")
		case err != nil:
			writeErrorLog(w, r, http.StatusServiceUnavailable, "upload_tokens_unreadable",
				"this bridge cannot read who may send it music; its log says why", err) // which names its own file
		case !s.receivesUploads():
			writeError(w, http.StatusNotFound, "not_found", "this bridge takes no music from another bridge")
		default:
			next(w, r.WithContext(withTokenID(r.Context(), tok.ID)))
		}
	}
}

// bodyless refuses a request that brings a body to a route that reads none:
// whatever it asked for there would be left undone, and nothing would say so.
func bodyless(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if n, err := io.CopyN(io.Discard, r.Body, 1); n > 0 || !errors.Is(err, io.EOF) {
			writeError(w, http.StatusBadRequest, "bad_request", "this request takes no body")
			return
		}
		next(w, r)
	}
}

// receiver is the upload manager as the sign-in that made r sees it, with its
// own sessions alone.
func (s *Server) receiver(r *http.Request) *upload.Receiver {
	return s.receiving.Load().Manager.Receiver(tokenIDFromContext(r.Context()))
}

type uploadCapacityDTO struct {
	AvailableBytes  *int64 `json:"availableBytes,omitempty"` // left out where it cannot be told
	BacklogBytes    *int64 `json:"backlogBytes,omitempty"`   // left out where no proof document is asked (upload.WithReceiverProof)
	MaxFileBytes    int64  `json:"maxFileBytes"`
	MaxSessionFiles int    `json:"maxSessionFiles"`
	ChunkBytes      int64  `json:"chunkBytes"`
}

type uploadCheckDTO struct {
	Files []uploadAnswerDTO `json:"files"`
}

type uploadAnswerDTO struct {
	Path   string `json:"path"`
	State  string `json:"state"`
	SHA256 string `json:"sha256,omitempty"`
	Reason string `json:"reason,omitempty"`
}

type uploadSessionDTO struct {
	ID         string              `json:"id"`
	CreatedAt  time.Time           `json:"createdAt"`
	ChunkBytes int64               `json:"chunkBytes"`
	Files      []uploadFileDTO     `json:"files"`
	Rejected   []uploadRejectedDTO `json:"rejected,omitempty"`
}

type uploadFileDTO struct {
	ID          string `json:"id"`
	Path        string `json:"path"`
	Size        int64  `json:"size"`
	Offset      int64  `json:"offset"`
	Complete    bool   `json:"complete"`
	SHA256      string `json:"sha256,omitempty"`
	Digest      string `json:"digest,omitempty"`
	Modified    int64  `json:"modified,omitempty"`
	Fingerprint string `json:"fingerprint,omitempty"`
}

type uploadRejectedDTO struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

type uploadChunkDTO struct {
	Offset   int64  `json:"offset"`
	Size     int64  `json:"size"`
	Complete bool   `json:"complete"`
	SHA256   string `json:"sha256,omitempty"`
}

type uploadCommitDTO struct {
	Files []uploadCommittedDTO `json:"files"`
}

type uploadCommittedDTO struct {
	uploadAnswerDTO
	Size int64 `json:"size"`
}

type uploadOffsetResponse struct {
	Error   string `json:"error"`
	Message string `json:"message"`
	Offset  int64  `json:"offset"`
}

type uploadNoSpaceResponse struct {
	Error            string `json:"error"`
	Message          string `json:"message"`
	FreeBytes        int64  `json:"freeBytes"`
	NeededBytes      int64  `json:"neededBytes"`
	ReclaimableBytes int64  `json:"reclaimableBytes"`
}

// uploadAskedFile is a file of a check, and uploadDeclaredFile one of a create.
// The size is a pointer because an empty file has one.
type uploadAskedFile struct {
	Path string `json:"path"`
	Size *int64 `json:"size"`
}

type uploadDeclaredFile struct {
	uploadAskedFile
	Digest      string `json:"digest"`
	Modified    int64  `json:"modified"`
	Fingerprint string `json:"fingerprint"`
}

func (f uploadAskedFile) sized() bool { return f.Size != nil }

func uploadAnswerOf(a upload.FileAnswer) uploadAnswerDTO {
	return uploadAnswerDTO{Path: a.Path, State: a.State, SHA256: a.SHA256, Reason: a.Reason}
}

func uploadSessionOf(sess *upload.Session) uploadSessionDTO {
	out := uploadSessionDTO{
		ID:         sess.ID,
		CreatedAt:  sess.CreatedAt.UTC().Truncate(time.Second),
		ChunkBytes: sess.ChunkBytes,
		Files:      make([]uploadFileDTO, len(sess.Files)),
	}
	for i, f := range sess.Files {
		out.Files[i] = uploadFileDTO{ID: f.ID, Path: f.Path, Size: f.Size, Offset: f.Offset, Complete: f.Complete,
			SHA256: f.SHA256, Digest: f.Digest, Modified: f.Modified, Fingerprint: f.Fingerprint}
	}
	for _, f := range sess.Rejected {
		out.Rejected = append(out.Rejected, uploadRejectedDTO{Path: f.Path, Reason: f.Reason})
	}
	return out
}

// GET /v1/uploads/capacity
func (s *Server) uploadCapacity(w http.ResponseWriter, r *http.Request) {
	c, err := s.receiver(r).Capacity()
	if err != nil {
		writeUploadFailure(w, r, err)
		return
	}
	backlog, err := s.receiver(r).Backlog(r.Context())
	if err != nil {
		writeUploadFailure(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, uploadCapacityDTO{AvailableBytes: c.Available, BacklogBytes: backlog,
		MaxFileBytes: c.MaxFileBytes, MaxSessionFiles: c.MaxSessionFiles, ChunkBytes: c.ChunkBytes})
}

// POST /v1/uploads/check
func (s *Server) checkUploads(w http.ResponseWriter, r *http.Request) {
	files, ok := uploadFiles[uploadAskedFile](w, r, uploadsMaxAsked)
	if !ok {
		return
	}
	asked := make([]upload.FileQuery, len(files))
	for i, f := range files {
		asked[i] = upload.FileQuery{Path: f.Path, Size: *f.Size}
	}
	found, err := s.receiver(r).Check(r.Context(), asked)
	if err != nil {
		writeUploadFailure(w, r, err)
		return
	}
	out := uploadCheckDTO{Files: make([]uploadAnswerDTO, len(found))}
	for i, a := range found {
		out.Files[i] = uploadAnswerOf(a)
	}
	writeJSON(w, http.StatusOK, out)
}

// POST /v1/uploads/sessions
func (s *Server) createUpload(w http.ResponseWriter, r *http.Request) {
	files, ok := uploadFiles[uploadDeclaredFile](w, r, uploadsMaxDeclared)
	if !ok {
		return
	}
	decls := make([]upload.FileDecl, len(files))
	for i, f := range files {
		decls[i] = upload.FileDecl{Path: f.Path, Size: *f.Size, Digest: f.Digest, Modified: f.Modified, Fingerprint: f.Fingerprint}
	}
	sess, err := s.receiver(r).Create(decls)
	if err != nil {
		writeUploadFailure(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, uploadSessionOf(sess))
}

// GET /v1/uploads/sessions
func (s *Server) listUploads(w http.ResponseWriter, r *http.Request) {
	list, err := s.receiver(r).List()
	if err != nil {
		writeUploadFailure(w, r, err)
		return
	}
	out := make([]uploadSessionDTO, len(list))
	for i, sess := range list {
		out[i] = uploadSessionOf(sess)
	}
	writeJSON(w, http.StatusOK, out)
}

// GET /v1/uploads/sessions/{sid}
func (s *Server) getUpload(w http.ResponseWriter, r *http.Request) {
	sess, err := s.receiver(r).Get(r.PathValue("sid"))
	if err != nil {
		writeUploadFailure(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, uploadSessionOf(sess))
}

// DELETE /v1/uploads/sessions/{sid}
func (s *Server) abandonUpload(w http.ResponseWriter, r *http.Request) {
	if err := s.receiver(r).Abandon(r.PathValue("sid")); err != nil {
		writeUploadFailure(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// PUT /v1/uploads/sessions/{sid}/files/{fid}?offset=N
func (s *Server) putUploadChunk(w http.ResponseWriter, r *http.Request) {
	offset, err := strconv.ParseInt(r.URL.Query().Get("offset"), 10, 64)
	if err != nil || offset < 0 {
		writeError(w, http.StatusBadRequest, "bad_request", "offset must be a non-negative integer")
		return
	}
	digest, err := uploadhttp.ParseContentDigest(r.Header.Get("Content-Digest"))
	if err == nil && digest == nil {
		err = errors.New("Content-Digest must name the SHA-256 of the chunk")
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	sid, fid := r.PathValue("sid"), r.PathValue("fid")
	body := &notedReader{Reader: uploadhttp.NewBodyReader(w, r.Body)}
	next, err := s.receiver(r).WriteChunk(sid, fid, offset, body, digest, r.ContentLength)
	var file upload.FileStatus
	if err == nil {
		file, err = s.receiver(r).File(sid, fid)
	}
	answerNow(w)
	switch {
	case body.err != nil: // asked first: half a chunk reads as other bytes
		writeError(w, http.StatusBadRequest, "body_incomplete", "the chunk broke off or stopped coming; the session says where to go on")
	case err != nil:
		writeUploadFailure(w, r, err)
	default:
		writeJSON(w, http.StatusOK, uploadChunkDTO{Offset: next, Size: file.Size, Complete: file.Complete, SHA256: file.SHA256})
	}
}

// POST /v1/uploads/sessions/{sid}/commit
//
// A commit may copy and count for many minutes. Its sender's leaving does not end
// it, the bridge's stop does.
func (s *Server) commitUpload(w http.ResponseWriter, r *http.Request) {
	in := s.receiving.Load()
	ctx, end := context.WithCancel(context.WithoutCancel(r.Context()))
	defer end()
	defer context.AfterFunc(in.Stopping, end)()

	res, err := func() (*upload.Received, error) {
		if in.Stopping.Err() != nil || !s.uploadCommits.TryRLock() {
			return nil, context.Canceled
		}
		defer s.uploadCommits.RUnlock()
		return s.receiver(r).Commit(ctx, r.PathValue("sid"))
	}()
	if res != nil && len(res.ScanDirs) > 0 {
		in.Scan(res.Root, res.ScanDirs)
	}
	answerNow(w)
	switch {
	case errors.Is(err, context.Canceled):
		writeError(w, http.StatusServiceUnavailable, "shutting_down", "this bridge is stopping; commit again once it runs")
	case err != nil:
		writeUploadFailure(w, r, err)
	default:
		out := uploadCommitDTO{Files: make([]uploadCommittedDTO, len(res.Files))}
		for i, a := range res.Files {
			out.Files[i] = uploadCommittedDTO{uploadAnswerDTO: uploadAnswerOf(a), Size: a.Size}
		}
		writeJSON(w, http.StatusOK, out)
	}
}

// answerNow gives the answer of a route without a write deadline the time a
// bounded route has, from now.
func answerNow(w http.ResponseWriter) {
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(boundedRouteWriteDeadline))
}

// writeUploadFailure answers what the upload manager refused or could not do. No
// answer names a path of this host: where the manager's words can hold one, the
// answer has its own.
func writeUploadFailure(w http.ResponseWriter, r *http.Request, err error) {
	var (
		away   *manifest.RootAwayError
		offset *upload.OffsetMismatch
		space  *upload.NoSpace
	)
	switch {
	case errors.As(err, &away):
		LoggerFromContext(r.Context()).Info("music from another bridge is refused: the library's folder reads as not mounted",
			"root", away.Root, "reads", away.Reason())
		writeError(w, http.StatusConflict, "root_not_mounted", away.Message())
	case errors.Is(err, manifest.ErrRootNotMounted):
		writeError(w, http.StatusConflict, "root_not_mounted", err.Error())
	case errors.Is(err, upload.ErrUnknownRoot), errors.Is(err, fsutil.ErrInDataDir):
		writeError(w, http.StatusNotFound, "not_found", "this bridge has no library folder that takes music")
	case errors.Is(err, upload.ErrNotFound):
		writeError(w, http.StatusNotFound, "not_found", "no such upload session, or no such file in it")
	case errors.As(err, &offset):
		writeJSON(w, http.StatusConflict, uploadOffsetResponse{Error: "offset_mismatch",
			Message: "this bridge holds the file up to another offset", Offset: offset.Actual})
	case errors.As(err, &space):
		msg := "the library is full"
		if space.Staging {
			msg = "the folder music is prepared in is full"
		}
		writeJSON(w, http.StatusInsufficientStorage, uploadNoSpaceResponse{Error: "insufficient_storage", Message: msg,
			FreeBytes: space.FreeBytes, NeededBytes: space.NeedBytes, ReclaimableBytes: space.ReclaimableBytes})
	case errors.Is(err, upload.ErrNoSpace): // the probe failed, which is not "full"
		writeErrorLog(w, r, http.StatusServiceUnavailable, "space_unknown", "this bridge cannot tell how much room it has", withoutPath{err})
	case errors.Is(err, upload.ErrBacklogFull): // nothing has failed: what waits is confirmed by itself
		w.Header().Set("Retry-After", "60")
		writeError(w, http.StatusTooManyRequests, "backlog_full", "too much of what this bridge received still waits for the storage to confirm it; ask again later")
	case errors.Is(err, upload.ErrTooLarge):
		writeError(w, http.StatusRequestEntityTooLarge, "too_large", err.Error())
	case errors.Is(err, upload.ErrInvalidPath):
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
	case errors.Is(err, upload.ErrDigestMismatch):
		writeError(w, http.StatusBadRequest, "digest_mismatch", err.Error())
	case errors.Is(err, upload.ErrCommitRunning):
		writeError(w, http.StatusConflict, "commit_in_flight", "this bridge is finishing or removing the session right now")
	case errors.Is(err, upload.ErrStagedFileShort):
		writeError(w, http.StatusConflict, "staging_lost", "what this bridge held of the file is gone; send it in a new session")
	case errors.Is(err, upload.ErrNoReplace):
		writeError(w, http.StatusConflict, "no_replace_unsupported", "the library's storage has no way to add a file without the risk of replacing one")
	case errors.Is(err, upload.ErrNotDurable):
		writeError(w, http.StatusConflict, "storage_not_durable", "the library's storage, or the one music is prepared on, does not say that it keeps what is written to it")
	case errors.Is(err, upload.ErrLibraryNotWritable): // whose own words name the folder
		writeErrorLog(w, r, http.StatusServiceUnavailable, "library_read_only", "this bridge may not write to its library", upload.ErrLibraryNotWritable)
	case errors.Is(err, upload.ErrStagingNotWritable):
		writeErrorLog(w, r, http.StatusServiceUnavailable, "library_read_only", "this bridge may not write to the folder music is prepared in", upload.ErrStagingNotWritable)
	case errors.Is(err, upload.ErrStorageUnavailable): // logged where it was met, as the next is
		writeError(w, http.StatusServiceUnavailable, "storage_unavailable", "the library cannot take more files just now")
	case errors.Is(err, upload.ErrLibraryUnreadable):
		writeError(w, http.StatusServiceUnavailable, "library_unreadable", "this bridge cannot read its library")
	case errors.Is(err, upload.ErrNotEnded):
		writeError(w, http.StatusServiceUnavailable, "commit_unfinished", "the files are in the library, but this bridge could not write its list of them; commit again")
	default:
		writeErrorLog(w, r, http.StatusInternalServerError, "internal", "the upload failed", withoutPath{err})
	}
}

// withoutPath is an error in the words of a log line, without the paths of this
// host a file operation's error names. It still is what it wraps.
type withoutPath struct{ error }

func (e withoutPath) Error() string {
	if link := (*os.LinkError)(nil); errors.As(e.error, &link) {
		return link.Op + ": " + link.Err.Error()
	}
	return fsutil.ErrorWithoutPath(e.error)
}
func (e withoutPath) Unwrap() error { return e.error }

// notedReader keeps the error that ended a body before its time.
type notedReader struct {
	io.Reader
	err error
}

func (n *notedReader) Read(p []byte) (int, error) {
	got, err := n.Reader.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		n.err = err
	}
	return got, err
}

var (
	errUploadBody    = errors.New("it must be one JSON object whose one member, files, is a list")
	errNoUploadFiles = errors.New("files is empty")
	errUploadSize    = errors.New("a file has no size")
	errUploadCount   = errors.New("files is too long")
)

// uploadFiles reads the files a request names, from one to most, and answers a
// request it does not take.
func uploadFiles[T interface{ sized() bool }](w http.ResponseWriter, r *http.Request, most int) ([]T, bool) {
	body := &notedReader{Reader: uploadhttp.NewBodyReader(w, http.MaxBytesReader(w, r.Body, uploadsMaxBodyBytes))}
	files, err := decodeUploadFiles[T](body, most)
	var large *http.MaxBytesError
	switch {
	case errors.As(body.err, &large), errors.Is(err, errUploadCount):
		writeError(w, http.StatusRequestEntityTooLarge, "too_large",
			fmt.Sprintf("a request names at most %d files, in at most %d bytes", most, uploadsMaxBodyBytes))
	case body.err != nil:
		writeError(w, http.StatusBadRequest, "body_incomplete", "the request's body broke off or stopped coming")
	case err != nil:
		writeError(w, http.StatusBadRequest, "bad_request", "the request's body is not taken: "+err.Error())
	default:
		return files, true
	}
	return nil, false
}

// decodeUploadFiles takes {"files":[…]} and nothing else: a sender that asks for
// a root, or for a file to be replaced, is refused and not obeyed by half. It
// reads a file at a time and stops past most, since a body within its limit can
// name millions of empty ones.
func decodeUploadFiles[T interface{ sized() bool }](body io.Reader, most int) (files []T, err error) {
	dec := json.NewDecoder(body)
	dec.DisallowUnknownFields()
	expect := func(want ...json.Token) {
		for _, t := range want {
			if err != nil {
				return
			}
			var got json.Token
			if got, err = dec.Token(); err == nil && got != t {
				err = errUploadBody
			}
		}
	}
	expect(json.Delim('{'), "files", json.Delim('['))
	for err == nil && dec.More() {
		var f T
		if len(files) == most {
			return nil, errUploadCount
		}
		if err = dec.Decode(&f); err == nil && !f.sized() {
			err = errUploadSize
		}
		files = append(files, f)
	}
	expect(json.Delim(']'), json.Delim('}'))
	if err != nil {
		return nil, err
	}
	if _, after := dec.Token(); !errors.Is(after, io.EOF) {
		return nil, errUploadBody
	}
	if len(files) == 0 {
		return nil, errNoUploadFiles
	}
	return files, nil
}

package admin

import (
	"errors"
	"maps"
	"net/http"
	"path"
	"path/filepath"
	"slices"

	"github.com/acoseac/1-bit-bridge/internal/cloudcopy"
	"github.com/acoseac/1-bit-bridge/internal/fsutil"
	"github.com/acoseac/1-bit-bridge/internal/librarycat"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

// The console's routes for the plan of a copy to 1-bit Cloud (backlog B2023):
// what it would take, and whether that fits. A press names what to copy as the
// console's other routes do. That becomes songs and folders here, and
// internal/cloudcopy makes the plan of them, with its groups and its words.

// copyScope is the body of POST /api/cloud-copy/plan: one member of the five,
// the others absent.
type copyScope struct {
	Everything *bool    `json:"everything"` // true alone: each library folder that the bridge has at the press
	Sources    []string `json:"sources"`    // library folders, by their names
	Albums     []string `json:"albums"`     // by the ids of GET /api/player/albums
	Playlists  []string `json:"playlists"`  // by the ids of GET /api/player/playlists
	Mixes      []string `json:"mixes"`      // by the ids of GET /api/player/mixes
}

// everything is the kind of a choice that names nothing and means all there is,
// which copyChoice makes one of library folders by their names.
const everything = "everything"

// chosen is the member that was sent and what it names, each once; ok is false
// for none, for more than one, and for one that names nothing, which is not the
// same as an absent one and must not read as everything.
func (b copyScope) chosen() (kind string, ids []string, ok bool) {
	for k, v := range map[string][]string{
		cloudcopy.ChoiceSources: b.Sources, cloudcopy.ChoiceAlbums: b.Albums,
		cloudcopy.ChoicePlaylists: b.Playlists, cloudcopy.ChoiceMixes: b.Mixes,
	} {
		if v == nil {
			continue
		}
		if kind != "" || len(v) == 0 {
			return "", nil, false
		}
		kind = k
		had := map[string]bool{}
		for _, id := range v {
			if !had[id] {
				had[id], ids = true, append(ids, id)
			}
		}
	}
	if b.Everything != nil {
		return everything, nil, *b.Everything && kind == ""
	}
	return kind, ids, kind != ""
}

// copyHere is what a plan reads of this bridge.
func (s *Server) copyHere() cloudcopy.Here {
	return cloudcopy.Here{Store: s.deps.Manifest, Scanner: s.deps.Scanner, Resolver: s.deps.Resolver, Playing: s.deps.InflightSessions}
}

// apiCloudCopyPlan handles GET /api/cloud-copy/plan: what this bridge knows
// itself, so it waits for neither the library nor a disk of the music.
func (s *Server) apiCloudCopyPlan(w http.ResponseWriter, r *http.Request) {
	if job := s.cloudCopy(w, r); job != nil {
		s.answerPlan(w, r, job, http.StatusOK)
	}
}

// answerPlan answers with the plan as it is now, and with status.
func (s *Server) answerPlan(w http.ResponseWriter, r *http.Request, job *cloudcopy.Job, status int) {
	st, err := job.PlanStatus(r.Context(), cloudcopy.Console(), s.copyHere())
	if err != nil {
		refuseCopy(w, r, job, err)
		return
	}
	writeJSON(w, status, st)
}

// apiCloudCopyPlanFiles handles GET /api/cloud-copy/plan/files: a part of one
// group of the plan that the request names, after the next of the part before.
func (s *Server) apiCloudCopyPlanFiles(w http.ResponseWriter, r *http.Request) {
	job := s.cloudCopy(w, r)
	if job == nil {
		return
	}
	q := safeQuery(r)
	page, err := job.PlanFiles(r.Context(), cloudcopy.Console(), s.copyHere(), q.Get("plan"), q.Get("group"), q.Get("after"))
	if err != nil {
		refuseCopy(w, r, job, err)
		return
	}
	writeJSON(w, http.StatusOK, page)
}

// apiCloudCopyMakePlan handles POST /api/cloud-copy/plan. The plan is made
// behind the answer, which waits for no disk of the music.
func (s *Server) apiCloudCopyMakePlan(w http.ResponseWriter, r *http.Request) {
	var scope copyScope
	job := s.cloudCopy(w, r)
	if job == nil || !decodeCloudCopyBody(w, r, &scope) {
		return
	}
	kind, ids, ok := scope.chosen()
	if !ok {
		writeError(w, http.StatusBadRequest, "bad_request", "name what to copy in one of everything, sources, albums, playlists and mixes, and in one alone")
		return
	}
	if err := job.MayPlan(cloudcopy.Console()); err != nil { // before the lookups, which can take a while
		refuseCopy(w, r, job, err)
		return
	}
	choice, ok := s.copyChoice(w, r, kind, ids)
	if !ok {
		return
	}
	if err := job.Plan(cloudcopy.Console(), s.copyHere(), choice); err != nil {
		refuseCopy(w, r, job, err)
		return
	}
	s.answerPlan(w, r, job, http.StatusAccepted)
}

// apiCloudCopyCancelPlan handles POST /api/cloud-copy/plan/cancel. The plan is named as
// for a start, so a press on a page that shows an earlier one ends nothing. Where it is not
// being made this changes nothing.
func (s *Server) apiCloudCopyCancelPlan(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Plan string `json:"plan"`
	}
	job := s.cloudCopy(w, r)
	if job == nil || !decodeCloudCopyBody(w, r, &body) {
		return
	}
	if body.Plan == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "name what to cancel, by the id that it has in GET /api/cloud-copy/plan")
		return
	}
	if err := job.CancelPlan(cloudcopy.Console(), body.Plan); err != nil {
		refuseCopy(w, r, job, err)
		return
	}
	s.answerPlan(w, r, job, http.StatusOK)
}

// refuseCopy answers what refused a press on the plan or on the copy, or a look at
// either's files.
func refuseCopy(w http.ResponseWriter, r *http.Request, job *cloudcopy.Job, err error) {
	switch {
	case errors.Is(err, cloudcopy.ErrUnavailable):
		st := job.Status(cloudcopy.Console())
		writeError(w, http.StatusServiceUnavailable, "cloud_copy_unavailable", st.Message+" "+st.Next)
	case errors.Is(err, cloudcopy.ErrNotSignedIn):
		writeError(w, http.StatusConflict, "cloud_copy_not_signed_in",
			"a copy goes to your library in 1-bit Cloud: sign in first")
	case errors.Is(err, cloudcopy.ErrPlanning):
		writeError(w, http.StatusConflict, "cloud_copy_planning",
			"this bridge is still looking through your music: wait for it, or cancel it")
	case errors.Is(err, cloudcopy.ErrNoPlan):
		writeError(w, http.StatusConflict, "cloud_copy_no_plan",
			"something else has been chosen by now, or this does not hold any more: look at it again")
	case errors.Is(err, cloudcopy.ErrNoRoom):
		writeError(w, http.StatusConflict, "cloud_copy_no_room",
			"there is not enough room in your library: make room there and choose again, or choose less")
	case errors.Is(err, cloudcopy.ErrNothingToCopy):
		writeError(w, http.StatusConflict, "cloud_copy_nothing_to_copy",
			"there is nothing left to copy or to check")
	case errors.Is(err, cloudcopy.ErrCopying):
		writeError(w, http.StatusConflict, "cloud_copy_copying",
			"a copy has not come to its end yet: wait for it, or cancel it")
	case errors.Is(err, cloudcopy.ErrNotPaused):
		writeError(w, http.StatusConflict, "cloud_copy_not_paused", "only a copy that is paused can be resumed")
	case errors.Is(err, cloudcopy.ErrNoCopy):
		writeError(w, http.StatusConflict, "cloud_copy_no_copy",
			"there is no copy, or it is another one by now: look at the copy again")
	case errors.Is(err, cloudcopy.ErrNoGroup):
		writeError(w, http.StatusBadRequest, "bad_request", "there is no such list of files, or no such place in it, or the request does not say whose list it wants")
	default:
		failCopy(w, r, err)
	}
}

// failCopy answers a fault of this bridge's own, whose words the log has.
func failCopy(w http.ResponseWriter, r *http.Request, err error) {
	if r.Context().Err() == nil { // a reader who left is no fault
		logger.Error("cloud copy: this bridge's own library, plan or copy cannot be read", "cause", fsutil.ErrorWithoutPath(err))
	}
	writeError(w, http.StatusInternalServerError, "internal", "this bridge could not read its own library, or its own files for the copy: its log says why")
}

// copyChoice looks up what ids name. One of them that this bridge does not have,
// or cannot read, refuses them all: a plan without it would pass for one of
// everything that was chosen.
func (s *Server) copyChoice(w http.ResponseWriter, r *http.Request, kind string, ids []string) (c cloudcopy.Choice, ok bool) {
	// The library folders first: a plan holds only while they are the same, so a
	// change of them during the lookups ends it.
	c = cloudcopy.Choice{Kind: kind, IDs: ids, From: s.deps.Resolver.Snapshot(), Elsewhere: map[string]string{}}
	if kind == everything {
		// By name from here on, and by the names of those very folders: with a second
		// look at the resolver, a folder that comes between the two would be among the
		// folders of the plan and not in its choice, and nothing would say so.
		c.Kind = cloudcopy.ChoiceSources
		for _, root := range c.From.Roots() {
			c.IDs = append(c.IDs, filepath.Base(root))
		}
		if len(c.IDs) == 0 {
			writeError(w, http.StatusNotFound, "not_found", "this bridge has no library folder: add one in its settings first")
			return c, false
		}
	}
	ctx, whole := r.Context(), map[string]bool{}
	var look func(id string) (found bool, err error)
	switch c.Kind {
	case cloudcopy.ChoiceSources:
		look = func(name string) (bool, error) {
			c.Names = append(c.Names, name)
			return slices.ContainsFunc(c.From.Roots(), func(root string) bool { return filepath.Base(root) == name }), nil
		}
	case cloudcopy.ChoiceAlbums:
		cat, ok := s.playerCatalog(w, r)
		if !ok {
			return c, false
		}
		in, below := foldersByAlbum(cat.Albums)
		look = func(id string) (bool, error) {
			a, found := cat.AlbumByID(id)
			c.Names = append(c.Names, cloudcopy.SongName(a.AlbumArtist, a.Title, a.FolderPath))
			c.Songs = append(c.Songs, a.TrackPaths...)
			for _, p := range a.LocalPaths { // a folder here with the path of another device's song holds none of it
				folder := libraryFolderOf(p)
				if in[folder] == id {
					whole[folder] = true
				}
				// The folder above the discs of a set is the set's own.
				if above := libraryFolderOf(folder); manifest.IsDiscFolder(path.Base(folder)) && below[above] == id {
					whole[above] = true
				}
			}
			return found, nil
		}
	case cloudcopy.ChoicePlaylists:
		look = func(id string) (bool, error) {
			row, items, err := s.deps.Manifest.GetPlaylist(ctx, id)
			if err != nil || row == nil {
				return false, err
			}
			c.Names = append(c.Names, row.Name)
			for _, it := range items {
				if it.Path != "" {
					c.Songs = append(c.Songs, it.Path)
				} else {
					c.Elsewhere[it.OriginFingerprint+"/"+it.OriginPath] = cloudcopy.SongName(it.Artist, it.Title, it.OriginPath)
				}
			}
			return true, nil
		}
	case cloudcopy.ChoiceMixes:
		mixes, err := s.deps.Manifest.LoadSmartPlaylists(ctx)
		if err != nil {
			failCopy(w, r, err)
			return c, false
		}
		look = func(slug string) (bool, error) {
			i := slices.IndexFunc(mixes, func(m manifest.StoredSmartPlaylist) bool { return m.Slug == slug })
			if i < 0 {
				return false, nil
			}
			tracks, err := smartMixTracks(mixes[i])
			c.Names = append(c.Names, mixes[i].Title)
			for _, t := range tracks {
				c.Songs = append(c.Songs, t.Path)
			}
			return true, err
		}
	}
	for _, id := range c.IDs {
		found, err := look(id)
		if err != nil {
			failCopy(w, r, err)
			return c, false
		}
		if !found {
			these := c.Kind
			if these == cloudcopy.ChoiceSources {
				these = "library folders"
			}
			writeError(w, http.StatusNotFound, "not_found", "this bridge does not have all of these "+these+": choose again")
			return c, false
		}
	}
	c.Folders = slices.Sorted(maps.Keys(whole))
	return c, true
}

// foldersByAlbum is the one album that every song in a library folder belongs
// to, "" where two share the folder: in of the songs that lie in it, and below
// of those in the folders inside it too. Songs of other devices lie in none.
func foldersByAlbum(albums []librarycat.Album) (in, below map[string]string) {
	in, below = map[string]string{}, map[string]string{}
	claim := func(of map[string]string, folder, album string) {
		if first, known := of[folder]; !known {
			of[folder] = album
		} else if first != album {
			of[folder] = ""
		}
	}
	for _, a := range albums {
		for _, p := range a.LocalPaths {
			folder := libraryFolderOf(p)
			claim(in, folder, a.ID)
			for claim(below, folder, a.ID); folder != ""; claim(below, folder, a.ID) {
				folder = libraryFolderOf(folder)
			}
		}
	}
	return in, below
}

// libraryFolderOf is the folder that the library path p lies in, "" for one at
// the top. The tracks inside a disc image lie where the image does.
func libraryFolderOf(p string) string {
	if image, inside := manifest.SACDVirtualContainer(p); inside {
		p = image
	}
	if dir := path.Dir(p); dir != "." && dir != "/" {
		return dir
	}
	return ""
}

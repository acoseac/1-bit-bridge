package cloudcopy

import (
	"cmp"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	bridgefs "github.com/acoseac/1-bit-bridge/internal/fs"
	"github.com/acoseac/1-bit-bridge/internal/fsutil"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
	"github.com/acoseac/1-bit-bridge/internal/upload"
)

const (
	lookAtOnce  = 200  // files that one call to a disk looks at
	indexAtOnce = 1000 // songs that are read from the index at a time
)

var errNoAnswer = errors.New("the disk did not answer in time")

// touch has look ask the disk of source i. Such a call can hang in the kernel,
// where nothing ends it (internal/doctor/rootprobes.go), so it runs on a
// goroutine that nobody waits for past the end of ctx or the bound, one for a
// source at a time. What look answers later goes nowhere: so it changes nothing
// itself, and reads nothing that changes after the call, neither of t nor of its
// caller's variables.
func touch[T any](ctx context.Context, t *task, i int, look func() (T, error)) (none T, err error) {
	type answer struct {
		v   T
		err error
	}
	root := t.head.Roots[i].Path
	if t.busy[root] == nil {
		t.busy[root] = make(chan struct{}, 1)
	}
	busy, first, came := t.busy[root], t.seams.touch, make(chan answer, 1)
	bound := time.NewTimer(t.seams.look) // what bounds a call, where the job's clock counts the waits between two
	defer bound.Stop()
	select {
	case busy <- struct{}{}:
	case <-bound.C:
		return none, errNoAnswer
	case <-ctx.Done():
		return none, ctx.Err()
	}
	go func() {
		first(root)
		v, err := look()
		<-busy
		came <- answer{v, err}
	}()
	select {
	case a := <-came:
		return a.v, a.err
	case <-bound.C:
		return none, errNoAnswer
	case <-ctx.Done():
		return none, ctx.Err()
	}
}

// yield comes before each folder and each request (giveWay, hold).
func (t *task) yield(ctx context.Context) error {
	if err := t.giveWay(ctx, t.seams.yield); err != nil {
		return err
	}
	return t.hold(ctx)
}

// giveWay waits while somebody listens, and after its longest wait, most, lets one
// more step go all the same.
func (t *task) giveWay(ctx context.Context, most time.Duration) error {
	for left := most; left > 0 && t.here.Playing != nil && t.here.Playing() > 0; left -= t.seams.listen {
		if err := t.wait(ctx, min(left, t.seams.listen)); err != nil {
			return err
		}
	}
	return ctx.Err()
}

// list puts every file of the choice into the plan, with the group that this
// bridge's side decides, or none where the library is to be asked. It looks at
// each library folder that the choice draws on before and after: one that is
// away, empty or exchanged would read as one that holds little.
func (m *making) list(ctx context.Context) error {
	var walks []int
	var folders []*folder
	from := make([]bool, len(m.head.Roots))
	if m.choice.Kind == ChoiceSources {
		for i, r := range m.head.Roots {
			if slices.Contains(m.choice.IDs, r.Name) {
				walks = append(walks, i)
			}
		}
		if len(walks) != len(m.choice.IDs) {
			return stop(reasonOtherFolders)
		}
		// A folder inside another is walked with it, and its files are named by
		// the outer one.
		slices.SortStableFunc(walks, func(a, b int) int { return cmp.Compare(len(m.head.Roots[a].Path), len(m.head.Roots[b].Path)) })
		for _, w := range walks {
			for i, r := range m.head.Roots {
				from[i] = from[i] || i == w || within(m.head.Roots[w].Path, r.Path) && !m.passedOver(m.head.Roots[w].Path, r.Path)
			}
		}
	} else {
		var err error
		if folders, err = m.songs(ctx); err != nil {
			return err
		}
		for _, d := range folders {
			from[d.source] = true
		}
	}
	look := func() error {
		for i := range from {
			if from[i] {
				if err := m.look(ctx, i); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err := look(); err != nil {
		return err
	}
	for _, i := range walks {
		if err := m.walk(ctx, i); err != nil {
			return err
		}
	}
	for _, d := range folders {
		if err := m.visit(ctx, d); err != nil {
			return err
		}
	}
	return look()
}

// look requires that source i is there, holds something and, from the second
// look on, is the folder that it was at the first. The scanner's own guard
// permits a folder that is not there yet, for a first upload; this does not.
func (t *task) look(ctx context.Context, i int) error {
	root, start, scanner := t.head.Roots[i].Path, t.before[i], t.here.Scanner
	now, err := touch(ctx, t, i, func() (now fs.FileInfo, err error) {
		if start == nil {
			now, err = fsutil.DirIdentity(root)
		} else {
			err = fsutil.DirStillIs(root, start)
		}
		switch {
		case gone(err):
			return nil, stop(reasonSourceAway)
		case errors.Is(err, fsutil.ErrDirReplaced):
			return nil, stop(reasonSourceChanged)
		case err != nil:
			return nil, err
		}
		if err := scanner.RefuseWritesUnder(ctx, []string{filepath.Join(root, upload.StagingDirName)}); errors.Is(err, manifest.ErrRootNotMounted) {
			return nil, stop(reasonSourceEmpty) // it is there, and nothing of what the index has in it is
		} else if err != nil {
			return nil, err
		}
		f, err := fsutil.OpenDir(root)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		if _, err := f.ReadDir(1); errors.Is(err, io.EOF) {
			return nil, stop(reasonSourceEmpty)
		} else if err != nil {
			return nil, err
		}
		return now, nil
	})
	if err != nil {
		return t.stopAt(ctx, i, root, err)
	}
	if start == nil {
		t.before[i] = now
	}
	return nil
}

// stopAt is the stop for err, met in the folder dir of source i.
func (t *task) stopAt(ctx context.Context, i int, dir string, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	why := &stopped{reason: reasonFolder, cause: err}
	if !errors.As(err, &why) && errors.Is(err, errNoAnswer) {
		why.reason = reasonNoAnswer
	}
	why.folder = path.Join(t.head.Roots[i].Name, t.at(i, dir).name)
	return why
}

// failed is stopAt for a folder of the walk: where the source itself is away, or
// another by now, that is the reason.
func (t *task) failed(ctx context.Context, i int, dir string, err error) error {
	if ctx.Err() == nil && !errors.Is(err, errNoAnswer) {
		if own := t.look(ctx, i); own != nil {
			return own
		}
	}
	return t.stopAt(ctx, i, dir, err)
}

// at is the file at abs, below source i, under the name that a copy gives it.
func (t *task) at(i int, abs string) file {
	rel, _ := filepath.Rel(t.head.Roots[i].Path, abs)
	return file{root: i, disk: abs, name: manifest.NFCCompose(filepath.ToSlash(rel))}
}

// place is the source and the path on the disk of the library path p. A track
// inside a disc image stands for the image.
func (m *making) place(p string) (i int, abs string, err error) {
	if image, inside := manifest.SACDVirtualContainer(p); inside {
		p = image
	}
	root, _, err := m.choice.From.SplitRoot(p)
	if err != nil {
		return 0, "", err
	}
	abs, err = m.choice.From.Resolve(p)
	return slices.IndexFunc(m.head.Roots, func(r planRoot) bool { return r.Path == filepath.Clean(root) }), abs, err
}

func within(root, abs string) bool {
	rel, err := filepath.Rel(root, abs)
	return err == nil && filepath.IsLocal(rel)
}

// passedOver reports whether the library's scan passes over dir or a folder
// between it and the source root.
func (m *making) passedOver(root, dir string) bool {
	for ; len(dir) > len(root); dir = filepath.Dir(dir) {
		if m.here.Scanner.PassesOver(root, dir, true) {
			return true
		}
	}
	return false
}

func gone(err error) bool { return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) }

// isLink reports whether abs, whose Lstat is info, is a link: on Windows a
// junction too, which reads as an irregular file that leads to a folder, where a
// file that a cloud drive keeps elsewhere leads to none.
func isLink(abs string, info fs.FileInfo) bool {
	if info.Mode()&fs.ModeIrregular != 0 {
		through, err := os.Stat(abs)
		return err == nil && through.IsDir()
	}
	return info.Mode()&fs.ModeSymlink != 0
}

// behindLink reports whether dir, or a folder between it and the source root, is
// a link.
func behindLink(root, dir string) (bool, error) {
	for ; len(dir) > len(root); dir = filepath.Dir(dir) {
		info, err := os.Lstat(dir)
		if err != nil && !gone(err) {
			return false, err
		}
		if err == nil && isLink(dir, info) {
			return true, nil
		}
	}
	return false, nil
}

// judge is files after a look at each on the disk.
func judge(files []file, largest int64) ([]file, error) {
	files = slices.Clone(files)
	for i := range files {
		if err := files[i].judge(largest); err != nil {
			return nil, err
		}
	}
	return files, nil
}

// judge looks at f on the disk, following no link, and gives it the group that
// this bridge's side decides, none where the library is to be asked.
func (f *file) judge(largest int64) error {
	info, err := os.Lstat(f.disk)
	if err != nil && !gone(err) {
		return err
	}
	there := err == nil && !info.IsDir()
	if there {
		f.size, f.mtime = info.Size(), info.ModTime().UnixNano()
	}
	accepted, _ := upload.AcceptedExt(f.name)
	_, unnamed := upload.ValidateRelPath(f.name)
	switch {
	case there && isLink(f.disk, info):
		f.group, f.size = GroupLink, 0
	case !accepted, there && fsutil.NotAFile(info.Mode()) != "":
		f.group = GroupKind
	case !there:
		f.group = GroupNotOnDisk
	case unnamed != nil:
		f.group = GroupName
	case f.size == 0:
		f.group = GroupEmpty
	case f.size > largest:
		f.group = GroupTooLarge
	default:
		open, _, err := fsutil.OpenAsFile(f.disk)
		switch {
		case err == nil:
			_ = open.Close()
		case gone(err):
			f.group = GroupNotOnDisk
		default:
			f.group = GroupUnreadable
		}
	}
	return nil
}

// take looks at files, in the folder dir of source i, and puts them into the
// plan. music counts what says that a library is here: the songs, and the links,
// which may lead to some.
func (m *making) take(ctx context.Context, i int, dir string, files []file) (music int, err error) {
	largest := m.max
	for part := range slices.Chunk(files, lookAtOnce) {
		if err := m.hold(ctx); err != nil {
			return music, err
		}
		found, err := touch(ctx, &m.task, i, func() ([]file, error) { return judge(part, largest) })
		if err != nil {
			return music, m.failed(ctx, i, dir, err)
		}
		for _, f := range found {
			if _, song := upload.AcceptedExt(f.name); f.group == GroupLink || song && f.group != GroupNotOnDisk {
				music++
			}
		}
		if err := m.put(ctx, found); err != nil {
			return music, err
		}
	}
	return music, nil
}

// put writes files down and counts those that the plan did not have.
func (m *making) put(ctx context.Context, files []file) error {
	added, err := m.db.add(ctx, m.head.id, files)
	m.settle(m.press, func() { m.files += added })
	return err
}

// walk puts everything below source i into the plan, folder by folder, but for
// what the library's scan passes over, which it counts.
func (m *making) walk(ctx context.Context, i int) error {
	if err := m.expect(ctx, i); err != nil {
		return err
	}
	root, music := m.head.Roots[i].Path, 0
	start, err := touch(ctx, &m.task, i, func() (string, error) { return fsutil.WalkableRoot(root) })
	if err != nil {
		return m.failed(ctx, i, root, err)
	}
	for folders := []string{start}; len(folders) > 0; {
		dir := folders[len(folders)-1]
		if err := m.yield(ctx); err != nil {
			return err
		}
		l, err := touch(ctx, &m.task, i, func() (listing, error) { return m.read(root, dir) })
		if err != nil {
			return m.failed(ctx, i, dir, err)
		}
		folders = append(folders[:len(folders)-1], l.folders...)
		m.head.Passed += l.passed
		m.head.Copies += l.copies
		files := make([]file, len(l.files))
		for n, abs := range l.files {
			files[n] = m.at(i, abs)
		}
		n, err := m.take(ctx, i, dir, files)
		if err != nil {
			return err
		}
		music += n
	}
	if music == 0 { // as the mount point of a disk that is away, with a stray file in it
		return &stopped{reason: reasonSourceEmpty, folder: m.head.Roots[i].Name}
	}
	return m.missing(ctx, i)
}

// listing is what one folder holds, by its path on the disk.
type listing struct {
	folders, files []string
	passed, copies int
}

// read lists the folder dir of the source root. An error is never taken for a
// folder with nothing in it, nor is something else that is now in its place.
func (m *making) read(root, dir string) (l listing, err error) {
	if err := m.choice.From.CheckDataDir(dir); errors.Is(err, fsutil.ErrInDataDir) {
		return listing{passed: 1}, nil
	} else if err != nil {
		return l, err
	}
	err = m.seams.walk(dir, func(at string, e fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case at == dir && !e.IsDir():
			return fsutil.ErrDirReplaced
		case at == dir:
			return nil
		case !e.IsDir() && m.here.Scanner.PassesOver(root, at, false):
			l.copies++
			return nil
		case !e.IsDir():
			l.files = append(l.files, at)
			return nil
		case m.here.Scanner.PassesOver(root, at, true):
			l.passed++
		default:
			l.folders = append(l.folders, at)
		}
		return fs.SkipDir
	})
	return l, err
}

// expect puts the songs into the plan that the index has in source i, and their
// correction files, for the walk to come to.
func (m *making) expect(ctx context.Context, i int) error {
	for _, r := range m.head.Roots {
		folder := r.Name
		if len(m.head.Roots) == 1 {
			folder = ""
		} else if !within(m.head.Roots[i].Path, r.Path) {
			continue // neither the source nor one configured inside it
		}
		for after, more := "", true; more; {
			rows, err := m.here.Store.LocalTracksAfter(ctx, folder, after, indexAtOnce)
			if err != nil {
				return err
			}
			var songs []file
			for _, t := range rows {
				after = t.Path
				_, abs, err := m.place(t.Path)
				if errors.Is(err, bridgefs.ErrNotFound) {
					continue // in the bridge's own data directory, from before the scan left that out
				}
				song := m.at(i, abs)
				song.group = groupExpected
				if err != nil { // a path no disk has, which only a look at the index shows
					song = file{root: i, disk: "?" + t.Path, name: t.Path, group: GroupNotOnDisk}
				}
				song.size = t.Size
				songs = append(songs, song)
				if t.Correction == "" {
					continue
				}
				if _, abs, err := m.place(t.Correction); err == nil {
					with := m.at(i, abs)
					with.song, with.size, with.group = song.name, t.CorrectionSize, groupExpected
					songs = append(songs, with)
				}
			}
			if _, err := m.db.add(ctx, m.head.id, songs); err != nil {
				return err
			}
			more = len(rows) == indexAtOnce
		}
	}
	return nil
}

// missing decides about the songs that the index has in source i and the walk
// did not come to. That the source is the same folder before and after shows
// that nothing was exchanged meanwhile, and no more: whether it is the disk that
// the library was read from is what this answers. A song that is not there is
// named, since a share can lose a folder without an error; one that is there
// after all means that the listing left things out, and stops the plan.
func (m *making) missing(ctx context.Context, i int) error {
	root := m.head.Roots[i].Path
	for {
		left, err := m.db.page(ctx, m.head.id, groupExpected, "", 0, lookAtOnce)
		if err != nil || len(left) == 0 {
			return err
		}
		found, err := touch(ctx, &m.task, i, func() ([]file, error) {
			m.seams.search()
			return m.lookFor(root, left)
		})
		if err != nil {
			return m.failed(ctx, i, root, err)
		}
		var lost, others []file
		for _, f := range found {
			switch f.group {
			case GroupNotOnDisk:
				lost = append(lost, f)
				continue
			case groupExpected:
				listed, err := m.db.alike(ctx, m.head.id, f.name)
				if err != nil {
					return err
				}
				same, err := touch(ctx, &m.task, i, func() (bool, error) { return isOneOf(f, listed) })
				if err != nil {
					return m.failed(ctx, i, filepath.Dir(f.disk), err)
				}
				if !same {
					return m.stopAt(ctx, i, filepath.Dir(f.disk), stop(reasonIncomplete))
				}
			}
			others = append(others, f)
		}
		if err := errors.Join(m.db.settle(ctx, lost), m.db.drop(ctx, others)); err != nil {
			return err
		}
		m.settle(m.press, func() { m.files += int64(len(lost)) })
	}
}

// lookFor looks for the songs left, which no folder's listing held, and leaves
// the group of one that is there as it is. Songs that the choice does not take,
// in a folder that the scan passes over or behind a link, which is counted
// itself, get none.
func (m *making) lookFor(root string, left []file) ([]file, error) {
	left = slices.Clone(left)
	for i := range left {
		f, dir := &left[i], filepath.Dir(left[i].disk)
		if m.passedOver(root, dir) || m.here.Scanner.PassesOver(root, f.disk, false) {
			f.group = ""
			continue
		}
		linked, err := behindLink(root, dir)
		if err != nil {
			return nil, err
		}
		info, err := os.Lstat(f.disk)
		switch {
		case linked:
			f.group = ""
		case gone(err) || err == nil && info.IsDir():
			f.group = GroupNotOnDisk
		case err != nil:
			return nil, err
		}
	}
	return left, nil
}

// isOneOf reports whether f is a file that was listed, under another spelling.
func isOneOf(f file, listed []file) (bool, error) {
	info, err := os.Lstat(f.disk)
	if err != nil {
		return false, err
	}
	for _, other := range listed {
		if o, err := os.Lstat(other.disk); err == nil && os.SameFile(info, o) {
			return true, nil
		}
	}
	return false, nil
}

// folder is a folder of the music that a choice of songs draws on.
type folder struct {
	source int
	path   string
	songs  []file // and their correction files
	whole  bool   // every picture and PDF in it goes along
}

// songs looks up the songs of the choice, by their folders. An entry that names
// no song on this bridge's own disks goes into the plan at once.
func (m *making) songs(ctx context.Context) (folders []*folder, err error) {
	known := map[string]*folder{}
	in := func(i int, dir string) *folder {
		if known[dir] == nil {
			known[dir] = &folder{source: i, path: dir}
			folders = append(folders, known[dir])
		}
		return known[dir]
	}
	var nowhere []file
	entry := func(id, name, group string, size int64) {
		nowhere = append(nowhere, file{root: -1, disk: "?" + group + "/" + id, name: name, size: size, group: group})
	}
	for id, name := range m.choice.Elsewhere {
		entry(id, name, GroupElsewhere, 0)
	}
	for part := range slices.Chunk(m.choice.Songs, indexAtOnce) {
		found, err := m.here.Store.CatalogTrackRowsForPaths(ctx, part)
		if err != nil {
			return nil, err
		}
		rows := make(map[string]manifest.CatalogTrackRow, len(found))
		for _, r := range found {
			rows[r.Path] = r
		}
		for _, p := range part {
			row, listed := rows[p]
			i, abs, err := m.place(p)
			switch {
			case !utf8.ValidString(p): // which no lookup finds, and no library takes
				entry(p, p, GroupName, 0)
				continue
			case row.RoutedUDN != "":
				entry(p, SongName(row.Artist, row.Title, p), GroupElsewhere, row.Size)
				continue
			case !listed || err != nil:
				entry(p, p, GroupUnknown, row.Size)
				continue
			}
			song, d := m.at(i, abs), in(i, filepath.Dir(abs))
			song.size = row.Size
			d.songs = append(d.songs, song)
			if row.Codec != "WAVPACK" {
				continue
			}
			t, err := m.here.Store.GetTrack(ctx, p) // the catalog's rows leave its correction file out
			if err != nil {
				return nil, err
			}
			if t == nil || t.Correction == nil {
				continue
			}
			if i, abs, err := m.place(t.Correction.Path); err == nil {
				with := m.at(i, abs)
				with.size, with.song = t.Correction.Size, song.name
				d.songs = append(d.songs, with)
			}
		}
	}
	for _, p := range m.choice.Folders {
		if i, abs, err := m.place(p); err == nil {
			in(i, abs).whole = true
		}
	}
	return folders, m.put(ctx, nowhere)
}

// SongName is what a song is called that has no file here: by its tags, or by
// its path where they say nothing.
func SongName(artist, title, path string) string {
	switch {
	case title == "":
		return path
	case artist == "":
		return title
	}
	return artist + " – " + title
}

// visit puts into the plan what the choice takes from the folder d.
func (m *making) visit(ctx context.Context, d *folder) error {
	if err := m.yield(ctx); err != nil {
		return err
	}
	root := m.head.Roots[d.source].Path
	linked, err := touch(ctx, &m.task, d.source, func() (bool, error) { return behindLink(root, d.path) })
	if err != nil {
		return m.failed(ctx, d.source, d.path, err)
	}
	if linked {
		for i := range d.songs {
			d.songs[i].group, d.songs[i].size = GroupLink, 0
		}
		return m.put(ctx, d.songs)
	}
	if _, err := m.take(ctx, d.source, d.path, d.songs); err != nil {
		return err
	}
	along, err := touch(ctx, &m.task, d.source, func() ([]string, error) { return m.along(root, d) })
	if err != nil {
		return m.failed(ctx, d.source, d.path, err)
	}
	files := make([]file, len(along))
	for n, abs := range along {
		files[n] = m.at(d.source, abs)
	}
	_, err = m.take(ctx, d.source, d.path, files)
	return err
}

// pictures are the kinds that go along with the songs of a whole folder. The
// library refuses some of them, which is then said.
var pictures = []string{".jpg", ".jpeg", ".png", ".gif", ".webp", ".bmp", ".tif", ".tiff", ".pdf"}

// along is what goes along with the songs of d: the picture that the scanner
// takes for their cover and, where the folder is theirs alone, every picture and
// PDF in it.
func (m *making) along(root string, d *folder) ([]string, error) {
	if _, err := os.Lstat(d.path); gone(err) {
		return nil, nil // as each of its songs says
	}
	cover, err := m.here.Scanner.FolderCover(d.path)
	if err != nil {
		return nil, err
	}
	var out []string
	if cover != "" {
		out = append(out, cover)
	}
	if !d.whole {
		return out, nil
	}
	dir := d.path
	if dir == root { // which may be a link, unlike the folders below it
		if dir, err = fsutil.WalkableRoot(root); err != nil {
			return nil, err
		}
	}
	l, err := m.read(root, dir)
	for _, abs := range l.files {
		if slices.Contains(pictures, strings.ToLower(filepath.Ext(abs))) {
			out = append(out, abs)
		}
	}
	return out, err
}

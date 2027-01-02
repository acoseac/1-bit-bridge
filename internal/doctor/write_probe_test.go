package doctor

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// formerProbeName is the one name both write probes gave their file until
// 2027-01-02. Anything may stand under it in a directory the doctor probes.
const formerProbeName = ".doctor-probe"

// writeProbes are the two callers of writeProbe. run probes dir and returns
// what the check says of a refusal, nothing where it passes.
var writeProbes = []struct {
	name   string
	run    func(ctx context.Context, dir string) string
	writes string // what it writes into its file
}{
	{"the config directory's check", func(ctx context.Context, dir string) string {
		if c := checkConfigDir(ctx, Deps{ConfigDir: dir}); c.Status != OK || c.Summary != dir {
			return c.Hint
		}
		return ""
	}, "probe"},
	{"the Startup folder's check", func(_ context.Context, dir string) string {
		if err := probeWritable(dir); err != nil {
			return err.Error()
		}
		return ""
	}, ""},
}

// TestTheWriteProbesLeaveWhatStandsInTheDirectory puts an entry of each kind
// under the probes' former name and requires both checks to pass and the
// directory, and what a link there leads to, to be as it was.
func TestTheWriteProbesLeaveWhatStandsInTheDirectory(t *testing.T) {
	for _, tc := range []struct {
		name  string
		plant func(t *testing.T, path, elsewhere string)
	}{
		{"nothing", func(*testing.T, string, string) {}},
		{"a file", func(t *testing.T, path, _ string) { writeKept(t, path) }},
		{"a folder", func(t *testing.T, path, _ string) {
			if err := os.Mkdir(path, 0o700); err != nil {
				t.Fatal(err)
			}
			writeKept(t, filepath.Join(path, "kept.txt"))
		}},
		{"a link to a file", func(t *testing.T, path, elsewhere string) {
			target := filepath.Join(elsewhere, "kept.txt")
			writeKept(t, target)
			linkOrSkip(t, target, path)
		}},
		{"a link to a file that is not there", func(t *testing.T, path, elsewhere string) {
			linkOrSkip(t, filepath.Join(elsewhere, "absent.txt"), path)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) { requireLeftAsItWas(t, tc.plant, func(string) {}) })
	}
}

// requireLeftAsItWas runs each write probe over a directory in which plant
// has put an entry at path, the probes' former name, and elsewhere what that
// entry leads to. The check must pass within a second and leave both
// directories as they were. release lets go of an open that waits on the
// entry, so a probe that waits fails its case and not the package.
func requireLeftAsItWas(t *testing.T, plant func(t *testing.T, path, elsewhere string), release func(path string)) {
	t.Helper()
	for _, probe := range writeProbes {
		t.Run(probe.name, func(t *testing.T) {
			root := t.TempDir()
			dir, elsewhere := filepath.Join(root, "probed"), filepath.Join(root, "elsewhere")
			for _, d := range []string{dir, elsewhere} {
				if err := os.Mkdir(d, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			path := filepath.Join(dir, formerProbeName)
			plant(t, path, elsewhere)
			before := entriesBelow(t, root)

			refusal := answerWithin(t, 30*time.Second, func() string { return probe.run(t.Context(), dir) },
				func() { release(path) })
			if refusal != "" {
				t.Errorf("%s refused a directory that can be written: %q", probe.name, refusal)
			}
			if after := entriesBelow(t, root); !slices.Equal(before, after) {
				t.Errorf("%s changed what stood there.\nbefore:\n%s\nafter:\n%s",
					probe.name, strings.Join(before, "\n"), strings.Join(after, "\n"))
			}
		})
	}
}

// answerWithin is probe's answer. One that takes longer than bound fails the
// test, and release is then called until the answer comes.
func answerWithin(t *testing.T, bound time.Duration, probe func() string, release func()) string {
	t.Helper()
	answered := make(chan string, 1)
	go func() { answered <- probe() }()
	select {
	case s := <-answered:
		return s
	case <-time.After(bound):
		t.Errorf("the check was still running after %v", bound)
	}
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	giveUp := time.After(30 * time.Second)
	for {
		select {
		case s := <-answered:
			return s
		case <-tick.C:
			release()
		case <-giveUp:
			t.Fatal("the check was still running 30 s after it was let go")
		}
	}
}

// TestAWriteProbeThatFailsSaysSoAndLeavesNoFile fails the create, the write
// and the close of the probe's file in turn. What the check says is its
// sentence and the cause, without the file's name, and no file is left.
func TestAWriteProbeThatFailsSaysSoAndLeavesNoFile(t *testing.T) {
	for _, tc := range []struct {
		name                     string
		create, write, closeFile error
		configDir, startup       string // what each check says
	}{
		{name: "the create", create: syscall.EACCES,
			configDir: "not writable: " + syscall.EACCES.Error(), startup: syscall.EACCES.Error()},
		{name: "the write", write: syscall.ENOSPC,
			configDir: "not writable: " + syscall.ENOSPC.Error(), startup: ""},
		{name: "the close", closeFile: syscall.EIO,
			configDir: "not writable: " + syscall.EIO.Error(), startup: ""},
		{name: "the write and the close", write: syscall.ENOSPC, closeFile: syscall.EIO,
			configDir: "not writable: " + syscall.ENOSPC.Error(), startup: ""},
	} {
		for i, want := range []string{tc.configDir, tc.startup} {
			probe := writeProbes[i]
			t.Run(tc.name+", "+probe.name, func(t *testing.T) {
				made := standInForProbeFile(t, tc.create, tc.write, tc.closeFile)
				dir := t.TempDir()
				if got := probe.run(t.Context(), dir); got != want {
					t.Errorf("the check says %q, want %q", got, want)
				}
				if left := entriesBelow(t, dir); len(left) != 1 {
					t.Errorf("the probe left something behind: %q", left)
				}
				if tc.create == nil && (len(*made) != 1 || !(*made)[0].closed) {
					t.Errorf("the probe made %d files, want the one whose %s fails, closed", len(*made), tc.name)
				}
			})
		}
	}
}

// TestTheConfigDirProbeWritesItsFiveBytes reads what each probe wrote: an
// empty file says nothing of a full disk, so the config directory's check
// writes, and the Startup folder's makes its file and writes nothing. Both
// close it, since Windows removes no open file.
func TestTheConfigDirProbeWritesItsFiveBytes(t *testing.T) {
	for _, probe := range writeProbes {
		t.Run(probe.name, func(t *testing.T) {
			made := standInForProbeFile(t, nil, nil, nil)
			if refusal := probe.run(t.Context(), t.TempDir()); refusal != "" {
				t.Fatalf("the check refused a directory that can be written: %q", refusal)
			}
			if len(*made) != 1 || (*made)[0].written != probe.writes || !(*made)[0].closed {
				t.Errorf("the check made %d files, want one with %q written to it, closed", len(*made), probe.writes)
			}
		})
	}
}

// standInFile is a probe's file, really there, that notes what is written to
// it and that it was closed, and whose write and close fail as the os package
// says it.
type standInFile struct {
	*os.File
	written            string
	closed             bool
	writeErr, closeErr error
}

func (f *standInFile) Write(p []byte) (int, error) {
	if f.writeErr != nil {
		return 0, &fs.PathError{Op: "write", Path: f.Name(), Err: f.writeErr}
	}
	f.written += string(p)
	return f.File.Write(p)
}

func (f *standInFile) Close() error {
	err := f.File.Close()
	f.closed = true
	if f.closeErr != nil {
		return &fs.PathError{Op: "close", Path: f.Name(), Err: f.closeErr}
	}
	return err
}

// standInForProbeFile stands in for the create of the probes' file for the
// rest of the test: it fails with create where that is set, and otherwise
// hands out a file whose write and close fail with the other two. It returns
// the files it handed out.
func standInForProbeFile(t *testing.T, create, write, closeFile error) *[]*standInFile {
	t.Helper()
	orig := createProbeFile
	t.Cleanup(func() { createProbeFile = orig })
	made := &[]*standInFile{}
	createProbeFile = func(dir, pattern string) (probeFile, error) {
		if create != nil {
			return nil, &fs.PathError{Op: "open", Path: filepath.Join(dir, strings.ReplaceAll(pattern, "*", "1")), Err: create}
		}
		f, err := os.CreateTemp(dir, pattern)
		if err != nil {
			return nil, err
		}
		*made = append(*made, &standInFile{File: f, writeErr: write, closeErr: closeFile})
		return (*made)[len(*made)-1], nil
	}
	return made
}

// entriesBelow describes root and every entry below it: its path, its mode,
// and what a file holds and where a link leads.
func entriesBelow(t *testing.T, root string) []string {
	t.Helper()
	var out []string
	if err := filepath.WalkDir(root, func(path string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		line := strings.TrimPrefix(path, root) + " " + info.Mode().String()
		switch {
		case info.Mode().IsRegular():
			b, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			line += " " + strconv.Quote(string(b))
		case info.Mode()&fs.ModeSymlink != 0:
			target, err := os.Readlink(path)
			if err != nil {
				return err
			}
			line += " -> " + target
		}
		out = append(out, line)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func writeKept(t *testing.T, path string) {
	t.Helper()
	if err := os.WriteFile(path, []byte("kept"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func linkOrSkip(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("this host cannot create a symlink: %v", err)
	}
}

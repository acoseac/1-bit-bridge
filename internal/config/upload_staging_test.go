package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// upload.stagingDir (backlog B1946): where its value comes from, and the
// folders serve refuses to prepare uploads in.

// TestTheUploadStagingFolderComesFromTheConfig: the setting is empty unless
// somebody sets it, in the file or in the environment, a relative folder is one
// beside the file, as every other path is, and a config saved without it does
// not name it, so that an older bridge can still read the file.
func TestTheUploadStagingFolderComesFromTheConfig(t *testing.T) {
	apart := filepath.Join(t.TempDir(), "uploads")
	for _, tc := range []struct {
		name, line, env string
		want            func(beside string) string
	}{
		{"not set", "", "", func(string) string { return "" }},
		{"a relative folder", "upload:\n  stagingDir: fast/../uploads\n", "", func(beside string) string { return filepath.Join(beside, "uploads") }},
		{"an absolute one", "upload:\n  stagingDir: " + yamlStr(apart) + "\n", "", func(string) string { return apart }},
		{"in the environment", "upload:\n  stagingDir: uploads\n", "elsewhere", func(beside string) string { return filepath.Join(beside, "elsewhere") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path, _ := writeConfig(t, "libraryRoots:\n  - {{LIBRARY_ROOT}}\n"+tc.line)
			if tc.env != "" {
				t.Setenv("BRIDGE_UPLOAD_STAGING_DIR", tc.env)
			}
			cfg, err := Load(path)
			if err != nil {
				t.Fatal(err)
			}
			if got, want := cfg.Upload.StagingDir, tc.want(filepath.Dir(path)); got != want {
				t.Errorf("upload.stagingDir is %q, want %q", got, want)
			}
			if tc.line != "" {
				return
			}
			if err := saveAt(cfg, path); err != nil {
				t.Fatal(err)
			}
			if saved, err := os.ReadFile(path); err != nil || strings.Contains(string(saved), "stagingDir") {
				t.Errorf("a config without the setting is saved with it (%v):\n%s", err, saved)
			}
		})
	}
}

// TestACLIWritersSaveKeepsTheUploadFolderTheFileNames: a writer outside the live
// holder, config.Edit's, saves upload.stagingDir as the file writes it, be that
// no folder, a relative path or an absolute one, never as a variable of the
// shell that runs it has it: a release from before the setting refuses a file
// that names it. A folder the writer names itself lands.
func TestACLIWritersSaveKeepsTheUploadFolderTheFileNames(t *testing.T) {
	const env = "BRIDGE_UPLOAD_STAGING_DIR"
	top := t.TempDir()
	elsewhere, own, chosen := filepath.Join(top, "elsewhere"), filepath.Join(top, "own"), filepath.Join(top, "chosen")
	for _, tc := range []struct {
		name, file, variable, sets string
		want                       any // nil where the file is to name none
	}{
		{"the file names none", "", elsewhere, "", nil},
		{"the file's own is relative", "upload:\n  stagingDir: uploads\n", elsewhere, "", "uploads"},
		{"the file's own is absolute", "upload:\n  stagingDir: " + yamlStr(own) + "\n", elsewhere, "", own},
		{"there is no variable", "upload:\n  stagingDir: uploads\n", "", "", "uploads"},
		{"the writer names another", "upload:\n  stagingDir: uploads\n", elsewhere, chosen, chosen},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(env, tc.variable)
			if tc.variable == "" {
				os.Unsetenv(env)
			}
			path := envSaveConfig(t, tc.file)
			if err := Edit(path, func(cfg *Config) (bool, error) {
				cfg.LibraryName = "Edited"
				if tc.sets != "" {
					cfg.Upload.StagingDir = tc.sets
				}
				return true, nil
			}); err != nil {
				t.Fatalf("Edit = %v", err)
			}
			if got, _ := fileLeaf(t, path, "libraryName"); got != "Edited" {
				t.Fatalf("the edit was not saved: libraryName = %#v", got)
			}
			if got, there := fileLeaf(t, path, "upload.stagingDir"); got != tc.want || there != (tc.want != nil) {
				t.Errorf("the save wrote upload.stagingDir = %#v (there %t), want %#v", got, there, tc.want)
			}
		})
	}
}

// TestAnUploadStagingFolderThatCannotBeUsedIsRefused: a folder that is there
// passes, and so does one whose last part alone is missing, which the check
// does not make. A missing parent, a file, a link to nothing and the top of a
// filesystem are refused in words that name the setting and no path.
func TestAnUploadStagingFolderThatCannotBeUsedIsRefused(t *testing.T) {
	const away, file, top = "is not there or cannot be read", "is a file and not a folder", "must not be the top of a filesystem"
	for _, tc := range []struct {
		name string
		at   func(t *testing.T, dir string) string
		want string // in the refusal; empty where the folder passes
	}{
		{"not set", func(*testing.T, string) string { return "" }, ""},
		{"a folder that is there", func(_ *testing.T, dir string) string { return dir }, ""},
		{"its last part missing", func(_ *testing.T, dir string) string { return filepath.Join(dir, "uploads") }, ""},
		{"its parent missing", func(_ *testing.T, dir string) string { return filepath.Join(dir, "disk", "uploads") }, away},
		{"a file", func(t *testing.T, dir string) string { return fileIn(t, dir) }, file},
		{"under a file", func(t *testing.T, dir string) string { return filepath.Join(fileIn(t, dir), "uploads") }, "upload.stagingDir"},
		{"a link to nothing", func(t *testing.T, dir string) string { return linkIn(t, dir, filepath.Join(dir, "gone")) }, away},
		{"the top of a filesystem", func(_ *testing.T, dir string) string { return topOf(dir) }, top},
		{"a link to the top of one", func(t *testing.T, dir string) string { return linkIn(t, dir, topOf(dir)) }, top},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			cfg := &Config{Upload: UploadConfig{StagingDir: tc.at(t, dir)}}
			err := cfg.CheckUploadStagingDir()
			switch {
			case tc.want == "" && err != nil:
				t.Errorf("refused: %v", err)
			case tc.want != "" && err == nil:
				t.Error("passes, want a refusal")
			case err != nil:
				if said := err.Error(); !strings.HasPrefix(said, "upload.stagingDir") || !strings.Contains(said, tc.want) || strings.Contains(said, dir) {
					t.Errorf("the refusal is %q, want the setting's name, %q and no path", said, tc.want)
				}
			}
			if _, err := os.Lstat(filepath.Join(dir, "uploads")); !os.IsNotExist(err) {
				t.Errorf("the check made the folder (%v)", err)
			}
		})
	}
}

func fileIn(t *testing.T, dir string) string {
	t.Helper()
	name := filepath.Join(dir, "file")
	if err := os.WriteFile(name, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	return name
}

func linkIn(t *testing.T, dir, target string) string {
	t.Helper()
	name := filepath.Join(dir, "link")
	if err := os.Symlink(target, name); err != nil {
		t.Skipf("this host makes no symbolic link: %v", err)
	}
	return name
}

func topOf(dir string) string { return filepath.VolumeName(dir) + string(filepath.Separator) }

// TestTheUploadStagingFolderStandsApart: the staging folder is refused where it
// is, lies inside or holds a library root, the data directory or another folder
// the bridge keeps its files in, by its own path or through a link on either
// side, and the refusal says which. A neighbour whose name merely begins the
// same passes.
func TestTheUploadStagingFolderStandsApart(t *testing.T) {
	folders := []struct {
		name string
		set  func(cfg *Config, dir string)
	}{
		{"dataDir", func(cfg *Config, dir string) { cfg.DataDir = dir }},
		{"upscale.variantsDir", func(cfg *Config, dir string) { cfg.Upscale.VariantsDir = dir }},
		{"upscale.tempDir", func(cfg *Config, dir string) { cfg.Upscale.TempDir = dir }},
		{"autocert.cacheDir", func(cfg *Config, dir string) { cfg.Autocert.CacheDir = dir }},
		{"a library folder", func(cfg *Config, dir string) { cfg.LibraryRoots = append(cfg.LibraryRoots, dir) }},
	}
	// Every folder has a parent of its own, <top>/<its number>/parent/folder.
	for i, folder := range folders {
		for _, tc := range []struct {
			name    string
			staging func(t *testing.T, top, dir string) string
			refused bool
		}{
			{"it is it", func(_ *testing.T, _, dir string) string { return dir }, true},
			{"it lies inside it", func(_ *testing.T, _, dir string) string { return filepath.Join(dir, "uploads") }, true},
			{"it holds it", func(_ *testing.T, _, dir string) string { return filepath.Dir(dir) }, true},
			{"it lies inside it through a link", func(t *testing.T, top, dir string) string {
				return filepath.Join(linkIn(t, top, dir), "uploads")
			}, true},
			{"it holds it through a link", func(t *testing.T, top, dir string) string {
				return linkIn(t, top, filepath.Dir(dir))
			}, true},
			{"its name begins the same", func(_ *testing.T, _, dir string) string { return dir + "-uploads" }, false},
		} {
			t.Run(folder.name+", "+tc.name, func(t *testing.T) {
				top, cfg := t.TempDir(), &Config{}
				var dir string
				for j, f := range folders {
					at := filepath.Join(top, string(rune('a'+j)), "parent", "folder")
					if err := os.MkdirAll(at, 0o755); err != nil {
						t.Fatal(err)
					}
					f.set(cfg, at)
					if i == j {
						dir = at
					}
				}
				cfg.Upload.StagingDir = tc.staging(t, top, dir)
				err := cfg.CheckUploadStagingDir()
				if !tc.refused {
					if err != nil {
						t.Errorf("refused: %v", err)
					}
					return
				}
				if err == nil {
					t.Fatal("passes, want a refusal")
				}
				if want := "upload.stagingDir and " + folder.name + " must be two separate folders, neither inside the other"; err.Error() != want {
					t.Errorf("the refusal is %q, want %q", err, want)
				}
			})
		}
	}
}

// TestALibraryFolderNamedThroughALinkIsComparedByWhereItLeads: a root the
// config names through a link is the folder the link leads to.
func TestALibraryFolderNamedThroughALinkIsComparedByWhereItLeads(t *testing.T) {
	top, library := t.TempDir(), t.TempDir()
	cfg := &Config{LibraryRoots: []string{linkIn(t, top, library)}}
	for _, at := range []string{library, filepath.Join(library, "uploads"), filepath.Dir(library)} {
		cfg.Upload.StagingDir = at
		if err := cfg.CheckUploadStagingDir(); err == nil || !strings.Contains(err.Error(), "a library folder") {
			t.Errorf("a staging folder over the library a link leads to: %v, want a refusal", err)
		}
	}
}

// TestALibraryThatIsAwayIsComparedByItsWrittenPath: a root whose volume is not
// there refuses the staging folder that overlaps its path, and no other.
func TestALibraryThatIsAwayIsComparedByItsWrittenPath(t *testing.T) {
	top := t.TempDir()
	mount := filepath.Join(top, "mnt", "nas")
	cfg := &Config{LibraryRoots: []string{filepath.Join(mount, "Music")}}
	for at, refused := range map[string]bool{
		filepath.Join(mount, "Music", "uploads"): true,
		mount:                                    true,
		filepath.Join(mount, "Uploads"):          false,
		filepath.Join(top, "uploads"):            false,
	} {
		cfg.Upload.StagingDir = at
		if err := cfg.CheckUploadStagingOverlap(); (err != nil) != refused {
			t.Errorf("a staging folder at %s: %v, refused should be %t", strings.TrimPrefix(at, top), err, refused)
		}
	}
	cfg.Upload.StagingDir = filepath.Join(top, "uploads")
	if err := cfg.CheckUploadStagingDir(); err != nil {
		t.Errorf("a library that is away stops the start: %v", err)
	}
}

// TestAFolderChosenLaterIsComparedWithTheUploadStagingFolder: a folder the
// config does not name yet, a library root being added or a new renditions
// folder, is asked both ways and called what it is.
func TestAFolderChosenLaterIsComparedWithTheUploadStagingFolder(t *testing.T) {
	top := t.TempDir()
	staging := filepath.Join(top, "parent", "uploads")
	if err := os.MkdirAll(staging, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := &Config{Upload: UploadConfig{StagingDir: staging}}
	const want = "upload.stagingDir and the folder chosen must be two separate folders, neither inside the other"
	for _, chosen := range []string{staging, filepath.Join(staging, "Music"), filepath.Dir(staging), linkIn(t, top, staging)} {
		if err := cfg.CheckUploadStagingOverlap(chosen); err == nil || err.Error() != want {
			t.Errorf("%s chosen: %v, want %q", strings.TrimPrefix(chosen, top), err, want)
		}
	}
	if err := cfg.CheckUploadStagingOverlap(filepath.Join(top, "parent", "Music")); err != nil {
		t.Errorf("a folder beside it: %v", err)
	}
	cfg.Upload.StagingDir = ""
	if err := cfg.CheckUploadStagingOverlap(staging); err != nil {
		t.Errorf("without the setting: %v", err)
	}
}

package main

import (
	"bytes"
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestMainBeginsWithTheListenLock: whatever main does ahead of the call, it
// does unheld, and a second time once the bridge is held. So the call is its
// first statement, and the only use the program makes of the package.
func TestMainBeginsWithTheListenLock(t *testing.T) {
	names, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	mains, uses := 0, 0
	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.FuncDecl:
				if n.Name.Name != "main" || n.Recv != nil {
					break
				}
				mains++
				first, ok := n.Body.List[0].(*ast.ExprStmt)
				if !ok || types.ExprString(first.X) != "listenlock.Hold()" {
					t.Errorf("%s: main doesn't begin with listenlock.Hold()", name)
				}
			case *ast.SelectorExpr:
				if from, ok := n.X.(*ast.Ident); ok && from.Name == "listenlock" {
					uses++
				}
			}
			return true
		})
	}
	if mains != 1 || uses != 1 {
		t.Errorf("%d main functions and %d uses of listenlock, want one of each", mains, uses)
	}
}

// TestABadListOfPortsStopsTheProgramBeforeItsSettings runs the real program,
// main and all, since runAsBridge begins behind main. Told ports that can't be
// read it ends with its one line, and with no word on the settings file, which
// isn't there. Told nothing, it is that file it complains about.
func TestABadListOfPortsStopsTheProgramBeforeItsSettings(t *testing.T) {
	goTool, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Minute)
	defer cancel()
	// The name ends in .exe everywhere, for Windows starts no other.
	program := filepath.Join(t.TempDir(), "bridge.exe")
	args := []string{"build", "-buildvcs=false", "-tags", "ts_omit_webclient,ts_omit_debugeventbus", "-o", program}
	// With the tests' own race setting, both share the compiled packages.
	if info, ok := debug.ReadBuildInfo(); ok && slices.Contains(info.Settings, debug.BuildSetting{Key: "-race", Value: "true"}) {
		args = append(args, "-race")
	}
	if out, err := exec.CommandContext(ctx, goTool, append(args, ".")...).CombinedOutput(); err != nil {
		t.Fatalf("building the bridge: %v\n%s", err, out)
	}

	for _, c := range []struct {
		name string
		env  []string
		code int
		says string
	}{
		{"ports that can't be read", []string{"BRIDGE_TCP_LISTEN_PORTS=7788,"}, 1,
			"bridge: BRIDGE_TCP_LISTEN_PORTS is set, but its value can't be read: "},
		{"no ports named", nil, 2, "config load failed: "},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			cmd := exec.CommandContext(ctx, program, "serve", "--config", filepath.Join(dir, "bridge.yaml"))
			own := slices.DeleteFunc(os.Environ(), func(pair string) bool {
				return strings.HasPrefix(pair, "BRIDGE_TCP_LISTEN_")
			})
			cmd.Dir, cmd.Env = dir, append(own, c.env...)
			var stdout, stderr bytes.Buffer
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			err := cmd.Run()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != c.code {
				t.Errorf("the program ended with %v, want exit status %d", err, c.code)
			}
			if stdout.Len() > 0 {
				t.Errorf("on stdout: %q", &stdout)
			}
			if said := stderr.String(); !strings.HasPrefix(said, c.says) || strings.Count(said, "\n") != 1 || !strings.HasSuffix(said, "\n") {
				t.Errorf("on stderr: %q, want one line that begins %q", said, c.says)
			}
			if left, err := os.ReadDir(dir); err != nil || len(left) > 0 {
				t.Errorf("it left %v in its folder (%v)", left, err)
			}
		})
	}
}

package admin

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/net/html"

	"github.com/acoseac/1-bit-bridge/internal/cloudcopy"
	"github.com/acoseac/1-bit-bridge/internal/config"
)

// The page "1-bit Cloud" is for somebody who wants music copied, to whom the word that the code,
// the routes and the log have for a choice and what it comes to says nothing. The words of
// internal/cloudcopy are judged there, and what the page's script adds in cloud_harness.mjs.

// cloudPlanWord is that word.
var cloudPlanWord = regexp.MustCompile(`(?i)\bplans?\b`)

// TestTheRefusalsOfTheCloudRoutesSayNoPlan: the page shows a refusal in the bridge's own words.
// Judged is each string with a space in it that these handlers have outside a line of the log,
// without the routes that it names.
func TestTheRefusalsOfTheCloudRoutesSayNoPlan(t *testing.T) {
	files, err := filepath.Glob("handlers_cloudcopy*.go")
	if err != nil {
		t.Fatal(err)
	}
	route, sentences := regexp.MustCompile(`/api/[a-z/-]+`), 0
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.CallExpr:
				if of, ok := n.Fun.(*ast.SelectorExpr); ok {
					if log, ok := of.X.(*ast.Ident); ok && log.Name == "logger" {
						return false
					}
				}
			case *ast.BasicLit:
				words, err := strconv.Unquote(n.Value)
				if n.Kind != token.STRING || err != nil || !strings.Contains(words, " ") {
					break
				}
				sentences++
				if cloudPlanWord.MatchString(route.ReplaceAllString(words, "")) {
					t.Errorf("%s refuses with %q", name, words)
				}
			}
			return true
		})
	}
	if sentences < 20 {
		t.Errorf("%d sentences were read, and there are more", sentences)
	}
}

// TestTheCloudPagesTemplateSaysNoPlan, whether the page has something to offer or says why not,
// in no text of it, hidden ones and what only a screen reader gets too; nor does the switch's
// row in Settings. A library folder's name is not the page's to change.
func TestTheCloudPagesTemplateSaysNoPlan(t *testing.T) {
	const folder = "The Plan"
	spoken := []string{"aria-label", "aria-description", "title", "placeholder", "alt"}
	type shown struct {
		job, onLAN bool
		why        config.CloudCopyShut
	}
	pages := []shown{{job: true}, {job: true, onLAN: true}}
	for _, why := range []config.CloudCopyShut{config.CloudCopyDemo, config.CloudCopyControlled, config.CloudCopyOwned, config.CloudCopyHosted,
		config.CloudCopyDirect, config.CloudCopyMirror, config.CloudCopyReceiver, config.CloudCopyOff, "a reason of a later release"} {
		pages = append(pages, shown{why: why})
	}
	for _, tc := range pages {
		srv, _, _ := newTestServer(t)
		srv.deps.CloudCopyShut = tc.why
		if tc.job {
			srv.deps.CloudCopy = cloudcopy.WithoutLock()
		}
		srv.deps.Resolver.SetRoots([]string{filepath.Join(t.TempDir(), folder)}) // not on the disk, which no page asks

		page := railFind(parsedPage(t, srv, "/cloud", tc.onLAN), func(n *html.Node) bool { return n.Data == "main" })
		_, row := cloudCopyField(t, srv, tc.onLAN)
		var texts []string
		var walk func(*html.Node)
		walk = func(n *html.Node) {
			if n.Type == html.TextNode && strings.TrimSpace(n.Data) != "" {
				texts = append(texts, n.Data)
			}
			for _, a := range n.Attr {
				if slices.Contains(spoken, a.Key) {
					texts = append(texts, a.Val)
				}
			}
			for c := n.FirstChild; c != nil; c = c.NextSibling {
				walk(c)
			}
		}
		walk(page)
		if row != nil {
			walk(row)
		}
		if listed := slices.Contains(texts, folder); listed != (tc.job && !tc.onLAN) || len(texts) < 2 {
			t.Errorf("the page of %+v has %d texts, and the library folder among them: %t", tc, len(texts), listed)
		}
		for _, text := range texts {
			if text != folder && cloudPlanWord.MatchString(text) {
				t.Errorf("the page of %+v says %q", tc, text)
			}
		}
	}
}

package main

import (
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/acoseac/1-bit-bridge/internal/api"
)

// TestABookletThatCannotBeReadToItsEndLeavesTheStoredOne: a booklet takes the
// place of the one on disk only where the whole of it came.
func TestABookletThatCannotBeReadToItsEndLeavesTheStoredOne(t *testing.T) {
	const mbid = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	store := bookletDiskStore{dir: t.TempDir()}
	if err := store.WriteBooklet(mbid, strings.NewReader("the older one")); err != nil {
		t.Fatal(err)
	}
	brokeOff := errors.New("broke off")
	err := store.WriteBooklet(mbid, io.MultiReader(strings.NewReader("the new"), iotest.ErrReader(brokeOff)))
	if !errors.Is(err, brokeOff) {
		t.Errorf("WriteBooklet = %v, want the reader's own error", err)
	}
	got, err := os.ReadFile(api.BookletPath(store.dir, mbid))
	if err != nil || string(got) != "the older one" {
		t.Errorf("on disk: %q, %v; want the older booklet", got, err)
	}
}

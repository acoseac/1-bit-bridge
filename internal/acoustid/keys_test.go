package acoustid

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
)

// The keys a lookup is sent with (backlog B1972): the application key names
// the program and the user key the person who runs it. Both go as headers,
// and from 1 January 2027 AcoustID refuses a lookup without the second.

// lookupQuery is the whole query testFP's lookup is sent with: what it asks
// about the song, and no key.
const lookupQuery = "duration=244&fingerprint=AQABz0mUaEkSRZEG&format=json" +
	"&meta=recordings+releasegroups+sources+compress"

// TestALookupSendsItsKeysAsHeadersAndNotInItsURL: each key goes in the header
// AcoustID reads it from and none in the URL, which a proxy or a server's own
// log keeps; without a user key its header is not there at all, since AcoustID
// checks one that is.
func TestALookupSendsItsKeysAsHeadersAndNotInItsURL(t *testing.T) {
	for _, c := range []struct {
		name   string
		client func(base string) *Client
		app    []string
		user   []string // nil: no header
	}{
		{
			"an application key alone",
			func(base string) *Client { return NewClient(base, testKey, "test-agent", nil, onSwitches) },
			[]string{testKey}, nil,
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			var got *http.Request
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				got = r.Clone(context.Background())
				fmt.Fprint(w, `{"status":"ok","results":[]}`)
			}))
			defer srv.Close()

			if _, err := c.client(srv.URL).Lookup(context.Background(), testFP()); !errors.Is(err, ErrNoMatch) {
				t.Fatalf("the lookup: %v, want ErrNoMatch", err)
			}
			if got.URL.RawQuery != lookupQuery {
				t.Errorf("the lookup's query:\n%s\nwant:\n%s", got.URL.RawQuery, lookupQuery)
			}
			if h := got.Header["Acoustid-App-Key"]; !slices.Equal(h, c.app) {
				t.Errorf("Acoustid-App-Key = %q, want %q", h, c.app)
			}
			if h, there := got.Header["Acoustid-User-Key"]; there != (c.user != nil) || !slices.Equal(h, c.user) {
				t.Errorf("Acoustid-User-Key = %q (there %v), want %q", h, there, c.user)
			}
		})
	}
}

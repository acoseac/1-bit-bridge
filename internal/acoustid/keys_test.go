package acoustid

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

// The keys a lookup is sent with (backlog B1972): the application key names
// the program and the user key the person who runs it. Both go as headers,
// and from 1 January 2027 AcoustID refuses a lookup without the second.

// lookupQuery is the whole query testFP's lookup is sent with: what it asks
// about the song, and no key.
const lookupQuery = "duration=244&fingerprint=AQABz0mUaEkSRZEG&format=json" +
	"&meta=recordings+releasegroups+sources+compress"

// The reasons KeyRefusal gives for a key that was not sent.
const (
	appKeyNotSent  = "acoustid: the application key was not sent: it holds a character no header can carry"
	userKeyNotSent = "acoustid: the user key was not sent: it holds a character no header can carry"
)

// bothKeys are a pair to look up with.
var bothKeys = Keys{App: testKey, User: "test-user-key-do-not-use"}

// keysOf are the keys a request came with.
func keysOf(r *http.Request) Keys {
	return Keys{App: r.Header.Get("Acoustid-App-Key"), User: r.Header.Get("Acoustid-User-Key")}
}

// newKeyedClient is a client that looks up at base with the keys given.
func newKeyedClient(base string, keys Keys) *Client {
	return NewClient(base, "constructed-key", "test-agent", nil, onSwitches).
		WithLiveKeys(func() Keys { return keys })
}

// TestALookupSendsItsKeysAsHeadersAndNotInItsURL: each key goes in the header
// AcoustID reads it from and none in the URL, which a proxy or a server's own
// log keeps; without a user key its header is not there at all, since AcoustID
// checks one that is.
func TestALookupSendsItsKeysAsHeadersAndNotInItsURL(t *testing.T) {
	both := func(keys Keys) func(base string) *Client {
		return func(base string) *Client { return newKeyedClient(base, keys) }
	}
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
		{"both keys", both(bothKeys), []string{bothKeys.App}, []string{bothKeys.User}},
		{"both keys, padded", both(Keys{App: "\t" + bothKeys.App + " \r\n", User: " " + bothKeys.User + "\n"}),
			[]string{bothKeys.App}, []string{bothKeys.User}},
		{"a user key of blanks alone", both(Keys{App: testKey, User: " \t\n"}), []string{testKey}, nil},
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

// TestALookupTakesBothItsKeysFromOneReading: the keys are live, and another
// pair is there at every reading. A lookup asks once and sends that pair, so
// the next one sends the new pair, and none sends an old key beside a new one.
func TestALookupTakesBothItsKeysFromOneReading(t *testing.T) {
	var sent []Keys
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sent = append(sent, keysOf(r))
		fmt.Fprint(w, `{"status":"ok","results":[]}`)
	}))
	defer srv.Close()

	readings := 0
	c := NewClient(srv.URL, "", "test-agent", nil, onSwitches).WithLiveKeys(func() Keys {
		readings++
		return Keys{App: fmt.Sprintf("app%d", readings), User: fmt.Sprintf("user%d", readings)}
	})
	for range 2 {
		if _, err := c.Lookup(context.Background(), testFP()); !errors.Is(err, ErrNoMatch) {
			t.Fatalf("the lookup: %v, want ErrNoMatch", err)
		}
	}
	if want := []Keys{{"app1", "user1"}, {"app2", "user2"}}; !slices.Equal(sent, want) || readings != len(want) {
		t.Errorf("two lookups sent %+v and read the keys %d times, want %+v and once each", sent, readings, want)
	}
}

// TestAKeyNoHeaderCanCarryIsRefusedAndNotSent puts every byte there is inside
// each key in turn, a line break among them, as a file or a variable can hold
// one. net/http carries the lookup or refuses it, and its refusal reads as an
// error that lasts, which a sweep keeps for the song. So what it would refuse
// the client refuses first, as the key's fault: nothing is sent, and what it
// says names the key and holds no part of it.
func TestAKeyNoHeaderCanCarryIsRefusedAndNotSent(t *testing.T) {
	var sent []Keys
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sent = append(sent, keysOf(r))
		fmt.Fprint(w, `{"status":"ok","results":[]}`)
	}))
	defer srv.Close()

	for _, tc := range []struct {
		name   string
		keys   func(broken string) Keys
		reason string
	}{
		{"the application key", func(broken string) Keys { return Keys{App: broken, User: bothKeys.User} }, appKeyNotSent},
		{"the user key", func(broken string) Keys { return Keys{App: bothKeys.App, User: broken} }, userKeyNotSent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var refused []byte
			for b := range 256 {
				keys, before := tc.keys("fIrSt"+string([]byte{byte(b)})+"sEcOnD"), len(sent)
				_, err := newKeyedClient(srv.URL, keys).Lookup(context.Background(), testFP())
				if errors.Is(err, ErrNoMatch) {
					if got := sent[before:]; !slices.Equal(got, []Keys{keys}) {
						t.Errorf("byte %#x: the service was asked with %q, want %q", b, got, keys)
					}
					continue
				}
				refused = append(refused, byte(b))
				if len(sent) != before {
					t.Errorf("byte %#x: a refused key was sent", b)
				}
				wantKeyRefusal(t, err, tc.reason)
				wantKeyRefusal(t, fmt.Errorf("lookup: %w", err), tc.reason)
				if IsTransient(err) || err.Error() != tc.reason {
					t.Errorf("byte %#x: the lookup failed with %q (transient %v), want a refusal that lasts, in its reason's words",
						b, err, IsTransient(err))
				}
			}
			// Every control character but the tab, which a header carries.
			if want := []byte("\x00\x01\x02\x03\x04\x05\x06\x07\x08\n\x0b\x0c\r\x0e\x0f" +
				"\x10\x11\x12\x13\x14\x15\x16\x17\x18\x19\x1a\x1b\x1c\x1d\x1e\x1f\x7f"); !slices.Equal(refused, want) {
				t.Errorf("refused with %q inside, want %q", refused, want)
			}
		})
	}
}

// TestAnErrorAnswerRepeatsNeitherKey: what the upstream says can be the request
// it was sent, under an error status and under HTTP 200 alike, and an error's
// text is logged. Both keys that lookup sent are taken out of it, whole, also
// where one holds the other.
func TestAnErrorAnswerRepeatsNeitherKey(t *testing.T) {
	for _, keys := range []struct {
		name string
		sent Keys
	}{
		{"two keys", Keys{App: "sEnTaPp1", User: "sEnTuSeR22"}},
		{"the user key inside the application key", Keys{App: "AAUsErKeYyy", User: "UsErKeY"}},
		{"the application key inside the user key", Keys{App: "ApPkEy", User: "xxApPkEyyy"}},
		{"an application key that begins with the user key", Keys{App: "UsErKeYyy", User: "UsErKeY"}},
		{"a user key that begins with the application key", Keys{App: "ApPkEy", User: "ApPkEyyy"}},
		{"one key for both", Keys{App: "OnEkEy", User: "OnEkEy"}},
	} {
		for status, want := range map[int]string{
			http.StatusBadRequest: `acoustid: HTTP 400: {"status":"error","error":{"code":2,"message":"app=[key] user=[key] app=[key]"}}`,
			http.StatusOK:         "acoustid: upstream error 2: app=[key] user=[key] app=[key]",
		} {
			t.Run(fmt.Sprintf("%s, HTTP %d", keys.name, status), func(t *testing.T) {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.WriteHeader(status)
					fmt.Fprintf(w, `{"status":"error","error":{"code":2,"message":"app=%[1]s user=%[2]s app=%[1]s"}}`,
						r.Header.Get("Acoustid-App-Key"), r.Header.Get("Acoustid-User-Key"))
				}))
				defer srv.Close()
				_, err := newKeyedClient(srv.URL, keys.sent).Lookup(context.Background(), testFP())
				if err == nil || strings.TrimSpace(err.Error()) != want {
					t.Errorf("the error reads:\n%v\nwant:\n%s", err, want)
				}
			})
		}
	}
}

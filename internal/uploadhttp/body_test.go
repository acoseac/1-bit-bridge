package uploadhttp

import (
	"io"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"
)

// deadlines counts the read deadlines set on it.
type deadlines struct {
	*httptest.ResponseRecorder
	set int
}

func (d *deadlines) SetReadDeadline(time.Time) error {
	d.set++
	return nil
}

// slowly gives a byte every forty seconds, after which a read sets the deadline
// anew, and its end with the last one or after it.
type slowly struct {
	rest string
	with bool
}

func (s *slowly) Read(p []byte) (int, error) {
	if s.rest == "" {
		return 0, io.EOF
	}
	time.Sleep(40 * time.Second)
	p[0], s.rest = s.rest[0], s.rest[1:]
	if s.with && s.rest == "" {
		return 1, io.EOF
	}
	return 1, nil
}

// TestTheReadThatEndsABodySetsNoDeadline: with it net/http begins to wait for the
// next request on an HTTP/1.1 connection, however long this one's answer takes,
// and a deadline set after it ends the context of them both once it passes.
func TestTheReadThatEndsABodySetsNoDeadline(t *testing.T) {
	for name, c := range map[string]struct {
		with bool
		want int
	}{
		"the end comes with the last byte": {true, 2},
		"the end comes after it":           {false, 3},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				w := &deadlines{ResponseRecorder: httptest.NewRecorder()}
				got, err := io.ReadAll(NewBodyReader(w, &slowly{"ab", c.with}))
				if err != nil || string(got) != "ab" {
					t.Fatalf("the body read as %q, %v", got, err)
				}
				if w.set != c.want {
					t.Errorf("%d read deadlines were set, want %d: the first, and one after each read that did not end the body", w.set, c.want)
				}
			})
		})
	}
}

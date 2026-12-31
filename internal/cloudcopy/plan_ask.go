package cloudcopy

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/upload"
)

const (
	askAtOnce = 1000 // files in one check, the most the library takes
	askTries  = 8    // requests in a row that bring no answer, before a plan stops
	maxHalves = 100  // extra requests in a task to find the files the library cannot look at
)

// capacity is what the library says of its room (PROTOCOL.md).
type capacity struct {
	AvailableBytes  *int64 `json:"availableBytes"` // nil where it does not say
	MaxFileBytes    int64  `json:"maxFileBytes"`
	MaxSessionFiles int64  `json:"maxSessionFiles"`
}

// capacity asks the library how much room it has.
func (t *task) capacity(ctx context.Context) (c capacity, err error) {
	if _, err = t.ask(ctx, http.MethodGet, "/v1/uploads/capacity", nil, &c); err != nil {
		return c, err
	}
	if c.MaxFileBytes <= 0 || c.AvailableBytes != nil && *c.AvailableBytes < 0 {
		return c, stop(reasonBadAnswer)
	}
	return c, nil
}

// checked is one file in a check, and the library's answer for it. The digest is of
// what it has by a receipt: a plan has no match for it yet, and a copy holds it
// against the file at home.
type checked struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	State  string `json:"state,omitempty"`
	SHA256 string `json:"sha256,omitempty"`
	Reason string `json:"reason,omitempty"` // the library's words
}

// groupOf is the group of a file that the library answered a state for. A state
// that is none of these is a later release's, and says nothing here.
var groupOf = map[string]string{
	upload.StateAbsent:   GroupToSend,
	upload.StateStored:   GroupThere,
	upload.StateReceived: GroupThere,
	upload.StatePresent:  GroupSameSize,
	upload.StateConflict: GroupOther,
	upload.StateRefused:  GroupName,
}

// check asks the library about files and has took write down what it says of each,
// part by part. One folder that it cannot read fails the request for all of them,
// and the answer does not name it: the files are asked about in halves then, down
// to one, of which it has said nothing. A task has so many requests for that, and a
// copy, which waits then, as many again.
func (t *task) check(ctx context.Context, files []file, took func([]file, []checked) error) error {
	for parts := [][]file{files}; len(parts) > 0; {
		part := parts[len(parts)-1]
		parts = parts[:len(parts)-1]
		said, unreadable, err := t.checkOnce(ctx, part)
		switch {
		case err != nil:
			return err
		case unreadable && len(part) > 1:
			if t.halves += 2; t.halves > maxHalves {
				a := answer{status: http.StatusServiceUnavailable, code: codeUnreadable}
				if err := t.again(ctx, a, reasonLibraryUnreadable, askTries, maxWait); err != nil {
					return err
				}
				t.halves = 0
			}
			half := len(part) / 2
			parts = append(parts, part[half:], part[:half])
			continue
		case unreadable:
			said = make([]checked, 1)
		}
		if err := took(part, said); err != nil {
			return err
		}
	}
	return nil
}

func (t *task) checkOnce(ctx context.Context, files []file) (said []checked, unreadable bool, err error) {
	var in, out struct {
		Files []checked `json:"files"`
	}
	for _, f := range files {
		in.Files = append(in.Files, checked{Path: f.name, Size: f.size})
	}
	if unreadable, err = t.ask(ctx, http.MethodPost, "/v1/uploads/check", in, &out); unreadable || err != nil {
		return nil, unreadable, err
	}
	if !slices.EqualFunc(files, out.Files, func(f file, a checked) bool { return f.name == a.Path }) {
		return nil, false, stop(reasonBadAnswer) // a guess would call a file there that is not
	}
	return out.Files, false, nil
}

// ask sends the library one request and reads its answer into out. What passes
// by itself is waited out, for as long as the library asks for. unreadable says
// that the library could not read its own files, for a check, which can be asked
// again for fewer.
func (t *task) ask(ctx context.Context, method, path string, in, out any) (unreadable bool, err error) {
	var body []byte
	if in != nil {
		if body, err = json.Marshal(in); err != nil {
			return false, err
		}
	}
	backoff := time.Duration(0)
	for tried := 1; ; tried++ {
		if err := t.yield(ctx); err != nil {
			return false, err
		}
		lib, ok := t.j.Library() // afresh: the token of a sign-in that is over goes nowhere
		if !ok || lib.URL != t.head.Library || lib.Grant != t.head.Grant {
			return false, stop(reasonOtherSignIn)
		}
		a := t.j.client.library(lib).do(ctx, method, path, body, out)
		backoff = longer(backoff)
		wait, why := a.trouble(backoff)
		switch {
		case ctx.Err() != nil:
			return false, ctx.Err()
		case a.status == http.StatusOK:
			return false, nil
		case a.status == http.StatusUnauthorized && a.code == codeUnauthorized:
			t.j.refused(lib)
			return false, stop(reasonOver)
		case a.status == http.StatusNotFound:
			return false, stop(reasonTakesNone)
		case a.status == http.StatusConflict && a.code == codeFolderAway:
			why = reasonLibraryAway
		case a.code == codeUnreadable && in != nil:
			return true, t.wait(ctx, a.retry)
		case a.code == codeUnreadable:
			why = reasonLibraryUnreadable
		case a.status != 0 && a.status < http.StatusInternalServerError && a.status != http.StatusTooManyRequests,
			a.cause == causeForm, a.cause == causeLength: // the next would be no other
			return false, &stopped{reason: reasonBadAnswer, cause: errors.New(a.forLog())}
		}
		if err := t.again(ctx, a, why, tried, cmp.Or(a.retry, wait)); err != nil {
			return false, err
		}
	}
}

// fewTimes is a plan's again: somebody looks on, and is told soon.
func (m *making) fewTimes(ctx context.Context, a answer, why string, tried int, d time.Duration) error {
	if tried >= askTries || why == reasonLibraryAway {
		return &stopped{reason: why, cause: errors.New(a.forLog())}
	}
	return m.wait(ctx, d)
}

// wait waits for d on the job's clock, or until ctx ends.
func (t *task) wait(ctx context.Context, d time.Duration) error {
	if d > 0 {
		due, cancel := t.j.clock.after(d)
		defer cancel()
		select {
		case <-due:
		case <-ctx.Done():
		}
	}
	return ctx.Err()
}

// compare has the library say of every file whether it has it, and adds up what
// is to be sent and whether it fits.
func (m *making) compare(ctx context.Context) error {
	if err := m.db.clashes(ctx, m.head.id); err != nil {
		return err
	}
	for {
		files, err := m.db.page(ctx, m.head.id, "", "", 0, askAtOnce)
		if err != nil {
			return err
		}
		if len(files) == 0 {
			break
		}
		if err := m.check(ctx, files, func(part []file, said []checked) error {
			for i, a := range said {
				group, known := groupOf[a.State]
				if !known {
					group = GroupNotLooked
				}
				part[i].group = group
			}
			if err := m.db.settle(ctx, part); err != nil {
				return err
			}
			m.settle(m.press, func() { m.asked += int64(len(part)) })
			return nil
		}); err != nil {
			return err
		}
	}
	room, err := m.capacity(ctx) // again: the first answer may be hours old
	if err != nil {
		return err
	}
	m.head.Room = room.AvailableBytes
	if err := m.db.twins(ctx, m.head.id); err != nil {
		return err
	}
	if m.head.Groups, err = m.db.tallies(ctx, m.head.id); err != nil {
		return err
	}
	return m.holds(ctx)
}

// holds stops a task whose plan does not hold any more.
func (t *task) holds(ctx context.Context) error {
	epoch, err := t.here.Store.BackupEpoch(ctx)
	if err != nil {
		return err
	}
	lib, _ := t.j.Library()
	if why := t.head.stale(lib, t.here.Resolver.Roots(), epoch); why != "" {
		return stop(why)
	}
	return nil
}

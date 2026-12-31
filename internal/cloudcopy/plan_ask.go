package cloudcopy

import (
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
	askTries  = 8    // requests in a row that bring no answer, before the plan stops
	maxHalves = 100  // extra requests in a plan to find the files the library cannot look at
)

// capacity is what the library says of its room (PROTOCOL.md).
type capacity struct {
	AvailableBytes *int64 `json:"availableBytes"` // nil where it does not say
	MaxFileBytes   int64  `json:"maxFileBytes"`
}

// capacity asks the library how much room it has.
func (m *making) capacity(ctx context.Context) (c capacity, err error) {
	if _, err = m.ask(ctx, http.MethodGet, "/v1/uploads/capacity", nil, &c); err != nil {
		return c, err
	}
	if c.MaxFileBytes <= 0 || c.AvailableBytes != nil && *c.AvailableBytes < 0 {
		return c, stop(reasonBadAnswer)
	}
	return c, nil
}

// checked is one file in a check, and the library's answer for it. The answer
// may hold a digest too, which nothing here has a match for yet.
type checked struct {
	Path  string `json:"path"`
	Size  int64  `json:"size"`
	State string `json:"state,omitempty"`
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

// check asks the library about files and writes down what it says of each. One
// folder that it cannot read fails the request for all of them, and the answer
// does not name it: the files are asked about in halves then, down to one, as
// long as the plan has requests left for that.
func (m *making) check(ctx context.Context, files []file) error {
	for parts := [][]file{files}; len(parts) > 0; {
		part := parts[len(parts)-1]
		parts = parts[:len(parts)-1]
		unreadable, err := m.checkOnce(ctx, part)
		switch {
		case err != nil:
			return err
		case unreadable && len(part) > 1:
			if m.halves += 2; m.halves > maxHalves {
				return stop(reasonLibraryUnreadable)
			}
			half := len(part) / 2
			parts = append(parts, part[half:], part[:half])
			continue
		case unreadable:
			part[0].group = GroupNotLooked
		}
		if err := m.db.settle(ctx, part); err != nil {
			return err
		}
		m.settle(m.press, func() { m.asked += int64(len(part)) })
	}
	return nil
}

func (m *making) checkOnce(ctx context.Context, files []file) (unreadable bool, err error) {
	var in, out struct {
		Files []checked `json:"files"`
	}
	for _, f := range files {
		in.Files = append(in.Files, checked{Path: f.name, Size: f.size})
	}
	if unreadable, err = m.ask(ctx, http.MethodPost, "/v1/uploads/check", in, &out); unreadable || err != nil {
		return unreadable, err
	}
	if !slices.EqualFunc(files, out.Files, func(f file, a checked) bool { return f.name == a.Path }) {
		return false, stop(reasonBadAnswer) // a guess would call a file there that is not
	}
	for i, a := range out.Files {
		group, known := groupOf[a.State]
		if !known {
			group = GroupNotLooked
		}
		files[i].group = group
	}
	return false, nil
}

// ask sends the library one request and reads its answer into out. What passes
// by itself is waited out, for as long as the library asks for. unreadable says
// that the library could not read its own files, for a check, which can be asked
// again for fewer.
func (m *making) ask(ctx context.Context, method, path string, in, out any) (unreadable bool, err error) {
	var body []byte
	if in != nil {
		if body, err = json.Marshal(in); err != nil {
			return false, err
		}
	}
	backoff := time.Duration(0)
	for tried := 1; ; tried++ {
		if err := m.yield(ctx); err != nil {
			return false, err
		}
		lib, ok := m.j.Library() // afresh: the token of a sign-in that is over goes nowhere
		if !ok || lib.URL != m.head.Library || lib.Grant != m.head.Grant {
			return false, stop(reasonOtherSignIn)
		}
		a := m.j.client.library(lib).do(ctx, method, path, body, out)
		backoff = longer(backoff)
		wait, why := a.trouble(backoff)
		switch {
		case ctx.Err() != nil:
			return false, ctx.Err()
		case a.status == http.StatusOK:
			return false, nil
		case a.status == http.StatusUnauthorized && a.code == codeUnauthorized:
			m.j.refused(lib)
			return false, stop(reasonOver)
		case a.status == http.StatusNotFound:
			return false, stop(reasonTakesNone)
		case a.status == http.StatusConflict && a.code == codeFolderAway:
			return false, stop(reasonLibraryAway)
		case a.code == codeUnreadable && in != nil:
			return true, m.wait(ctx, a.retry)
		case a.code == codeUnreadable:
			why = reasonLibraryUnreadable
		case a.status != 0 && a.status < http.StatusInternalServerError && a.status != http.StatusTooManyRequests,
			a.cause == causeForm, a.cause == causeLength:
			why, tried = reasonBadAnswer, askTries // the next would be no other
		}
		if tried >= askTries {
			return false, &stopped{reason: why, cause: errors.New(a.forLog())}
		}
		if err := m.wait(ctx, wait); err != nil {
			return false, err
		}
	}
}

// wait waits for d on the job's clock, or until ctx ends.
func (m *making) wait(ctx context.Context, d time.Duration) error {
	if d > 0 {
		due, cancel := m.j.clock.after(d)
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
		if err := m.check(ctx, files); err != nil {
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
	epoch, err := m.here.Store.BackupEpoch(ctx)
	if err != nil {
		return err
	}
	lib, _ := m.j.Library()
	if why := m.head.stale(lib, m.here.Resolver.Roots(), epoch); why != "" {
		return stop(why)
	}
	return nil
}

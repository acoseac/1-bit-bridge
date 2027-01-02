package auth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/atomicwrite"
	"github.com/acoseac/1-bit-bridge/internal/fsutil"
)

// The forms of a row in tokens.json. Every version of this store has given an id and a
// hash in these, the first one included, and a new token (Rotate) changes the hash alone,
// so that the id is no longer its beginning.
var (
	pairingID   = regexp.MustCompile(`^[0-9a-f]{12}$`)
	pairingHash = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// IsPairingID reports whether id is spelled as a paired device's, which no
// upload token's is (IsUploadID).
func IsPairingID(id string) bool { return pairingID.MatchString(id) }

// ErrPairingsUnreadable is Paired's answer while tokens.json is there and cannot
// be read, or is no whole list of pairings. It says nothing about the pairing
// that was asked for.
var ErrPairingsUnreadable = errors.New("the paired devices cannot be read")

// missingWait stands between Paired's two looks for a file that is not there.
const missingWait = 3 * time.Second

// Paired answers from the file itself whether the pairing id is there, and with
// what name. It is for whoever has to end something together with a pairing:
// List and Get pass over a file whose size and date are the ones they know. It
// touches nothing of the store, so what a request is checked against and when a
// device was last seen stay as they are.
//
// A pairing that is not in a whole list, an empty one included, is gone, and so
// is one whose time has passed. Where there is no file, somebody may be putting
// it back by hand: a second look a few seconds later decides. Every other
// failure is an ErrPairingsUnreadable and no answer, or ctx's own error. An empty
// file and a null are such failures, though reload takes them for no pairings,
// and so is a list with a row whose id or whose hash is not whole.
func (s *Store) Paired(ctx context.Context, id string) (name string, there bool, err error) {
	tokens, err := s.wholeList(ctx)
	if errors.Is(err, fs.ErrNotExist) {
		if err := s.waitForMissing(ctx); err != nil {
			return "", false, err
		}
		if tokens, err = s.wholeList(ctx); errors.Is(err, fs.ErrNotExist) {
			return "", false, nil
		}
	}
	if err != nil {
		return "", false, err
	}
	now := time.Now()
	for _, t := range tokens {
		if t.ID == id && !t.expired(now) {
			return t.Name, true, nil
		}
	}
	return "", false, nil
}

// wholeList reads the file for Paired: its rows, fs.ErrNotExist where there is
// none, and ErrPairingsUnreadable for everything but a whole list.
func (s *Store) wholeList(ctx context.Context) ([]Token, error) {
	var data []byte
	err := atomicwrite.ReadWithRetryCtx(ctx, func() (err error) {
		data, err = fsutil.ReadAsFile(s.path) // which waits at no named pipe
		return err
	})
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	var tokens []Token
	if err == nil {
		tokens, err = parsePairings(data)
	}
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrPairingsUnreadable, err)
	}
	return tokens, nil
}

// parsePairings reads a whole list of pairings, or says why the file holds none,
// quoting nothing of it. One row whose id or hash is missing, or in no form that this
// store has written, condemns the list: an id that was cut short is missing under its
// own name, and what is left of a damaged file proves of no pairing that it is gone. A
// null is no list either, though this store writes one itself where it stops and found
// no file.
func parsePairings(data []byte) ([]Token, error) {
	if !bytes.HasPrefix(bytes.TrimSpace(data), []byte("[")) {
		return nil, errors.New("the file holds no list")
	}
	var tokens []Token
	if json.Unmarshal(data, &tokens) != nil {
		return nil, errors.New("the file does not parse")
	}
	for i, t := range tokens {
		if !IsPairingID(t.ID) || !pairingHash.MatchString(t.Hash) {
			return nil, fmt.Errorf("row %d has no whole id or no whole hash", i+1)
		}
	}
	return tokens, nil
}

// waitForMissing waits for missingWait, or until ctx ends.
func (s *Store) waitForMissing(ctx context.Context) error {
	if wait := s.onMissing.Load(); wait != nil {
		return (*wait)(ctx)
	}
	t := time.NewTimer(missingWait)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// SetMissingWaitForTest has wait stand between Paired's two looks for a file
// that is not there, in place of the few seconds.
func (s *Store) SetMissingWaitForTest(wait func(context.Context) error) { s.onMissing.Store(&wait) }

// OnPairingEnd has told called each time that this process has ended a pairing:
// once Revoke has removed one, and once SetExpiry has given one a time that has
// passed. There is one such hook, a second call replaces the first. It is called
// with no lock of the store held, but on the goroutine that ended the pairing,
// which may hold others (the console's), so told waits for nothing. Nobody is told
// of a pairing that another process ended.
func (s *Store) OnPairingEnd(told func()) { s.onEnd.Store(&told) }

func (s *Store) pairingEnded() {
	if told := s.onEnd.Load(); told != nil {
		(*told)()
	}
}

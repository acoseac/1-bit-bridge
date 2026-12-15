package main

import (
	"bytes"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/auth"
)

// TestTokenExpireSaysWhenTheBearerNeedsSenderQualification runs `bridge token
// expire` over a setter that answers what the token store will answer once
// sender qualification ships (B1041): auth.ErrSenderQualificationRequired, as
// it is and wrapped, for a clear and for an extension. Each is one call of
// the setter with the token's ID and the expiry asked for, exit 1, nothing on
// stdout and one line on stderr naming the token and the reason, nothing of
// the error's text; another failure keeps the line it had.
func TestTokenExpireSaysWhenTheBearerNeedsSenderQualification(t *testing.T) {
	cfgPath := writeValidConfig(t)
	const id = "tok-kitchen"
	wrapped := fmt.Errorf("store said %q: %w", "distinctive-cause-7f3a", auth.ErrSenderQualificationRequired)
	refusal := "expire: token " + id + ": current bearer requires sender qualification\n"
	for _, tc := range []struct {
		name  string
		args  []string
		clear bool
		err   error
		want  string
	}{
		{"a clear refused", []string{"--clear"}, true, auth.ErrSenderQualificationRequired, refusal},
		{"a clear refused, wrapped", []string{"--clear"}, true, wrapped, refusal},
		{"an extension refused", []string{"--in", "24h"}, false, auth.ErrSenderQualificationRequired, refusal},
		{"an extension refused, wrapped", []string{"--in", "24h"}, false, wrapped, refusal},
		{"a store fault", []string{"--in", "24h"}, false, errors.New("disk on fire"), "expire: disk on fire\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			type call struct {
				ID  string
				Exp *time.Time
			}
			var calls []call
			setExpiry := func(_ *auth.Store, id string, exp *time.Time) (auth.Token, error) {
				c := call{ID: id}
				if exp != nil {
					e := *exp
					c.Exp = &e
				}
				calls = append(calls, c)
				return auth.Token{ID: id, Name: "Kitchen iPad"}, tc.err
			}
			var stdout, stderr bytes.Buffer
			args := append([]string{"--config", cfgPath}, tc.args...)
			start := time.Now()
			code := tokenExpire(append(args, id), &stdout, &stderr, setExpiry)
			end := time.Now()
			if code != 1 || stdout.String() != "" || stderr.String() != tc.want {
				t.Errorf("exit %d, stdout %q, stderr %q; want 1, nothing, %q", code, stdout.String(), stderr.String(), tc.want)
			}
			if len(calls) != 1 || calls[0].ID != id || (calls[0].Exp == nil) != tc.clear {
				t.Fatalf("the setter was called %+v, want once with %s, an expiry unless a clear", calls, id)
			}
			if exp := calls[0].Exp; exp != nil && (exp.Location() != time.UTC ||
				exp.Before(start.Add(24*time.Hour).Add(-time.Second)) || exp.After(end.Add(24*time.Hour).Add(time.Second))) {
				t.Errorf("the setter was asked for %v, want 24h from the run, in UTC", exp)
			}
		})
	}
}

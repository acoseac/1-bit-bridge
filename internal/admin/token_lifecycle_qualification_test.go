package admin

import (
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/auth"
)

// TestATokenExpiryRefusedForSenderQualificationIsItsOwn403 binds the token
// lifecycle's handler, on a mux of its own, to a setter that answers what the
// token store will answer once sender qualification ships (B1041):
// auth.ErrSenderQualificationRequired, as it is and wrapped, for a clear and
// for an extension. Each is one call of the setter with the token's ID and
// the expiry asked for, answered 403 sender_qualification_required naming
// the token and nothing of the error's text, never a token row; the store's
// other answers keep theirs, 404 unknown-token and the 500 of a store fault.
func TestATokenExpiryRefusedForSenderQualificationIsItsOwn403(t *testing.T) {
	s, _, _ := newTestServer(t)
	const id = "tok-kitchen"
	at := time.Date(2026, 12, 20, 9, 30, 0, 0, time.UTC)
	wrapped := fmt.Errorf("store said %q: %w", "distinctive-cause-7f3a", auth.ErrSenderQualificationRequired)
	refusal := map[string]any{"error": "sender_qualification_required",
		"message": "token " + id + ": current bearer requires sender qualification"}
	for _, tc := range []struct {
		name   string
		exp    *time.Time // the expiry asked for, nil a clear
		err    error
		status int
		want   map[string]any
	}{
		{"a clear refused", nil, auth.ErrSenderQualificationRequired, http.StatusForbidden, refusal},
		{"a clear refused, wrapped", nil, wrapped, http.StatusForbidden, refusal},
		{"an extension refused", &at, auth.ErrSenderQualificationRequired, http.StatusForbidden, refusal},
		{"an extension refused, wrapped", &at, wrapped, http.StatusForbidden, refusal},
		{"a token the store does not hold", &at, auth.ErrNotFound, http.StatusNotFound,
			map[string]any{"error": errCodeUnknownToken, "message": id}},
		{"a store fault", nil, errors.New("disk on fire"), http.StatusInternalServerError,
			map[string]any{"error": "set-expiry", "message": "the token's expiry was not changed: " + errMsgTokensNotSaved}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			type call struct {
				ID  string
				Exp *time.Time
			}
			var calls []call
			setExpiry := func(id string, exp *time.Time) (auth.Token, error) {
				c := call{ID: id}
				if exp != nil {
					e := *exp
					c.Exp = &e
				}
				calls = append(calls, c)
				return auth.Token{ID: id, Name: "Kitchen iPad"}, tc.err
			}
			mux := http.NewServeMux()
			mux.HandleFunc("PATCH /api/tokens/{id}", func(w http.ResponseWriter, r *http.Request) {
				s.setTokenLifecycle(w, r, setExpiry)
			})
			body := map[string]any{"expiresAt": nil}
			if tc.exp != nil {
				body["expiresAt"] = *tc.exp
			}
			var got map[string]any
			if code := doJSON(t, mux, http.MethodPatch, "/api/tokens/"+id, body, &got); code != tc.status {
				t.Errorf("answered %d, want %d", code, tc.status)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("answered %v, want %v", got, tc.want)
			}
			if len(calls) != 1 || calls[0].ID != id || (calls[0].Exp == nil) != (tc.exp == nil) ||
				(tc.exp != nil && !calls[0].Exp.Equal(*tc.exp)) {
				t.Errorf("the setter was called %+v, want once with %s and %v", calls, id, tc.exp)
			}
		})
	}
}

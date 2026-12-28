package main

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/packaging"
)

// TestAnUpdatesRestartSaysWhatItFound: once `bridge update --yes` has installed
// a version, a check of the service that could not tell has a hint of its own,
// never the one of a bridge with no service, and the Windows service is asked
// to restart, whether this terminal may do that or not (backlog B1831).
func TestAnUpdatesRestartSaysWhatItFound(t *testing.T) {
	const saysNone, saysRequested = "no service unit installed", "service restart requested"
	errRefused := errors.New("open service (need admin?): Access is denied.")
	service := serviceCheck{kind: packaging.KindWindowsSCM}
	for _, c := range []struct {
		name           string
		found          serviceCheck
		refusal        error // the restart's answer
		code, restarts int
		says, never    []string
	}{
		{"a check that could not tell", serviceCheck{err: errUntold}, nil, 0, 0,
			[]string{saysUnchecked, errUntold.Error(), "bridge serve"}, []string{saysNone, saysRequested}},
		{"no service", serviceCheck{}, nil, 0, 0, []string{saysNone}, []string{saysUnchecked, saysRequested}},
		{"the Windows service", service, nil, 0, 1, []string{saysRequested}, []string{saysNone, saysUnchecked}},
		{"the Windows service, its restart refused", service, errRefused, 1, 1,
			[]string{errRefused.Error(), "net stop 1-bit-bridge"}, []string{saysNone, saysUnchecked, saysRequested}},
	} {
		t.Run(c.name, func(t *testing.T) {
			standInForServiceChecks(t, &c.found)
			restarts, orig := 0, restartService
			restartService = func() error { restarts++; return c.refusal }
			t.Cleanup(func() { restartService = orig })
			var printed bytes.Buffer
			code := restartAfterInstall(true, strings.NewReader(""), &printed, &printed)
			if code != c.code || restarts != c.restarts {
				t.Errorf("the update ended with %d after %d restart(s), want %d after %d", code, restarts, c.code, c.restarts)
			}
			for _, text := range c.says {
				if !strings.Contains(printed.String(), text) {
					t.Errorf("the update did not say %q:\n%s", text, printed.String())
				}
			}
			for _, text := range c.never {
				if strings.Contains(printed.String(), text) {
					t.Errorf("the update said %q:\n%s", text, printed.String())
				}
			}
		})
	}
}

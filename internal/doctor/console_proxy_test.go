package doctor

import (
	"context"
	"slices"
	"testing"
)

// TestRunPrintsTheConsoleProxyLineAfterTheInstallLayoutLine pins where the
// report carries the line on a public console that answers plain HTTP for a
// proxy (Deps.ConsoleProxy, backlog B1875): asked once, right after the
// install-layout line and before tls-cert, and carried as it was answered; a
// func that returns no line adds none, and neither does a nil one; and a
// managed bridge never asks it, its console's address being the host's.
func TestRunPrintsTheConsoleProxyLineAfterTheInstallLayoutLine(t *testing.T) {
	layout := Check{Name: "install-layout", Status: Warn, Summary: "the data directory /m/data is inside library root /m (libraryRoots[0])"}
	console := Check{Name: "console-proxy", Status: Warn, Summary: "what the console is set to", Hint: "what to set"}
	asked := 0
	d := Deps{
		InstallLayout: func(context.Context) []Check { return []Check{layout} },
		ConsoleProxy:  func(context.Context) []Check { asked++; return []Check{console} },
	}
	rep := Run(context.Background(), d)
	i := slices.Index(rep.Checks, console)
	if asked != 1 || i < 1 || i+1 >= len(rep.Checks) || rep.Checks[i-1] != layout || rep.Checks[i+1].Name != checkNameTLSCert {
		t.Errorf("the console-proxy line was asked %d times and the report reads %v, want it once, between %s and %s",
			asked, checkNamesOf(rep.Checks), layout.Name, checkNameTLSCert)
	}

	without := Run(context.Background(), Deps{InstallLayout: d.InstallLayout})
	silent := Run(context.Background(), Deps{InstallLayout: d.InstallLayout,
		ConsoleProxy: func(context.Context) []Check { return nil }})
	if !slices.Equal(checkNamesOf(silent.Checks), checkNamesOf(without.Checks)) {
		t.Errorf("a console with no line changed the report:\n%v\nwant\n%v", checkNamesOf(silent.Checks), checkNamesOf(without.Checks))
	}

	asked = 0
	d.Managed = true
	managed := Run(context.Background(), d)
	if asked != 0 || slices.Contains(checkNamesOf(managed.Checks), console.Name) {
		t.Errorf("a managed bridge's report asked the console-proxy line %d times and carries %v", asked, checkNamesOf(managed.Checks))
	}
}

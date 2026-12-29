package main

import (
	"context"
	"fmt"
	"io"

	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/doctor"
)

// A public bridge's console that a proxy puts HTTPS in front of (backlog
// B1875): with deployment.adminTLSTerminatedByProxy on, the console itself
// answers plain HTTP. bridge init gives it 127.0.0.1, which a proxy on this
// machine reaches; a proxy on another machine or in a container needs another
// address, so the config takes any. Where the address is one other machines
// may reach, four places say so, from one question (plainConsoleBeyondLoopback)
// and in one set of words: bridge init once it has written or kept a config,
// serve in its journal at each start, and bridge doctor and the console's
// doctor in a line of their own. None of them refuses anything or changes an
// exit code.

// consoleProxyCheckName is the doctors' line on that console, shown only where
// it warns.
const consoleProxyCheckName = "console-proxy"

// consoleProxySummary and consoleProxyHint are the doctors' line, and
// consoleProxyNotice the two as init and serve say them. The words are fixed
// and hold no value from the config. They say no more than its settings show: a
// name may lead back to this machine, the environment can set the address in
// the file's place, and a doctor reads the settings, not the listener.
const (
	consoleProxySummary = "the console is set to answer plain HTTP at an address other machines may reach, " +
		"for a proxy to put HTTPS in front"
	consoleProxyHint = "If the proxy can reach 127.0.0.1 on this machine, use that as the host of adminAddress " +
		"(or of BRIDGE_ADMIN_ADDRESS, where it is set); otherwise let only the proxy reach the port"
	consoleProxyNotice = consoleProxySummary + ". " + consoleProxyHint
)

// plainConsoleBeyondLoopback reports whether cfg, as it loaded, is a public
// bridge whose console answers plain HTTP for a proxy at any address but one of
// this machine's own: a loopback IP or localhost, as a loopback install's
// adminAddress must be (config.ValidateLoopbackAddress, which looks no name
// up). A nil cfg, one that did not load, is not.
func plainConsoleBeyondLoopback(cfg *config.Config) bool {
	return cfg != nil && cfg.IsPublic() && cfg.Deployment.AdminTLSTerminatedByProxy &&
		config.ValidateLoopbackAddress("adminAddress", cfg.AdminAddress) != nil
}

// warnConsoleProxy is bridge init's line on that console, for the config it
// wrote or kept as that config loads. init's preflight carries no such line
// (initPreflightDeps), so a run says it once whether or not the preflight runs.
func warnConsoleProxy(w io.Writer, cfg *config.Config) {
	if plainConsoleBeyondLoopback(cfg) {
		fmt.Fprintf(w, "warning: %s.\n", consoleProxyNotice)
	}
}

// doctorConsoleProxy is doctor.Deps.ConsoleProxy for a config that loaded as
// cfg: one warn, or no line at all.
func doctorConsoleProxy(cfg *config.Config) func(context.Context) []doctor.Check {
	return func(context.Context) []doctor.Check {
		if !plainConsoleBeyondLoopback(cfg) {
			return nil
		}
		return []doctor.Check{{Name: consoleProxyCheckName, Status: doctor.Warn,
			Summary: consoleProxySummary, Hint: consoleProxyHint}}
	}
}

// logConsoleProxy is serve's journal line on that console, once at each start,
// at Warn, for the config serve starts from, the environment's overrides
// included.
func logConsoleProxy(cfg *config.Config) {
	if plainConsoleBeyondLoopback(cfg) {
		logger.Warn(consoleProxyNotice)
	}
}

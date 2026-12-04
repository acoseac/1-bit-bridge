package doctor

import (
	"strconv"

	"github.com/acoseac/1-bit-bridge/internal/consolelan"
)

// The console's home-network lines (backlog B989, the plan's §5.3), right
// after port-admin.
const (
	checkNameConsoleLAN         = "console-lan"
	checkNameConsoleLANRollback = "console-lan-rollback"
)

// adminPortCheckAt is port-admin's place in Run's list, after which the
// console's home-network lines go.
const adminPortCheckAt = 4

// ConsoleLANFacts is what a doctor knows of the console's home-network
// posture (the plan's §5.3): what the running bridge reports of its socket,
// which is the service's and its start's, and apart from it what bridge.yaml
// says now and what this process's own environment sets, each said as what it
// is, since a doctor run from a shell need not share the service's
// environment.
type ConsoleLANFacts struct {
	// Port is adminAddress's port, the home-network socket's.
	Port int
	// Reported says a bridge on Port said where its console answers, a
	// bridge older than this change saying nothing; State is what it said.
	Reported bool
	State    consolelan.State
	// FileKey is bridge.yaml's adminLANAddress as the file reads now
	// (consolelan.FileKey*).
	FileKey string
	// EnvSet says this process's environment sets BRIDGE_ADMIN_LAN_ADDRESS
	// to something.
	EnvSet bool
	// Console is the console's own doctor, whose process is the running
	// bridge and whose environment is the service's.
	Console bool
	// NotGraded is why the config was not read, "" where it was; the
	// rollback line does not run then, as the port checks do not.
	NotGraded string
}

// consoleLANChecks are the two lines: console-lan on every run, nil facts
// included, and console-lan-rollback only from facts of a config this run read.
func consoleLANChecks(d Deps) []Check {
	out := []Check{consoleLANLine(d.ConsoleLAN)}
	f := d.ConsoleLAN
	if f == nil || f.NotGraded != "" {
		return out
	}
	if c, ok := consoleLANRollbackLine(*f); ok {
		out = append(out, c)
	}
	return out
}

// fileSays reports whether bridge.yaml holds the key now, empty or not.
func (f ConsoleLANFacts) fileSays() bool {
	return f.FileKey != "" && f.FileKey != consolelan.FileKeyAbsent
}

// consoleLANLine is console-lan, whatever was asked or answered: the facts, then
// consolelan.TurnOff with RollbackWords, in the hint of the warn a socket that listens
// or waits makes, else in the summary of an ok, which a plain report prints alone.
func consoleLANLine(f *ConsoleLANFacts) Check {
	way := consolelan.TurnOff() + " " + consolelan.RollbackWords
	summary := "the running bridge was not asked where its console answers"
	var st consolelan.State
	switch {
	case f == nil:
	case !f.Reported:
		summary = "nothing on port " + strconv.Itoa(f.Port) + ", the admin port this doctor's config names, said where the console answers"
	default:
		st, summary = f.State, runningConsoleLANLine(*f)
	}
	switch st.State {
	case consolelan.StateListening:
		return warn(checkNameConsoleLAN, summary, way+" Don't forward this port on a router.")
	case consolelan.StateWaiting:
		return warn(checkNameConsoleLAN, summary, "If you meant to open it: "+consolelan.ReasonHint(st.Reason, st.Interface)+". "+way)
	}
	return ok(checkNameConsoleLAN, summary+". "+way)
}

// runningConsoleLANLine is console-lan's facts for a running bridge that
// reported its socket: the socket's state and its start's source, and this
// shell's variable where it is not the running bridge's (D14).
func runningConsoleLANLine(f ConsoleLANFacts) string {
	st := f.State
	summary := "the console's home-network socket is in a state this doctor does not know"
	switch st.State {
	case consolelan.StateListening:
		summary = "the console answers on the home network at " + st.URL + ", with no password and over plain HTTP: " +
			"anyone on that network can watch it and change the bridge's settings, music and devices"
		if st.Interface != "" {
			summary += "; held to " + st.Interface
			if st.Hold != "" {
				summary += " (" + st.Hold + ")"
			}
		}
	case consolelan.StateWaiting:
		summary = "the console answers on this machine only: " + consolelan.ReasonWords(st.Reason, st.Address, f.Port, st.Interface)
		if consolelan.Retried(st.Reason) {
			summary += "; tried again every 5 s"
		}
	case consolelan.StateOff:
		summary = "the console's home-network socket is off; the running bridge keeps what it took at its start until it restarts"
	}
	if where := consolelan.SourceWords(st.Source); where != "" {
		summary += ". It is " + where
	}
	if !f.Console {
		envServed := st.Source == consolelan.SourceEnvironment || st.Source == consolelan.SourceBoth
		if f.EnvSet != envServed {
			summary += "; this shell's BRIDGE_ADMIN_LAN_ADDRESS is not the running bridge's: the service's environment is the one that counts"
		}
	}
	return summary
}

// consoleLANRollbackLine is console-lan-rollback: while bridge.yaml holds the
// key now, empty or not, whatever the running bridge does (the plan's §2.7).
func consoleLANRollbackLine(f ConsoleLANFacts) (Check, bool) {
	if !f.fileSays() {
		return Check{}, false
	}
	return warn(checkNameConsoleLANRollback,
		"the bridge.yaml this doctor read defines adminLANAddress: bridge 0.2.3 and earlier refuse this file, so an update's automatic rollback to one of them is not made "+
			"and one installed by hand will not start",
		consolelan.RollbackWords+" Where the posture is wanted, BRIDGE_ADMIN_LAN_ADDRESS costs no rollback"), true
}

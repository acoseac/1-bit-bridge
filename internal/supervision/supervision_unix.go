//go:build !windows

package supervision

import (
	"os"
	"strconv"
	"strings"
)

// isSupervisedForOS asks whether launchd or systemd started this
// process: a supervisor that will relaunch us after we exit with
// RestartExitCode (launchd's KeepAlive {SuccessfulExit: false},
// which relaunches an unsuccessful exit only, and systemd's
// Restart=always, which relaunches any: both of which the bridge's
// `init` command writes into the unit files it ships). Otherwise →
// unsupervised; the admin UI must not promise auto-relaunch.
func isSupervisedForOS() bool {
	return startedByServiceManager(os.LookupEnv, os.Getpid(), os.Getppid())
}

// startedByServiceManager reports whether launchd or systemd started
// the process pid itself, from its environment and its parent's PID.
// The variables alone do not say so: every child inherits them, and a
// bridge started by hand in a terminal was taken for a service (backlog
// B1813). So each manager's variable is held to a PID as well.
//
// A variable counts as set when it is there and not empty. Only
// SYSTEMD_EXEC_PID tells "not there" from "there but empty", which is
// why lookup has the shape of os.LookupEnv. The PIDs and the lookup
// are parameters so that `supervision_unix_test.go` needs no real
// environment and no subprocess.
func startedByServiceManager(lookup func(string) (string, bool), pid, ppid int) bool {
	get := func(name string) string { v, _ := lookup(name); return v }
	self := strconv.Itoa(pid)
	// launchd sets XPC_SERVICE_NAME to the job's Label for the jobs it
	// starts (packaging.ServiceLabel for the agent `bridge init`
	// installs), and is itself their parent, PID 1. Both are asked,
	// because neither is enough.
	//
	// The label is inherited, and the entire macOS user session is a
	// launchd subtree: a shell inside a desktop app has the app's own
	// label, "application.<bundle id>.…", and a nohup-launched bridge
	// on a Mac dev fixture had "0" (found after PR #124: the admin UI
	// promised a relaunch that was not going to happen). Neither names
	// a service. A service's own label reaches its children too.
	//
	// The parent is PID 1 as well for a bridge that a closed app
	// window left running.
	label := strings.TrimSpace(get("XPC_SERVICE_NAME"))
	if label != "" && label != "0" && !strings.HasPrefix(label, "application.") && ppid == 1 {
		return true
	}
	// systemd sets INVOCATION_ID for services it spawns, the same one
	// for every process of the unit. SYSTEMD_EXEC_PID, since systemd
	// 248, is the PID of the process systemd itself started, there to
	// be compared with one's own (systemd.exec(5)): a child finds
	// another process's. One that is not there is taken for an older
	// systemd, where INVOCATION_ID alone has to decide; one that is
	// there but empty or no number is no match. INVOCATION_ID has no
	// analogous "0" sentinel: it is either an actual ID or unset.
	if get("INVOCATION_ID") != "" {
		if execPID, ok := lookup("SYSTEMD_EXEC_PID"); !ok || execPID == self {
			return true
		}
	}
	// systemd socket activation: a `bridge.socket` unit hands the
	// listening fd to the bridge and starts it on the first incoming
	// connection. The handoff sets LISTEN_FDS to the inherited fd
	// count and LISTEN_PID to the receiving process's PID. Per
	// sd_listen_fds(3) we MUST verify LISTEN_PID matches getpid() —
	// the env can leak from a parent that exec()'d us, and without
	// the PID check a parent socket-activated by systemd would
	// falsely promote any unrelated child to "supervised". Socket
	// activation implies the same Restart=on-failure semantics as a
	// service-unit launch, so it correctly answers "yes, supervised."
	//
	// LISTEN_FDS=0 is the documented "no fds inherited" sentinel
	// (sd_listen_fds(3): "the function returns the number of file
	// descriptors passed … if no file descriptors have been passed,
	// 0 is returned"). Same semantic as the XPC_SERVICE_NAME=0
	// sentinel above: a value is set but it announces "you are NOT
	// socket-activated." Parse with strconv and require fds > 0 to
	// reject the false-positive case.
	if fds, err := strconv.Atoi(get("LISTEN_FDS")); err == nil && fds > 0 &&
		get("LISTEN_PID") == self {
		return true
	}
	return false
}

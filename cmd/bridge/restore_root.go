package main

import (
	"os"
	"sync/atomic"
	"time"
)

// The probes of the data dir bridge restore holds, named by when they are
// made.
const (
	probeBeforeLock = "before its lock"
	probeLocked     = "once its lock was taken"
	probeAsked      = "after the confirmation"
)

// dataDirProbeWait bounds each probe of restore's data dir. A test shortens
// it.
var dataDirProbeWait = 10 * time.Second

// restoreProbeHook, nil in production, runs where restore probes its data
// dir: at "begin" before a probe's read, a non-nil answer standing in for
// the read's error; at "opened" once the first probe holds its root; at
// "end" once a probe has answered. And at "open" just before the lock file
// is opened, at "held" once its lock is found held, before the pid's read.
var restoreProbeHook atomic.Pointer[func(phase, at string, r *os.Root) error]

// probeStep runs restoreProbeHook's hook, if any.
func probeStep(phase, at string, r *os.Root) error {
	if hook := restoreProbeHook.Load(); hook != nil && *hook != nil {
		return (*hook)(phase, at, r)
	}
	return nil
}

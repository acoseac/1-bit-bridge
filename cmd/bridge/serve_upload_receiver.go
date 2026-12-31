package main

import (
	"context"
	"errors"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/api"
	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/ctxerr"
	"github.com/acoseac/1-bit-bridge/internal/fsutil"
	"github.com/acoseac/1-bit-bridge/internal/logging"
	"github.com/acoseac/1-bit-bridge/internal/upload"
)

// takesUploads is whether this start opens the routes for music from another bridge.
func takesUploads(cfg *config.Config) bool { return cfg.Upload.Receiver && !cfg.Demo.Enabled }

// receiverProof has the upload manager wait for the word of the storage where
// upload.receiverProofFile says so. Only what other bridges send is waited for, so on
// a bridge that takes nothing from them the setting changes nothing, and that is said.
func receiverProof(cfg *config.Config, waiting upload.WaitingReceipts) upload.Option {
	file := cfg.Upload.ReceiverProofFile
	if file != "" && !takesUploads(cfg) {
		logging.Component("upload").Info("upload.receiverProofFile has no effect: this bridge takes no music from other bridges")
		file = ""
	}
	return upload.WithReceiverProof(file, cfg.Upload.ReceiverMaxBacklogBytes, waiting)
}

// startUploadReceiver lets another bridge send music to apiSrv, through the
// console's own manager: one manager has the locks, the sessions and the count for
// the library limit. What goes with it runs in join and ends with ctx: the pass
// over the receipts, the scans of what arrived, and the wait for the commits under
// way, which outlive their requests, so that no server's shutdown waits for them.
func startUploadReceiver(ctx context.Context, join *sync.WaitGroup, apiSrv *api.Server, mgr *upload.Manager, scanner libraryScans, scanned func()) {
	scans := &receivedScans{scanner: scanner, scanned: scanned, wake: make(chan struct{}, 1)}
	join.Go(func() { mgr.RunReceipts(ctx, 10*time.Minute) })
	join.Go(func() { scans.run(ctx) })
	join.Go(func() {
		<-ctx.Done()
		apiSrv.DrainUploads()
	})
	apiSrv.ReceiveUploads(api.UploadReceiving{Manager: mgr, Stopping: ctx, Scan: scans.ask})
}

// libraryScans is what receivedScans asks of the library's scanner.
type libraryScans interface {
	Scan(ctx context.Context) (int, error)
	ScanSubtree(ctx context.Context, dir string) (int, error)
}

// receivedScans scans the folders that music from another bridge arrived in, as the
// console does after an upload of its own, one scan at a time. It is apart from the
// console's scans, which nothing may join once the console has begun to stop.
type receivedScans struct {
	scanner libraryScans
	scanned func()        // told after the scan of each folder; a full scan has a hook of its own
	wake    chan struct{} // holds one

	mu    sync.Mutex
	asked []arrival
}

// arrival is the folders that one commit brought files into.
type arrival struct {
	root string   // the library's folder
	dirs []string // below root, with slashes
}

// ask has dirs scanned and returns at once.
func (s *receivedScans) ask(root string, dirs []string) {
	s.mu.Lock()
	s.asked = append(s.asked, arrival{root, dirs})
	s.mu.Unlock()
	select {
	case s.wake <- struct{}{}:
	default: // the look it holds already finds this too
	}
}

// run scans what is asked for until ctx ends.
func (s *receivedScans) run(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.wake:
		}
		s.mu.Lock()
		asked := s.asked
		s.asked = nil
		s.mu.Unlock()
		for _, a := range asked {
			if s.scan(ctx, a) {
				break
			}
		}
	}
}

// scan looks at the folders of a. Nothing asked for so far is left to look at once
// that took a full scan, which takes every library in, or at a stop.
func (s *receivedScans) scan(ctx context.Context, a arrival) (done bool) {
	dirs, all := upload.PlanScanDirs(a.dirs, upload.MaxSubtreeScans)
	if !all {
		dirs, all = upload.SpellScanDirs(a.root, dirs)
	}
	if all {
		_, err := s.scanner.Scan(ctx)
		a.logFailure(ctx, ".", err)
		return true
	}
	for _, dir := range dirs {
		if ctx.Err() != nil {
			return true
		}
		_, err := s.scanner.ScanSubtree(ctx, filepath.Join(a.root, filepath.FromSlash(dir)))
		a.logFailure(ctx, dir, err)
		s.scanned()
	}
	return false
}

// logFailure logs that a scan of the library's folder dir failed. One that a stop
// ended did not, nor one that a change of the library's folders ended, which scans
// them itself. An error of the scanner may quote where the library lies: that is
// left out.
func (a arrival) logFailure(ctx context.Context, dir string, err error) {
	if err = ctxerr.WithoutCancellation(ctx, err); err == nil || errors.Is(err, context.Canceled) {
		return
	}
	why := strings.ReplaceAll(fsutil.ErrorWithoutPath(err), strings.Trim(strconv.Quote(a.root), `"`), "")
	logger.Error("the scan of received music failed", "folder", dir, "err", why)
}

//go:build unix

package admin

import (
	"encoding/json"
	"net/http"
	"os"
	"syscall"
	"testing"
	"time"
)

// TestAPipeAtTheConfigsNameIsNoFileToTheSwitch: with a named pipe standing at
// bridge.yaml's name, the switch's read of the file refuses it at once and
// waits for no writer: the page is answered, the switch cannot be moved, and
// it says the file's reason.
func TestAPipeAtTheConfigsNameIsNoFileToTheSwitch(t *testing.T) {
	srv, cfgPath := newLANSwitchServer(t, "", "", lanSwitchBox(lanSwitchA+"/24"))
	if err := os.Remove(cfgPath); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(cfgPath, 0o600); err != nil {
		t.Skipf("no named pipe here: %v", err)
	}
	// A read that waits on the pipe gets a writer, and so its end, as the
	// test ends.
	t.Cleanup(func() {
		if f, err := os.OpenFile(cfgPath, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			_ = f.Close()
		}
	})
	answered := make(chan []byte, 1)
	go func() {
		rr := serveTo(srv, loopbackRequest(http.MethodGet, "/api/settings", testConsoleHost, nil))
		answered <- rr.Body.Bytes()
	}()
	select {
	case body := <-answered:
		var got struct {
			ConsoleLAN *lanSwitchShown `json:"consoleLAN"`
		}
		if err := json.Unmarshal(body, &got); err != nil || got.ConsoleLAN == nil || got.ConsoleLAN.Usable || got.ConsoleLAN.Status != lanWhyFile {
			t.Errorf("the switch over a pipe: %+v (%v)", got.ConsoleLAN, err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the switch's read of bridge.yaml waits on the named pipe at its name")
	}
}

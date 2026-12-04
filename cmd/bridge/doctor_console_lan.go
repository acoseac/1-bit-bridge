package main

import (
	"context"
	"os"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/admin"
	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/consolelan"
	"github.com/acoseac/1-bit-bridge/internal/doctor"
)

// consoleLANAskBound bounds bridge doctor's ask of the running bridge's
// GET /api/console (the plan's §5.3): a second, and no answer is a bridge
// not running.
const consoleLANAskBound = time.Second

// consoleLANEnvVar is the field's variable, as config derives it.
const consoleLANEnvVar = "BRIDGE_ADMIN_LAN_ADDRESS"

// consoleLANFileNow is what bridge.yaml's adminLANAddress key holds as the
// file reads now: the doctor's own read (D14), apart from what the running
// bridge took at its start.
func consoleLANFileNow(path string) string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	k, err := config.LANKeyOf(raw)
	if err != nil {
		return ""
	}
	return string(k.State)
}

// doctorConsoleLAN is bridge doctor's facts: the running bridge's report of
// its socket, asked over adminAddress within consoleLANAskBound; what the
// file holds now; and whether this shell's environment sets the variable.
// The source is never judged from this shell's environment (D7, D14).
func doctorConsoleLAN(ctx context.Context, cfgPath string, cfg *config.Config) *doctor.ConsoleLANFacts {
	if cfg == nil || cfg.IsPublic() {
		return nil
	}
	f := &doctor.ConsoleLANFacts{Port: consoleLANPortOf(cfg), FileKey: consoleLANFileNow(cfgPath), EnvSet: os.Getenv(consoleLANEnvVar) != ""}
	askCtx, cancel := context.WithTimeout(ctx, consoleLANAskBound)
	defer cancel()
	var got struct {
		LAN *consolelan.State `json:"lan"`
	}
	if fetchAdminJSON(askCtx, probeLoopbackAddr(adminListenAddress(cfg)), "/api/console", &got) == nil && got.LAN != nil {
		f.Reported, f.State = true, *got.LAN
	}
	return f
}

// servingConsoleLAN is the console's doctor's facts: the serving process's
// own socket state and its plan's port, whatever d's load set, and the file
// as it reads now only where that load took a loopback config.
func servingConsoleLAN(lan func() (admin.ConsoleLANState, int), d doctor.Deps) *doctor.ConsoleLANFacts {
	st, port := lan()
	f := &doctor.ConsoleLANFacts{Port: port, Reported: true, State: st, Console: true}
	if d.ConfigFile != nil && d.ConfigFile.LoadErr == nil && d.ConfigFile.Path != "" && d.DataDir != "" && !d.PublicMode {
		f.FileKey = consoleLANFileNow(d.ConfigFile.Path)
	}
	return f
}

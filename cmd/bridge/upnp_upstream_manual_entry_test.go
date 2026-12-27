package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/admin"
	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/upnp"
	"github.com/acoseac/1-bit-bridge/internal/upnpingest"
)

// describedServer answers a media server's description, which names udn as
// the device's own (none when empty), and returns the address of it, as an
// operator types it.
func describedServer(t *testing.T, udn string) string {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/xml")
		fmt.Fprintf(w, `<?xml version="1.0"?>
<root xmlns="urn:schemas-upnp-org:device-1-0"><device>
<deviceType>urn:schemas-upnp-org:device:MediaServer:1</deviceType>
<friendlyName>Cellar NAS</friendlyName><manufacturer>Acme</manufacturer><UDN>%s</UDN>
<serviceList><service>
<serviceType>urn:schemas-upnp-org:service:ContentDirectory:1</serviceType>
<serviceId>urn:upnp-org:serviceId:ContentDirectory</serviceId>
<controlURL>/ctl/ContentDir</controlURL>
</service></serviceList></device></root>`, udn)
	}))
	t.Cleanup(ts.Close)
	return ts.URL + "/rootDesc.xml"
}

// announced is the cache entry of a server SSDP found, as the discovery
// client writes it: under the UDN it announced, with no DeviceUDN.
func announced(udn string) upnp.ServerInfo {
	return upnp.ServerInfo{
		UDN: udn, FriendlyName: "Cellar NAS", Manufacturer: "Acme",
		ContentDirectoryControlURL: "http://192.168.0.70:8200/ctl", LastSeenAt: time.Now(),
	}
}

// consoleOver is the console's adapter over a bridge.yaml that holds servers,
// with a discovery cache that has found none yet.
func consoleOver(t *testing.T, servers ...config.UPnPUpstreamServerConfig) *upnpAdminAdapter {
	t.Helper()
	a, _, _ := upnpAdapterForPersistTest(t, newUPnPTestCfg(t, servers...))
	a.cache, a.state = upnp.NewServerCache(), newUPnPAdminState()
	if err := a.updateCfg(func(*config.Config) error { return nil }); err != nil {
		t.Fatalf("write bridge.yaml: %v", err)
	}
	return a
}

// pollManualServers runs the manual poller once over the console's servers
// and into its cache, with the server list and the UDNs serve hands it. It
// stands for the poll after a restart: serve hands the poller the servers it
// started with, and this reads the live ones. Never use it for the time
// between an add and that restart, when the poller does not know the address.
func pollManualServers(t *testing.T, a *upnpAdminAdapter) {
	t.Helper()
	upnp.NewManualPoller(upnp.ManualPollerConfig{
		Cache:     a.cache,
		Servers:   func() []upnp.ManualServer { return manualServersFrom(a.cfgHolder.Load()) },
		KnownUDNs: func() map[string]struct{} { return foreignConfiguredUDNs(a.cfgHolder.Load()) },
	}).PollOnce(t.Context())
}

// TestAConfiguredServersRowSaysWhatItsEntryHolds drives the console's row of
// a server from "not seen" to what its cache entry says, whichever way the
// server is configured and found. ResolvedUDN is the device's own UDN, never
// the key the bridge caches a server under that was given by its address.
func TestAConfiguredServersRowSaysWhatItsEntryHolds(t *testing.T) {
	const own = "uuid:Cellar-1" // as the device writes it
	for _, tc := range []struct {
		name, udn string // udn as configured
		byAddress bool
		described string // the UDN the description names
		resolved  string
	}{
		{"by its address", "", true, own, own},
		{"by its address, its description naming no UDN", "", true, "", ""},
		{"an uppercase UDN beside the address", "uuid:CELLAR-1", true, own, own},
		{"a lowercase UDN beside the address", "uuid:cellar-1", true, own, own},
		{"a mixed-case UDN that SSDP found, typed with stray spaces", " " + own + " ", false, "", own},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := config.UPnPUpstreamServerConfig{Name: "Cellar", UDN: tc.udn}
			if tc.byAddress {
				srv.ManualDescriptionURL = describedServer(t, tc.described)
			}
			a := consoleOver(t, srv)
			if row := a.ConfiguredServers(t.Context())[0]; row.Discovered || row.FriendlyName != "" || row.LastSeenAt != nil {
				t.Errorf("before anything answered the row is %+v, want one not seen", row)
			}

			if tc.byAddress {
				pollManualServers(t, a)
			} else {
				a.cache.Upsert(announced(own))
			}
			row := a.ConfiguredServers(t.Context())[0]
			if !row.Discovered || row.FriendlyName != "Cellar NAS" || row.Manufacturer != "Acme" ||
				!strings.Contains(row.ControlURL, "/ctl") || row.LastSeenAt == nil {
				t.Errorf("row = %+v, want it discovered, with its entry's name, maker, control address and time", row)
			}
			if row.ResolvedUDN != tc.resolved {
				t.Errorf("ResolvedUDN = %q, want %q", row.ResolvedUDN, tc.resolved)
			}
			row.StableKey = "" // the one field that carries the bridge's own key
			if body, err := json.Marshal(row); err != nil || strings.Contains(strings.ToLower(string(body)), "manual:") {
				t.Errorf("the row names the bridge's own key outside its stable key: %s (err %v)", body, err)
			}
		})
	}
}

// TestThePlayersRowOfAManualServerFollowsItsEntry reads the player's source
// rows through the closure serve hands the console.
func TestThePlayersRowOfAManualServerFollowsItsEntry(t *testing.T) {
	a := consoleOver(t,
		config.UPnPUpstreamServerConfig{Name: "Cellar", ManualDescriptionURL: describedServer(t, "uuid:Cellar-1")},
		config.UPnPUpstreamServerConfig{Name: "Attic", UDN: "uuid:ATTIC-1", ManualDescriptionURL: describedServer(t, "uuid:Attic-1")},
	)
	sources := playerUPnPSourcesAdapter(&upnpUpstreamLifecycle{cache: a.cache}, a.cfgHolder)
	servers := a.cfgHolder.Load().UPnPUpstream.Servers
	rows := func(online bool) []admin.UPnPSource {
		return []admin.UPnPSource{
			{Key: upnpingest.StableServerKey(servers[0]), Name: "Cellar", Online: online},
			{Key: "uuid:attic-1", Name: "Attic", Online: online},
		}
	}
	if got, want := sources(), rows(false); !slices.Equal(got, want) {
		t.Errorf("before the poller found them the rows are %+v, want %+v", got, want)
	}
	pollManualServers(t, a)
	if got, want := sources(), rows(true); !slices.Equal(got, want) {
		t.Errorf("with their entries cached the rows are %+v, want %+v", got, want)
	}
	unnamed := servers[0]
	unnamed.Name = " "
	if got := upnpSourceFor(unnamed, a.cache).Name; got != "Cellar NAS" {
		t.Errorf("a server with no name of the operator's reads %q, want its device's name", got)
	}
}

// TestTheConsoleOffersNoServerItHas pins what "Discovered on LAN" leaves
// out. Each cached entry below is one that a single exclusion catches, and a
// stranger beside it is offered still.
func TestTheConsoleOffersNoServerItHas(t *testing.T) {
	manual := func(t *testing.T) *upnpAdminAdapter {
		a := consoleOver(t, config.UPnPUpstreamServerConfig{
			Name: "Cellar", ManualDescriptionURL: describedServer(t, "uuid:Cellar-1"),
		})
		pollManualServers(t, a)
		return a
	}
	for name, console := range map[string]func(t *testing.T) *upnpAdminAdapter{
		"the entry of a server given by its address": manual,
		"that entry, the server removed a moment ago": func(t *testing.T) *upnpAdminAdapter {
			a := manual(t)
			address := a.cfgHolder.Load().UPnPUpstream.Servers[0].ManualDescriptionURL
			if err := a.RemoveServer(t.Context(), address); err != nil {
				t.Fatalf("RemoveServer: %v", err)
			}
			return a
		},
		"a key of the bridge's own in another letter case": func(t *testing.T) *upnpAdminAdapter {
			a := consoleOver(t)
			a.cache.Upsert(announced("Manual:ab12"))
			return a
		},
		"a configured UDN announced in another letter case": func(t *testing.T) *upnpAdminAdapter {
			a := consoleOver(t, config.UPnPUpstreamServerConfig{Name: "Attic", UDN: "uuid:Attic-1"})
			a.cache.Upsert(announced("uuid:ATTIC-1"))
			return a
		},
		"the device of a server given by its address, announced in another letter case": func(t *testing.T) *upnpAdminAdapter {
			a := manual(t)
			a.cache.Upsert(announced("uuid:CELLAR-1"))
			return a
		},
	} {
		t.Run(name, func(t *testing.T) {
			a := console(t)
			a.cache.Upsert(announced("uuid:stranger"))
			var offered []string
			for _, s := range a.DiscoveredServers() {
				offered = append(offered, s.UDN)
			}
			if !slices.Equal(offered, []string{"uuid:stranger"}) {
				t.Errorf("offered %q, want the stranger alone", offered)
			}
		})
	}
}

// TestTheConsoleRefusesAServerItHasByItsAddress: one server must not get a
// second entry. A stale offer of the bridge's own key would share the first
// one's stable key, and each entry's walk deletes the other's tracks; the
// device's own UDN would make the poller leave the first one out, and its
// tracks stop playing.
func TestTheConsoleRefusesAServerItHasByItsAddress(t *testing.T) {
	asIs := func(key string) string { return key }
	for _, tc := range []struct {
		name   string
		udn    func(key string) string
		remove bool
		want   error
	}{
		{"its key", asIs, false, admin.ErrUPnPValidation},
		{"its key in another letter case", strings.ToUpper, false, admin.ErrUPnPValidation},
		{"its key, the server removed a moment ago", asIs, true, admin.ErrUPnPValidation},
		{"its device's UDN", func(string) string { return "uuid:Cellar-1" }, false, admin.ErrUPnPDuplicateUDN},
		{"its device's UDN in another letter case", func(string) string { return "UUID:CELLAR-1" }, false, admin.ErrUPnPDuplicateUDN},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := config.UPnPUpstreamServerConfig{Name: "Cellar", ManualDescriptionURL: describedServer(t, "uuid:Cellar-1")}
			a := consoleOver(t, srv)
			pollManualServers(t, a)
			if tc.remove {
				if err := a.RemoveServer(t.Context(), srv.ManualDescriptionURL); err != nil {
					t.Fatalf("RemoveServer: %v", err)
				}
			}
			before, err := os.ReadFile(a.cfgPath)
			if err != nil {
				t.Fatal(err)
			}
			err = a.AddServer(t.Context(), admin.UPnPServerAddRequest{Name: "Again", UDN: tc.udn(upnpingest.StableServerKey(srv))})
			if !errors.Is(err, tc.want) {
				t.Errorf("AddServer = %v, want %v", err, tc.want)
			}
			if after, err := os.ReadFile(a.cfgPath); err != nil || !bytes.Equal(after, before) {
				t.Errorf("bridge.yaml changed over a refused entry (err %v):\n%s", err, after)
			}
		})
	}
}

// TestTheConsoleStillTakesAnotherServer: only two UDNs that are both there
// are compared, and only with an entry that is still configured.
func TestTheConsoleStillTakesAnotherServer(t *testing.T) {
	for _, tc := range []struct {
		name, described string
		remove          bool
		add             admin.UPnPServerAddRequest
	}{
		{"by its UDN", "uuid:Cellar-1", false, admin.UPnPServerAddRequest{UDN: "uuid:Attic-1"}},
		{"by its address, the first one's description naming no UDN", "", false,
			admin.UPnPServerAddRequest{ManualDescriptionURL: "http://192.168.0.63:8200/rootDesc.xml"}},
		{"by its UDN, its entry by the address removed", "uuid:Cellar-1", true, admin.UPnPServerAddRequest{UDN: "uuid:Cellar-1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := config.UPnPUpstreamServerConfig{Name: "Cellar", ManualDescriptionURL: describedServer(t, tc.described)}
			a := consoleOver(t, srv)
			pollManualServers(t, a)
			if tc.remove {
				if err := a.RemoveServer(t.Context(), srv.ManualDescriptionURL); err != nil {
					t.Fatalf("RemoveServer: %v", err)
				}
			}
			tc.add.Name = "Attic"
			if err := a.AddServer(t.Context(), tc.add); err != nil {
				t.Errorf("AddServer = %v, want it taken", err)
			}
		})
	}
}

// TestAFileThatHoldsOneServerTwiceLoadsAndShowsBoth: a bridge.yaml whose
// operator took the offer, before the console refused it, keeps both entries.
func TestAFileThatHoldsOneServerTwiceLoadsAndShowsBoth(t *testing.T) {
	first := config.UPnPUpstreamServerConfig{Name: "Cellar", ManualDescriptionURL: describedServer(t, "uuid:Cellar-1"), PathPrefix: "cellar"}
	key := upnpingest.StableServerKey(first)
	a := consoleOver(t, first, config.UPnPUpstreamServerConfig{Name: "Cellar NAS", UDN: key, PathPrefix: "cellar-2"})
	loaded, err := config.Load(a.cfgPath)
	if err != nil {
		t.Fatalf("load bridge.yaml: %v", err)
	}
	a.cfgHolder = config.NewRuntimeConfig(loaded)
	pollManualServers(t, a)
	rows := a.ConfiguredServers(t.Context())
	if len(rows) != 2 {
		t.Fatalf("the console shows %d rows, want both", len(rows))
	}
	for _, row := range rows {
		if !row.Discovered || row.StableKey != key || row.ResolvedUDN != "uuid:Cellar-1" {
			t.Errorf("row = %+v, want it discovered under %q, its device named", row, key)
		}
	}
}

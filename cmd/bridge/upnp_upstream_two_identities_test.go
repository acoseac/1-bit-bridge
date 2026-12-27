package main

import (
	"bytes"
	"errors"
	"os"
	"slices"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/admin"
	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/upnp"
	"github.com/acoseac/1-bit-bridge/internal/upnpingest"
)

// A media server has two identities, its UDN and the address of its
// description, and can be configured by either. Until a restart hands an added
// address to the manual poller, only where SSDP read a device's description
// says that the two are one server (backlog B1859), so nothing here polls.

// cellarAddress is where uuid:Cellar-1 describes itself.
const cellarAddress = "http://192.0.2.7:8200/rootDesc.xml"

// foundAt is the cache entry of a server that SSDP found, whose announcement
// gave address as the place of its description.
func foundAt(udn, address string) upnp.ServerInfo {
	info := announced(udn)
	info.DescriptionURL = address
	return info
}

// TestTheConsoleOffersNoServerFoundAtAnAddressItHas: taken up, the offer would
// make a second entry of the server, and the poller would leave the first one
// out from the next restart on.
func TestTheConsoleOffersNoServerFoundAtAnAddressItHas(t *testing.T) {
	for _, tc := range []struct {
		name string
		has  config.UPnPUpstreamServerConfig
		want []string
	}{
		{"a server given by its address", config.UPnPUpstreamServerConfig{Name: "Cellar", ManualDescriptionURL: cellarAddress},
			[]string{"uuid:Attic-1", "uuid:Shed-1"}},
		{"a server given by another", config.UPnPUpstreamServerConfig{Name: "Loft", ManualDescriptionURL: "http://192.0.2.8:8200/rootDesc.xml"},
			[]string{"uuid:Attic-1", "uuid:Cellar-1", "uuid:Shed-1"}},
		{"a server with no address", config.UPnPUpstreamServerConfig{Name: "Loft", UDN: "uuid:Loft-1"},
			[]string{"uuid:Attic-1", "uuid:Cellar-1", "uuid:Shed-1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := consoleOver(t, tc.has)
			a.cache.Upsert(foundAt("uuid:Cellar-1", cellarAddress))
			a.cache.Upsert(foundAt("uuid:Attic-1", "http://192.0.2.9:8200/rootDesc.xml"))
			a.cache.Upsert(announced("uuid:Shed-1")) // no address of its description
			var offered []string
			for _, s := range a.DiscoveredServers() {
				offered = append(offered, s.UDN)
			}
			if !slices.Equal(offered, tc.want) {
				t.Errorf("offered %q, want %q", offered, tc.want)
			}
		})
	}
}

// TestTheConsoleRefusesAServerUnderItsOtherIdentity adds a server that is
// configured already, by the identity its entry does not name. The last one is
// a row of a bridge.yaml from when the console took the bridge's own key for a
// UDN: with the address beside it again, two entries would have one stable key,
// and each one's walk would delete the other's tracks.
func TestTheConsoleRefusesAServerUnderItsOtherIdentity(t *testing.T) {
	byAddress := config.UPnPUpstreamServerConfig{Name: "Cellar", ManualDescriptionURL: cellarAddress}
	byUDN := config.UPnPUpstreamServerConfig{Name: "Cellar", UDN: "uuid:Cellar-1"}
	byKey := config.UPnPUpstreamServerConfig{Name: "Cellar NAS", UDN: upnpingest.StableServerKey(byAddress)}
	found := foundAt("uuid:Cellar-1", cellarAddress)
	for _, tc := range []struct {
		name string
		has  config.UPnPUpstreamServerConfig
		seen []upnp.ServerInfo
		add  admin.UPnPServerAddRequest
	}{
		{"its address, then its UDN", byAddress, []upnp.ServerInfo{found},
			admin.UPnPServerAddRequest{UDN: "uuid:Cellar-1"}},
		{"its UDN, then its address", byUDN, []upnp.ServerInfo{found},
			admin.UPnPServerAddRequest{ManualDescriptionURL: cellarAddress}},
		{"its address, then its UDN in another letter case", byAddress, []upnp.ServerInfo{found},
			admin.UPnPServerAddRequest{UDN: "uuid:CELLAR-1"}},
		{"its UDN in another letter case, then its address", byUDN, []upnp.ServerInfo{foundAt("uuid:CELLAR-1", cellarAddress)},
			admin.UPnPServerAddRequest{ManualDescriptionURL: cellarAddress}},
		{"its UDN, then its address, announced with stray spaces", byUDN, []upnp.ServerInfo{foundAt("uuid:Cellar-1", " "+cellarAddress+" ")},
			admin.UPnPServerAddRequest{ManualDescriptionURL: cellarAddress}},
		{"its UDN, then the same in another letter case", byUDN, nil,
			admin.UPnPServerAddRequest{UDN: "uuid:CELLAR-1"}},
		{"the bridge's own key, then its address", byKey, nil,
			admin.UPnPServerAddRequest{ManualDescriptionURL: cellarAddress}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := consoleOver(t, tc.has)
			for _, info := range tc.seen {
				a.cache.Upsert(info)
			}
			before, err := os.ReadFile(a.cfgPath)
			if err != nil {
				t.Fatal(err)
			}
			tc.add.Name = "Again"
			if err := a.AddServer(t.Context(), tc.add); !errors.Is(err, admin.ErrUPnPDuplicateUDN) {
				t.Errorf("AddServer = %v, want %v", err, admin.ErrUPnPDuplicateUDN)
			}
			if after, err := os.ReadFile(a.cfgPath); err != nil || !bytes.Equal(after, before) {
				t.Errorf("bridge.yaml changed over a refused entry (err %v):\n%s", err, after)
			}
		})
	}
}

// TestTheConsoleTakesAServerThatIsNoOther: what the cache does not tie to a
// configured server is taken, and one entry may name a server both ways.
func TestTheConsoleTakesAServerThatIsNoOther(t *testing.T) {
	byAddress := config.UPnPUpstreamServerConfig{Name: "Cellar", ManualDescriptionURL: cellarAddress}
	byUDN := config.UPnPUpstreamServerConfig{Name: "Cellar", UDN: "uuid:Cellar-1"}
	const atticAddress = "http://192.0.2.9:8200/rootDesc.xml"
	for _, tc := range []struct {
		name string
		has  []config.UPnPUpstreamServerConfig
		seen []upnp.ServerInfo
		add  admin.UPnPServerAddRequest
	}{
		{"by both its identities", nil, []upnp.ServerInfo{foundAt("uuid:Cellar-1", cellarAddress)},
			admin.UPnPServerAddRequest{UDN: "uuid:Cellar-1", ManualDescriptionURL: cellarAddress}},
		{"by its UDN, neither having an address", []config.UPnPUpstreamServerConfig{byUDN},
			[]upnp.ServerInfo{announced("uuid:Cellar-1"), announced("uuid:Attic-1")},
			admin.UPnPServerAddRequest{UDN: "uuid:Attic-1"}},
		{"by its UDN, beside one given by its address", []config.UPnPUpstreamServerConfig{byAddress},
			[]upnp.ServerInfo{foundAt("uuid:Cellar-1", cellarAddress), foundAt("uuid:Attic-1", atticAddress)},
			admin.UPnPServerAddRequest{UDN: "uuid:Attic-1"}},
		{"by an address nothing was found at", []config.UPnPUpstreamServerConfig{byUDN},
			[]upnp.ServerInfo{foundAt("uuid:Cellar-1", cellarAddress), announced("uuid:Attic-1")},
			admin.UPnPServerAddRequest{ManualDescriptionURL: atticAddress}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := consoleOver(t, tc.has...)
			for _, info := range tc.seen {
				a.cache.Upsert(info)
			}
			tc.add.Name = "Attic"
			if err := a.AddServer(t.Context(), tc.add); err != nil {
				t.Errorf("AddServer = %v, want it taken", err)
			}
			if got := len(a.cfgHolder.Load().UPnPUpstream.Servers); got != len(tc.has)+1 {
				t.Errorf("%d servers configured, want %d", got, len(tc.has)+1)
			}
		})
	}
}

// TestAFileThatHoldsAServerUnderEveryIdentityIsLeftAsItIs: what the console
// refuses to add is no error in a bridge.yaml that holds it already. It loads,
// it can be edited, and the walk finds the server under the UDN as before.
func TestAFileThatHoldsAServerUnderEveryIdentityIsLeftAsItIs(t *testing.T) {
	byAddress := config.UPnPUpstreamServerConfig{Name: "Cellar", ManualDescriptionURL: cellarAddress, PathPrefix: "cellar"}
	a := consoleOver(t, byAddress,
		config.UPnPUpstreamServerConfig{Name: "Cellar NAS", UDN: "uuid:Cellar-1", PathPrefix: "cellar-2"},
		config.UPnPUpstreamServerConfig{Name: "Old", UDN: upnpingest.StableServerKey(byAddress), PathPrefix: "cellar-3"})
	loaded, err := config.Load(a.cfgPath)
	if err != nil {
		t.Fatalf("load bridge.yaml: %v", err)
	}
	a.cfgHolder = config.NewRuntimeConfig(loaded)
	found := foundAt("uuid:Cellar-1", cellarAddress)
	a.cache.Upsert(found)
	if rows := a.ConfiguredServers(t.Context()); len(rows) != 3 || !rows[1].Discovered {
		t.Errorf("rows = %+v, want all three, the one by its UDN discovered", rows)
	}
	resolver := &discoveryServerResolver{cache: a.cache}
	if got, _, err := resolver.ResolveControlURL(t.Context(), loaded.UPnPUpstream.Servers[1]); err != nil || got != found.ContentDirectoryControlURL {
		t.Errorf("the walk of the entry by its UDN goes to %q (err %v), want %q", got, err, found.ContentDirectoryControlURL)
	}
	name := "Cellar, renamed"
	if err := a.UpdateServer(t.Context(), cellarAddress, admin.UPnPServerUpdateRequest{Name: &name}); err != nil {
		t.Errorf("UpdateServer = %v, want the edit taken", err)
	}
}

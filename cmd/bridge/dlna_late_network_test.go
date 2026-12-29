package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/admin"
	"github.com/acoseac/1-bit-bridge/internal/advertise"
	"github.com/acoseac/1-bit-bridge/internal/api"
	"github.com/acoseac/1-bit-bridge/internal/auth"
	"github.com/acoseac/1-bit-bridge/internal/dlna"
	"github.com/acoseac/1-bit-bridge/internal/dlna/ssdptest"
	"github.com/acoseac/1-bit-bridge/internal/logging/loggingtest"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
	"github.com/acoseac/1-bit-bridge/internal/player/lan"
	"github.com/acoseac/1-bit-bridge/internal/player/lan/lantest"
	"github.com/acoseac/1-bit-bridge/internal/player/openhome"
)

// The MediaServer of a bridge whose network comes after serve has started
// (backlog B1981), through the real serve on a host of the test's own. Serve
// tries again when a test sends a pass, which the running MediaServer's own
// poll of its host takes afterwards.

const (
	// everyAddress is dlna.listenAddress on every address of the host.
	everyAddress = "0.0.0.0:7790"
	// searchOn switches the search for players on, under dlna:.
	searchOn = "  discovery:\n    enabled: true\n"
	// asksNobody keeps serve from the internet: its library holds a track to
	// enrich, and a start looks for an update.
	asksNobody = "enrich:\n  enabled: false\nupdate:\n  checkEnabled: false\n"
	// healthHost is the address /v1/health names where a test gives it one.
	healthHost = "192.168.7.7"
	// lateTrack is the library's one track, and lateArtwork its cover's key.
	lateTrack   = "Glasswing/Harbour/01 Harbour Light.flac"
	lateArtwork = "5d41402a-bc4b-4a76-b971-9d911017c592"
	// lateImport is a track of another MediaServer, imported in an earlier run,
	// and lateCopy one that has since got a file of its own in the library.
	lateImport = "Lantern/Harbour/02 Harbour Lantern.flac"
	lateCopy   = "Lantern/Harbour/03 Harbour Bell.flac"
)

// mediaFeatures are the features of /v1/health that say a MediaServer runs, in
// the order it lists them; the last says its search for players does too.
var mediaFeatures = []string{"dlnaArtwork", "dlnaServer", "dsdSilence", "rendererDiscovery"}

// lateBridge is such a serve. The rig it embeds lends its methods over the
// host, the networks, the log and the passes; the rig's lc, subsystem and
// listener stay nil.
type lateBridge struct {
	*mediaServerRig
	ps *playerServe
	// surface is the player's OpenHome surface once it runs, and surfaceBox
	// the network it listens on.
	surface    <-chan *openhome.Surface
	surfaceBox *lantest.Box
	// web reaches the console, whose listener is console, and the API, which
	// takes token.
	web     *http.Client
	console net.Listener
	token   string
	finder  *standInSearch
	// waits holds, for each wait serve began, the channel it closes once it
	// tries no more.
	waits chan (<-chan struct{})
	// reads counts the listings of the host's interfaces.
	reads  atomic.Int32
	mu     sync.Mutex
	handed []*standInListener
}

// lateCase is what a test gives bootLate: dlna.listenAddress (everyAddress
// for ""), the lines beside it, whether the MediaServer is switched off,
// whether the player runs with its OpenHome surface, whether the library has
// lateImport and lateCopy too, the adapters the host has as serve starts, and a
// last change to what serve is given.
type lateCase struct {
	listen, dlna            string
	off, openhome, imported bool
	links                   []hostLink
	with                    func(*lateBridge, *serveOpts)
}

func newLateBridge(t *testing.T) *lateBridge {
	t.Helper()
	b := &lateBridge{
		mediaServerRig: &mediaServerRig{box: lantest.NewMemory(t), ssdp: ssdptest.New(), log: loggingtest.Record(t), port: 7790,
			host: newStandInHost(t), passes: make(chan func()), id: dlna.TrackID("", lateTrack),
			body: []byte("fLaC-the-one-track-of-this-library")},
		surfaceBox: lantest.NewMemory(t),
		waits:      make(chan (<-chan struct{}), 4),
	}
	b.finder = &standInSearch{sent: b.writes}
	return b
}

// network is what the MediaServer's wiring reads and is given on this host.
func (b *lateBridge) network(t *testing.T, listenAddress string) *dlnaBootNetwork {
	return &dlnaBootNetwork{
		Interfaces:     func() ([]net.Interface, error) { b.reads.Add(1); return b.host.interfaces() },
		Addrs:          b.host.addresses,
		Listen:         func() net.Listener { return b.listen(t, listenAddress) },
		EndpointPasses: b.passes,
		Waiting:        func(ended <-chan struct{}) { b.waits <- ended },
		Search:         b.finder.start,
	}
}

// listen hands out the listener of one attempt at a start: it accepts on each
// address of the host listenAddress covers, and says the address the real
// bind would.
func (b *lateBridge) listen(t *testing.T, listenAddress string) net.Listener {
	bound := netip.MustParseAddrPort(listenAddress)
	at := []string{movingFrom, movingTo, otherSubnet, healthHost}
	if !bound.Addr().IsUnspecified() {
		at = []string{bound.Addr().String()}
	}
	var inner []net.Listener
	for _, a := range at {
		l, _, err := b.box.Listen(context.Background(), b.at(a), lan.Address{})
		if err != nil {
			t.Errorf("a stand-in listener on %s: %v", a, err)
			continue
		}
		inner = append(inner, l)
	}
	l := newStandInListener(t, net.TCPAddrFromAddrPort(bound), inner...)
	b.mu.Lock()
	defer b.mu.Unlock()
	b.handed = append(b.handed, l)
	return l
}

// bootLate starts serve on c's host over a library of one track, and returns
// once its API listens, by when serve has made its first attempt.
func bootLate(t *testing.T, c lateCase) *lateBridge {
	t.Helper()
	b := newLateBridge(t)
	b.host.set(t, c.links...)
	root := t.TempDir()
	file, data := filepath.Join(root, "Music", filepath.FromSlash(lateTrack)), filepath.Join(root, "data")
	if err := errors.Join(os.MkdirAll(filepath.Dir(file), 0o700), os.MkdirAll(data, 0o700), os.WriteFile(file, b.body, 0o600)); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(file)
	if err != nil {
		t.Fatal(err)
	}
	store, err := manifest.OpenStore(manifest.DefaultDBPath(data))
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(store.UpsertTrack(context.Background(), &manifest.Track{Path: lateTrack, Size: info.Size(), ModTime: info.ModTime(),
		Title: "Harbour Light", Artist: "Glasswing", Album: "Harbour", Codec: "FLAC", ArtworkMBID: lateArtwork})); err != nil {
		t.Fatal(err)
	}
	if c.imported {
		for _, p := range []string{lateImport, lateCopy} {
			if err := errors.Join(store.UpsertTrack(context.Background(), &manifest.Track{Path: p, Size: info.Size(), ModTime: info.ModTime(),
				Title: "Harbour of " + p, Artist: "Lantern", Album: "Harbour", Codec: "FLAC"}),
				store.UpsertUPnPRouting(context.Background(), &manifest.UPnPRouting{SourcePath: p, ServerUDN: "uuid:other", ObjectID: p,
					ResURL: "http://" + movingPlayer + ":8200/1.flac", ProtocolInfo: "http-get:*:audio/x-flac:*", LastSeenAt: info.ModTime()})); err != nil {
				t.Fatal(err)
			}
		}
		at := filepath.Join(root, "Music", filepath.FromSlash(lateCopy))
		if err := errors.Join(os.MkdirAll(filepath.Dir(at), 0o700), os.WriteFile(at, b.body, 0o600)); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	tokens, err := auth.OpenStore(filepath.Join(data, tokensFileName))
	if err != nil {
		t.Fatal(err)
	}
	if b.token, _, err = tokens.Mint("phone"); err != nil {
		t.Fatal(err)
	}

	player, listen := goBarOff, c.listen
	if c.openhome {
		player = goBarPlayer + "    openhome: true\n    openhomePort: 0\n"
		b.surfaceBox.Set([]lan.Address{lantest.Address(movingFrom+"/24", "eth0", 2)})
	}
	if listen == "" {
		listen = everyAddress
	}
	// The boot rig's listeners are pipes, on which each end of a TLS connection
	// waits, five seconds at most, for the other to read its goodbye: a stop
	// that meets a request takes that long. These are the loopback's sockets.
	var moved []string
	onLoopback := func(l net.Listener) net.Listener {
		t.Helper()
		in, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = in.Close() })
		moved = append(moved, l.Addr().String(), in.Addr().String())
		return in
	}
	b.web = webClient(t)
	b.ps, b.surface = bootDiscoveryServe(t, root, !c.off, player, "linux", b.surfaceBox, b.ssdp, func(o *serveOpts) {
		o.lanListener, o.adminListener = onLoopback(o.lanListener), onLoopback(o.adminListener)
		b.console, o.dlnaNetwork = o.adminListener, b.network(t, listen)
		raw, err := os.ReadFile(o.configPath)
		if err != nil {
			t.Fatal(err)
		}
		text := strings.NewReplacer(moved...).Replace(string(raw))
		text = strings.Replace(text, "  listenAddress: "+everyAddress+"\n", "  listenAddress: "+listen+"\n"+c.dlna, 1)
		if err := os.WriteFile(o.configPath, []byte(text+asksNobody), 0o600); err != nil {
			t.Fatal(err)
		}
		if c.with != nil {
			c.with(b, o)
		}
	})
	return b
}

// webClient is an HTTPS client for one goroutine, whose requests come one
// after another. Two goroutines on one client can leave it a connection that
// carries no request, which a server that stops waits five seconds for.
func webClient(t *testing.T) *http.Client {
	t.Helper()
	tr := &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}
	t.Cleanup(tr.CloseIdleConnections)
	return &http.Client{Timeout: 30 * time.Second, Transport: tr}
}

// standInSearch stands in for the search clients on the host's interfaces:
// what it has found, how often it was started and stopped, and how many
// datagrams had been sent when it was stopped.
type standInSearch struct {
	mu                        sync.Mutex
	broken                    bool
	found                     []api.RendererInfo
	sent                      func() int
	starting                  func() // called as each start begins
	starts, stops, sentAtStop int
}

func (s *standInSearch) start() (api.RendererDiscoverySnapshotter, func()) {
	if s.starting != nil {
		s.starting()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.starts++
	if s.broken {
		return nil, nil
	}
	return s, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.stops++
		s.sentAtStop = s.sent()
	}
}

// Snapshot is what the search has found, never nil.
func (s *standInSearch) Snapshot() []api.RendererInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]api.RendererInfo{}, s.found...)
}

func (s *standInSearch) find(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.found = append(s.found, api.RendererInfo{UDN: "uuid:" + name, FriendlyName: name, ControlURL: "http://" + movingPlayer + "/control"})
}

// requireRuns requires the search to have been started and stopped that often.
func (s *standInSearch) requireRuns(t *testing.T, starts, stops int) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.starts != starts || s.stops != stops {
		t.Fatalf("the search for players was started %d times and stopped %d times, want %d and %d", s.starts, s.stops, starts, stops)
	}
}

// get asks the API for path with the phone's token.
func (b *lateBridge) get(web *http.Client, path string) (int, []byte, error) {
	req, err := http.NewRequest(http.MethodGet, "https://"+b.ps.addr+path, nil)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+b.token)
	return answerOf(web.Do(req))
}

// answerOf reads an answer whole and closes it.
func answerOf(resp *http.Response, err error) (int, []byte, error) {
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	return resp.StatusCode, body, err
}

// mediaFeaturesOf are those of mediaFeatures a /v1/health body names.
func mediaFeaturesOf(body []byte) ([]string, error) {
	var got api.HealthResponse
	err := json.Unmarshal(body, &got)
	return slices.DeleteFunc(got.Features, func(f string) bool { return !slices.Contains(mediaFeatures, f) }), err
}

// requireFeatures requires one /v1/health response to name want, and no other
// of mediaFeatures.
func (b *lateBridge) requireFeatures(t *testing.T, want ...string) {
	t.Helper()
	status, body, err := b.get(b.web, "/v1/health")
	if err != nil || status != http.StatusOK {
		t.Fatalf("GET /v1/health = %d (%v)", status, err)
	}
	if got, err := mediaFeaturesOf(body); err != nil || !slices.Equal(got, want) {
		t.Fatalf("/v1/health names %q of the MediaServer (%v), want %q", got, err, want)
	}
}

// requireShown requires one /v1/health response to name want, each after a
// space, and no other of mediaFeatures. Unlike requireFeatures it may run on
// any goroutine.
func (b *lateBridge) requireShown(t *testing.T, want string) {
	t.Helper()
	status, body, err := b.get(b.web, "/v1/health")
	if err != nil || status != http.StatusOK {
		t.Errorf("GET /v1/health = %d (%v)", status, err)
		return
	}
	if got, err := mediaFeaturesOf(body); err != nil || strings.Join(got, " ") != want {
		t.Errorf("/v1/health names %q of the MediaServer (%v), want %q", got, err, want)
	}
}

// requireRenderers requires GET /v1/renderers to answer status, and with a 200
// the players named want in a list that is never null.
func (b *lateBridge) requireRenderers(t *testing.T, status int, want ...string) {
	t.Helper()
	got, body, err := b.get(b.web, "/v1/renderers")
	if err != nil || got != status {
		t.Fatalf("GET /v1/renderers = %d %s (%v), want %d", got, body, err, status)
	}
	if status != http.StatusOK {
		return
	}
	var list api.RenderersResponse
	err = json.Unmarshal(body, &list)
	var names []string
	for _, r := range list.Renderers {
		names = append(names, r.FriendlyName)
	}
	if err != nil || list.Renderers == nil || !slices.Equal(names, want) {
		t.Fatalf("GET /v1/renderers lists %s (%v), want the players %q", body, err, want)
	}
}

// requireBinds requires attempts to have been handed that many listeners, and
// that many of them to be open.
func (b *lateBridge) requireBinds(t *testing.T, handed, open int) {
	t.Helper()
	b.mu.Lock()
	defer b.mu.Unlock()
	var up int
	for _, l := range b.handed {
		if !closedNow(l.done) {
			up++
		}
	}
	if len(b.handed) != handed || up != open {
		t.Fatalf("%d binds were tried and %d listeners are open, want %d and %d; serve said\n%s", len(b.handed), up, handed, open,
			strings.Join(b.said(), "\n"))
	}
}

// requireNoMediaServer requires a serve that answers its API and shows,
// listens for and announces no MediaServer.
func (b *lateBridge) requireNoMediaServer(t *testing.T) {
	t.Helper()
	b.requireBinds(t, 0, 0)
	b.requireOpen(t, 0, 0)
	b.requireBursts(t, 0)
	b.requireFeatures(t)
}

// requireStopped requires that nothing of a MediaServer is open any more.
func (b *lateBridge) requireStopped(t *testing.T, handed int) {
	t.Helper()
	b.requireBinds(t, handed, 0)
	if listeners, senders, replies := b.ssdp.OpenSockets(); listeners+senders+replies != 0 {
		t.Fatalf("after serve returned %d SSDP listeners, %d senders and %d answers are open", listeners, senders, replies)
	}
}

// requireServed requires a player to get the library's description and its one
// track on the address a. The MediaServer's view of its host may be a second
// old, so it may refuse a connection on an address the host has just got.
func (b *lateBridge) requireServed(t *testing.T, a string) {
	t.Helper()
	give := serveGiveUp(t)
	fetch := func(path string) string {
		t.Helper()
		for {
			status, body, err := answerOf(b.box.Client(netip.MustParseAddr(movingPlayer)).Get("http://" + b.at(a).String() + path))
			if err == nil && status == http.StatusOK {
				return string(body)
			}
			if err == nil {
				t.Fatalf("GET %s on %s = %d %s", path, a, status, body)
			}
			select {
			case <-time.After(20 * time.Millisecond):
			case <-give:
				t.Fatalf("GET %s on %s: %v", path, a, err)
			}
		}
	}
	if d := fetch("/dlna/description.xml"); !strings.Contains(d, "urn:schemas-upnp-org:device:MediaServer:1") {
		t.Fatalf("the description on %s is no MediaServer's: %s", a, d)
	}
	if got := fetch("/dlna/file/" + b.id); got != string(b.body) {
		t.Fatalf("the track on %s is %q, want its own bytes", a, got)
	}
}

// said are serve's lines about the MediaServer and its search, at every level.
func (b *lateBridge) said() []string {
	return slices.DeleteFunc(b.log.All(), func(l string) bool { return !strings.Contains(l, "DLNA") })
}

// requireSaid requires the lines said since the from-th to carry want, one
// each in that order, and returns how many there are now.
func (b *lateBridge) requireSaid(t *testing.T, from int, want ...string) int {
	t.Helper()
	got := b.said()[from:]
	if !slices.EqualFunc(got, want, strings.Contains) {
		t.Fatalf("serve said\n%s\nwant lines with\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	return from + len(got)
}

// requireSaidTimes requires exactly n lines so far to carry what.
func (b *lateBridge) requireSaidTimes(t *testing.T, n int, what string) {
	t.Helper()
	if lines := slices.DeleteFunc(b.said(), func(l string) bool { return !strings.Contains(l, what) }); len(lines) != n {
		t.Fatalf("%d lines say %q, want %d; serve said\n%s", len(lines), what, n, strings.Join(b.said(), "\n"))
	}
}

// keepsTrying requires serve, after its first attempt, to go on trying, and
// returns the channel it closes once it tries no more. Serve says so before
// its API listens.
func (b *lateBridge) keepsTrying(t *testing.T) <-chan struct{} {
	t.Helper()
	select {
	case ended := <-b.waits:
		return ended
	default:
		t.Fatalf("serve does not try again; it said\n%s", strings.Join(b.said(), "\n"))
		return nil
	}
}

// requireEnded requires serve to try no more, which it says once the last
// attempt and all that follows it are done.
func requireEnded(t *testing.T, ended <-chan struct{}) {
	t.Helper()
	select {
	case <-ended:
	case <-serveGiveUp(t):
		t.Fatal("serve still tries to start the MediaServer")
	}
}

// keepReading reads /v1/health and /v1/renderers over and over until the API
// answers no more, and returns once each has been answered. What it returns
// waits for both readers and gives every set of mediaFeatures a health
// response named.
func (b *lateBridge) keepReading(t *testing.T) func() []string {
	t.Helper()
	var readers, answered sync.WaitGroup
	var mu sync.Mutex
	shown, stop := map[string]bool{}, make(chan struct{})
	for _, path := range []string{"/v1/health", "/v1/renderers"} {
		web := webClient(t)
		answered.Add(1)
		readers.Go(func() {
			first := sync.OnceFunc(answered.Done)
			defer first()
			for !closedNow(stop) {
				status, body, err := b.get(web, path)
				if err != nil {
					return
				}
				if path == "/v1/health" && status == http.StatusOK {
					features, err := mediaFeaturesOf(body)
					if err != nil {
						t.Errorf("a health response does not decode: %v", err)
					}
					mu.Lock()
					shown[strings.Join(features, " ")] = true
					mu.Unlock()
				}
				first()
			}
		})
	}
	t.Cleanup(func() { close(stop); readers.Wait() })
	answered.Wait()
	return func() []string {
		readers.Wait()
		mu.Lock()
		defer mu.Unlock()
		var sets []string
		for set := range shown {
			sets = append(sets, set)
		}
		slices.Sort(sets)
		return sets
	}
}

// TestTheMediaServerStartsOnceItsNetworkIsThere is B1981: the computer boots,
// serve starts, and its network comes a while later. Until then serve answers
// its API and shows no MediaServer, on a host with no adapter and on one whose
// adapter holds no address it serves. Once the adapter holds one the
// MediaServer runs as if the network had been there from the start: one
// listener, announced, found, serving the library, and shown whole in one
// health response. Then it follows its host's address as any other does
// (B1820), under the UDN it had.
func TestTheMediaServerStartsOnceItsNetworkIsThere(t *testing.T) {
	b := bootLate(t, lateCase{})
	b.requireNoMediaServer(t)
	ended := b.keepsTrying(t)
	b.move(t, lanLink(2, "eth0", "fd00::20/64"))
	b.requireNoMediaServer(t)

	b.move(t, lanLink(2, "eth0", movingFrom+"/24"))
	requireEnded(t, ended)
	b.requireBinds(t, 1, 1)
	b.requireBursts(t, 0, "eth0 alive "+movingFrom)
	b.requireFoundAt(t, movingPlayer+":1901", "eth0", 2, movingFrom)
	b.requireServed(t, movingFrom)
	b.requireFeatures(t, mediaFeatures[:3]...)

	from := b.move(t, lanLink(2, "eth0", movingTo+"/24"))
	b.requireBursts(t, from, "eth0 byebye "+movingFrom, "eth0 alive "+movingTo)
	b.requireServed(t, movingTo)
	b.requireBinds(t, 1, 1)
	stopDiscoveryServe(t, b.ps)
}

// TestALateMediaServerListsOnlyWhatItCanPlay: the import from other
// MediaServers looks for its network once, as serve starts, so a MediaServer
// that starts later has no proxy for the tracks an earlier run imported. It
// lists none of them but one with a file of its own here: a player told to play
// another would get a 404.
func TestALateMediaServerListsOnlyWhatItCanPlay(t *testing.T) {
	b := bootLate(t, lateCase{imported: true})
	ended := b.keepsTrying(t)
	b.move(t, lanLink(2, "eth0", movingFrom+"/24"))
	requireEnded(t, ended)
	b.requireServed(t, movingFrom)
	hits := cdsSearch(t, func(w http.ResponseWriter, r *http.Request) {
		req, err := http.NewRequest(r.Method, "http://"+b.at(movingFrom).String()+r.URL.Path, r.Body)
		if err != nil {
			t.Fatal(err)
		}
		req.Header = r.Header
		status, body, err := answerOf(b.box.Client(netip.MustParseAddr(movingPlayer)).Do(req))
		if err != nil {
			t.Fatalf("a search on %s: %v", movingFrom, err)
		}
		w.WriteHeader(status)
		_, _ = w.Write(body)
	}, "Harbour")
	if got, want := cdsItemIDs(hits.items), dlnaIDsOf([]string{lateTrack, lateCopy}); !slices.Equal(got, want) || hits.totalMatches != len(want) {
		t.Errorf("a search lists %q of %d, want the two tracks with a file, %q", got, hits.totalMatches, want)
	}
	stopDiscoveryServe(t, b.ps)
}

// TestAMediaServerNamedByAnAddressWaitsForIt: while no interface holds the
// private address dlna.listenAddress names, serve has no network for the
// MediaServer yet, though another interface is up. It tries no bind, however
// often it looks, and so spends none of its ten attempts. Once the address is
// there the MediaServer runs on it.
func TestAMediaServerNamedByAnAddressWaitsForIt(t *testing.T) {
	b := bootLate(t, lateCase{listen: movingFrom + ":7790", links: []hostLink{lanLink(3, "eth1", otherSubnet+"/24")}})
	b.requireNoMediaServer(t)
	ended := b.keepsTrying(t)
	for range 12 {
		b.pass(t)
	}
	b.requireNoMediaServer(t)

	b.move(t, lanLink(2, "eth0", movingFrom+"/24"))
	requireEnded(t, ended)
	b.requireBinds(t, 1, 1)
	b.requireBursts(t, 0, "eth0 alive "+movingFrom)
	b.requireServed(t, movingFrom)
	b.requireFeatures(t, mediaFeatures[:3]...)
	stopDiscoveryServe(t, b.ps)
}

// TestTheSearchForPlayersStartsWithALateMediaServer: GET /v1/renderers is 404
// until the MediaServer runs. A late start then starts the search as the first
// one would: not where it is switched off, once where it is on, and with the
// MediaServer running and shown where the search does not start. While serve
// still tries, nothing says the search was refused.
func TestTheSearchForPlayersStartsWithALateMediaServer(t *testing.T) {
	for _, c := range []struct {
		name, dlna string
		broken     bool
		starts     int
		features   []string
	}{
		{"switched off", "", false, 0, mediaFeatures[:3]},
		{"switched on", searchOn, false, 1, mediaFeatures},
		{"does not start", searchOn, true, 1, mediaFeatures[:3]},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := bootLate(t, lateCase{dlna: c.dlna, with: func(b *lateBridge, _ *serveOpts) {
				b.finder.broken = c.broken
				b.finder.starting = func() { b.requireShown(t, "") }
			}})
			b.requireRenderers(t, http.StatusNotFound)
			ended := b.keepsTrying(t)
			b.pass(t)
			b.finder.requireRuns(t, 0, 0)
			b.move(t, lanLink(2, "eth0", movingFrom+"/24"))
			requireEnded(t, ended)
			b.requireServed(t, movingFrom)
			b.requireFeatures(t, c.features...)
			if len(c.features) == len(mediaFeatures) {
				b.requireRenderers(t, http.StatusOK)
				b.finder.find("Living Room")
				b.requireRenderers(t, http.StatusOK, "Living Room")
			} else {
				b.requireRenderers(t, http.StatusNotFound)
			}
			b.pass(t) // the MediaServer's own, which starts no second search
			b.finder.requireRuns(t, c.starts, 0)
			b.requireSaidTimes(t, 0, "refused")
			stopDiscoveryServe(t, b.ps)
		})
	}
}

// insertAt asks the player's OpenHome surface to take the library's track at
// its address on host, and says whether it did; any answer but a taken Insert
// and the refusal 600 fails the test.
func (b *lateBridge) insertAt(t *testing.T, surface *openhome.Surface, host string) bool {
	t.Helper()
	var at netip.AddrPort
	for _, l := range surface.Status().Listening {
		at = l.Bound
	}
	if !at.IsValid() {
		t.Fatalf("the OpenHome surface listens nowhere: %+v", surface.Status())
	}
	req, err := http.NewRequest(http.MethodPost, "http://"+at.String()+"/openhome/playlist/control", strings.NewReader(
		`<s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/"><s:Body><u:Insert xmlns:u="urn:av-openhome-org:service:Playlist:1">`+
			`<AfterId>0</AfterId><Uri>http://`+host+`:7790/dlna/file/`+b.id+`</Uri><Metadata></Metadata></u:Insert></s:Body></s:Envelope>`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", `text/xml; charset="utf-8"`)
	req.Header.Set("SOAPAction", `"urn:av-openhome-org:service:Playlist:1#Insert"`)
	status, body, err := answerOf(b.surfaceBox.Client(netip.MustParseAddr(movingPlayer)).Do(req))
	switch {
	case err == nil && status == http.StatusOK && strings.Contains(string(body), "<NewId>"):
		return true
	case err == nil && status == http.StatusInternalServerError && strings.Contains(string(body), "<errorCode>600</errorCode>"):
		return false
	}
	t.Fatalf("an Insert on %s = %d %s (%v)", host, status, body, err)
	return false
}

// consoleCover has the console replace the player's queue with the library's
// track, its seq-th command, and returns the cover's address the entry is
// given, "" for none.
func (b *lateBridge) consoleCover(t *testing.T, seq int) string {
	t.Helper()
	call := func(method, path, body string) []byte {
		t.Helper()
		req, err := http.NewRequest(method, "http://"+b.console.Addr().String()+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		status, answer, err := answerOf(b.web.Do(req))
		if err != nil || status != http.StatusOK {
			t.Fatalf("%s %s = %d %s (%v)", method, path, status, answer, err)
		}
		return answer
	}
	var st admin.PlayerState
	if err := json.Unmarshal(call(http.MethodGet, "/api/output/player/now", ""), &st); err != nil {
		t.Fatal(err)
	}
	command, err := json.Marshal(map[string]any{"op": map[string]any{"tab": strings.Repeat("ab", 16), "seq": seq, "epoch": st.Epoch},
		"at": st.Generation, "tracks": []string{lateTrack}})
	if err != nil {
		t.Fatal(err)
	}
	answer := call(http.MethodPost, "/api/output/player/queue", string(command))
	queue := b.ps.runningEngine(t).Snapshot()
	ids := queue.IDs()
	if len(ids) != 1 {
		t.Fatalf("the console's replace left %d entries: %s", len(ids), answer)
	}
	entry, _ := queue.Read(ids[0])
	_, rest, ok := strings.Cut(string(entry.Meta), "<upnp:albumArtURI")
	if !ok {
		return ""
	}
	_, rest, _ = strings.Cut(rest, ">")
	cover, _, _ := strings.Cut(rest, "<")
	return cover
}

// TestThePlayerHearsOfALateMediaServer: the bridge's own player asks the
// MediaServer's listener two things, and a late start answers both as the
// first one would. Its OpenHome Source takes an Insert on an address that
// listener serves and /v1/health does not name, and the console gives an entry
// the address of its cover, on a host health does name. Before the start it
// does neither.
func TestThePlayerHearsOfALateMediaServer(t *testing.T) {
	needsDirectorySync(t)
	t.Cleanup(advertise.SetInterfacesForTest([]advertise.InterfaceForTest{{Name: "eth9", Flags: mediaServerLANFlags, Addrs: []string{healthHost}}}))
	b := bootLate(t, lateCase{openhome: true})
	surface := discoverySurface(t, b.surface)
	if b.insertAt(t, surface, movingFrom) {
		t.Fatalf("an Insert on %s is taken with no MediaServer there", movingFrom)
	}
	if cover := b.consoleCover(t, 1); cover != "" {
		t.Fatalf("the console gives an entry the cover %s with no MediaServer to serve it", cover)
	}
	ended := b.keepsTrying(t)

	b.move(t, lanLink(2, "eth0", movingFrom+"/24", healthHost+"/24"))
	requireEnded(t, ended)
	if !b.insertAt(t, surface, movingFrom) {
		t.Errorf("the OpenHome Source refuses an Insert on %s, which the MediaServer serves", movingFrom)
	}
	if cover, want := b.consoleCover(t, 2), "http://"+healthHost+":7790/dlna/artwork/"+lateArtwork; cover != want {
		t.Errorf("the console gives an entry the cover %q, want %q", cover, want)
	}
	stopDiscoveryServe(t, b.ps)
}

// TestABridgeThatMayServeNoMediaNeverTriesAgain: a MediaServer switched off,
// or refused in public mode or for a hosted tenant, is off for good. Serve
// makes no second attempt and never reads the host's interfaces, though its
// network is there, and refuses the search for players once.
func TestABridgeThatMayServeNoMediaNeverTriesAgain(t *testing.T) {
	home := []hostLink{lanLink(2, "eth0", movingFrom+"/24")}
	requireOff := func(t *testing.T, b *lateBridge) {
		t.Helper()
		if len(b.waits) != 0 || b.reads.Load() != 0 {
			t.Errorf("serve began %d waits to try again and listed the interfaces %d times, want neither", len(b.waits), b.reads.Load())
		}
		b.requireBinds(t, 0, 0)
		b.requireOpen(t, 0, 0)
		b.finder.requireRuns(t, 0, 0)
		b.requireSaidTimes(t, 1, "DLNA renderer discovery refused")
	}
	t.Run("switched off", func(t *testing.T) {
		b := bootLate(t, lateCase{off: true, dlna: searchOn, links: home})
		requireOff(t, b)
		b.requireFeatures(t)
	})
	t.Run("a hosted tenant", func(t *testing.T) {
		unsetDirectMediaVars(t)
		t.Setenv("BRIDGE_DIRECT_MEDIA_HOSTED_TENANT", "true")
		t.Setenv("BRIDGE_DIRECT_MEDIA_STATE_DIR", filepath.Join(t.TempDir(), "state"))
		b := bootLate(t, lateCase{dlna: searchOn, links: home})
		requireOff(t, b)
		b.requireFeatures(t)
		b.requireSaidTimes(t, 1, "directMedia.hostedTenant")
	})
	// A public bridge prints no TLS fingerprint, which bootLate waits for.
	t.Run("public mode", func(t *testing.T) {
		b, dir, ports := newLateBridge(t), t.TempDir(), pickPublicInitPorts(t)
		b.host.set(t, home...)
		music := filepath.Join(dir, "Music")
		if err := os.MkdirAll(music, 0o755); err != nil {
			t.Fatal(err)
		}
		if code, out := publicInit(t, dir, ports, "Public", "--library", music); code != 0 {
			t.Fatalf("bridge init --public = %d:\n%s", code, out)
		}
		file := filepath.Join(dir, "bridge.yaml")
		settings, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, append(settings, "disableHttp3: true\ndlna:\n  enabled: true\n  listenAddress: "+everyAddress+"\n"+searchOn+asksNobody...), 0o600); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		stderr, done, exited := &safeBuffer{}, make(chan int, 1), make(chan struct{})
		go func() {
			defer close(exited)
			done <- runServe(ctx, serveOpts{configPath: file, ssdpNetwork: b.ssdp.Transport(), dlnaNetwork: b.network(t, everyAddress)}, &safeBuffer{}, stderr)
		}()
		drainServeOnCleanup(t, cancel, exited, done, stderr)
		waitForAdminReady(t, "127.0.0.1:"+strconv.Itoa(ports.admin), done, stderr)
		requireOff(t, b)
		b.requireSaidTimes(t, 1, "DLNA refused")
	})
}

// TestAMediaServerThatDoesNotStartIsTriedTenTimes: a host whose address has
// just appeared can refuse a bind or a socket for a moment, so a start that
// fails is tried again, each attempt closing its own listener; and what stays
// broken is tried ten times in serve's run, the first attempt among them, and
// then off for good. Only the last says so, and only then is the search for
// players refused. Finding no network in between is no failed start.
func TestAMediaServerThatDoesNotStartIsTriedTenTimes(t *testing.T) {
	home := lanLink(2, "eth0", movingFrom+"/24")
	refuse := func(b *lateBridge, _ *serveOpts) {
		b.ssdp.Configure(func(n *ssdptest.Network) { n.SenderErr["eth0"] = errors.New("network is unreachable") })
	}
	t.Run("the third starts", func(t *testing.T) {
		b := bootLate(t, lateCase{links: []hostLink{home}, with: refuse})
		b.requireBinds(t, 1, 0)
		ended := b.keepsTrying(t)
		b.pass(t)
		b.requireBinds(t, 2, 0)
		b.requireFeatures(t)
		b.ssdp.Configure(func(n *ssdptest.Network) { delete(n.SenderErr, "eth0") })
		b.pass(t)
		requireEnded(t, ended)
		b.requireBinds(t, 3, 1)
		b.requireServed(t, movingFrom)
		b.requireFeatures(t, mediaFeatures[:3]...)
		b.requireSaidTimes(t, 2, "the bridge tries again")
		b.requireSaidTimes(t, 0, "disabled")
		stopDiscoveryServe(t, b.ps)
	})
	t.Run("none does", func(t *testing.T) {
		b := bootLate(t, lateCase{dlna: searchOn, links: []hostLink{home}, with: refuse})
		ended := b.keepsTrying(t)
		b.move(t) // the adapter goes for one pass
		b.requireBinds(t, 1, 0)
		b.host.set(t, home)
		for tried := 2; tried < 9; tried++ {
			b.pass(t)
			b.requireBinds(t, tried, 0)
		}
		b.requireSaidTimes(t, 1, "no LAN-eligible interface")
		b.move(t) // it goes again, which is news after the starts that failed
		b.requireSaidTimes(t, 2, "no LAN-eligible interface")
		b.host.set(t, home)
		b.pass(t)
		b.requireBinds(t, 9, 0)
		if closedNow(ended) {
			t.Fatal("serve gave the MediaServer up after nine attempts")
		}
		b.requireSaidTimes(t, 9, "the bridge tries again")
		b.requireSaidTimes(t, 0, "disabled")
		b.requireSaidTimes(t, 0, "refused")

		b.pass(t)
		requireEnded(t, ended)
		b.requireBinds(t, 10, 0)
		b.requireSaidTimes(t, 9, "the bridge tries again")
		b.requireSaidTimes(t, 1, "DLNA disabled")
		b.requireSaidTimes(t, 1, "DLNA renderer discovery refused")
		b.requireFeatures(t)
		b.finder.requireRuns(t, 0, 0)
		b.requireOpen(t, 0, 0)
		stopDiscoveryServe(t, b.ps)
	})
}

// TestABridgeWithoutItsNetworkSaysSoOnce: serve says once why it has no
// network, and that it keeps looking, however often it looks; the first
// attempt alone writes what it leaves out on the way. Another reason is said
// once more, and another text of the same reason is not. The start that
// succeeds says what a first one says, but for the public address it leaves
// out, which serve has said already.
func TestABridgeWithoutItsNetworkSaysSoOnce(t *testing.T) {
	const public = "203.0.113.9/24"
	b := bootLate(t, lateCase{links: []hostLink{lanLink(2, "eth0", "fd00::20/64", public)}})
	at := b.requireSaid(t, 0, "INFO DLNA leaves out an address", "DEBUG DLNA SSDP: skipping interface",
		"WARN DLNA has not started — couldn't resolve a dialable server URL; the bridge keeps looking")
	b.keepsTrying(t)
	for range 4 {
		b.pass(t)
	}
	at = b.requireSaid(t, at)
	b.move(t)
	at = b.requireSaid(t, at, "WARN DLNA has not started — no LAN-eligible interface; the bridge keeps looking")
	b.host.fail(errors.New("one reading's trouble"), nil)
	b.pass(t)
	at = b.requireSaid(t, at, "WARN DLNA has not started — the interfaces could not be listed; the bridge keeps looking")
	b.host.fail(errors.New("another's"), nil)
	b.pass(t)
	at = b.requireSaid(t, at)
	b.host.fail(nil, nil)
	b.move(t, lanLink(2, "eth0", movingFrom+"/24", public), lanLink(3, "eth1", "fd00::21/64", "203.0.113.10/24"))
	b.requireSaid(t, at, "DEBUG DLNA SSDP: skipping interface", "INFO DLNA server started", "INFO DLNA MediaServer started")
	stopDiscoveryServe(t, b.ps)
}

// TestAStopEndsTheWaitForANetwork: serve's stop ends its wait for a network,
// and serve returns only once the goroutine that waits has.
func TestAStopEndsTheWaitForANetwork(t *testing.T) {
	b := bootLate(t, lateCase{})
	ended := b.keepsTrying(t)
	b.pass(t)
	b.keepReading(t)
	stopDiscoveryServe(t, b.ps)
	if !closedNow(ended) {
		t.Fatal("serve returned while its wait for a network went on")
	}
	b.requireStopped(t, 0)
}

// TestAStopWaitsForAnAttemptUnderWay parks an attempt where it opens its SSDP
// sender, its listener bound, and stops serve. Serve returns only once the
// attempt has, and with all of it closed. On an ordinary stop serve's context
// is done, so the attempt announces nothing (the teardown's byebye alone goes
// out), nothing shows a MediaServer, and nothing says that a start failed, not
// even where its sender then does not open: serve's stop ended that one. On an
// error exit that context is still live, so the attempt starts the
// MediaServer and its search, and the teardown withdraws what was announced and
// stops both, with all of its time for that still ahead.
func TestAStopWaitsForAnAttemptUnderWay(t *testing.T) {
	for _, c := range []struct {
		name     string
		stop     func(*lateBridge)
		refused  error // the sender's opening, once serve has been stopped
		code     int
		sent     []string
		searches int
	}{
		{"an ordinary stop", func(b *lateBridge) { b.ps.stop() }, nil, 0, []string{"eth0 byebye " + movingFrom}, 0},
		{"a stop that ends the start", func(b *lateBridge) { b.ps.stop() }, errors.New("network is down"), 0, nil, 0},
		{"an error exit", func(b *lateBridge) { _ = b.console.Close() }, nil, 1, []string{"eth0 alive " + movingFrom, "eth0 byebye " + movingFrom}, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			opening, hold := make(chan struct{}), newGate()
			b := bootLate(t, lateCase{dlna: searchOn, with: func(_ *lateBridge, o *serveOpts) {
				// Less than the attempt is held for, which must not use it up.
				o.ssdpStopTimeout = 900 * time.Millisecond
				open, first := o.ssdpNetwork.OpenSender, sync.OnceFunc(func() { close(opening) })
				o.ssdpNetwork.OpenSender = func(ifi *net.Interface) (dlna.SSDPSender, error, error) {
					first()
					hold.wait()
					if c.refused != nil {
						return nil, nil, c.refused
					}
					return open(ifi)
				}
			}})
			t.Cleanup(hold.open)
			ended := b.keepsTrying(t)
			shown := b.keepReading(t)
			b.host.set(t, lanLink(2, "eth0", movingFrom+"/24"))
			b.askPass(t)
			select {
			case <-opening:
			case <-serveGiveUp(t):
				t.Fatal("the attempt opened no SSDP sender")
			}
			c.stop(b)
			select {
			case <-b.ps.exited:
				t.Fatal("serve returned while its attempt was under way")
			case <-time.After(time.Second):
			}
			hold.open()
			if code := waitServeExit(t, b.ps.exited, b.ps.done, b.ps.stderr); code != c.code {
				t.Errorf("serve exit code = %d, want %d; stderr=%s", code, c.code, b.ps.stderr.String())
			}
			if !closedNow(ended) {
				t.Error("serve returned while its wait for a network went on")
			}
			b.requireStopped(t, 1)
			b.requireBursts(t, 0, c.sent...)
			b.finder.requireRuns(t, c.searches, c.searches)
			for _, failed := range []string{"did not start", "disabled", "refused"} {
				b.requireSaidTimes(t, 0, failed)
			}
			if sets := shown(); c.code == 0 && !slices.Equal(sets, []string{""}) {
				t.Errorf("while serve stopped, /v1/health named %q of the MediaServer, want nothing", sets)
			}
		})
	}
}

// TestALateMediaServerIsStoppedWithServe: serve's stop ends a MediaServer that
// started late as it ends any other: its search first, then the byebye, then
// its listener. Requests read what a late start changes all the while, and
// each response shows the MediaServer whole or not at all.
func TestALateMediaServerIsStoppedWithServe(t *testing.T) {
	b := bootLate(t, lateCase{dlna: searchOn})
	ended := b.keepsTrying(t)
	shown := b.keepReading(t)
	b.move(t, lanLink(2, "eth0", movingFrom+"/24"))
	requireEnded(t, ended)
	b.requireFeatures(t, mediaFeatures...)
	from := b.writes()
	stopDiscoveryServe(t, b.ps)
	b.requireBursts(t, from, "eth0 byebye "+movingFrom)
	b.requireStopped(t, 1)
	b.finder.requireRuns(t, 1, 1)
	if b.finder.sentAtStop != from {
		t.Errorf("%d datagrams were sent before the search was stopped, want the %d from before serve's stop", b.finder.sentAtStop, from)
	}
	for _, set := range shown() {
		if set != "" && set != strings.Join(mediaFeatures, " ") {
			t.Errorf("a health response named %q of the MediaServer, neither all of it nor nothing", set)
		}
	}
}

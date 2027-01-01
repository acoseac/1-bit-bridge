package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/acoseac/1-bit-bridge/internal/config"
)

// What `bridge init` keeps when it overwrites a config: with --force, or
// "Overwrite?" answered y.
//
// An overwrite replaces the install's settings with the run's answers and
// the defaults, as its flag and its prompt say. It does not replace the
// install. It used to: the rewrite built bridge.yaml from baseConfig and the
// flags alone, so a config naming its own TLS pair or its own data dir lost
// it, init minted a new pair, and every paired device lost its pin, its
// bearer token or both (measured 2026-09-27). What a rewrite keeps is decided
// by who could give a value back if it were lost:
//
//   - dataDir, tlsCertPath and tlsKeyPath, always. The data dir holds
//     tokens.json, the database, a public install's admin account and the
//     default TLS pair, and the pair is what every device pinned. Neither can
//     be handed back to a device without pairing it again.
//   - customEndpoints, on a loopback rewrite of a loopback install. init never
//     asks for them, and iOS replaces its alternates with /v1/health's
//     endpoints on every successful fetch, so dropping one took that route
//     from every device at its next health check. A --public rewrite writes
//     the domain's endpoint in their place, as it always has, and a rewrite
//     that changes posture starts from the new posture's: the old list names
//     the addresses the other posture listened on. A kept endpoint that names
//     the port the rewrite moves the API off is kept, and named in a warning
//     (warnKeptEndpointsOnAMovedPort).
//   - libraryRoots, when the run names no --library, which only a public run
//     may do: a public install takes its roots later, in the console, and a
//     rewrite that emptied them left every track unplayable.
//   - libraryName, when the run names no --name, in either posture, since a
//     name, unlike an endpoint, names no address. It is the name the install
//     is served under: /v1/health gives it to a caller with no token too, and
//     every pairing QR carries it as the name a newly paired device takes for
//     its own. The rewrite gave it the host's name, the guess init makes for
//     a first install, which has nothing better to go on, and the prompt
//     offered that guess as its default. A config that gives no name, or a
//     blank one, has none to keep, and the run takes the host's as a first
//     install does: DefaultLibraryName, which Load serves such a config, is
//     a fallback nobody chose.
//   - listenAddress and adminAddress, when the run names neither address
//     flag and the posture does not change (addressesARewriteKeeps). A
//     posture change writes the new posture's ports. Naming either flag
//     writes that flag and the posture's address for the one it does not
//     name. A script that re-runs init --yes --force and expects :7788
//     keeps the old port instead. printKept lists an address only when a
//     first install of this posture would have written another. A public
//     install's adminAddress is kept only while the same side ends its
//     console's TLS, the bridge or a proxy (backlog B1875). Where a rewrite
//     moves that from one to the other, the console gets the address a first
//     install of its new kind gets, and the run says so once it has saved
//     (warnConsoleAddressMoved), or refuses before it writes anything where
//     that address is on the port the API keeps
//     (refuseConsoleOnTheAPIsPort).
//   - output, the whole block, in either posture (backlog B505). It says
//     what is beside the bridge on this box, the MPD and the player's DAC,
//     and init asks for none of it. The player's binding names a unit by a
//     serial that bridge output dac bind reads from the unit and never
//     prints, so only the unit can give it back; MPD's password is typed
//     from MPD's own configuration; MPD keeps the loopback route's URLs in
//     its queue, so a port the rewrite reset broke every queued track; and
//     output.mpd: off is the operator's opt-out, which the default, auto,
//     would turn back on. A setting that does not read, or that the
//     config's own check refuses, is not kept, and the run says which and
//     why (priorOutput, warnOutputNotKept).
//   - enrich.enabled and enrich.deezerEnabled, each where the config writes
//     it off, in either posture (backlog B617), for the reason output.mpd:
//     off is kept: each is the operator's opt-out of lookups that send the
//     library's names out, which the default, on, would turn back on without
//     a word, and init asks for neither. One written on is the default, which
//     a first install writes no key for. One that does not read is not kept,
//     and the run says which (priorEnrich, warnEnrichNotKept).
//   - enrich.musicbrainzBaseURL and enrich.coverArtBaseURL, each on its own,
//     where the config writes a base Load takes that is not the default, in
//     either posture (backlog B761), as Load keeps it: each names the mirror
//     the operator set up, with any credential it carries, and init asks for
//     neither. One written empty, or as the default (config's
//     DefaultMusicBrainzBaseURL and DefaultCoverArtBaseURL), is written as
//     no key, as a first install writes it. One that does not read, or that
//     Load's own check refuses (config.NormalizeEnrichBaseURL), is not kept,
//     and the run names it by its line, never its value, and says the
//     default is used in its place (priorEnrich, warnEnrichNotKept).
//     printKept shows a kept base only where it carries no user information,
//     query or fragment, which a credential can ride in, and "set (not
//     shown)" where it does.
//   - update.checkEnabled, where the config writes it off, in either posture
//     (backlog B761), for the reason the enrichment switches are kept: it is
//     the operator's opt-out of the update check's requests to GitHub, which
//     the default, on, would turn back on without a word, and init asks for
//     it no more than for them. One written on is the default, which a first
//     install writes no key for. One that does not read is not kept, and the
//     run says so and that the check is on now (priorUpdate,
//     warnUpdateNotKept). The auto-installer's own settings are features and
//     cadences, and take the overwrite below.
//   - cloudCopy.enabled, off or on, in either posture (backlog B2059), as the
//     file writes it: an off is the operator's opt-out of copying music to
//     1-bit Cloud, which the default, on, would turn back on without a word,
//     and an on counts where nothing written does not, on a bridge whose
//     environment names a setting that a control plane decides (a file that
//     names one is not rewritten). A file without the key gets none, which a
//     release from before the key would refuse to start with. One that does
//     not read is not kept, and the run says so and that the copying is
//     offered without it (priorCloudCopy, warnCloudCopyNotKept).
//
// Everything else is this run's value or the default, which is the
// documented overwrite: features and cadences. The ports are kept under
// the rule above; init grades the addresses the rewrite saves.

// priorInstallFile is what the config already at init's path says about the
// install it describes: the fields a rewrite keeps, and those that decide
// whether it may rewrite at all.
//
// Read from the FILE, not through config.Load. Load applies the BRIDGE_*
// overrides, and a rewrite that kept Load's values would write the
// environment of whoever ran init into the file, which the serve auto-init
// refuses to do for the same reason (writeAutoInitConfig). And read without
// Load's unknown-key refusal or its validation, so a config that does not
// load for a misspelt key (#1027's row C, the config re-running init exists
// to replace) still gives up what the rewrite keeps. A struct of its own
// rather than config.Config, so a type error in a field it does not keep
// cannot cost the ones it does. Its yaml keys and types are config.Config's
// (TestPriorInstallTagsAreConfigs).
type priorInstallFile struct {
	DataDir         string                  `yaml:"dataDir"`
	TLSCertPath     string                  `yaml:"tlsCertPath"`
	TLSKeyPath      string                  `yaml:"tlsKeyPath"`
	LibraryRoots    []string                `yaml:"libraryRoots"`
	LibraryName     string                  `yaml:"libraryName"`
	CustomEndpoints []string                `yaml:"customEndpoints"`
	Deployment      config.DeploymentConfig `yaml:"deployment"`
	Demo            config.DemoConfig       `yaml:"demo"`
	// ListenAddress and AdminAddress are kept when the run names neither
	// address flag and the posture does not change, a public install's
	// AdminAddress only while the side that ends its console's TLS does not
	// either (addressesARewriteKeeps). ListenAddress also says which kept
	// endpoint names the port a rewrite that does move the API moves it off
	// (warnKeptEndpointsOnAMovedPort).
	ListenAddress string `yaml:"listenAddress"`
	AdminAddress  string `yaml:"adminAddress,omitempty"`
	// AdminLANAddress is kept where the addresses are kept, while it still
	// passes its check against the admin address the rewrite writes
	// (lanAddressARewriteKeeps, backlog B989).
	AdminLANAddress string `yaml:"adminLANAddress,omitempty"`
	// Enrich is the enrich block's two switches, which a rewrite keeps where
	// the file writes them off, and its two base URLs, which it keeps where
	// Load takes them (priorEnrich).
	Enrich priorEnrich `yaml:"enrich"`
	// Update is the update block's check switch, which a rewrite keeps where
	// the file writes it off (priorUpdate).
	Update priorUpdate `yaml:"update"`
	// CloudCopy is the cloudCopy block's switch, which a rewrite keeps as the
	// file writes it (priorCloudCopy).
	CloudCopy priorCloudCopy `yaml:"cloudCopy"`
}

// priorUpdate is what a rewrite reads of the update block of the config it
// replaces: its check switch (backlog B761). Its UnmarshalYAML reads the
// switch on its own and never fails the file's decode, so a switch that does
// not read, or a block that is no block, costs the rewrite nothing else the
// file gives up: the switch is left out, and notKept says so and on what
// line, never its value. Its exported field's yaml key and type are
// config.UpdateConfig's (TestPriorInstallTagsAreConfigs).
type priorUpdate struct {
	CheckEnabled *bool `yaml:"checkEnabled"`
	// notKept is a line for the switch, or the block, the rewrite does not
	// keep.
	notKept []string
}

// UnmarshalYAML reads the block as the decoder hands it, a value that does
// not read as a block of settings keeping nothing, and the switch as Load's
// decoder reads it into config.UpdateConfig, null read as no key. It never
// returns an error.
func (u *priorUpdate) UnmarshalYAML(n *yaml.Node) error {
	var each struct {
		CheckEnabled yaml.Node `yaml:"checkEnabled"`
	}
	if err := n.Decode(&each); err != nil {
		u.notKept = []string{fmt.Sprintf("update (line %d): it does not read as a block of settings, "+
			"so its check switch is not kept", n.Line)}
		return nil
	}
	var notKept string
	u.CheckEnabled, notKept = readPriorSwitch("update.checkEnabled", &each.CheckEnabled)
	if notKept != "" {
		u.notKept = append(u.notKept, notKept)
	}
	return nil
}

// priorCloudCopy is what a rewrite reads of the cloudCopy block of the config
// it replaces: its switch (backlog B2059), read on its own and never failing
// the file's decode, as priorUpdate reads the update check's. Its exported
// field's yaml key and type are config.CloudCopyConfig's
// (TestPriorInstallTagsAreConfigs).
type priorCloudCopy struct {
	Enabled *bool `yaml:"enabled"`
	// notKept is a line for the switch, or the block, the rewrite does not
	// keep.
	notKept []string
}

// UnmarshalYAML reads the block and its switch as priorUpdate's reads its own.
// It never returns an error.
func (c *priorCloudCopy) UnmarshalYAML(n *yaml.Node) error {
	var each struct {
		Enabled yaml.Node `yaml:"enabled"`
	}
	if err := n.Decode(&each); err != nil {
		c.notKept = []string{fmt.Sprintf("cloudCopy (line %d): it does not read as a block of settings, "+
			"so its switch is not kept", n.Line)}
		return nil
	}
	var notKept string
	c.Enabled, notKept = readPriorSwitch("cloudCopy.enabled", &each.Enabled)
	if notKept != "" {
		c.notKept = append(c.notKept, notKept)
	}
	return nil
}

// readPriorSwitch is the value of setting the node v holds, nil where the
// block writes no such key or writes it null, and nil with a line saying so,
// by the setting's line and never its value, where it does not read as on or
// off.
func readPriorSwitch(setting string, v *yaml.Node) (on *bool, notKept string) {
	if v.Kind == 0 {
		return nil, ""
	}
	if err := v.Decode(&on); err != nil {
		return nil, fmt.Sprintf("%s (line %d): it does not read as on or off, so it is not kept", setting, v.Line)
	}
	return on, ""
}

// priorEnrich is what a rewrite reads of the enrich block of the config it
// replaces: its two switches (backlog B617) and its two base URLs (backlog
// B761). Its UnmarshalYAML reads each setting on its own and never fails the
// file's decode, so a setting that does not read, or a base Load refuses,
// costs the rewrite nothing else the file gives up: the setting is left out,
// and notKept says which and on what line, never its value. Its exported
// fields' yaml keys and types are config.EnrichConfig's
// (TestPriorInstallTagsAreConfigs).
type priorEnrich struct {
	Enabled       *bool `yaml:"enabled"`
	DeezerEnabled *bool `yaml:"deezerEnabled"`
	// MusicBrainzBaseURL and CoverArtBaseURL are each base as the rewrite
	// keeps it (readBase): as Load keeps it, where Load takes it and it is
	// not the default, and "" otherwise, which the rewrite writes as no key.
	MusicBrainzBaseURL string `yaml:"musicbrainzBaseURL"`
	CoverArtBaseURL    string `yaml:"coverArtBaseURL"`
	// notKept is a line for each setting the rewrite does not keep, or for
	// the block; switchesLost and basesLost say whether a switch, and a
	// base, is among them, for what warnEnrichNotKept says each costs.
	notKept                 []string
	switchesLost, basesLost bool
}

// UnmarshalYAML reads the block as the decoder hands it, through an alias or
// a merge key as the decoder reads them, a value that does not read as a
// block of settings keeping none of its settings, and each setting as Load's
// decoder reads it into config.EnrichConfig, null read as no key. It never
// returns an error.
func (e *priorEnrich) UnmarshalYAML(n *yaml.Node) error {
	var each struct {
		Enabled            yaml.Node `yaml:"enabled"`
		DeezerEnabled      yaml.Node `yaml:"deezerEnabled"`
		MusicBrainzBaseURL yaml.Node `yaml:"musicbrainzBaseURL"`
		CoverArtBaseURL    yaml.Node `yaml:"coverArtBaseURL"`
	}
	if err := n.Decode(&each); err != nil {
		e.notKept = []string{fmt.Sprintf("enrich (line %d): it does not read as a block of settings, "+
			"so none of its switches or base URLs is kept", n.Line)}
		e.switchesLost, e.basesLost = true, true
		return nil
	}
	e.Enabled = e.readSwitch("enrich.enabled", &each.Enabled)
	e.DeezerEnabled = e.readSwitch("enrich.deezerEnabled", &each.DeezerEnabled)
	e.MusicBrainzBaseURL = e.readBase("enrich.musicbrainzBaseURL", config.DefaultMusicBrainzBaseURL, &each.MusicBrainzBaseURL)
	e.CoverArtBaseURL = e.readBase("enrich.coverArtBaseURL", config.DefaultCoverArtBaseURL, &each.CoverArtBaseURL)
	return nil
}

// readSwitch is the value of setting the node v holds, nil where the block
// writes no such key or writes it null, and nil, said in notKept, where it
// does not read as on or off (readPriorSwitch).
func (e *priorEnrich) readSwitch(setting string, v *yaml.Node) *bool {
	on, notKept := readPriorSwitch(setting, v)
	if notKept != "" {
		e.notKept = append(e.notKept, notKept)
		e.switchesLost = true
	}
	return on
}

// readBase is the base the node v holds for setting, whose default is def,
// as the rewrite keeps it: "" where the block writes no such key, or writes
// it null, empty or as the default, which a first install writes no key for;
// the base as Load keeps it where Load's own check takes it
// (config.NormalizeEnrichBaseURL); and "", said in notKept by its line and
// never its value, where it does not read as text or that check refuses it.
// A refusal is the check's alone: its words, which name the value's scheme
// and host, are not printed.
func (e *priorEnrich) readBase(setting, def string, v *yaml.Node) string {
	if v.Kind == 0 {
		return ""
	}
	var raw *string
	if err := v.Decode(&raw); err != nil {
		e.notKept = append(e.notKept, fmt.Sprintf("%s (line %d): it does not read as a URL, so it is not kept", setting, v.Line))
		e.basesLost = true
		return ""
	}
	if raw == nil {
		return ""
	}
	base, err := config.NormalizeEnrichBaseURL(setting, *raw)
	if err != nil {
		e.notKept = append(e.notKept, fmt.Sprintf("%s (line %d): it is not an absolute http(s) URL "+
			"(http(s)://host[:port][/path]), which the bridge refuses, so it is not kept", setting, v.Line))
		e.basesLost = true
		return ""
	}
	if base == def {
		return ""
	}
	return base
}

// optedOut is what a rewrite writes for a switch the config it replaces
// gives as v: false where v is off, and nil, the default, on, otherwise.
func optedOut(v *bool) *bool {
	if v == nil || *v {
		return nil
	}
	off := false
	return &off
}

// readPriorInstall reads the config at cfgPath as priorInstallFile, with its
// paths resolved as config.Load resolves them: against the file's directory,
// dataDir defaulting to the one beside it. The listen address defaults as
// Load defaults it, and so does the admin address, only for a loopback
// install. The name is as written, with no default: a rewrite keeps a name
// the config gives, and DefaultLibraryName, which Load serves a config that
// gives none, is a fallback nobody chose. A config that is not there is no
// install, and answers nil and no error.
func readPriorInstall(cfgPath string) (*priorInstallFile, error) {
	return priorInstallFrom(cfgPath, readConfigAsIs(cfgPath))
}

// priorInstallFrom is readPriorInstall over a read of cfgPath already made,
// so initCmd can check later that the config is still as it read it
// (configChangedSinceRead).
func priorInstallFrom(cfgPath string, read configAsRead) (*priorInstallFile, error) {
	if errors.Is(read.err, fs.ErrNotExist) {
		return nil, nil
	}
	if read.err != nil {
		return nil, fmt.Errorf("read %s: %w", cfgPath, read.err)
	}
	var p priorInstallFile
	if err := yaml.Unmarshal(read.raw, &p); err != nil {
		// Without the file's text, as config.Load says it: refuseRewrite
		// prints this, and yaml.v3 quotes what it cannot decode.
		return nil, fmt.Errorf("parse %s: %w", cfgPath, config.ValueFreeYAMLError(err))
	}
	abs, err := filepath.Abs(cfgPath)
	if err != nil {
		return nil, fmt.Errorf("resolve %s: %w", cfgPath, err)
	}
	base := filepath.Dir(abs)
	if p.DataDir == "" {
		p.DataDir = config.DefaultDataDir
	}
	if p.ListenAddress == "" {
		p.ListenAddress = config.DefaultListenAddress
	}
	if p.AdminAddress == "" && !p.public() {
		p.AdminAddress = config.DefaultAdminAddress
	}
	p.DataDir = config.ResolvePath(base, p.DataDir)
	p.TLSCertPath = config.ResolvePath(base, p.TLSCertPath)
	p.TLSKeyPath = config.ResolvePath(base, p.TLSKeyPath)
	for i, root := range p.LibraryRoots {
		p.LibraryRoots[i] = config.ResolvePath(base, root)
	}
	return &p, nil
}

// configAsRead is the config file at a path as a run read it: its bytes, or
// the error the read gave, fs.ErrNotExist where there was no file.
type configAsRead struct {
	raw []byte
	err error
}

// readConfigAsIs reads the config at cfgPath as it is.
func readConfigAsIs(cfgPath string) configAsRead {
	raw, err := os.ReadFile(cfgPath)
	return configAsRead{raw: raw, err: err}
}

// sameAs says a and b read one config: the same bytes, or no file both
// times. A read that failed any other way cannot say the config is the one
// read, so it is a change. (A config the first read could not read never
// gets this far: refuseRewrite refuses it.)
func (a configAsRead) sameAs(b configAsRead) bool {
	if a.err != nil || b.err != nil {
		return errors.Is(a.err, fs.ErrNotExist) && errors.Is(b.err, fs.ErrNotExist)
	}
	return bytes.Equal(a.raw, b.raw)
}

// configChangedSinceRead refuses a run whose config is no longer the one it
// read at its start, and says so: asRead is that read. initCmd asks it right
// before Config.Save, after every prompt, refusal and check, so what is left
// between the check and the write is Save's own staging and rename, where
// Save compares the file once more (backlog B506).
//
// A run reads the config (what a rewrite keeps, readPriorInstall) and decides
// whether to keep or replace it before its preflight and its name prompt,
// which wait on the operator for as long as they take. A config another
// process wrote after that read, a second init or an edit or the console's
// save, is one the run neither read nor asked about, and writing over it
// drops what that process wrote. Until 2026-09-29 (backlog B61) "Overwrite?"
// came after both, so a config that appeared while they waited was asked
// about; moving the question ahead of the preflight widened the window to
// take them in, which CodeRabbit's security review of #1106 named. The
// check holds for a first install and a rewrite alike, and for a change the
// old order let through too (a rewrite keeps what it read at the start).
//
// It sat after the last prompt, before anything was written, until the same
// review's next round: the second port pass and the TLS load ran after it,
// and a change there was still written over. Right before Save, a refusal
// can follow a first install's TLS mint, which the next run loads, as it
// loads the pair a Save that fails leaves. Since backlog B506 the check and
// the save are one turn of bridge.yaml's lock (saveInitConfig), which every
// writer that takes the lock waits for: the check compares the read with
// what the turn found (FileLock.Found, B506's third round: the save is
// decided on the turn's own bytes), and the save's own comparison before
// each attempt at its rename leaves an edit only the rename itself, which no
// rename can be made conditional on.
func configChangedSinceRead(stderr io.Writer, cfgPath string, asRead configAsRead, lock *config.FileLock) bool {
	found := configAsRead{err: fs.ErrNotExist}
	if raw, ok := lock.Found(); ok {
		found = configAsRead{raw: raw}
	}
	if asRead.sameAs(found) {
		return false
	}
	sayConfigChangedWhileInitRan(stderr, cfgPath)
	return true
}

// sayConfigChangedWhileInitRan is init's refusal of a config that changed
// after the run read it: found by configChangedSinceRead, or by the save's
// own comparison just before its rename.
func sayConfigChangedWhileInitRan(stderr io.Writer, cfgPath string) {
	fmt.Fprintf(stderr, "the config at %s changed while this init ran, after it read it (another init, or an edit?).\n", cfgPath)
	fmt.Fprintln(stderr, "run init again to decide about the config as it is now; this run did not write it.")
}

// loopback says the file's posture is loopback: deployment.mode unset or
// "loopback". A mode the build does not know is neither posture.
func (p *priorInstallFile) loopback() bool {
	mode, err := p.Deployment.EffectiveMode()
	return err == nil && mode == config.DeploymentModeLoopback
}

// public says the file's posture is public: deployment.mode "public".
func (p *priorInstallFile) public() bool {
	mode, err := p.Deployment.EffectiveMode()
	return err == nil && mode == config.DeploymentModePublic
}

// refuseRewrite decides whether this run may overwrite the config at
// cfgPath, before anything is written, and says why when it may not. prior
// and priorErr are readPriorInstall's answer for cfgPath.
//
//   - A config this user cannot read is read by the bridge's own user at
//     every start, so this run is the wrong user's, and it cannot tell which
//     data dir and pair it would keep.
//   - A file that does not parse names nothing the rewrite can read, so it
//     cannot keep the data dir, the pair, the endpoints or the roots: a
//     rewrite would reset all four, the defect this file exists to stop. It
//     proceeded when init's own data dir held a pair, until CodeRabbit's
//     review of #1040: that pair being there does not make it the one the
//     install serves, and the file may name another. A config that does not
//     load for a misspelt key does parse, and is kept from as usual. Moving
//     the file aside is the remedy it names: init then runs as on a first
//     install, and LoadOrGenerate keeps a pair it finds in the data dir.
//   - A config naming one half of a TLS pair names a pair nothing can load,
//     and dropping the half it names would serve the data dir's pair, or mint
//     one, which no device may have pinned: the reported pin break by another
//     route. Kept, the half failed validation, a refusal too, but one that
//     said neither what to do nor that nothing had changed.
//   - A demo bridge's config and a managed tenant's are written by other
//     tooling, in postures init never writes: a rewrite made the demo an
//     ordinary bridge, dropping the token every shipped app carries, and a
//     tenant an unmanaged one, handing the controls its operator withholds to
//     whoever holds a console session.
func refuseRewrite(stderr io.Writer, cfgPath string, prior *priorInstallFile, priorErr error) bool {
	var postures []postureKey
	if prior != nil {
		postures = prior.madeElsewhere()
	}
	switch {
	case errors.Is(priorErr, fs.ErrPermission):
		fmt.Fprintf(stderr, "%v\n", priorErr)
		fmt.Fprintf(stderr, "this user cannot read the config at %s, so init cannot tell which data dir and TLS pair a rewrite would keep.\n", cfgPath)
		fmt.Fprintln(stderr, "run init as the user the bridge runs as.")
	case priorErr != nil:
		fmt.Fprintf(stderr, "%v\n", priorErr)
		fmt.Fprintln(stderr, "init cannot tell which data dir and TLS pair this install uses, so a rewrite could not keep them, and every device paired with it could have to pair again.")
		fmt.Fprintln(stderr, "fix the YAML, or move bridge.yaml aside to set this install up from scratch (init keeps a TLS pair it finds in its data dir).")
	case prior != nil && (prior.TLSCertPath == "") != (prior.TLSKeyPath == ""):
		named, missing := "tlsCertPath", "tlsKeyPath"
		if prior.TLSCertPath == "" {
			named, missing = missing, named
		}
		fmt.Fprintf(stderr, "the config at %s names %s without %s, so init cannot tell which TLS pair this install serves.\n", cfgPath, named, missing)
		fmt.Fprintf(stderr, "add %s, or remove %s to use the pair in the data dir.\n", missing, named)
	case len(postures) > 0:
		var keys, costs []string
		for _, m := range postures {
			keys, costs = append(keys, m.key), append(costs, m.cost)
		}
		fmt.Fprintf(stderr, "the config at %s sets %s, a posture bridge init never writes.\n",
			cfgPath, strings.Join(keys, " and "))
		fmt.Fprintf(stderr, "a rewrite would make it an ordinary bridge: %s.\n", strings.Join(costs, ", and "))
		fmt.Fprintln(stderr, "change it by hand, or with the tooling that manages this bridge.")
	default:
		return false
	}
	fmt.Fprintln(stderr, configNotChanged)
	return true
}

// postureKey is a key only the tooling running a demo bridge or a managed
// tenant writes, with what a rewrite that dropped it would cost.
type postureKey struct{ key, cost string }

// madeElsewhere lists the postureKeys the file sets.
func (p *priorInstallFile) madeElsewhere() []postureKey {
	var out []postureKey
	if p.Demo.Enabled {
		out = append(out, postureKey{"demo.enabled",
			"the demo's pinned token would stop working in every shipped app"})
	}
	if len(p.Deployment.ManagedControls) > 0 {
		out = append(out, postureKey{"deployment.managedControls",
			"its console would offer the controls its operator withholds (" + managedControlsSaid(p.Deployment) + ")"})
	}
	if len(p.Deployment.ManagedSettings) > 0 {
		out = append(out, postureKey{"deployment.managedSettings",
			"its console could change the settings its operator manages"})
	}
	return out
}

// managedControlsSaid names the managed controls d lists, for init's
// refusal: each name this build knows as it is, one of a fixed set, and each
// other entry by its place in the list with a fixed explanation
// (config.DeploymentConfig.UnknownManagedControls), never by what it holds,
// which can be anything, a password pasted onto the list's line included
// (B505's round 4: the entries were joined as written).
func managedControlsSaid(d config.DeploymentConfig) string {
	var known []string
	for _, m := range d.ManagedControls {
		if slices.Contains(config.KnownManagedControls(), m) && !slices.Contains(known, m) {
			known = append(known, m)
		}
	}
	said := strings.Join(known, ", ")
	if unknown := d.UnknownManagedControls(); len(unknown) > 0 {
		if said != "" {
			said += "; "
		}
		said += strings.Join(unknown, ", ") + ": not a control this build knows"
	}
	return said
}

// keepFromPrior sets on cfg what a rewrite keeps from prior that has not
// reached it already: the TLS pair, the enrichment switches and the update
// check's written off, the enrich bases Load takes that are not the default,
// 1-bit Cloud's switch as it is written, and a loopback install's custom
// endpoints on a loopback rewrite. The data dir, the roots and the name reach
// cfg through baseConfig: initCmd decides the first two before the preflight,
// which uses the data dir, and the name at its prompt. It reports whether it
// kept the endpoints, for printKept.
func keepFromPrior(cfg *config.Config, prior *priorInstallFile) (endpointsKept bool) {
	if prior == nil {
		return false
	}
	cfg.TLSCertPath, cfg.TLSKeyPath = prior.TLSCertPath, prior.TLSKeyPath
	cfg.Enrich.Enabled = optedOut(prior.Enrich.Enabled)
	cfg.Enrich.DeezerEnabled = optedOut(prior.Enrich.DeezerEnabled)
	cfg.Enrich.MusicBrainzBaseURL = prior.Enrich.MusicBrainzBaseURL
	cfg.Enrich.CoverArtBaseURL = prior.Enrich.CoverArtBaseURL
	cfg.Update.CheckEnabled = optedOut(prior.Update.CheckEnabled)
	cfg.CloudCopy.Enabled = prior.CloudCopy.Enabled
	if cfg.IsPublic() || !prior.loopback() || len(prior.CustomEndpoints) == 0 {
		return false
	}
	cfg.CustomEndpoints = slices.Clone(prior.CustomEndpoints)
	return true
}

// warnKeptEndpointsOnAMovedPort warns about the kept custom endpoints that
// name the port the rewrite moves the API off: fromListen is the install's
// listen address, toListen the one the rewrite saves.
//
// A loopback rewrite of a loopback install keeps its customEndpoints and
// writes the run's ports (the list above), so a kept endpoint can name a port
// the bridge no longer binds, and /v1/health then advertises it beside the
// bridge's own addresses: an alternate every device puts into its failover
// rotation and fails on (measured with the real binary on 2026-09-29, backlog
// B61). The rewrite keeps the endpoint and says so, rather than dropping it or
// rewriting its port. The endpoint is the operator's word for what reaches
// this bridge, and its port need not be the bridge's: a router or proxy may
// forward it, and a forward from that port is right again once it is pointed
// at the new one (the rule on endpoints synthesised from the listen port, in
// CLAUDE.md, is the same fact from the other side).
func warnKeptEndpointsOnAMovedPort(stderr io.Writer, fromListen, toListen string, endpoints []string) {
	named, from, to := endpointsNamingAMovedPort(fromListen, toListen, endpoints)
	if len(named) == 0 {
		return
	}
	fmt.Fprintf(stderr, "warning: customEndpoints kept from the config name :%d, the port this rewrite moves the API off "+
		"(it listens on :%d now):\n", from, to)
	for _, e := range named {
		fmt.Fprintf(stderr, "  %s\n", e)
	}
	fmt.Fprintf(stderr, "where one reaches this bridge directly, a device tries it and fails over past it: change its port "+
		"in bridge.yaml, or re-run init with --listen-address on :%d to keep the API there. Where a router or proxy "+
		"forwards it, point that at :%d.\n", from, to)
}

// endpointsNamingAMovedPort returns the endpoints that name the port the API
// listens on at fromListen when toListen moves it to another, and the two
// ports. An endpoint names a port by its own, or by its scheme's (443 for
// https, 80 for http). It returns nothing where the port does not move, or
// where fromListen names no port a client can dial: one that does not parse,
// or 0, the port the system picks at each start.
func endpointsNamingAMovedPort(fromListen, toListen string, endpoints []string) (named []string, from, to int) {
	from, okFrom := configuredPort(fromListen)
	to, okTo := configuredPort(toListen)
	if !okFrom || !okTo || from == 0 || from == to {
		return nil, 0, 0
	}
	for _, e := range endpoints {
		if endpointPort(e) == from {
			named = append(named, e)
		}
	}
	return named, from, to
}

// endpointPort is the port an endpoint URL names: its own, or its scheme's
// default. 0 where it names none this can read.
func endpointPort(raw string) int {
	u, err := url.Parse(raw)
	if err != nil {
		return 0
	}
	if p := u.Port(); p != "" {
		n, err := strconv.Atoi(p)
		if err != nil {
			return 0
		}
		return n
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		return 443
	case "http":
		return 80
	}
	return 0
}

// keptFromHeading opens the list printKept prints.
const keptFromHeading = "kept from the config this run replaces:"

// addressesARewriteKeeps returns the listen and admin addresses a rewrite
// saves, and whether printKept lists each. It keeps the install's pair when
// the run replaces the config, names neither address flag and does not
// change posture. A named flag, a posture change, a first install and a run
// that keeps the file all leave the addresses the run already chose. An
// address is listed only when it was kept and a first install of this
// posture would have written another.
//
// A public install's console keeps its address only while the same side ends
// its TLS, the bridge or a proxy in front of it (backlog B1875): the two kinds
// have defaults of their own, for the reason initAddresses gives. Where a
// rewrite moves the TLS from one side to the other, the console gets the
// address a first install of its new kind gets, whatever port the old one was
// on; adminMoved says so, and adminLeft is the install's own, as its file
// spells it, which the rewrite gives up. adminLeft is empty for every other
// run, and where the file names none, which a public install's can (a bridge
// starts on such a file only where BRIDGE_ADMIN_ADDRESS names one). Such a
// console gets the default of the kind the next start makes it, which the proxy
// setting's variable can decide (consoleTLSMoves). The API's address is kept
// either way, so the comparison is the console's alone and no part of the early
// return.
func addressesARewriteKeeps(listen, admin string, listenNamed, adminNamed, public, proxy, replace bool, prior *priorInstallFile) (saveListen, saveAdmin string, listenListed, adminListed, adminMoved bool, adminLeft string) {
	if !replace || prior == nil || prior.public() != public || listenNamed || adminNamed {
		return listen, admin, false, false, false, ""
	}
	firstListen, firstAdmin := initAddresses(public, proxy, "", "")
	if prior.ListenAddress != "" {
		listen = prior.ListenAddress
		listenListed = listen != firstListen
	}
	if public && consoleTLSMoves(prior.Deployment.AdminTLSTerminatedByProxy, proxy) {
		adminMoved, adminLeft = true, prior.AdminAddress
	} else if prior.AdminAddress != "" {
		admin = prior.AdminAddress
		adminListed = admin != firstAdmin
	} else if on, _ := config.AdminTLSProxyFromEnv(); public && on {
		admin = proxiedAdminDefault
	}
	return listen, admin, listenListed, adminListed, adminMoved, adminLeft
}

// consoleTLSMoves reports whether a rewrite of a public install moves the
// console's TLS between the bridge and a proxy: was is the install's proxy
// setting, as its file has it, and proxy the one the run writes. A loopback run
// writes none, so its --admin-tls-proxy, which init warns that it ignores, is
// not asked about.
//
// The setting's variable wins over the file at the next start
// (config.AdminTLSProxyFromEnv). Where it says a proxy, the console still
// answers plain HTTP after a rewrite to the bridge's own TLS, so nothing moved:
// the console keeps its address, rather than get that kind's default, which
// other machines reach. A rewrite to a proxy moves it whatever the variable
// says, since that default is this machine's own.
func consoleTLSMoves(was, proxy bool) bool {
	if !proxy {
		if on, _ := config.AdminTLSProxyFromEnv(); on {
			return false
		}
	}
	return was != proxy
}

// refuseConsoleOnTheAPIsPort refuses a rewrite whose console gets a new default
// address (adminMoved, addressesARewriteKeeps) on the port of the address the
// API keeps, and reports whether it did. initCmd asks it before the preflight,
// whose port checks take the two one after the other and so pass both, and
// whether or not the preflight runs. The hosts are not compared: this run chose
// the console's address, not the operator. An API and a console on two addresses
// may share a port on purpose, and a run that names both of them is never asked
// about. The port named is the default's, and nothing else of either address is.
func refuseConsoleOnTheAPIsPort(stderr io.Writer, adminMoved bool, listen, admin string) bool {
	apiPort, apiOK := configuredPort(listen)
	port, ok := configuredPort(admin)
	if !adminMoved || !apiOK || !ok || apiPort != port {
		return false
	}
	fmt.Fprintf(stderr, "this run moves the admin console's TLS between the bridge and a proxy, so the console gets its default "+
		"address, on port %d. The API keeps its own address, on the same port, and the bridge may not start with both there.\n", port)
	fmt.Fprintln(stderr, "run it again with both --listen-address and --admin-address: naming one alone resets the other to its default.")
	fmt.Fprintln(stderr, configNotChanged)
	return true
}

// warnConsoleAddressMoved says, once a rewrite is saved, that the console's
// address changed with the side that ends its TLS: from is the install's
// address the rewrite gave up (adminLeft, addressesARewriteKeeps) and to the
// one it saved, whole. Whatever the operator pointed at the old one, a proxy, a
// firewall rule or a bookmark, still points there, and only they can change it.
// Nothing is said where the rewrite gave up none, or saved the same one.
//
// The old address is named by its port alone, and only where it is an address
// the bridge would bind: from is read from a file nothing has validated
// (priorInstallFrom), so it can be any text, a password pasted onto the wrong
// line included, and configuredPort takes a number past the last port.
func warnConsoleAddressMoved(stderr io.Writer, from, to string) {
	if from == "" || from == to {
		return
	}
	old := ""
	if port, ok := configuredPort(from); ok && config.ValidateBindAddress("adminAddress", from) == nil {
		old = fmt.Sprintf(", and the old address was on port %d", port)
	}
	fmt.Fprintf(stderr, "warning: the admin console's address changed with its TLS setup: it is %s from the bridge's next start%s. "+
		"A proxy, a firewall rule or a bookmark can still point at the old one: change it there.\n", to, old)
}

// printKept lists, after the rewrite is saved, what it kept that a first
// install would not have: a data dir other than initDataDir (init's own,
// beside the config), a pair the config names, the roots when the run named
// none, the name when it named none and a first install would have taken
// another (nameKept), the listen and admin addresses when the run named
// neither and they are not the ones a first install of this posture writes
// (listenKept, adminKept), the custom endpoints. An operator who rewrote a
// config should not have to diff it to learn that these stayed, and a
// rewrite that gives an install init made the answers it was made with
// prints nothing.
//
// Both sides of the data dir comparison are absolute, so it compares
// directories and not spellings: initCmd makes cfgDir absolute before it
// derives initDataDir from it, and a kept data dir is readPriorInstall's,
// which resolves the file's value against the config's directory.
// NormalizeAndValidate resolves no path. (Gemini on #1040, twice, assumed a
// relative cfgDir.)
func printKept(w io.Writer, cfg *config.Config, initDataDir string, rootsKept, nameKept, endpointsKept, listenKept, adminKept bool) {
	var lines [][2]string
	add := func(key string, values ...string) {
		for i, v := range values {
			if i > 0 {
				key = ""
			}
			lines = append(lines, [2]string{key, v})
		}
	}
	if cfg.DataDir != initDataDir {
		add("dataDir", cfg.DataDir)
	}
	if cfg.TLSCertPath != "" {
		add("tlsCertPath", cfg.TLSCertPath)
	}
	if cfg.TLSKeyPath != "" {
		add("tlsKeyPath", cfg.TLSKeyPath)
	}
	if rootsKept {
		add("libraryRoots", cfg.LibraryRoots...)
	}
	if nameKept {
		add("libraryName", cfg.LibraryName)
	}
	if endpointsKept {
		add("customEndpoints", cfg.CustomEndpoints...)
	}
	if listenKept {
		add("listenAddress", cfg.ListenAddress)
	}
	if adminKept {
		add("adminAddress", cfg.AdminAddress)
	}
	// A first install writes no output block, so one in cfg was kept.
	for _, l := range keptOutputLines(cfg.Output) {
		add(l[0], l[1])
	}
	// Nor an enrichment switch, so one in cfg was kept, off (optedOut).
	if cfg.Enrich.Enabled != nil {
		add("enrich.enabled", strconv.FormatBool(*cfg.Enrich.Enabled))
	}
	if cfg.Enrich.DeezerEnabled != nil {
		add("enrich.deezerEnabled", strconv.FormatBool(*cfg.Enrich.DeezerEnabled))
	}
	// Nor an enrich base, so one in cfg was kept (readBase), shown without
	// what a credential can ride in (keptBaseShown).
	if cfg.Enrich.MusicBrainzBaseURL != "" {
		add("enrich.musicbrainzBaseURL", keptBaseShown(cfg.Enrich.MusicBrainzBaseURL))
	}
	if cfg.Enrich.CoverArtBaseURL != "" {
		add("enrich.coverArtBaseURL", keptBaseShown(cfg.Enrich.CoverArtBaseURL))
	}
	// Nor the update check's switch, so one in cfg was kept, off (optedOut).
	if cfg.Update.CheckEnabled != nil {
		add("update.checkEnabled", strconv.FormatBool(*cfg.Update.CheckEnabled))
	}
	// Nor 1-bit Cloud's, so one in cfg was kept, off or on.
	if cfg.CloudCopy.Enabled != nil {
		add("cloudCopy.enabled", strconv.FormatBool(*cfg.CloudCopy.Enabled))
	}
	if len(lines) == 0 {
		return
	}
	// Sixteen columns, or the longest key's (enrich.musicbrainzBaseURL is 25).
	width := 16
	for _, l := range lines {
		width = max(width, len(l[0]))
	}
	fmt.Fprintln(w)
	fmt.Fprintln(w, keptFromHeading)
	for _, l := range lines {
		fmt.Fprintf(w, "  %-*s %s\n", width, l[0], l[1])
	}
	fmt.Fprintln(w, "every other setting is this run's or the default.")
}

// priorOutput reads the output block of the config a rewrite replaces (raw,
// the bytes the run read): what the rewrite keeps of it, and a line for each
// setting, or for the block, it does not keep.
//
// A file Load's decoder takes whole gives up Load's own block: raw decoded
// by Load's own decode (config.DecodeFile: the decoder set the same way,
// KnownFields, and a whole number written as a fraction refused) into
// config.Config, before Load's defaults, its BRIDGE_* overrides, its paths
// and its checks (outputAsLoadDecodes). So no merge key, alias, tag or
// encoded key is read one way here and another by Load, and neither is
// anything the decoder counts across the document (B505's round 4: round 3
// decoded the block on its own, and yaml.v3 counts aliases document-wide, so
// a block whose merges expand aliases tenfold a level beside 1,000 library
// roots, which Load takes, was refused as "excessive aliasing" and lost its
// password; round 2's resolver of its own disagreed with the decoder on
// encoded keys, on a merge past 64 blocks and on an alias key). Of that
// block, the settings config.OutputConfig.WithoutRefused refuses are the
// ones Load refuses it for: each is left out, and the rest kept as decoded.
//
// A file the decoder refuses, anywhere, is one Load refuses, and of its
// block the rewrite keeps only what is certain: the block as the decoder
// decodes it on its own, when it does (outputAsLoaded; what the decoder
// counts outside the block can only make it refuse more, never read a value
// otherwise); else, of a block whose keys are plain text, each written once,
// beside no merge key, alias or tag among the keys, each setting decoded on
// its own (outputRecovered); else nothing, and a line that says so. So is a
// block the file writes twice, which Load refuses whatever each holds.
//
// Each line names the setting and the line of its key, or the block and its
// line, never a value. A player block never fails: one this release cannot
// read is kept as the file holds it, as Load keeps it, and the player stays
// off. Read on its own, never as a field of priorInstallFile: a type error in
// the block fails that struct's whole decode, and refuseRewrite would then
// refuse the rewrite over a block it can do without.
func priorOutput(raw []byte) (kept config.OutputConfig, notKept []string) {
	if block, ok := outputAsLoadDecodes(raw); ok {
		kept, refused := block.WithoutRefused()
		node := outputNode(raw)
		for _, p := range refused {
			notKept = append(notKept, outputRefusal(p, node))
		}
		return kept, notKept
	}
	keyLines := outputKeyLines(raw)
	if len(keyLines) > 1 {
		return config.OutputConfig{}, []string{fmt.Sprintf("output (lines %s): it is written twice, which Load refuses, so none of it is kept",
			lineList(keyLines))}
	}
	var file struct {
		Output outputAsLoaded `yaml:"output"`
	}
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	// Every other key of the file is one this struct does not have, and the
	// decoder's error says so: what matters is what outputAsLoaded recorded.
	_ = dec.Decode(&file)
	o := file.Output
	switch {
	case !o.found:
		// No block, or a null one: Load decodes none either.
		return config.OutputConfig{}, nil
	case o.node == nil:
		return config.OutputConfig{}, []string{"output: it does not load, so none of it is kept"}
	case o.err == nil:
		kept, refused := o.block.WithoutRefused()
		for _, p := range refused {
			notKept = append(notKept, outputRefusal(p, o.node))
		}
		return kept, notKept
	}
	at := o.node.Line
	if len(keyLines) == 1 {
		at = keyLines[0]
	}
	return outputRecovered(o.node, at)
}

// outputAsLoadDecodes is the output block of raw as config.Load decodes it,
// when Load's decode takes the whole file: Load's own, config.DecodeFile,
// into config.Config, the type Load decodes into, taken before anything
// Load does after the decode. ok is false when the decode refuses any of the
// file, a fraction in a whole-number setting included (backlog B528). An
// empty file decodes as no block.
func outputAsLoadDecodes(raw []byte) (block config.OutputConfig, ok bool) {
	var cfg config.Config
	if err := config.DecodeFile(raw, &cfg); err != nil && !errors.Is(err, io.EOF) {
		return config.OutputConfig{}, false
	}
	return cfg.Output, true
}

// outputNode is the node the decoder hands the file's output field, through
// a top-level merge or an alias as it reads them, and nil for no block or a
// null one: where the lines of a block's own keys are, for the warnings. It
// decodes no value, so it counts no alias the block expands.
func outputNode(raw []byte) *yaml.Node {
	var file struct {
		Output nodeOf `yaml:"output"`
	}
	_ = yaml.Unmarshal(raw, &file)
	return file.Output.node
}

// outputAsLoaded is the output block as Load's decoder decodes it on its
// own: the node the decoder hands it, through an alias, and
// config.OutputConfig decoded from that node by the same decoder, with the
// error of that decode alone, nil for a block the decoder takes. found is
// false for a file with no block, or a null one, which Load decodes as none.
// It is what priorOutput reads of a file the decoder refuses elsewhere.
type outputAsLoaded struct {
	found bool
	node  *yaml.Node
	block config.OutputConfig
	err   error
}

// UnmarshalYAML is yaml.v3's older Unmarshaler, whose unmarshal decodes a
// value with the decoder at hand, Load's settings included, and returns the
// errors of that value alone, a refusal the decoder panics with included. A
// whole number the block writes as a fraction decodes as its whole part, and
// Load's decode refuses it (config.CheckWholeNumbers), so the block is one
// the decoder refuses here too (backlog B528). It never fails the file's
// decode.
func (o *outputAsLoaded) UnmarshalYAML(unmarshal func(any) error) error {
	o.found = true
	var n nodeOf
	_ = unmarshal(&n)
	o.node = n.node
	o.err = unmarshal(&o.block)
	if o.err == nil && o.node != nil {
		o.err = config.CheckWholeNumbers(o.node, &o.block)
	}
	return nil
}

// nodeOf holds the node yaml.v3 decodes into it.
type nodeOf struct{ node *yaml.Node }

// UnmarshalYAML takes the node.
func (n *nodeOf) UnmarshalYAML(v *yaml.Node) error {
	n.node = v
	return nil
}

// outputRecovered is what a rewrite keeps of n, an output block yaml.v3
// does not decode, whose key is on line at. A block whose keys are each
// plain text (plainKey) gives up each setting a key names once, when the
// setting's value decodes on its own and config.OutputConfig.WithoutRefused
// keeps it, and a line for each key it does not: one output does not take,
// one written more than once, a value that does not read or is refused. Any
// other block gives up nothing, and one line that says so: a merge key, an
// alias or a tag among the keys is the decoder's to resolve, and the decoder
// refused the block, so which setting a value is for is not certain.
func outputRecovered(n *yaml.Node, at int) (kept config.OutputConfig, notKept []string) {
	if n.Kind != yaml.MappingNode {
		return config.OutputConfig{}, []string{fmt.Sprintf("output (line %d): it is not a block of output settings, so none of it is kept", at)}
	}
	lines := map[string][]int{}
	for i := 0; i+1 < len(n.Content); i += 2 {
		k := n.Content[i]
		if !plainKey(k) {
			return config.OutputConfig{}, []string{fmt.Sprintf("output (line %d): it does not load, and a key of it is a merge key (<<), an alias, "+
				"tagged or not plain text, so which setting a value is for is not certain: none of it is kept", at)}
		}
		lines[k.Value] = append(lines[k.Value], k.Line)
	}
	said := map[string]bool{}
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, v := n.Content[i], n.Content[i+1]
		setting, known := outputSettingNamed(k.Value)
		switch {
		case !known:
			notKept = append(notKept, fmt.Sprintf("a key of output (line %d): it is not an output setting", k.Line))
			continue
		case len(lines[k.Value]) > 1:
			if !said[k.Value] {
				said[k.Value] = true
				notKept = append(notKept, fmt.Sprintf("%s (lines %s): it is written more than once in one block, so no value of it is kept",
					setting, lineList(lines[k.Value])))
			}
			continue
		}
		// A fraction where a whole number goes decodes as its whole part,
		// and does not read as Load reads it (config.CheckWholeNumbers).
		var one config.OutputConfig
		pair := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map", Content: []*yaml.Node{k, v}}
		if err := pair.Decode(&one); err != nil || config.CheckWholeNumbers(pair, &one) != nil {
			notKept = append(notKept, fmt.Sprintf("%s (line %d): it does not read as that setting", setting, k.Line))
			continue
		}
		one, refused := one.WithoutRefused()
		for _, p := range refused {
			notKept = append(notKept, fmt.Sprintf("%s (line %d): %s", p.Setting, k.Line, p.Why))
		}
		// The one setting the pair holds, into what is kept. Each comes once,
		// so one left at its zero (an explicit "" or null) is its value.
		from, into := reflect.ValueOf(one), reflect.ValueOf(&kept).Elem()
		for f := 0; f < from.NumField(); f++ {
			if from.Type().Field(f).IsExported() && !from.Field(f).IsZero() {
				into.Field(f).Set(from.Field(f))
			}
		}
	}
	return kept, notKept
}

// plainKey reports whether k is a key that names its setting with
// certainty: text with no tag written on it, which yaml.v3 reads as the text
// itself. A merge key (<<) resolves to !!merge, an alias is no scalar, and a
// key that resolves to a number, a boolean, a null or a time is read as one.
func plainKey(k *yaml.Node) bool {
	return k.Kind == yaml.ScalarNode && k.Style&yaml.TaggedStyle == 0 && k.Tag == "!!str"
}

// outputSettingNamed is output.<name> when name is a key of
// config.OutputConfig's own, and false for any other key, which is never
// quoted.
func outputSettingNamed(name string) (string, bool) {
	t := reflect.TypeOf(config.OutputConfig{})
	for f := 0; f < t.NumField(); f++ {
		if tag, _, _ := strings.Cut(t.Field(f).Tag.Get("yaml"), ","); tag != "" && tag == name {
			return "output." + tag, true
		}
	}
	return "", false
}

// outputRefusal is the line for a setting of a block yaml.v3 decodes that
// Validate refuses (config.OutputProblem, whose reason carries no value): the
// setting and the line of the block's own key that writes it, or that it was
// merged when none does.
func outputRefusal(p *config.OutputProblem, block *yaml.Node) string {
	if line := settingKeyLine(block, strings.TrimPrefix(p.Setting, "output.")); line > 0 {
		return fmt.Sprintf("%s (line %d): %s", p.Setting, line, p.Why)
	}
	return fmt.Sprintf("%s (from a merged block): %s", p.Setting, p.Why)
}

// settingKeyLine is the line of the key of block, the output block as the
// decoder handed it, that names name as the decoder reads a key, and 0 when
// none of the block's own keys does. In a block yaml.v3 decodes, one key of
// its own at most names a setting, and its value is the one decoded: a key
// of the block wins over a merged one.
func settingKeyLine(block *yaml.Node, name string) int {
	if block == nil || block.Kind != yaml.MappingNode {
		return 0
	}
	for i := 0; i+1 < len(block.Content); i += 2 {
		var key string
		if block.Content[i].Decode(&key) == nil && key == name {
			return block.Content[i].Line
		}
	}
	return 0
}

// outputKeyLines lists the lines of the keys of the file's top level that
// name output, as the decoder reads a key. Two are a block written twice,
// once encoded (a key written twice as it is, refuseRewrite refuses): the
// decoder takes the first and Load refuses the config, so neither is certain
// to be the block the operator meant.
func outputKeyLines(raw []byte) []int {
	var doc yaml.Node
	if yaml.Unmarshal(raw, &doc) != nil || len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		return nil
	}
	top := doc.Content[0]
	var lines []int
	for i := 0; i+1 < len(top.Content); i += 2 {
		var key string
		if top.Content[i].Decode(&key) == nil && key == "output" {
			lines = append(lines, top.Content[i].Line)
		}
	}
	return lines
}

// lineList is lines as a warning says them: "5", "5 and 9", "5, 9 and 12".
func lineList(lines []int) string {
	s := make([]string, len(lines))
	for i, l := range lines {
		s[i] = strconv.Itoa(l)
	}
	if len(s) < 2 {
		return strings.Join(s, "")
	}
	return strings.Join(s[:len(s)-1], ", ") + " and " + s[len(s)-1]
}

// keptOutputLines lists, for printKept, the output settings a rewrite kept:
// each key, with its value where it is no secret. MPD's password and the
// player's serial are never shown, nor anything the player's binding names
// but its kind.
func keptOutputLines(o config.OutputConfig) [][2]string {
	var lines [][2]string
	if o.MPD != "" {
		lines = append(lines, [2]string{"output.mpd", o.Mode()})
	}
	if o.Endpoint != "" {
		lines = append(lines, [2]string{"output.endpoint", o.Endpoint})
	}
	if o.Conf != "" {
		lines = append(lines, [2]string{"output.conf", o.Conf})
	}
	if o.Password != "" {
		lines = append(lines, [2]string{"output.password", "set (not shown)"})
	}
	if o.LoopbackPort != nil {
		lines = append(lines, [2]string{"output.loopbackPort", strconv.Itoa(*o.LoopbackPort)})
	}
	if !o.Player.IsZero() {
		lines = append(lines, [2]string{"output.player", keptPlayerSummary(o.Player)})
	}
	return lines
}

// keptPlayerSummary says what a kept player block asks for: whether the
// player is enabled, and the binding's kind when it is one this release
// knows.
func keptPlayerSummary(p config.PlayerConfig) string {
	if p.Unread() != nil {
		return "kept as written (it does not read, so the player is off)"
	}
	s := "not enabled"
	if p.Enabled {
		s = "enabled"
	}
	switch b := p.Device.Binding; {
	case b == config.BindingSerial || b == config.BindingUniqueModel || b == config.BindingPort:
		return s + ", bound by " + b
	case p.Device.Configured():
		return s + ", with a binding this release refuses"
	}
	return s + ", no DAC bound"
}

// warnOutputNotKept names, once the rewrite is saved, the output settings it
// could not keep (priorOutput), so none is dropped without a word.
func warnOutputNotKept(w io.Writer, notKept []string) {
	if len(notKept) == 0 {
		return
	}
	fmt.Fprintln(w, "warning: output settings in the config this run replaced do not read, so the rewrite did not keep them:")
	for _, s := range notKept {
		fmt.Fprintf(w, "  %s\n", s)
	}
	fmt.Fprintln(w, "the config did not load with them either. Set them again in bridge.yaml if you want them.")
}

// keptBaseShown is a kept enrich base as printKept shows it: as kept where
// it carries no user information, query or fragment, and "set (not shown)"
// where it carries any, since a mirror's credential can ride in each (a
// password, a token written as the user name, an API key in the query), and
// what the run prints holds no credential (backlog B54, B69).
func keptBaseShown(base string) string {
	u, err := url.Parse(base)
	if err != nil || u.User != nil || strings.ContainsAny(base, "?#") {
		return "set (not shown)"
	}
	return base
}

// warnEnrichNotKept names, once the rewrite is saved, the enrichment
// settings it could not keep (priorEnrich), so none is dropped without a
// word, and says what each kind costs in the config the run wrote: a switch
// is on there, and the default is used in a base's place.
func warnEnrichNotKept(w io.Writer, e priorEnrich) {
	if len(e.notKept) == 0 {
		return
	}
	fmt.Fprintln(w, "warning: enrichment settings in the config this run replaced do not read, or the bridge refuses them, "+
		"so the rewrite did not keep them:")
	for _, s := range e.notKept {
		fmt.Fprintf(w, "  %s\n", s)
	}
	fmt.Fprintln(w, "the config did not load with them either.")
	if e.switchesLost {
		fmt.Fprintln(w, "a switch not kept is on now: set it again in bridge.yaml to turn it off.")
	}
	if e.basesLost {
		fmt.Fprintln(w, "for a base URL not kept, the default is used now: set it again in bridge.yaml, "+
			"as an absolute http(s) URL, to use your mirror.")
	}
}

// warnUpdateNotKept names, once the rewrite is saved, the update check's
// switch it could not keep (priorUpdate), so it is not dropped without a
// word, and says what that costs in the config the run wrote: the check is
// on there.
func warnUpdateNotKept(w io.Writer, u priorUpdate) {
	if len(u.notKept) == 0 {
		return
	}
	fmt.Fprintln(w, "warning: the update check's switch in the config this run replaced does not read, "+
		"so the rewrite did not keep it:")
	for _, s := range u.notKept {
		fmt.Fprintf(w, "  %s\n", s)
	}
	fmt.Fprintln(w, "the config did not load with it either. update checks are on now: "+
		"set update.checkEnabled: false in bridge.yaml to turn them off.")
}

// warnCloudCopyNotKept names, once the rewrite is saved, 1-bit Cloud's switch
// it could not keep (priorCloudCopy), so it is not dropped without a word, and
// says what that costs: with nothing written of it the copying is offered.
func warnCloudCopyNotKept(w io.Writer, c priorCloudCopy) {
	if len(c.notKept) == 0 {
		return
	}
	fmt.Fprintln(w, "warning: the switch of copying to 1-bit Cloud in the config this run replaced does not read, "+
		"so the rewrite did not keep it:")
	for _, s := range c.notKept {
		fmt.Fprintf(w, "  %s\n", s)
	}
	fmt.Fprintln(w, "the config did not load with it either. without it the console offers that copying: "+
		"set cloudCopy.enabled: false in bridge.yaml to turn it off.")
}

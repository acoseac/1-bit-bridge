package config

import "gopkg.in/yaml.v3"

// CloudCopyShut is why a bridge does not offer to copy its music to its owner's library in
// 1-bit Cloud (internal/cloudcopy, backlog B2023), in the words that serve's log has for it:
// each names the setting that decides. The console has a sentence of its own for each.
type CloudCopyShut string

// The reasons, one of which comes with every no of CloudCopyOffered.
const (
	CloudCopyDemo       CloudCopyShut = "this is a demo bridge (demo.enabled)"
	CloudCopyControlled CloudCopyShut = "a control plane runs this bridge (deployment.managedControls)"
	CloudCopyOwned      CloudCopyShut = "a control plane decides this setting (deployment.managedSettings)"
	CloudCopyHosted     CloudCopyShut = "this bridge is a hosted tenant's (directMedia.hostedTenant)"
	CloudCopyDirect     CloudCopyShut = "this bridge hands out direct media (directMedia.enabled)"
	CloudCopyMirror     CloudCopyShut = "its library is a copy of another bridge's (mirror.enabled)"
	CloudCopyReceiver   CloudCopyShut = "this bridge takes music from other bridges (upload.receiver)"
	CloudCopyOff        CloudCopyShut = "it is turned off (cloudCopy.enabled)"
)

// cloudCopyNever are the bridges that do not offer it whatever their file or the variable
// says. One that somebody else runs, that hands out direct media, that is a copy of another
// bridge or that takes music from others can be a library in 1-bit Cloud itself, which would
// be copied into itself; and a demo bridge's visitors are strangers, who would be offered a
// sign-in. Any managed control counts, a name that this release does not know among them: the
// control plane that wrote it is newer, and is there all the same.
var cloudCopyNever = []struct {
	why CloudCopyShut
	is  func(*Config) bool
}{
	{CloudCopyDemo, func(c *Config) bool { return c.Demo.Enabled }},
	{CloudCopyControlled, func(c *Config) bool { return c.Deployment.IsManaged() }},
	{CloudCopyOwned, func(c *Config) bool { return c.Deployment.IsManagedSettingOrImplied("cloudCopyEnabled") }},
	{CloudCopyHosted, func(c *Config) bool { return c.DirectMedia.HostedTenant }},
	{CloudCopyDirect, func(c *Config) bool { return c.DirectMedia.Enabled }},
	{CloudCopyMirror, func(c *Config) bool { return c.Mirror.Enabled }},
	{CloudCopyReceiver, func(c *Config) bool { return c.Upload.Receiver }},
}

// CloudCopyOffered says whether this bridge offers to copy its music to 1-bit Cloud, and, where
// it does not, why. It goes by the settings alone and opens no file. serve asks it once, of the
// settings it starts with, and hands the console what came of it: the job, or the reason there
// is none. The console asks neither this nor the live settings, so that an edit of the file
// while the bridge runs cannot make the page, the menu and the routes disagree.
//
// Its one yes is its last line, and its zero answer is a no.
func (c *Config) CloudCopyOffered() (offered bool, why CloudCopyShut) {
	for _, never := range cloudCopyNever {
		if never.is(c) {
			return false, never.why
		}
	}
	if !c.CloudCopy.Enabled {
		return false, CloudCopyOff
	}
	return true, ""
}

// CloudCopyAsked reports whether somebody turned the copying on, in the file or by the
// variable. Where it does not run all the same, serve's log says why.
func (c *Config) CloudCopyAsked() bool { return c.CloudCopy.Enabled }

// WritesCloudCopyKey reports whether raw, a settings file's bytes, writes the key
// cloudCopy at all, whatever stands under it: a release from before the key refuses
// the file for the key's name, on or off, so the Settings page's advice on going back
// to one goes by this and never by the switch in effect, which a variable can turn
// either way. Settings that do not parse are an error, which a caller that cannot rule
// the key out takes for one written.
func WritesCloudCopyKey(raw []byte) (bool, error) {
	var doc map[string]any
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return false, ValueFreeYAMLError(err)
	}
	_, written := doc["cloudCopy"]
	return written, nil
}

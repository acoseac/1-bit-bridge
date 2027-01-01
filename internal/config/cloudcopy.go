package config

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
	CloudCopyUnasked    CloudCopyShut = "a control plane decides settings of this bridge (deployment.managedSettings), and nobody has turned this on (cloudCopy.enabled)"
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
// it does not, why. It does where nobody said otherwise (backlog B2059), but not on a bridge
// that is one of cloudCopyNever, and on one some of whose settings are a control plane's only
// where somebody wrote an on.
//
// It goes by the settings alone and opens no file. serve asks it once, of the settings it
// starts with, and hands the console what came of it: the job, or the reason there is none.
// The console asks neither this nor the live settings, so that an edit of the file while the
// bridge runs cannot make the page, the menu and the routes disagree.
//
// Its one yes is its last line, and its zero answer is a no.
func (c *Config) CloudCopyOffered() (offered bool, why CloudCopyShut) {
	for _, never := range cloudCopyNever {
		if never.is(c) {
			return false, never.why
		}
	}
	switch on := c.CloudCopy.Enabled; {
	case on == nil && len(c.Deployment.ManagedSettings) > 0:
		return false, CloudCopyUnasked
	case on != nil && !*on:
		return false, CloudCopyOff
	}
	return true, ""
}

// CloudCopyAsked reports whether somebody turned the copying on, in the file or by the
// variable; nobody did where it is on because nothing was written. Where somebody did and it
// does not run all the same, serve's log says why.
func (c *Config) CloudCopyAsked() bool { return c.CloudCopy.Enabled != nil && *c.CloudCopy.Enabled }

// clone is a copy of c that shares no pointer with it.
func (c CloudCopyConfig) clone() CloudCopyConfig {
	if c.Enabled != nil {
		on := *c.Enabled
		c.Enabled = &on
	}
	return c
}

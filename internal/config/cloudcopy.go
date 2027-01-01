package config

import "gopkg.in/yaml.v3"

// CloudCopyManaged reports whether this bridge's control plane decides
// cloudCopy.enabled, named in managedSettings or owned by one of its controls
// (managedControlSettings). Such a bridge is run by somebody else and may itself be
// a library in 1-bit Cloud, so it neither offers the switch nor acts on it, whatever
// the file or a variable says.
func (c *Config) CloudCopyManaged() bool {
	return c.Deployment.IsManagedSettingOrImplied("cloudCopyEnabled")
}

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

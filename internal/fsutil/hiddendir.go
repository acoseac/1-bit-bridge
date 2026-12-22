package fsutil

// HiddenDir reports whether a directory of that name is hidden by its leading
// dot. It hides nothing yet: the rule comes with the change its tests are for.
func HiddenDir(name string) bool { return false }

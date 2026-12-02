//go:build !darwin && !linux

package hostcontrol

// statLocalFilesystem cannot tell on this OS: the filesystem is taken as local.
func statLocalFilesystem(string) (bool, string, error) { return true, "", nil }

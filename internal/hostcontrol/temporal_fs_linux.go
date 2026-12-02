package hostcontrol

import (
	"fmt"
	"syscall"
)

// networkFilesystems are the statfs f_type values of the filesystems whose
// file locking SQLite cannot rely on.
var networkFilesystems = map[int64]string{
	0x6969:     "nfs",
	0x517B:     "smb",
	0xFF534D42: "cifs",
	0x65735546: "fuse",
	0x73757245: "coda",
	0x4F504653: "ocfs2",
	0x01021997: "9p",
	0xFE534D42: "smb2",
}

// statLocalFilesystem reports whether dir's filesystem is a local one.
func statLocalFilesystem(dir string) (bool, string, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return false, "", fmt.Errorf("statfs %s: %w", dir, err)
	}
	if name, network := networkFilesystems[int64(st.Type)]; network {
		return false, name, nil
	}
	return true, "", nil
}

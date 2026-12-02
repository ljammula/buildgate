package hostcontrol

import (
	"fmt"
	"syscall"
)

// mntLocal is MNT_LOCAL in statfs's flags: the filesystem is on a local disk.
const mntLocal = 0x1000

// statLocalFilesystem reports whether dir's filesystem is a local one.
func statLocalFilesystem(dir string) (bool, string, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return false, "", fmt.Errorf("statfs %s: %w", dir, err)
	}
	if st.Flags&mntLocal != 0 {
		return true, "", nil
	}
	var name []byte
	for _, c := range st.Fstypename {
		if c == 0 {
			break
		}
		name = append(name, byte(c))
	}
	return false, string(name), nil
}

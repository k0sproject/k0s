//go:build unix && !linux

// SPDX-FileCopyrightText: 2026 k0s authors
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"fmt"
	"os"
	"syscall"
)

// ensureUnixSocketMode ensures that the unix socket at path has the given
// file mode, reporting whether the mode has been changed. It refuses to
// operate on anything that's not a unix socket owned by uid and doesn't
// follow symbolic links, albeit with a small TOCTOU window between the checks
// and the chmod (production k0s controllers run on Linux, which has a
// race-free implementation).
func ensureUnixSocketMode(path string, uid int, mode os.FileMode) (bool, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return false, err
	}
	if info.Mode().Type() != os.ModeSocket {
		return false, fmt.Errorf("not a unix socket: %s", path)
	}
	if stat, ok := info.Sys().(*syscall.Stat_t); !ok || stat.Uid != uint32(uid) {
		return false, fmt.Errorf("unix socket not owned by UID %d: %s", uid, path)
	}
	if info.Mode().Perm() == mode.Perm() {
		return false, nil
	}
	if err := os.Chmod(path, mode.Perm()); err != nil {
		return false, err
	}
	return true, nil
}

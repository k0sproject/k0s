//go:build linux

// SPDX-FileCopyrightText: 2021 k0s authors
// SPDX-License-Identifier: Apache-2.0

package cleanup

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/sirupsen/logrus"
	"k8s.io/mount-utils"
)

// Test seams: constructing the mounter and removing directories touch the host,
// so tests replace these functions. Because they are package-level overrides,
// tests that change them must run serially and must not use t.Parallel().
var (
	newMounter = func() mount.Interface { return mount.New("") }
	removeAll  = os.RemoveAll
)

// Run removes all kubelet mounts and deletes generated dataDir and runDir
func (d *directories) Run(context.Context) error {
	// unmount any leftover overlays (such as in alpine)
	mounter := newMounter()
	procMounts, err := mounter.List()
	if err != nil {
		return err
	}

<<<<<<< HEAD
	var dataDirMounted bool
||||||| parent of f714bc3 (Unmount leftover mounts under the run dir on reset)
	var dataDirMounted, kubeletRootDirMounted bool

	// The kubelet root dir only needs special handling when it lives outside
	// the data dir. When it's under the data dir (the default location), it
	// gets cleaned up together with the data dir below, so we must let its
	// own mount be unmounted here just like any other mount under the data
	// dir; otherwise the data dir cleanup would choke on the busy mount.
	kubeletRootDirSeparate := !isUnderPath(d.kubeletRootDir, d.dataDir)
=======
	var dataDirMounted, kubeletRootDirMounted, runDirMounted bool

	// The kubelet root dir only needs special handling when it lives outside
	// the data dir. When it's under the data dir (the default location), it
	// gets cleaned up together with the data dir below, so we must let its
	// own mount be unmounted here just like any other mount under the data
	// dir; otherwise the data dir cleanup would choke on the busy mount.
	kubeletRootDirSeparate := !isUnderPath(d.kubeletRootDir, d.dataDir)

	// Same reasoning for the run dir, which lives outside the data dir
	// whenever k0s runs as root (/run/k0s).
	runDirSeparate := !isUnderPath(d.runDir, d.dataDir)
>>>>>>> f714bc3 (Unmount leftover mounts under the run dir on reset)

	// ensure that we don't delete any persistent data volumes that may be
	// mounted by kubernetes by unmount every mount point under DataDir.
	//
	// Unmount in the reverse order it was mounted so we handle recursive
	// bind mounts and over mounts properly. If we for any reason are not
	// able to unmount, fall back to lazy unmount and if that also fails
	// bail out and don't delete anything.
	//
	// Note that if there are any shared bind mounts under k0s data
	// directory, we may end up unmounting stuff outside the k0s DataDir.
	// If someone has set a bind mount to be shared, we assume that is the
	// desired behavior. See MS_SHARED and NOTES:
	//  - https://man7.org/linux/man-pages/man2/mount.2.html
	//  - https://man7.org/linux/man-pages/man2/umount.2.html#NOTES
	for i := len(procMounts) - 1; i >= 0; i-- {
		v := procMounts[i]
		// avoid unmount datadir if its mounted on separate partition
		// k0s didn't mount it so leave it alone
		if v.Path == d.dataDir {
			dataDirMounted = true
			continue
		}
		if v.Path == d.runDir && runDirSeparate {
			runDirMounted = true
			continue
		}
		if isUnderPath(v.Path, d.kubeletRootDir) || isUnderPath(v.Path, d.dataDir) || isUnderPath(v.Path, d.runDir) {
			logrus.Debugf("%v is mounted! attempting to unmount...", v.Path)
			if err = mounter.Unmount(v.Path); err != nil {
				// if we fail to unmount, try lazy unmount so
				// we don't end up deleting stuff that we
				// shouldn't
				logrus.Warningf("lazy unmounting %v", v.Path)
				if err = UnmountLazy(v.Path); err != nil {
					return fmt.Errorf("failed unmount %v", v.Path)
				}
			}
		}
	}

	logrus.Debugf("removing kubelet root dir (%s)", d.kubeletRootDir)
<<<<<<< HEAD
	if err := os.RemoveAll(d.kubeletRootDir); err != nil {
		return fmt.Errorf("failed to delete k0s kubelet root direcotory: %w", err)
||||||| parent of f714bc3 (Unmount leftover mounts under the run dir on reset)
	if err := os.RemoveAll(d.kubeletRootDir); err != nil {
		// if the kubelet root dir is itself a mount point (e.g. mounted on
		// a separate volume), it can't be removed; emptying its contents is
		// enough. Bail out only on other errors.
		if !kubeletRootDirMounted {
			return fmt.Errorf("failed to delete k0s kubelet root directory: %w", err)
		}
		if !errorIsUnlinkat(err, d.kubeletRootDir) {
			return fmt.Errorf("failed to delete contents of mounted kubelet root directory: %w", err)
		}
=======
	if err := removeAll(d.kubeletRootDir); err != nil {
		// if the kubelet root dir is itself a mount point (e.g. mounted on
		// a separate volume), it can't be removed; emptying its contents is
		// enough. Bail out only on other errors.
		if !kubeletRootDirMounted {
			return fmt.Errorf("failed to delete k0s kubelet root directory: %w", err)
		}
		if !errorIsUnlinkat(err, d.kubeletRootDir) {
			return fmt.Errorf("failed to delete contents of mounted kubelet root directory: %w", err)
		}
>>>>>>> f714bc3 (Unmount leftover mounts under the run dir on reset)
	}

	// The run dir is deleted before the data dir on purpose: the data dir
	// holds the bundled binaries (runc, containerd, ...) that a retried
	// reset needs in order to start containerd and clean up any containers
	// still holding mounts under the run dir. Deleting the data dir first
	// would make a failure here unrecoverable without a reboot (#8048).
	logrus.Debugf("deleting k0s generated run-dir (%s)", d.runDir)
	if err := removeAll(d.runDir); err != nil {
		// like the other two directories, the run dir may itself be a
		// mount point; emptying its contents is enough then.
		if !runDirMounted {
			return fmt.Errorf("failed to delete %s: %w", d.runDir, err)
		}
		if !errorIsUnlinkat(err, d.runDir) {
			return fmt.Errorf("failed to delete contents of mounted run-dir: %w", err)
		}
	}

	if dataDirMounted {
		logrus.Debugf("removing the contents of mounted data-dir (%s)", d.dataDir)
	} else {
		logrus.Debugf("removing k0s generated data-dir (%s)", d.dataDir)
	}

	if err := removeAll(d.dataDir); err != nil {
		if !dataDirMounted {
			return fmt.Errorf("failed to delete k0s generated data-dir: %w", err)
		}
		if !errorIsUnlinkat(err, d.dataDir) {
			return fmt.Errorf("failed to delete contents of mounted data-dir: %w", err)
		}
	}

	return nil
}

// test if the path is a directory equal to or under base
func isUnderPath(path, base string) bool {
	rel, err := filepath.Rel(base, path)
	return err == nil && !strings.HasPrefix(rel, "..") && !filepath.IsAbs(rel)
}

// this is for checking if the error returned by os.RemoveAll is due to
// it being a mount point. if it is, we can ignore the error. this way
// we can't rely on os.RemoveAll instead of recursively deleting the
// contents of the directory
func errorIsUnlinkat(err error, dir string) bool {
	if err == nil {
		return false
	}
	var pathErr *os.PathError
	if !errors.As(err, &pathErr) {
		return false
	}
	return pathErr.Path == dir && pathErr.Op == "unlinkat"
}

// SPDX-FileCopyrightText: 2026 k0s authors
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"errors"
	"os"
)

// ensureUnixSocketMode is unsupported on Windows, as is running etcd.
func ensureUnixSocketMode(string, int, os.FileMode) (bool, error) {
	return false, errors.ErrUnsupported
}

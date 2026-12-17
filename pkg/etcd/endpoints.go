// SPDX-FileCopyrightText: 2026 k0s authors
// SPDX-License-Identifier: Apache-2.0

package etcd

import (
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"runtime"

	"github.com/k0sproject/k0s/pkg/apis/k0s/v1beta1"
)

// SocketURL returns the TLS-enabled (unixs) URL for the internal etcd's
// client unix socket at the given absolute file system path.
//
// Note that the etcd client derives the TLS server name from the socket's
// base name, stripping any port suffix, so the base name has to match a SAN
// of the etcd server certificate (see [constant.EtcdSocket]).
func SocketURL(socketPath string) (string, error) {
	if runtime.GOOS == "windows" {
		return "", fmt.Errorf("etcd unix sockets on Windows: %w", errors.ErrUnsupported)
	}
	if !filepath.IsAbs(socketPath) {
		return "", fmt.Errorf("etcd socket path is not absolute: %s", socketPath)
	}
	return (&url.URL{Scheme: "unixs", Path: socketPath}).String(), nil
}

// Endpoints returns the external cluster endpoints, if configured, or the
// internal etcd's client unix socket URL for the given socket path.
func Endpoints(etcdConf *v1beta1.EtcdConfig, socketPath string) ([]string, error) {
	if etcdConf != nil && etcdConf.IsExternalClusterUsed() {
		return etcdConf.ExternalCluster.Endpoints, nil
	}
	socketURL, err := SocketURL(socketPath)
	if err != nil {
		return nil, err
	}
	return []string{socketURL}, nil
}

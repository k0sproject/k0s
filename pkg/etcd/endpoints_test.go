// SPDX-FileCopyrightText: 2026 k0s authors
// SPDX-License-Identifier: Apache-2.0

package etcd

import (
	"errors"
	"runtime"
	"testing"

	"github.com/k0sproject/k0s/pkg/apis/k0s/v1beta1"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSocketURL(t *testing.T) {
	if runtime.GOOS == "windows" {
		_, err := SocketURL(`C:\k0s\run\etcd\localhost:2379`)
		assert.ErrorIs(t, err, errors.ErrUnsupported, "unix sockets should be unsupported on Windows")
		return
	}

	t.Run("uses absolute paths as the URL's path", func(t *testing.T) {
		socketURL, err := SocketURL("/run/k0s/etcd/localhost:2379")
		require.NoError(t, err)
		assert.Equal(t, "unixs:///run/k0s/etcd/localhost:2379", socketURL, "the socket path should become the URL's path")
	})

	t.Run("rejects relative paths", func(t *testing.T) {
		_, err := SocketURL("etcd/localhost:2379")
		assert.ErrorContains(t, err, "not absolute", "relative socket paths should be rejected")
	})
}

func TestEndpoints(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Internal etcd uses unix sockets, which are unsupported on Windows")
	}

	const socketPath = "/run/k0s/etcd/localhost:2379"
	const socketURL = "unixs:///run/k0s/etcd/localhost:2379"

	t.Run("uses the socket URL for internal etcd", func(t *testing.T) {
		endpoints, err := Endpoints(v1beta1.DefaultEtcdConfig(), socketPath)
		require.NoError(t, err)
		assert.Equal(t, []string{socketURL}, endpoints, "internal etcd should be reached via its socket")
	})

	t.Run("uses the socket URL without config", func(t *testing.T) {
		endpoints, err := Endpoints(nil, socketPath)
		require.NoError(t, err)
		assert.Equal(t, []string{socketURL}, endpoints, "a nil config should be treated as internal etcd")
	})

	t.Run("uses the external cluster's endpoints", func(t *testing.T) {
		etcdConf := &v1beta1.EtcdConfig{
			ExternalCluster: &v1beta1.ExternalCluster{
				Endpoints: []string{"https://192.168.10.10:2379", "https://192.168.10.11:2379"},
			},
		}
		endpoints, err := Endpoints(etcdConf, socketPath)
		require.NoError(t, err)
		assert.Equal(t, []string{"https://192.168.10.10:2379", "https://192.168.10.11:2379"}, endpoints,
			"external cluster endpoints should be returned as configured")
	})
}

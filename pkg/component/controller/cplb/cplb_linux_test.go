// SPDX-FileCopyrightText: 2025 k0s authors
// SPDX-License-Identifier: Apache-2.0

package cplb

import (
	"bytes"
	"net"
	"strings"
	"testing"
	"text/template"

	k0sAPI "github.com/k0sproject/k0s/pkg/apis/k0s/v1beta1"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEscapeSingleQuotes(t *testing.T) {
	assert.Equal(t, `It\'s a "nice" \'test\'`, escapeSingleQuotes(`It's a "nice" \'test'`))
}

func TestProxyTarget(t *testing.T) {
	for _, test := range []struct {
		name, address, vip string
		want               []string
	}{
		{"IPv4", "10.0.0.1", "10.0.0.100", []string{"-j", "DNAT", "--to-destination", "10.0.0.1:8134"}},
		{"IPv6", "fd00::1", "fd00::100", []string{"-j", "DNAT", "--to-destination", "[fd00::1]:8134"}},
		{"other family", "10.0.0.1", "fd00::100", []string{"-j", "REDIRECT", "--to-port", "8134"}},
		{"no address", "", "10.0.0.100", []string{"-j", "REDIRECT", "--to-port", "8134"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			k := &Keepalived{Config: &k0sAPI.KeepalivedSpec{UserSpaceProxyPort: 6444}, Address: test.address}
			assert.Equal(t, test.want, k.proxyTarget(net.ParseIP(test.vip), 8134))
		})
	}
}

func TestVirtualServersTemplate(t *testing.T) {
	templ, err := template.New("keepalived-virtualservers").Parse(KeepalivedVirtualServersConfigTemplate)
	require.NoError(t, err)

	var buf bytes.Buffer
	require.NoError(t, templ.Execute(&buf, &keepalivedConfig{
		VirtualServers:        []k0sAPI.VirtualServer{{IPAddress: "10.0.0.100", PersistenceTimeoutSeconds: 360}},
		RealServers:           []string{"10.0.0.1"},
		APIServerPort:         6443,
		KonnectivityAgentPort: 8132,
		K0sAPIPort:            9443,
	}))
	config := strings.Join(strings.Fields(buf.String()), " ")

	assert.Contains(t, config, "virtual_server 10.0.0.100 6443 { delay_loop 0 lb_algo lb_kind persistence_timeout 360 protocol TCP real_server 10.0.0.1 6443 {")
	assert.Contains(t, config, "virtual_server 10.0.0.100 8132 { delay_loop 0 lb_algo lb_kind protocol TCP real_server 10.0.0.1 8132 {")
	assert.Contains(t, config, "virtual_server 10.0.0.100 9443 { delay_loop 0 lb_algo lb_kind persistence_timeout 360 protocol TCP real_server 10.0.0.1 9443 {")
}

func TestProxyBindPorts(t *testing.T) {
	for _, test := range []struct {
		name, konnectivityEnv, apiEnv, wantErr string
		proxyPort                              int
		wantKonnectivity, wantAPI              int
	}{
		{name: "defaults", proxyPort: 6444, wantKonnectivity: 8134, wantAPI: 9444},
		{name: "overrides", konnectivityEnv: "7000", apiEnv: "7001", proxyPort: 6444, wantKonnectivity: 7000, wantAPI: 7001},
		{name: "not a number", konnectivityEnv: "abc", proxyPort: 6444, wantErr: "invalid K0S_CPLB_KONNECTIVITY_PROXY_PORT"},
		{name: "zero", apiEnv: "0", proxyPort: 6444, wantErr: "invalid K0S_CPLB_K0S_API_PROXY_PORT"},
		{name: "out of range", apiEnv: "70000", proxyPort: 6444, wantErr: "invalid K0S_CPLB_K0S_API_PROXY_PORT"},
		{name: "same as each other", konnectivityEnv: "7000", apiEnv: "7000", proxyPort: 6444, wantErr: "must be distinct"},
		{name: "konnectivity same as proxy", proxyPort: 8134, wantErr: "must be distinct"},
		{name: "k0s API same as proxy", proxyPort: 9444, wantErr: "must be distinct"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv("K0S_CPLB_KONNECTIVITY_PROXY_PORT", test.konnectivityEnv)
			t.Setenv("K0S_CPLB_K0S_API_PROXY_PORT", test.apiEnv)
			gotKonnectivity, gotAPI, err := proxyBindPorts(test.proxyPort)
			if test.wantErr != "" {
				assert.ErrorContains(t, err, test.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, test.wantKonnectivity, gotKonnectivity)
			assert.Equal(t, test.wantAPI, gotAPI)
		})
	}
}

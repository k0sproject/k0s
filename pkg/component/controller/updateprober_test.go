// SPDX-FileCopyrightText: 2026 k0s authors
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/k0sproject/k0s/internal/testutil"
	k0sclientset "github.com/k0sproject/k0s/pkg/client/clientset"
	"github.com/k0sproject/k0s/pkg/component/controller/leaderelector"
	"github.com/k0sproject/k0s/pkg/leaderelection"
)

// failingK0sClientFactory counts the calls to GetK0sClient and fails each of them.
type failingK0sClientFactory struct {
	*testutil.FakeClientFactory
	calls int
}

func (f *failingK0sClientFactory) GetK0sClient() (k0sclientset.Interface, error) {
	f.calls++
	return nil, errors.New("no k0s client")
}

// following is a leader elector that never leads.
type following struct{}

func (following) IsLeader() bool                  { return false }
func (following) AddAcquiredLeaseCallback(func()) {}
func (following) AddLostLeaseCallback(func())     {}
func (following) CurrentStatus() (leaderelection.Status, <-chan struct{}) {
	return leaderelection.StatusPending, nil
}

func TestUpdateProberCheckUpdatesSkipsWhenNotLeader(t *testing.T) {
	factory := &failingK0sClientFactory{FakeClientFactory: testutil.NewFakeClientFactory()}
	prober := NewUpdateProber(factory, following{}, nil)

	prober.checkUpdates(t.Context())

	assert.Zero(t, factory.calls, "a controller that is not the leader must not check for updates")
}

func TestUpdateProberCheckUpdatesStopsWithoutClient(t *testing.T) {
	factory := &failingK0sClientFactory{FakeClientFactory: testutil.NewFakeClientFactory()}
	prober := NewUpdateProber(factory, leaderelector.Off(), nil)

	assert.NotPanics(t, func() { prober.checkUpdates(t.Context()) })
	assert.Equal(t, 1, factory.calls)
}

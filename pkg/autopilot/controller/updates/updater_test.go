//go:build unix

// SPDX-FileCopyrightText: 2026 k0s authors
// SPDX-License-Identifier: Apache-2.0

package updates

import (
	"net/http"
	"net/http/httptest"
	"testing"

	apv1beta2 "github.com/k0sproject/k0s/pkg/apis/autopilot/v1beta2"
	apconst "github.com/k0sproject/k0s/pkg/autopilot/constant"
	appc "github.com/k0sproject/k0s/pkg/autopilot/controller/plans/core"
	uc "github.com/k0sproject/k0s/pkg/autopilot/updater"
	"github.com/k0sproject/k0s/pkg/client/clientset/scheme"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	kubefake "k8s.io/client-go/kubernetes/fake"
	crcli "sigs.k8s.io/controller-runtime/pkg/client"
	crfake "sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestUpdaters_ExistingPlan(t *testing.T) {
	const currentVersion, nextVersion = "v1.2.3+k0s.0", "v1.2.4+k0s.0"

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("version: " + nextVersion + "\n"))
	}))
	t.Cleanup(server.Close)

	updaters := map[string]func(*testing.T, crcli.Client){
		"cron": func(t *testing.T, client crcli.Client) {
			updateClient, err := uc.NewClient(server.URL, "")
			require.NoError(t, err)
			u := newCronUpdater(t.Context(), apv1beta2.UpdateConfig{}, client, "cluster-id", updateClient)
			u.(*cronUpdater).checkUpdates()
		},
		"periodic": func(t *testing.T, client crcli.Client) {
			collector := &ClusterInfoCollector{client: kubefake.NewClientset(
				&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: metav1.NamespaceSystem}},
			)}
			updateConfig := apv1beta2.UpdateConfig{Spec: apv1beta2.UpdateSpec{
				Channel:      "latest",
				UpdateServer: server.URL,
				UpgradeStrategy: apv1beta2.UpgradeStrategy{
					Type:     apv1beta2.UpdateStrategyTypePeriodic,
					Periodic: apv1beta2.PeriodicUpgradeStrategy{StartTime: "00:00", Length: "24h"},
				},
			}}
			newPeriodicUpdater(t.Context(), updateConfig, client, nil, collector, currentVersion).checkForUpdate()
		},
	}

	k0sUpdate := func(version string) apv1beta2.PlanCommand {
		return apv1beta2.PlanCommand{K0sUpdate: &apv1beta2.PlanCommandK0sUpdate{Version: version}}
	}
	airgapUpdate := func(version string) apv1beta2.PlanCommand {
		return apv1beta2.PlanCommand{AirgapUpdate: &apv1beta2.PlanCommandAirgapUpdate{Version: version}}
	}

	tests := []struct {
		name     string
		state    apv1beta2.PlanStateType // no existing plan if empty
		command  apv1beta2.PlanCommand
		replaced bool
	}{
		{"none", "", apv1beta2.PlanCommand{}, true},
		{"completed", appc.PlanCompleted, k0sUpdate(currentVersion), true},
		{"completed_same_version", appc.PlanCompleted, k0sUpdate(nextVersion), false},
		{"completed_same_airgap_version", appc.PlanCompleted, airgapUpdate(nextVersion), false},
		{"in_progress", appc.PlanSchedulableWait, k0sUpdate(currentVersion), false},
	}

	for updaterName, checkForUpdates := range updaters {
		for _, test := range tests {
			t.Run(updaterName+"/"+test.name, func(t *testing.T) {
				testScheme := runtime.NewScheme()
				require.NoError(t, scheme.AddToScheme(testScheme))
				require.NoError(t, corev1.AddToScheme(testScheme))

				builder := crfake.NewClientBuilder().WithScheme(testScheme).WithStatusSubresource(&apv1beta2.Plan{})
				if test.state != "" {
					builder.WithObjects(&apv1beta2.Plan{
						ObjectMeta: metav1.ObjectMeta{Name: apconst.AutopilotName, UID: "existing"},
						Spec:       apv1beta2.PlanSpec{ID: "existing", Commands: []apv1beta2.PlanCommand{test.command}},
						Status:     apv1beta2.PlanStatus{State: test.state},
					})
				}
				client := builder.Build()

				checkForUpdates(t, client)

				var plan apv1beta2.Plan
				require.NoError(t, client.Get(t.Context(), crcli.ObjectKey{Name: apconst.AutopilotName}, &plan))
				if !test.replaced {
					assert.Equal(t, "existing", plan.Spec.ID)
					assert.Equal(t, test.state, plan.Status.State)
					return
				}

				assert.NotEqual(t, "existing", string(plan.UID), "Plan object should have been replaced")
				assert.Empty(t, plan.Status.State, "Only plans without a state get picked up")
				if assert.Len(t, plan.Spec.Commands, 1) && assert.NotNil(t, plan.Spec.Commands[0].K0sUpdate) {
					assert.Equal(t, nextVersion, plan.Spec.Commands[0].K0sUpdate.Version)
				}
			})
		}
	}
}

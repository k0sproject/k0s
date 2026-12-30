// SPDX-FileCopyrightText: 2021 k0s authors
// SPDX-License-Identifier: Apache-2.0

package k0supdate

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/k0sproject/k0s/internal/testutil"
	apv1beta2 "github.com/k0sproject/k0s/pkg/apis/autopilot/v1beta2"
	apdel "github.com/k0sproject/k0s/pkg/autopilot/controller/delegate"
	appc "github.com/k0sproject/k0s/pkg/autopilot/controller/plans/core"
	apsigcomm "github.com/k0sproject/k0s/pkg/autopilot/controller/signal/common"
	apsigv2 "github.com/k0sproject/k0s/pkg/autopilot/signaling/v2"
	apscheme "github.com/k0sproject/k0s/pkg/client/clientset/scheme"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	apimruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	"github.com/sirupsen/logrus"
	crcli "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/stretchr/testify/assert"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

// TestSchedulable tests the reconcile function of the `scheduleable` controller.
// This ensures that the proper signaling data is sent to control nodes, and that reconciliation
// ends when proper conditions are met.
func TestSchedulable(t *testing.T) {
	var tests = []struct {
		name                          string
		objects                       []crcli.Object
		command                       apv1beta2.PlanCommand
		status                        apv1beta2.PlanCommandStatus
		expectedNextState             apv1beta2.PlanStateType
		expectedRetry                 bool
		expectedPlanStatusControllers []apv1beta2.PlanCommandTargetStatus
		expectedPlanStatusWorkers     []apv1beta2.PlanCommandTargetStatus
		conflictUpdate                bool
	}{
		// Ensures that if a controller is completed, no additional execution will occur.
		{
			"ControllerCompletedNoExecute",
			[]crcli.Object{
				&apv1beta2.ControlNode{
					TypeMeta: metav1.TypeMeta{
						Kind:       "ControlNode",
						APIVersion: "autopilot.k0sproject.io/v1beta2",
					},
					ObjectMeta: metav1.ObjectMeta{
						Name:   "controller0",
						Labels: map[string]string{corev1.LabelOSStable: "theOS", corev1.LabelArchStable: "theArch"},
					},
				},
			},
			apv1beta2.PlanCommand{
				K0sUpdate: &apv1beta2.PlanCommandK0sUpdate{
					Version: "v99.99.99",
					Platforms: apv1beta2.PlanPlatformResourceURLMap{
						"theOS-theArch": {
							URL:    "https://k0s.example.com/downloads/k0s-v99.99.99-theOS-theArch",
							Sha256: "1234567890abcdef1234567890abcdef1234567890abcdef1234567890abcdef",
						},
					},
					Targets: apv1beta2.PlanCommandTargets{
						Controllers: apv1beta2.PlanCommandTarget{
							Discovery: apv1beta2.PlanCommandTargetDiscovery{
								Static: &apv1beta2.PlanCommandTargetDiscoveryStatic{
									Nodes: []string{"controller0"},
								},
							},
						},
					},
				},
			},
			apv1beta2.PlanCommandStatus{
				State: appc.PlanSchedulable,
				K0sUpdate: &apv1beta2.PlanCommandK0sUpdateStatus{
					Controllers: []apv1beta2.PlanCommandTargetStatus{
						apv1beta2.NewPlanCommandTargetStatus("controller0", appc.SignalCompleted),
					},
				},
			},
			appc.PlanCompleted,
			false,
			[]apv1beta2.PlanCommandTargetStatus{
				apv1beta2.NewPlanCommandTargetStatus("controller0", appc.SignalCompleted),
			},
			nil,
			false,
		},

		// Ensures that a signal node can be sent a signal, and individually transition
		// to 'SignalingSent'.
		{
			"HappyMoveToSchedulableWait",
			[]crcli.Object{
				&apv1beta2.ControlNode{
					TypeMeta: metav1.TypeMeta{
						Kind:       "ControlNode",
						APIVersion: "autopilot.k0sproject.io/v1beta2",
					},
					ObjectMeta: metav1.ObjectMeta{
						Name:   "controller0",
						Labels: map[string]string{corev1.LabelOSStable: "theOS", corev1.LabelArchStable: "theArch"},
					},
				},
			},
			apv1beta2.PlanCommand{
				K0sUpdate: &apv1beta2.PlanCommandK0sUpdate{
					Version: "v99.99.99",
					Platforms: apv1beta2.PlanPlatformResourceURLMap{
						"theOS-theArch": {
							URL:    "https://k0s.example.com/downloads/k0s-v99.99.99-theOS-theArch",
							Sha256: "1234567890abcdef1234567890abcdef1234567890abcdef1234567890abcdef",
						},
					},
					Targets: apv1beta2.PlanCommandTargets{
						Controllers: apv1beta2.PlanCommandTarget{
							Discovery: apv1beta2.PlanCommandTargetDiscovery{
								Static: &apv1beta2.PlanCommandTargetDiscoveryStatic{
									Nodes: []string{"controller0"},
								},
							},
						},
					},
				},
			},
			apv1beta2.PlanCommandStatus{
				ID:    123,
				State: appc.PlanSchedulable,
				K0sUpdate: &apv1beta2.PlanCommandK0sUpdateStatus{
					Controllers: []apv1beta2.PlanCommandTargetStatus{
						apv1beta2.NewPlanCommandTargetStatus("controller0", appc.SignalPending),
					},
				},
			},
			appc.PlanSchedulableWait,
			false,
			[]apv1beta2.PlanCommandTargetStatus{
				apv1beta2.NewPlanCommandTargetStatus("controller0", appc.SignalSent),
			},
			nil,
			false,
		},

		// Ensures conflicts on update request a retry and preserve status.
		{
			"ConflictRequeues",
			[]crcli.Object{
				&apv1beta2.ControlNode{
					TypeMeta: metav1.TypeMeta{
						Kind:       "ControlNode",
						APIVersion: "autopilot.k0sproject.io/v1beta2",
					},
					ObjectMeta: metav1.ObjectMeta{
						Name:   "controller0",
						Labels: map[string]string{corev1.LabelOSStable: "theOS", corev1.LabelArchStable: "theArch"},
					},
				},
			},
			apv1beta2.PlanCommand{
				K0sUpdate: &apv1beta2.PlanCommandK0sUpdate{
					Version: "v99.99.99",
					Platforms: apv1beta2.PlanPlatformResourceURLMap{
						"theOS-theArch": {
							URL:    "https://k0s.example.com/downloads/k0s-v99.99.99-theOS-theArch",
							Sha256: "1234567890abcdef1234567890abcdef1234567890abcdef1234567890abcdef",
						},
					},
					Targets: apv1beta2.PlanCommandTargets{
						Controllers: apv1beta2.PlanCommandTarget{
							Discovery: apv1beta2.PlanCommandTargetDiscovery{
								Static: &apv1beta2.PlanCommandTargetDiscoveryStatic{
									Nodes: []string{"controller0"},
								},
							},
						},
					},
				},
			},
			apv1beta2.PlanCommandStatus{
				ID:    123,
				State: appc.PlanSchedulable,
				K0sUpdate: &apv1beta2.PlanCommandK0sUpdateStatus{
					Controllers: []apv1beta2.PlanCommandTargetStatus{
						apv1beta2.NewPlanCommandTargetStatus("controller0", appc.SignalPending),
					},
				},
			},
			appc.PlanSchedulable,
			true,
			[]apv1beta2.PlanCommandTargetStatus{
				apv1beta2.NewPlanCommandTargetStatus("controller0", appc.SignalPending),
			},
			nil,
			true,
		},
	}

	scheme := apimruntime.NewScheme()
	assert.NoError(t, apscheme.AddToScheme(scheme))

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			builder := fake.NewClientBuilder().WithObjects(test.objects...).WithScheme(scheme)
			if test.conflictUpdate {
				var conflictOnce atomic.Bool
				builder.WithInterceptorFuncs(interceptor.Funcs{
					Update: func(ctx context.Context, client crcli.WithWatch, obj crcli.Object, opts ...crcli.UpdateOption) error {
						if !conflictOnce.Swap(true) {
							return apierrors.NewConflict(schema.GroupResource{
								Group:    "autopilot.k0sproject.io",
								Resource: "controlnodes",
							}, obj.GetName(), errors.New("injected conflict"))
						}
						return client.Update(ctx, obj, opts...)
					},
				})
				t.Cleanup(func() { assert.True(t, conflictOnce.Load(), "Conflict hasn't been injected.") })
			}
			client := builder.Build()

			provider := NewK0sUpdatePlanCommandProvider(
				logrus.NewEntry(logrus.StandardLogger()),
				client,
				client,
				map[string]apdel.ControllerDelegate{
					"controller": apdel.ControlNodeControllerDelegate(),
					"worker":     apdel.NodeControllerDelegate(),
				},
				testutil.NewFakeClientFactory(),
				[]string{},
			)

			ctx := t.Context()
			nextState, retry, err := provider.Schedulable(ctx, "id123", test.command, &test.status)

			assert.Equal(t, test.expectedNextState, nextState)
			assert.Equal(t, test.expectedRetry, retry)
			assert.NoError(t, err)

			assert.True(t, cmp.Equal(test.expectedPlanStatusControllers, test.status.K0sUpdate.Controllers, cmpopts.IgnoreFields(apv1beta2.PlanCommandTargetStatus{}, "LastUpdatedTimestamp")))
			assert.True(t, cmp.Equal(test.expectedPlanStatusWorkers, test.status.K0sUpdate.Workers, cmpopts.IgnoreFields(apv1beta2.PlanCommandTargetStatus{}, "LastUpdatedTimestamp")))

		})
	}
}

func TestSchedulableRecoversAlreadySignaledNode(t *testing.T) {
	scheme := apimruntime.NewScheme()
	assert.NoError(t, apscheme.AddToScheme(scheme))
	assert.NoError(t, corev1.AddToScheme(scheme))

	cmdID := 123
	existingSignal := apsigv2.SignalData{
		PlanID:  "id123",
		Created: "2026-01-01T00:00:00Z",
		Command: apsigv2.Command{
			ID: &cmdID,
			K0sUpdate: &apsigv2.CommandK0sUpdate{
				URL:     "https://k0s.example.com/downloads/k0s-v99.99.99-theOS-theArch",
				Version: "v99.99.99",
				Sha256:  "1234567890abcdef1234567890abcdef1234567890abcdef1234567890abcdef",
			},
		},
		Status: &apsigv2.Status{
			Status:    apsigcomm.Downloading,
			Timestamp: "2026-01-01T00:00:01Z",
		},
	}
	existingAnnotations := map[string]string{}
	assert.NoError(t, existingSignal.Marshal(existingAnnotations))

	t.Run("ControllerAlreadySignaled", func(t *testing.T) {
		ctrl0 := &apv1beta2.ControlNode{
			TypeMeta: metav1.TypeMeta{Kind: "ControlNode", APIVersion: "autopilot.k0sproject.io/v1beta2"},
			ObjectMeta: metav1.ObjectMeta{
				Name:        "controller0",
				Labels:      map[string]string{corev1.LabelOSStable: "theOS", corev1.LabelArchStable: "theArch"},
				Annotations: existingAnnotations,
			},
		}
		ctrl1 := &apv1beta2.ControlNode{
			TypeMeta: metav1.TypeMeta{Kind: "ControlNode", APIVersion: "autopilot.k0sproject.io/v1beta2"},
			ObjectMeta: metav1.ObjectMeta{
				Name:   "controller1",
				Labels: map[string]string{corev1.LabelOSStable: "theOS", corev1.LabelArchStable: "theArch"},
			},
		}

		client := fake.NewClientBuilder().WithObjects(ctrl0, ctrl1).WithScheme(scheme).Build()
		provider := NewK0sUpdatePlanCommandProvider(
			logrus.NewEntry(logrus.StandardLogger()),
			client,
			client,
			map[string]apdel.ControllerDelegate{
				"controller": apdel.ControlNodeControllerDelegate(),
				"worker":     apdel.NodeControllerDelegate(),
			},
			testutil.NewFakeClientFactory(),
			[]string{},
		)

		cmd := apv1beta2.PlanCommand{
			K0sUpdate: &apv1beta2.PlanCommandK0sUpdate{
				Version: "v99.99.99",
				Platforms: apv1beta2.PlanPlatformResourceURLMap{
					"theOS-theArch": {
						URL:    "https://k0s.example.com/downloads/k0s-v99.99.99-theOS-theArch",
						Sha256: "1234567890abcdef1234567890abcdef1234567890abcdef1234567890abcdef",
					},
				},
			},
		}
		status := apv1beta2.PlanCommandStatus{
			ID:    cmdID,
			State: appc.PlanSchedulable,
			K0sUpdate: &apv1beta2.PlanCommandK0sUpdateStatus{
				Controllers: []apv1beta2.PlanCommandTargetStatus{
					apv1beta2.NewPlanCommandTargetStatus("controller0", appc.SignalPending),
					apv1beta2.NewPlanCommandTargetStatus("controller1", appc.SignalPending),
				},
			},
		}

		nextState, retry, err := provider.Schedulable(t.Context(), "id123", cmd, &status)
		assert.NoError(t, err)
		assert.False(t, retry)
		assert.Equal(t, appc.PlanSchedulableWait, nextState)
		assert.Equal(t, appc.SignalSent, status.K0sUpdate.Controllers[0].State)
		assert.Equal(t, appc.SignalPending, status.K0sUpdate.Controllers[1].State)

		var gotCtrl0, gotCtrl1 apv1beta2.ControlNode
		assert.NoError(t, client.Get(t.Context(), crcli.ObjectKey{Name: "controller0"}, &gotCtrl0))
		assert.NoError(t, client.Get(t.Context(), crcli.ObjectKey{Name: "controller1"}, &gotCtrl1))
		assert.False(t, apsigv2.IsSignalingPresent(gotCtrl1.GetAnnotations()), "controller1 must not be signaled")
		var gotSignal apsigv2.SignalData
		assert.NoError(t, gotSignal.Unmarshal(gotCtrl0.GetAnnotations()))
		if assert.NotNil(t, gotSignal.Status, "controller0 status must not be overwritten") {
			assert.Equal(t, apsigcomm.Downloading, gotSignal.Status.Status)
		}
	})

	t.Run("WorkerAlreadySignaled", func(t *testing.T) {
		worker0 := &corev1.Node{
			TypeMeta: metav1.TypeMeta{Kind: "Node", APIVersion: "v1"},
			ObjectMeta: metav1.ObjectMeta{
				Name:        "worker0",
				Labels:      map[string]string{corev1.LabelOSStable: "theOS", corev1.LabelArchStable: "theArch"},
				Annotations: existingAnnotations,
			},
			Status: corev1.NodeStatus{
				Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}},
			},
		}
		worker1 := &corev1.Node{
			TypeMeta: metav1.TypeMeta{Kind: "Node", APIVersion: "v1"},
			ObjectMeta: metav1.ObjectMeta{
				Name:   "worker1",
				Labels: map[string]string{corev1.LabelOSStable: "theOS", corev1.LabelArchStable: "theArch"},
			},
			Status: corev1.NodeStatus{
				Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}},
			},
		}

		client := fake.NewClientBuilder().WithObjects(worker0, worker1).WithScheme(scheme).Build()
		provider := NewK0sUpdatePlanCommandProvider(
			logrus.NewEntry(logrus.StandardLogger()),
			client,
			client,
			map[string]apdel.ControllerDelegate{
				"controller": apdel.ControlNodeControllerDelegate(),
				"worker":     apdel.NodeControllerDelegate(),
			},
			testutil.NewFakeClientFactory(),
			[]string{},
		)

		cmd := apv1beta2.PlanCommand{
			K0sUpdate: &apv1beta2.PlanCommandK0sUpdate{
				Version: "v99.99.99",
				Platforms: apv1beta2.PlanPlatformResourceURLMap{
					"theOS-theArch": {
						URL:    "https://k0s.example.com/downloads/k0s-v99.99.99-theOS-theArch",
						Sha256: "1234567890abcdef1234567890abcdef1234567890abcdef1234567890abcdef",
					},
				},
			},
		}
		status := apv1beta2.PlanCommandStatus{
			ID:    cmdID,
			State: appc.PlanSchedulable,
			K0sUpdate: &apv1beta2.PlanCommandK0sUpdateStatus{
				Workers: []apv1beta2.PlanCommandTargetStatus{
					apv1beta2.NewPlanCommandTargetStatus("worker0", appc.SignalPending),
					apv1beta2.NewPlanCommandTargetStatus("worker1", appc.SignalPending),
				},
			},
		}

		nextState, retry, err := provider.Schedulable(t.Context(), "id123", cmd, &status)
		assert.NoError(t, err)
		assert.False(t, retry)
		assert.Equal(t, appc.PlanSchedulableWait, nextState)
		assert.Equal(t, appc.SignalSent, status.K0sUpdate.Workers[0].State)
		assert.Equal(t, appc.SignalPending, status.K0sUpdate.Workers[1].State)

		var gotWorker0, gotWorker1 corev1.Node
		assert.NoError(t, client.Get(t.Context(), crcli.ObjectKey{Name: "worker0"}, &gotWorker0))
		assert.NoError(t, client.Get(t.Context(), crcli.ObjectKey{Name: "worker1"}, &gotWorker1))
		assert.False(t, apsigv2.IsSignalingPresent(gotWorker1.GetAnnotations()), "worker1 must not be signaled")
		var gotSignal apsigv2.SignalData
		assert.NoError(t, gotSignal.Unmarshal(gotWorker0.GetAnnotations()))
		if assert.NotNil(t, gotSignal.Status, "worker0 status must not be overwritten") {
			assert.Equal(t, apsigcomm.Downloading, gotSignal.Status.Status)
		}
	})

	t.Run("TransientGetErrorRetriesWithoutSignaling", func(t *testing.T) {
		ctrl0 := &apv1beta2.ControlNode{
			TypeMeta: metav1.TypeMeta{Kind: "ControlNode", APIVersion: "autopilot.k0sproject.io/v1beta2"},
			ObjectMeta: metav1.ObjectMeta{
				Name:        "controller0",
				Labels:      map[string]string{corev1.LabelOSStable: "theOS", corev1.LabelArchStable: "theArch"},
				Annotations: existingAnnotations,
			},
		}
		ctrl1 := &apv1beta2.ControlNode{
			TypeMeta: metav1.TypeMeta{Kind: "ControlNode", APIVersion: "autopilot.k0sproject.io/v1beta2"},
			ObjectMeta: metav1.ObjectMeta{
				Name:   "controller1",
				Labels: map[string]string{corev1.LabelOSStable: "theOS", corev1.LabelArchStable: "theArch"},
			},
		}

		var failGet atomic.Bool
		failGet.Store(true)
		client := fake.NewClientBuilder().
			WithObjects(ctrl0, ctrl1).
			WithScheme(scheme).
			WithInterceptorFuncs(interceptor.Funcs{
				Get: func(ctx context.Context, c crcli.WithWatch, key crcli.ObjectKey, obj crcli.Object, opts ...crcli.GetOption) error {
					if failGet.Load() && key.Name == "controller0" {
						return errors.New("transient apiserver error")
					}
					return c.Get(ctx, key, obj, opts...)
				},
			}).
			Build()

		provider := NewK0sUpdatePlanCommandProvider(
			logrus.NewEntry(logrus.StandardLogger()),
			client,
			client,
			map[string]apdel.ControllerDelegate{
				"controller": apdel.ControlNodeControllerDelegate(),
				"worker":     apdel.NodeControllerDelegate(),
			},
			testutil.NewFakeClientFactory(),
			[]string{},
		)

		cmd := apv1beta2.PlanCommand{
			K0sUpdate: &apv1beta2.PlanCommandK0sUpdate{
				Version: "v99.99.99",
				Platforms: apv1beta2.PlanPlatformResourceURLMap{
					"theOS-theArch": {
						URL:    "https://k0s.example.com/downloads/k0s-v99.99.99-theOS-theArch",
						Sha256: "1234567890abcdef1234567890abcdef1234567890abcdef1234567890abcdef",
					},
				},
			},
		}
		status := apv1beta2.PlanCommandStatus{
			ID:    cmdID,
			State: appc.PlanSchedulable,
			K0sUpdate: &apv1beta2.PlanCommandK0sUpdateStatus{
				Controllers: []apv1beta2.PlanCommandTargetStatus{
					apv1beta2.NewPlanCommandTargetStatus("controller0", appc.SignalPending),
					apv1beta2.NewPlanCommandTargetStatus("controller1", appc.SignalPending),
				},
			},
		}

		nextState, retry, err := provider.Schedulable(t.Context(), "id123", cmd, &status)
		assert.NoError(t, err)
		assert.True(t, retry)
		assert.Equal(t, appc.PlanSchedulable, nextState)
		assert.Equal(t, appc.SignalPending, status.K0sUpdate.Controllers[0].State)
		assert.Equal(t, appc.SignalPending, status.K0sUpdate.Controllers[1].State)

		failGet.Store(false)
		var gotCtrl1 apv1beta2.ControlNode
		assert.NoError(t, client.Get(t.Context(), crcli.ObjectKey{Name: "controller1"}, &gotCtrl1))
		assert.False(t, apsigv2.IsSignalingPresent(gotCtrl1.GetAnnotations()), "controller1 must not be signaled on transient Get error")
	})

	t.Run("StaleCacheReadsFromAPIReader", func(t *testing.T) {
		staleCtrl0 := &apv1beta2.ControlNode{
			TypeMeta: metav1.TypeMeta{Kind: "ControlNode", APIVersion: "autopilot.k0sproject.io/v1beta2"},
			ObjectMeta: metav1.ObjectMeta{
				Name:   "controller0",
				Labels: map[string]string{corev1.LabelOSStable: "theOS", corev1.LabelArchStable: "theArch"},
			},
		}
		liveCtrl0 := staleCtrl0.DeepCopy()
		liveCtrl0.Annotations = existingAnnotations

		ctrl1 := &apv1beta2.ControlNode{
			TypeMeta: metav1.TypeMeta{Kind: "ControlNode", APIVersion: "autopilot.k0sproject.io/v1beta2"},
			ObjectMeta: metav1.ObjectMeta{
				Name:   "controller1",
				Labels: map[string]string{corev1.LabelOSStable: "theOS", corev1.LabelArchStable: "theArch"},
			},
		}

		cachedClient := fake.NewClientBuilder().WithObjects(staleCtrl0, ctrl1).WithScheme(scheme).Build()
		apiReader := fake.NewClientBuilder().WithObjects(liveCtrl0, ctrl1.DeepCopy()).WithScheme(scheme).Build()

		provider := NewK0sUpdatePlanCommandProvider(
			logrus.NewEntry(logrus.StandardLogger()),
			cachedClient,
			apiReader,
			map[string]apdel.ControllerDelegate{
				"controller": apdel.ControlNodeControllerDelegate(),
				"worker":     apdel.NodeControllerDelegate(),
			},
			testutil.NewFakeClientFactory(),
			[]string{},
		)

		cmd := apv1beta2.PlanCommand{
			K0sUpdate: &apv1beta2.PlanCommandK0sUpdate{
				Version: "v99.99.99",
				Platforms: apv1beta2.PlanPlatformResourceURLMap{
					"theOS-theArch": {
						URL:    "https://k0s.example.com/downloads/k0s-v99.99.99-theOS-theArch",
						Sha256: "1234567890abcdef1234567890abcdef1234567890abcdef1234567890abcdef",
					},
				},
			},
		}
		status := apv1beta2.PlanCommandStatus{
			ID:    cmdID,
			State: appc.PlanSchedulable,
			K0sUpdate: &apv1beta2.PlanCommandK0sUpdateStatus{
				Controllers: []apv1beta2.PlanCommandTargetStatus{
					apv1beta2.NewPlanCommandTargetStatus("controller0", appc.SignalPending),
					apv1beta2.NewPlanCommandTargetStatus("controller1", appc.SignalPending),
				},
			},
		}

		nextState, retry, err := provider.Schedulable(t.Context(), "id123", cmd, &status)
		assert.NoError(t, err)
		assert.False(t, retry)
		assert.Equal(t, appc.PlanSchedulableWait, nextState)
		assert.Equal(t, appc.SignalSent, status.K0sUpdate.Controllers[0].State)
		assert.Equal(t, appc.SignalPending, status.K0sUpdate.Controllers[1].State)

		var gotCtrl0 apv1beta2.ControlNode
		assert.NoError(t, cachedClient.Get(t.Context(), crcli.ObjectKey{Name: "controller0"}, &gotCtrl0))
		assert.False(t, apsigv2.IsSignalingPresent(gotCtrl0.GetAnnotations()), "controller0 must not be re-signaled via cachedClient when apiReader sees it already signaled")

		var gotCtrl1 apv1beta2.ControlNode
		assert.NoError(t, cachedClient.Get(t.Context(), crcli.ObjectKey{Name: "controller1"}, &gotCtrl1))
		assert.False(t, apsigv2.IsSignalingPresent(gotCtrl1.GetAnnotations()), "controller1 must not be signaled when apiReader sees controller0 already signaled")
	})
}

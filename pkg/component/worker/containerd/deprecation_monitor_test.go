// SPDX-FileCopyrightText: 2026 k0s authors
// SPDX-License-Identifier: Apache-2.0

package containerd

import (
	"context"
	"testing"

	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	apitypes "k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
)

func TestDeprecationMonitorUpdateNodeConditionPolarity(t *testing.T) {
	const nodeName = "worker-0"
	node := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: nodeName},
		Status: corev1.NodeStatus{
			Conditions: []corev1.NodeCondition{
				{
					Type:   nodeConditionContainerdNoDeprecationsLegacy,
					Status: corev1.ConditionTrue,
					Reason: "NoDeprecations",
				},
			},
		},
	}

	client := fake.NewSimpleClientset(node)
	monitor := &DeprecationMonitor{
		nodeName: apitypes.NodeName(nodeName),
		log:      logrus.NewEntry(logrus.New()),
	}
	ctx := context.Background()

	require.NoError(t, monitor.updateNodeCondition(ctx, client, false))

	updated, err := client.CoreV1().Nodes().Get(ctx, nodeName, metav1.GetOptions{})
	require.NoError(t, err)

	var deprecationsCond *corev1.NodeCondition
	for i := range updated.Status.Conditions {
		switch updated.Status.Conditions[i].Type {
		case nodeConditionContainerdDeprecationsDetected:
			deprecationsCond = &updated.Status.Conditions[i]
		case nodeConditionContainerdNoDeprecationsLegacy:
			t.Fatalf("legacy condition should be removed")
		}
	}
	require.NotNil(t, deprecationsCond)
	require.Equal(t, corev1.ConditionFalse, deprecationsCond.Status)
	require.Equal(t, "NoDeprecations", deprecationsCond.Reason)

	require.NoError(t, monitor.updateNodeCondition(ctx, client, true))

	updated, err = client.CoreV1().Nodes().Get(ctx, nodeName, metav1.GetOptions{})
	require.NoError(t, err)

	for i := range updated.Status.Conditions {
		if updated.Status.Conditions[i].Type == nodeConditionContainerdDeprecationsDetected {
			require.Equal(t, corev1.ConditionTrue, updated.Status.Conditions[i].Status)
			require.Equal(t, "DeprecationsDetected", updated.Status.Conditions[i].Reason)
			return
		}
	}
	t.Fatal("ContainerdDeprecationsDetected condition not found")
}
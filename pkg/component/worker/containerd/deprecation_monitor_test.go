// SPDX-FileCopyrightText: 2026 k0s authors
// SPDX-License-Identifier: Apache-2.0

package containerd

import (
	"testing"

	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

func TestDeprecationMonitor_updateNodeCondition(t *testing.T) {
	const (
		nodeName = "worker"

		noDeprecations  corev1.NodeConditionType = "ContainerdHasNoDeprecations"
		hasDeprecations corev1.NodeConditionType = "ContainerdHasDeprecations"
	)

	ready := corev1.NodeCondition{Type: corev1.NodeReady, Status: corev1.ConditionTrue}

	for _, test := range []struct {
		name                     string
		hasDeprecationsCondition bool
		hasDeprecations          bool
		existing                 []corev1.NodeCondition
		// Expected status per condition type; an empty status means absent.
		expected       map[corev1.NodeConditionType]corev1.ConditionStatus
		expectedReason string
	}{
		{
			name:           "without deprecations",
			expected:       map[corev1.NodeConditionType]corev1.ConditionStatus{noDeprecations: corev1.ConditionTrue, hasDeprecations: ""},
			expectedReason: "NoDeprecations",
		},
		{
			name:            "with deprecations",
			hasDeprecations: true,
			expected:        map[corev1.NodeConditionType]corev1.ConditionStatus{noDeprecations: corev1.ConditionFalse, hasDeprecations: ""},
			expectedReason:  "DeprecationsDetected",
		},
		{
			name:                     "feature gate without deprecations",
			hasDeprecationsCondition: true,
			expected:                 map[corev1.NodeConditionType]corev1.ConditionStatus{noDeprecations: "", hasDeprecations: corev1.ConditionFalse},
			expectedReason:           "NoDeprecations",
		},
		{
			name:                     "feature gate with deprecations",
			hasDeprecationsCondition: true,
			hasDeprecations:          true,
			expected:                 map[corev1.NodeConditionType]corev1.ConditionStatus{noDeprecations: "", hasDeprecations: corev1.ConditionTrue},
			expectedReason:           "DeprecationsDetected",
		},
		{
			name:                     "feature gate replaces legacy condition",
			hasDeprecationsCondition: true,
			hasDeprecations:          true,
			existing:                 []corev1.NodeCondition{ready, {Type: noDeprecations, Status: corev1.ConditionTrue}},
			expected:                 map[corev1.NodeConditionType]corev1.ConditionStatus{noDeprecations: "", hasDeprecations: corev1.ConditionTrue},
			expectedReason:           "DeprecationsDetected",
		},
		{
			name:           "disabled feature gate replaces new condition",
			existing:       []corev1.NodeCondition{ready, {Type: hasDeprecations, Status: corev1.ConditionFalse}},
			expected:       map[corev1.NodeConditionType]corev1.ConditionStatus{noDeprecations: corev1.ConditionTrue, hasDeprecations: ""},
			expectedReason: "NoDeprecations",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			client := fake.NewClientset(&corev1.Node{
				ObjectMeta: metav1.ObjectMeta{Name: nodeName},
				Status:     corev1.NodeStatus{Conditions: test.existing},
			})

			underTest := DeprecationMonitor{
				nodeName:                 nodeName,
				hasDeprecationsCondition: test.hasDeprecationsCondition,
				log:                      logrus.NewEntry(logrus.StandardLogger()),
			}

			require.NoError(t, underTest.updateNodeCondition(t.Context(), client, test.hasDeprecations))

			node, err := client.CoreV1().Nodes().Get(t.Context(), nodeName, metav1.GetOptions{})
			require.NoError(t, err)

			actual := make(map[corev1.NodeConditionType]corev1.NodeCondition)
			for _, cond := range node.Status.Conditions {
				assert.NotContains(t, actual, cond.Type, "Expected condition %s to be set only once", cond.Type)
				actual[cond.Type] = cond
			}

			for condType, status := range test.expected {
				cond, found := actual[condType]
				if status == "" {
					assert.False(t, found, "Expected condition %s not to be set", condType)
					continue
				}
				if assert.True(t, found, "Expected condition %s to be set", condType) {
					assert.Equal(t, status, cond.Status, "Expected condition %s to have status %s", condType, status)
					assert.Equal(t, test.expectedReason, cond.Reason, "Expected condition %s to have reason %s", condType, test.expectedReason)
				}
			}

			for _, cond := range test.existing {
				if cond.Type == corev1.NodeReady {
					assert.Contains(t, node.Status.Conditions, cond, "Expected unrelated conditions to be kept")
				}
			}
		})
	}
}

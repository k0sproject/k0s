//go:build unix

// SPDX-FileCopyrightText: 2026 k0s authors
// SPDX-License-Identifier: Apache-2.0

package k0s

import (
	"testing"

	apv1beta2 "github.com/k0sproject/k0s/pkg/apis/autopilot/v1beta2"
	apconst "github.com/k0sproject/k0s/pkg/autopilot/constant"
	apdel "github.com/k0sproject/k0s/pkg/autopilot/controller/delegate"
	apscheme "github.com/k0sproject/k0s/pkg/client/clientset/scheme"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/kubectl/pkg/drain"

	"github.com/sirupsen/logrus"
	crcli "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	crfake "sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestNeedsCordoning(t *testing.T) {
	for _, test := range []struct {
		name       string
		signalNode crcli.Object
		expected   bool
	}{
		{"a Node", &corev1.Node{Name: "worker0"}, true},
		{"a ControlNode of a controller that runs workloads", &apv1beta2.ControlNode{
			Name:        "controller0",
			Annotations: map[string]string{apconst.K0SControlNodeModeAnnotation: apconst.K0SControlNodeModeControllerWorker},
		}, true},
		{"a ControlNode of a controller that doesn't run workloads", &apv1beta2.ControlNode{
			Name:        "controller0",
			Annotations: map[string]string{apconst.K0SControlNodeModeAnnotation: apconst.K0SControlNodeModeController},
		}, false},
		{"a ControlNode without a mode", &apv1beta2.ControlNode{Name: "controller0"}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			assert.Equal(t, test.expected, needsCordoning(test.signalNode))
		})
	}
}

func TestCordonUncordon_Run(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, apscheme.AddToScheme(scheme))
	require.NoError(t, corev1.AddToScheme(scheme))

	for _, test := range []struct {
		name       string
		delegate   apdel.ControllerDelegate
		signalNode crcli.Object
		nodeName   string
	}{
		{
			"uses a Node as it is",
			apdel.NodeControllerDelegate(),
			&corev1.Node{Name: "worker0"},
			"worker0",
		},
		{
			"looks up the Node with the name of a ControlNode",
			apdel.ControlNodeControllerDelegate(),
			&apv1beta2.ControlNode{Name: "controller0"},
			"controller0",
		},
		{
			"looks up the Node with the host name of a ControlNode",
			apdel.ControlNodeControllerDelegate(),
			&apv1beta2.ControlNode{
				Name: "controller0",
				Status: apv1beta2.ControlNodeStatus{Addresses: []corev1.NodeAddress{
					{Type: corev1.NodeInternalIP, Address: "192.0.2.1"},
					{Type: corev1.NodeHostName, Address: "controller0.example.com"},
				}},
			},
			"controller0.example.com",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			objects := []crcli.Object{test.signalNode}
			if _, isNode := test.signalNode.(*corev1.Node); !isNode {
				objects = append(objects, &corev1.Node{Name: test.nodeName})
			}
			client := crfake.NewClientBuilder().WithScheme(scheme).WithObjects(objects...).Build()

			// Get the signal node the way the reconciler does.
			signalNode := test.delegate.CreateObject()
			require.NoError(t, client.Get(t.Context(), crcli.ObjectKeyFromObject(test.signalNode), signalNode))
			require.Empty(t, signalNode.GetObjectKind().GroupVersionKind().Kind, "Signal nodes aren't supposed to carry their kind")

			var nodes []*corev1.Node
			underTest := &cordonUncordon{
				log:    logrus.NewEntry(logrus.StandardLogger()),
				client: client,
				do: func(_ *drain.Helper, node *corev1.Node) error {
					nodes = append(nodes, node)
					return assert.AnError
				},
			}

			err := underTest.run(t.Context(), signalNode)

			assert.Same(t, assert.AnError, err, "Expected the error of the action to be returned")
			if assert.Len(t, nodes, 1, "Expected the action to be run once") {
				assert.Equal(t, test.nodeName, nodes[0].Name)
				if _, isNode := signalNode.(*corev1.Node); isNode {
					assert.Same(t, signalNode, nodes[0], "Expected the signal node to be used without looking it up again")
				}
			}
		})
	}
}

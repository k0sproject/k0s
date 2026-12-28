// SPDX-FileCopyrightText: 2021 k0s authors
// SPDX-License-Identifier: Apache-2.0

package k0scloudprovider

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/k0sproject/k0s/inttest/common"
	"github.com/k0sproject/k0s/pkg/k0scloudprovider"
	"github.com/k0sproject/k0s/pkg/kubernetes/watch"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"

	"github.com/go-openapi/jsonpointer"
	"github.com/stretchr/testify/suite"
)

type K0sCloudProviderSuite struct {
	common.BootlooseSuite
}

func (s *K0sCloudProviderSuite) TestK0sGetsUp() {
	ctx := s.Context()

	s.Require().NoError(s.InitController(0, "--enable-k0s-cloud-provider", "--k0s-cloud-provider-update-frequency=1s"))

	// The kubelet won't auto-detect its IP address when running with a cloud
	// provider, unless it's told to do so via an unspecified node IP. The k0s
	// cloud provider then reports back the address that the kubelet detected.
	s.Require().NoError(s.RunWorkers("--enable-cloud-provider", "--kubelet-extra-args=--node-ip=0.0.0.0"))

	kc, err := s.KubeClient(s.ControllerNode(0))
	s.Require().NoError(err)
	s.Require().NoError(s.WaitJoinAPI(s.ControllerNode(0)))

	nodeName := s.WorkerNode(0)
	err = s.WaitForNodeReady(nodeName, kc)
	s.Require().NoError(err)

	node, err := kc.CoreV1().Nodes().Get(ctx, nodeName, metav1.GetOptions{})
	s.Require().NoError(err)
	s.Equal("k0s-cloud-provider://"+nodeName, node.Spec.ProviderID)

	nodeIP := s.GetIPAddress(nodeName)
	s.Require().Contains(node.Status.Addresses, corev1.NodeAddress{Type: corev1.NodeInternalIP, Address: nodeIP})

	s.T().Log("Waiting for kube-router to become ready")
	s.Require().NoError(common.WaitForKubeRouterReady(ctx, kc))

	s.testAddAddress(ctx, kc, nodeName, nodeIP, "1.2.3.4")
	s.testAddAddress(ctx, kc, nodeName, nodeIP, "2041:0000:140F::875B:131B")
	s.testAddAddress(ctx, kc, nodeName, nodeIP, "GIGO")
	s.testAddAddress(ctx, kc, nodeName, nodeIP, "1.2.3.4,GIGO")
}

// testAddAddress sets the provided external addresses on a node and ensures
// that the cloud-provider reports exactly those, next to the node's internal
// IP and its hostname.
func (s *K0sCloudProviderSuite) testAddAddress(ctx context.Context, client kubernetes.Interface, nodeName, nodeIP string, addresses string) {
	// Adds or sets the special ExternalIPAnnotation with an IP address to the worker
	// node, and after a few seconds the IP address should be listed as a NodeExternalIP.
	patch := fmt.Sprintf(
		`[{"op":"add", "path":"/metadata/annotations/%s", "value":"%s"}]`,
		jsonpointer.Escape(k0scloudprovider.ExternalIPAnnotation), jsonpointer.Escape(addresses),
	)
	_, err := client.CoreV1().Nodes().Patch(ctx, nodeName, types.JSONPatchType, []byte(patch), metav1.PatchOptions{})
	s.Require().NoError(err, "Failed to add or set the annotation for the external IP address")

	// Need to ensure that the node's addresses are exactly the expected ones,
	// indicating that k0s-cloud-provider properly processed the annotation.
	expected := []corev1.NodeAddress{
		{Type: corev1.NodeInternalIP, Address: nodeIP},
		{Type: corev1.NodeHostName, Address: nodeName},
	}
	for addr := range strings.SplitSeq(addresses, ",") {
		expected = append(expected, corev1.NodeAddress{Type: corev1.NodeExternalIP, Address: addr})
	}

	s.T().Logf("Waiting for k0s-cloud-provider to update the external IP on node %s to %s", nodeName, addresses)
	var lastSeen []corev1.NodeAddress
	err = watch.Nodes(client.CoreV1().Nodes()).
		WithObjectName(nodeName).
		WithErrorCallback(common.RetryWatchErrors(s.T().Logf)).
		Until(ctx, func(node *corev1.Node) (bool, error) {
			lastSeen = node.Status.Addresses
			if len(lastSeen) != len(expected) {
				return false, nil
			}
			for _, addr := range expected {
				if !slices.Contains(lastSeen, addr) {
					return false, nil
				}
			}

			return true, nil
		})
	s.Require().NoError(err, "While waiting for k0s-cloud-provider to update the addresses of node %s to %v, last seen: %v", nodeName, expected, lastSeen)
}

func TestK0sCloudProviderSuite(t *testing.T) {
	suite.Run(t, &K0sCloudProviderSuite{
		common.BootlooseSuite{
			ControllerCount: 1,
			WorkerCount:     1,
			LaunchMode:      common.LaunchModeOpenRC,
		},
	})
}

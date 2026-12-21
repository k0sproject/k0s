// SPDX-FileCopyrightText: 2026 k0s authors
// SPDX-License-Identifier: Apache-2.0

package containerd_deprecations

import (
	"context"
	"testing"
	"time"

	"github.com/k0sproject/k0s/inttest/common"
	"github.com/stretchr/testify/suite"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

type ContainerdDeprecationsSuite struct {
	common.BootlooseSuite
}

func (s *ContainerdDeprecationsSuite) TestContainerdDeprecationMonitor() {
	ctx := s.Context()

	s.T().Log("Adding deprecated containerd configuration")
	s.addDeprecatedContainerdConfig()

	s.Require().NoError(s.InitController(0, "--enable-worker", "--feature-gates=ContainerdHasDeprecations=true"))

	token, err := s.GetJoinToken("worker")
	s.Require().NoError(err)
	s.Require().NoError(s.RunWithToken(s.WorkerNode(0), token))
	s.Require().NoError(s.RunWithToken(s.WorkerNode(1), token, "--feature-gates=ContainerdHasDeprecations=true"))

	kc, err := s.KubeClient(s.ControllerNode(0))
	s.Require().NoError(err)

	s.Require().NoError(s.WaitForNodeReady(s.ControllerNode(0), kc))
	s.Require().NoError(s.WaitForNodeReady(s.WorkerNode(0), kc))
	s.Require().NoError(s.WaitForNodeReady(s.WorkerNode(1), kc))

	s.Run("without feature gate", func() {
		s.waitForConditions(ctx, kc, s.WorkerNode(0), map[corev1.NodeConditionType]corev1.ConditionStatus{
			"ContainerdHasNoDeprecations": corev1.ConditionTrue,
		}, "ContainerdHasDeprecations")
	})

	s.Run("with ContainerdHasDeprecations feature gate", func() {
		s.waitForConditions(ctx, kc, s.WorkerNode(1), map[corev1.NodeConditionType]corev1.ConditionStatus{
			"ContainerdHasDeprecations": corev1.ConditionFalse,
		}, "ContainerdHasNoDeprecations")
	})

	s.Run("with ContainerdHasDeprecations feature gate on controller with worker", func() {
		s.waitForConditions(ctx, kc, s.ControllerNode(0), map[corev1.NodeConditionType]corev1.ConditionStatus{
			"ContainerdHasDeprecations": corev1.ConditionFalse,
		}, "ContainerdHasNoDeprecations")
	})

	/* Containerd only has one deprecated option which is enabled CDI. Unfortunately
	 * if it's explicitly disabled there is no deprecation warning because containerd
	 * overrides it to true, so we can't check for events.
	s.T().Log("Checking for deprecation events")
	s.Eventually(func() bool {
		events, err := kc.CoreV1().Events(metav1.NamespaceDefault).List(ctx, metav1.ListOptions{
			FieldSelector: "involvedObject.name=" + s.WorkerNode(0),
		})
		if err != nil {
			return false
		}

		for _, event := range events.Items {
			if event.Reason == "ContainerdDeprecationDetected" {
				s.T().Logf("Found event: %s", event.Message)
				return true
			}
		}
		return false
	}, 2*time.Minute, 5*time.Second, "Expected ContainerdDeprecationDetected event")
	*/
}

// waitForConditions waits until the node has all the expected conditions with
// their expected status, and checks that none of the absent conditions are set.
func (s *ContainerdDeprecationsSuite) waitForConditions(ctx context.Context, kc kubernetes.Interface, nodeName string, expected map[corev1.NodeConditionType]corev1.ConditionStatus, absent ...corev1.NodeConditionType) {
	s.T().Logf("Waiting for conditions %v on node %s", expected, nodeName)
	s.Eventually(func() bool {
		node, err := kc.CoreV1().Nodes().Get(ctx, nodeName, metav1.GetOptions{})
		if err != nil {
			s.T().Logf("Failed to get node: %v", err)
			return false
		}

		s.T().Logf("Node %s has %d conditions", nodeName, len(node.Status.Conditions))
		matching := 0
		for _, cond := range node.Status.Conditions {
			s.T().Logf("Condition: Type=%s, Status=%s, Reason=%s, Message=%s",
				cond.Type, cond.Status, cond.Reason, cond.Message)
			s.NotContains(absent, cond.Type, "Expected condition %s not to be set on node %s", cond.Type, nodeName)
			if status, ok := expected[cond.Type]; ok && cond.Status == status {
				matching++
			}
		}
		return matching == len(expected)
	}, 10*time.Minute, 10*time.Second, "Expected conditions %v on node %s", expected, nodeName)
}

func (s *ContainerdDeprecationsSuite) addDeprecatedContainerdConfig() {
	nodes := []string{s.ControllerNode(0)}
	for i := range s.WorkerCount {
		nodes = append(nodes, s.WorkerNode(i))
	}

	for _, node := range nodes {
		ssh, err := s.SSH(s.Context(), node)
		s.Require().NoError(err)
		s.Require().NoError(ssh.Exec(s.Context(), "mkdir -p /etc/k0s/containerd.d", common.SSHStreams{}))
		ssh.Disconnect()
		s.PutFile(node, "/etc/k0s/containerd.d/deprecated.toml", deprecatedConfig)
	}
}

func TestContainerdDeprecationsSuite(t *testing.T) {
	s := ContainerdDeprecationsSuite{
		common.BootlooseSuite{
			LaunchMode:      common.LaunchModeOpenRC,
			ControllerCount: 1,
			WorkerCount:     2,
		},
	}
	suite.Run(t, &s)
}

// In containerd 2.2 is no configuration that can throw deprecation warnings in containerd, therefore we just
// dump some legal file as a placeholder. In the future if deprecations are available we can update this to trigger them.
const deprecatedConfig = "version = 3"

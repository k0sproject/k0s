// SPDX-FileCopyrightText: 2026 k0s authors
// SPDX-License-Identifier: Apache-2.0

package status

import (
	"context"
	"fmt"
	"strings"

	"github.com/k0sproject/k0s/pkg/apis/k0s/v1beta1"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

const (
	conditionCNIReady = "CNIReady"

	reasonAllReady            = "AllReady"
	reasonNotReady            = "NotReady"
	reasonNotFound            = "NotFound"
	reasonError               = "Error"
	reasonWindowsNodesUnknown = "WindowsNodesUnknown"
	reasonNoScheduledPods     = "NoScheduledPods"

	kubeRouterDaemonSet         = "kube-router"
	calicoNodeDaemonSet         = "calico-node"
	calicoWindowsDaemonSet      = "calico-node-windows"
	calicoControllersDeployment = "calico-kube-controllers"
)

func cniCondition(status corev1.ConditionStatus, reason, message string) Condition {
	return Condition{
		Type:    conditionCNIReady,
		Status:  status,
		Reason:  reason,
		Message: message,
	}
}

func calicoCNICondition(ctx context.Context, client kubernetes.Interface, network *v1beta1.Network, hasWindowsNodes func() (*bool, <-chan struct{})) Condition {
	node := daemonSetCNICondition(ctx, client, calicoNodeDaemonSet)

	// Without workers, calico-kube-controllers can't be scheduled either, so
	// its pending pod says nothing about the network. Report the same as for
	// kube-router.
	if node.Reason == reasonNoScheduledPods {
		return node
	}

	parts := []Condition{
		node,
		deploymentCNICondition(ctx, client, calicoControllersDeployment),
	}

	// Check the state of the Windows DaemonSet, if applicable.
	if network.Calico.Mode == v1beta1.CalicoModeVXLAN {
		if hasWin, _ := hasWindowsNodes(); hasWin == nil {
			parts = append(parts, cniCondition(corev1.ConditionUnknown, reasonWindowsNodesUnknown, "Windows node count is not yet known"))
		} else if *hasWin {
			parts = append(parts, daemonSetCNICondition(ctx, client, calicoWindowsDaemonSet))
		}
	}

	return mergeCalicoConditions(parts)
}

func mergeCalicoConditions(parts []Condition) Condition {
	var falseParts, unknownParts, trueParts []Condition
	for _, p := range parts {
		switch p.Status {
		case corev1.ConditionFalse:
			falseParts = append(falseParts, p)
		case corev1.ConditionUnknown:
			unknownParts = append(unknownParts, p)
		case corev1.ConditionTrue:
			trueParts = append(trueParts, p)
		default:
			unknownParts = append(unknownParts, p)
		}
	}

	if len(falseParts) > 0 {
		return cniCondition(corev1.ConditionFalse, falseParts[0].Reason, joinConditionMessages(falseParts))
	}
	if len(unknownParts) > 0 {
		return unknownParts[0]
	}
	return cniCondition(corev1.ConditionTrue, reasonAllReady, joinConditionMessages(trueParts))
}

func joinConditionMessages(parts []Condition) string {
	msgs := make([]string, 0, len(parts))
	for _, p := range parts {
		msgs = append(msgs, p.Message)
	}
	return strings.Join(msgs, "; ")
}

func daemonSetCNICondition(ctx context.Context, client kubernetes.Interface, name string) Condition {
	ds, err := client.AppsV1().DaemonSets(metav1.NamespaceSystem).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return cniCondition(corev1.ConditionFalse, reasonNotFound, name+" DaemonSet not found")
	}
	if err != nil {
		return cniCondition(corev1.ConditionUnknown, reasonError, err.Error())
	}

	desired := ds.Status.DesiredNumberScheduled
	available := ds.Status.NumberAvailable
	message := fmt.Sprintf("%s DaemonSet reports %d/%d available, %d updated", name, available, desired, ds.Status.UpdatedNumberScheduled)
	if desired == 0 {
		return cniCondition(corev1.ConditionUnknown, reasonNoScheduledPods, message)
	}
	if available != desired {
		return cniCondition(corev1.ConditionFalse, reasonNotReady, message)
	}
	return cniCondition(corev1.ConditionTrue, reasonAllReady, message)
}

func deploymentCNICondition(ctx context.Context, client kubernetes.Interface, name string) Condition {
	deploy, err := client.AppsV1().Deployments(metav1.NamespaceSystem).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return cniCondition(corev1.ConditionFalse, reasonNotFound, name+" Deployment not found")
	}
	if err != nil {
		return cniCondition(corev1.ConditionUnknown, reasonError, err.Error())
	}

	for _, c := range deploy.Status.Conditions {
		if c.Type != appsv1.DeploymentAvailable {
			continue
		}
		switch c.Status {
		case corev1.ConditionTrue:
			return cniCondition(corev1.ConditionTrue, reasonAllReady, name+" Deployment is available")
		case corev1.ConditionUnknown:
			return cniCondition(corev1.ConditionUnknown, reasonError, name+" Deployment availability is unknown")
		default:
			return cniCondition(corev1.ConditionFalse, reasonNotReady, name+" Deployment is not available")
		}
	}
	return cniCondition(corev1.ConditionFalse, reasonNotReady, name+" Deployment has no Available condition")
}

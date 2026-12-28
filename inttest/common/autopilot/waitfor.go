// SPDX-FileCopyrightText: 2023 k0s authors
// SPDX-License-Identifier: Apache-2.0

package autopilot

import (
	"context"
	"fmt"

	apv1beta2 "github.com/k0sproject/k0s/pkg/apis/autopilot/v1beta2"
	appc "github.com/k0sproject/k0s/pkg/autopilot/controller/plans/core"
	apclient "github.com/k0sproject/k0s/pkg/client/clientset"
	"github.com/k0sproject/k0s/pkg/constant"
	"github.com/k0sproject/k0s/pkg/kubernetes/watch"

	"github.com/k0sproject/k0s/inttest/common"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	extensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	extensionsclient "k8s.io/apiextensions-apiserver/pkg/client/clientset/clientset/typed/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/sirupsen/logrus"
)

// WaitForPlanState waits for the Plan with the given name to reach the given state.
func WaitForPlanState(ctx context.Context, client apclient.Interface, name string, state apv1beta2.PlanStateType) (plan *apv1beta2.Plan, err error) {
	err = watch.FromClient[*apv1beta2.PlanList, apv1beta2.Plan](client.AutopilotV1beta2().Plans()).
		WithObjectName(name).
		WithErrorCallback(common.RetryWatchErrors(logrus.Infof)).
		Until(ctx, func(candidate *apv1beta2.Plan) (bool, error) {
			switch candidate.Status.State {
			case state:
				plan = candidate
				return true, nil

			// Those are non-terminal states, so keep on waiting.
			case appc.PlanSchedulable, appc.PlanSchedulableWait, "":
				return false, nil

			// All other states are considered terminal.
			default:
				return false, fmt.Errorf("unexpected Plan state: %s", candidate.Status.State)
			}
		})
	return
}

// WaitForCRDByName waits until the CRD with the given name is established.
// The given name is suffixed with the autopilot's API group.
func WaitForCRDByName(ctx context.Context, client extensionsclient.ApiextensionsV1Interface, name string) error {
	return WaitForCRDByGroupName(ctx, client, fmt.Sprintf("%s.%s", name, apv1beta2.GroupName))
}

// WaitForCRDByGroupName waits until the CRD with the given name is established.
func WaitForCRDByGroupName(ctx context.Context, client extensionsclient.ApiextensionsV1Interface, name string) error {
	return watch.CRDs(client.CustomResourceDefinitions()).
		WithObjectName(name).
		WithErrorCallback(common.RetryWatchErrors(logrus.Infof)).
		Until(ctx, func(item *extensionsv1.CustomResourceDefinition) (bool, error) {
			for _, cond := range item.Status.Conditions {
				if cond.Type == extensionsv1.Established {
					return cond.Status == extensionsv1.ConditionTrue, nil
				}
			}

			return false, nil
		})
}

// WaitForSystemComponentsUpdated waits until kube-proxy, kube-router and
// CoreDNS have rolled out the images of the k0s version under test and all of
// their pods are available. An update that leaves any of them broken, e.g.
// due to an unpullable image, makes this wait until the context is done.
func WaitForSystemComponentsUpdated(ctx context.Context, kc kubernetes.Interface) error {
	daemonSets := []struct{ name, image string }{
		{"kube-proxy", constant.KubeProxyImage + ":" + constant.KubeProxyImageVersion},
		{"kube-router", constant.KubeRouterCNIImage + ":" + constant.KubeRouterCNIImageVersion},
	}
	for _, ds := range daemonSets {
		err := watch.DaemonSets(kc.AppsV1().DaemonSets(metav1.NamespaceSystem)).
			WithObjectName(ds.name).
			WithErrorCallback(common.RetryWatchErrors(logrus.Infof)).
			Until(ctx, func(item *appsv1.DaemonSet) (bool, error) {
				status := &item.Status
				return hasContainerImage(&item.Spec.Template.Spec, ds.image) &&
					status.ObservedGeneration == item.Generation &&
					status.UpdatedNumberScheduled == status.DesiredNumberScheduled &&
					status.NumberAvailable == status.DesiredNumberScheduled, nil
			})
		if err != nil {
			return fmt.Errorf("DaemonSet %s not updated to %s: %w", ds.name, ds.image, err)
		}
	}

	coreDNSImage := constant.CoreDNSImage + ":" + constant.CoreDNSImageVersion
	err := watch.Deployments(kc.AppsV1().Deployments(metav1.NamespaceSystem)).
		WithObjectName("coredns").
		WithErrorCallback(common.RetryWatchErrors(logrus.Infof)).
		Until(ctx, func(item *appsv1.Deployment) (bool, error) {
			status := &item.Status
			return hasContainerImage(&item.Spec.Template.Spec, coreDNSImage) &&
				status.ObservedGeneration == item.Generation &&
				status.UpdatedReplicas == status.Replicas &&
				status.AvailableReplicas == status.Replicas, nil
		})
	if err != nil {
		return fmt.Errorf("deployment coredns not updated to %s: %w", coreDNSImage, err)
	}

	return nil
}

func hasContainerImage(spec *corev1.PodSpec, image string) bool {
	for i := range spec.Containers {
		if spec.Containers[i].Image == image {
			return true
		}
	}
	return false
}

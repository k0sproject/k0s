// SPDX-FileCopyrightText: 2026 k0s authors
// SPDX-License-Identifier: Apache-2.0

package containerd

import (
	"context"
	"fmt"
	"time"

	introspectionAPI "github.com/containerd/containerd/api/services/introspection/v1"
	containerdclient "github.com/containerd/containerd/v2/client"
	"github.com/sirupsen/logrus"

	"github.com/k0sproject/k0s/pkg/component/manager"
	kubeutil "github.com/k0sproject/k0s/pkg/kubernetes"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	apitypes "k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/scheme"
	typedcorev1 "k8s.io/client-go/kubernetes/typed/core/v1"
	"k8s.io/client-go/tools/record"
)

const (
	// componentName identifies this component in logs and events
	componentName = "containerd-deprecation-monitor"

	// Node condition following standard polarity: True when containerd reports deprecations.
	nodeConditionContainerdDeprecationsDetected corev1.NodeConditionType = "ContainerdDeprecationsDetected"

	// Legacy condition name with inverted polarity; removed when updating node status.
	nodeConditionContainerdNoDeprecationsLegacy corev1.NodeConditionType = "ContainerdHasNoDeprecations"

	// Event reason for deprecation detection
	eventReasonDeprecationDetected = "ContainerdDeprecationDetected"

	// Reconciliation interval
	reconcileInterval = 5 * time.Minute
)

// DeprecationMonitor watches for containerd deprecation warnings and surfaces them on Node objects
type DeprecationMonitor struct {
	containerdSocketPath string
	clients              kubeutil.ClientFactoryInterface
	nodeName             apitypes.NodeName

	eventRecorder record.EventRecorder
	log           *logrus.Entry
	stopCh        chan struct{}
}

var _ manager.Component = (*DeprecationMonitor)(nil)

// NewDeprecationMonitor creates a new deprecation monitor component
func NewDeprecationMonitor(containerdSocketPath string, clients kubeutil.ClientFactoryInterface, nodeName apitypes.NodeName) *DeprecationMonitor {
	return &DeprecationMonitor{
		containerdSocketPath: containerdSocketPath,
		clients:              clients,
		nodeName:             nodeName,
		log:                  logrus.WithField("component", componentName),
		stopCh:               make(chan struct{}),
	}
}

// Init initializes the kubernetes client
func (d *DeprecationMonitor) Init(ctx context.Context) error {
	return nil
}

// Start begins the reconciliation loop
func (d *DeprecationMonitor) Start(ctx context.Context) error {
	d.log.Info("Starting deprecation monitor")

	client, err := d.clients.GetClient()
	if err != nil {
		return fmt.Errorf("failed to create kubernetes client: %w", err)
	}

	// Create event broadcaster and recorder for proper event deduplication
	eventBroadcaster := record.NewBroadcaster(record.WithContext(ctx))
	eventBroadcaster.StartRecordingToSink(&typedcorev1.EventSinkImpl{Interface: client.CoreV1().Events(metav1.NamespaceDefault)})
	d.eventRecorder = eventBroadcaster.NewRecorder(scheme.Scheme, corev1.EventSource{Component: componentName})

	go func() {
		d.reconcileLoop(ctx, client)
	}()

	d.log.WithFields(logrus.Fields{
		"containerdSocketPath": d.containerdSocketPath,
		"nodeName":             d.nodeName,
	}).Info("Deprecation monitor initialized successfully")
	return nil
}

// Stop stops the reconciliation loop
func (d *DeprecationMonitor) Stop() error {
	close(d.stopCh)
	return nil
}

// reconcileLoop runs the reconciliation loop
func (d *DeprecationMonitor) reconcileLoop(ctx context.Context, client kubernetes.Interface) {
	// Wait for node to exist before starting reconciliation
	d.log.WithField("node", d.nodeName).Info("Waiting for node to be registered in Kubernetes API")

	if err := wait.PollUntilContextCancel(ctx, 5*time.Second, true, func(ctx context.Context) (bool, error) {
		_, err := client.CoreV1().Nodes().Get(ctx, string(d.nodeName), metav1.GetOptions{})
		if err != nil {
			d.log.WithError(err).Debug("Node not found yet, waiting...")
			return false, nil
		}
		return true, nil
	}); err != nil {
		d.log.WithError(err).Info("Stopped waiting for node")
		return
	}

	d.log.WithField("node", d.nodeName).Info("Node found, starting deprecation monitor reconciliation loop")

	// Do initial reconciliation immediately
	if err := d.reconcile(ctx, client); err != nil {
		d.log.WithError(err).Error("Initial reconciliation failed")
	}

	ticker := time.NewTicker(reconcileInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			d.log.WithField("node", d.nodeName).Info("Stopping deprecation monitor reconciliation loop")
			return
		case <-ticker.C:
			if err := d.reconcile(ctx, client); err != nil {
				d.log.WithError(err).Error("Reconciliation failed")
			}
		case <-d.stopCh:
			d.log.WithField("node", d.nodeName).Info("Stopping deprecation monitor reconciliation loop")
			return
		}
	}
}

// reconcile performs a single reconciliation cycle
func (d *DeprecationMonitor) reconcile(ctx context.Context, client kubernetes.Interface) error {
	d.log.Debug("Starting reconciliation cycle")

	// Query containerd for deprecation warnings
	warnings, err := d.getDeprecationWarnings(ctx)
	if err != nil {
		return fmt.Errorf("failed to get deprecation warnings: %w", err)
	}

	d.log.WithField("warningCount", len(warnings)).Info("Retrieved deprecation warnings from containerd")
	for _, w := range warnings {
		d.log.WithFields(logrus.Fields{
			"id":      w.ID,
			"message": w.Message,
		}).Debug("Deprecation warning")
	}

	// Update node condition
	hasDeprecations := len(warnings) > 0
	if err := d.updateNodeCondition(ctx, client, hasDeprecations); err != nil {
		return fmt.Errorf("failed to update node condition: %w", err)
	}

	// Emit events for all current deprecations
	if hasDeprecations {
		d.emitEventsForDeprecations(warnings)
	}

	return nil
}

// getDeprecationWarnings queries containerd's introspection API for deprecation warnings
func (d *DeprecationMonitor) getDeprecationWarnings(ctx context.Context) ([]*introspectionAPI.DeprecationWarning, error) {
	ctrdClient, err := containerdclient.New(d.containerdSocketPath)
	if err != nil {
		return nil, fmt.Errorf("failed to connect to containerd: %w", err)
	}
	defer ctrdClient.Close()

	introspectionClient := ctrdClient.IntrospectionService()
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	resp, err := introspectionClient.Server(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to query server info: %w", err)
	}

	return resp.Deprecations, nil
}

// updateNodeCondition updates the ContainerdDeprecationsDetected condition on the node
func (d *DeprecationMonitor) updateNodeCondition(ctx context.Context, client kubernetes.Interface, hasDeprecations bool) error {
	node, err := client.CoreV1().Nodes().Get(ctx, string(d.nodeName), metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("failed to get node: %w", err)
	}

	var status corev1.ConditionStatus
	var reason, message string

	if hasDeprecations {
		status = corev1.ConditionTrue
		reason = "DeprecationsDetected"
		message = "Containerd has detected deprecated configuration or runtime features"
	} else {
		status = corev1.ConditionFalse
		reason = "NoDeprecations"
		message = "No containerd deprecation warnings detected"
	}

	now := metav1.Now()
	conditionFound := false
	filtered := node.Status.Conditions[:0]
	for i := range node.Status.Conditions {
		cond := node.Status.Conditions[i]
		if cond.Type == nodeConditionContainerdNoDeprecationsLegacy {
			continue
		}
		if cond.Type == nodeConditionContainerdDeprecationsDetected {
			if cond.Status != status {
				cond.LastTransitionTime = now
			}
			cond.Status = status
			cond.Reason = reason
			cond.Message = message
			conditionFound = true
			filtered = append(filtered, cond)
			continue
		}
		filtered = append(filtered, cond)
	}
	node.Status.Conditions = filtered

	if !conditionFound {
		node.Status.Conditions = append(node.Status.Conditions, corev1.NodeCondition{
			Type:               nodeConditionContainerdDeprecationsDetected,
			Status:             status,
			Reason:             reason,
			Message:            message,
			LastTransitionTime: now,
		})
	}

	// Update node status
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	_, err = client.CoreV1().Nodes().UpdateStatus(ctx, node, metav1.UpdateOptions{})
	if err != nil {
		return fmt.Errorf("failed to update node status: %w", err)
	}

	d.log.WithFields(logrus.Fields{
		"node":            d.nodeName,
		"hasDeprecations": hasDeprecations,
		"status":          status,
	}).Debug("Updated node condition")

	return nil
}

// emitEventsForDeprecations emits events for all current deprecation warnings
// Events have a TTL and will naturally expire if deprecations are fixed
// Using EventRecorder provides automatic deduplication and count aggregation
func (d *DeprecationMonitor) emitEventsForDeprecations(warnings []*introspectionAPI.DeprecationWarning) {
	// Get a reference to the node object for the event
	nodeRef := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{
			Name: string(d.nodeName),
		},
	}

	for _, warning := range warnings {
		message := fmt.Sprintf("Containerd deprecation: %s - %s", warning.ID, warning.Message)

		// EventRecorder handles deduplication, count updates, and TTL automatically
		// Events with the same reason/message will be aggregated
		d.eventRecorder.Event(nodeRef, corev1.EventTypeWarning, eventReasonDeprecationDetected, message)

		d.log.WithFields(logrus.Fields{
			"node":           d.nodeName,
			"warningID":      warning.ID,
			"warningMessage": warning.Message,
		}).Debug("Recorded deprecation event")
	}
}

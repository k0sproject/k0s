// SPDX-FileCopyrightText: 2021 k0s authors
// SPDX-License-Identifier: Apache-2.0

package k0supdate

import (
	"context"
	"fmt"

	apv1beta2 "github.com/k0sproject/k0s/pkg/apis/autopilot/v1beta2"
	apdel "github.com/k0sproject/k0s/pkg/autopilot/controller/delegate"
	appku "github.com/k0sproject/k0s/pkg/autopilot/controller/plans/cmdprovider/k0supdate/utils"
	appc "github.com/k0sproject/k0s/pkg/autopilot/controller/plans/core"
	apsigv2 "github.com/k0sproject/k0s/pkg/autopilot/signaling/v2"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/sirupsen/logrus"
	crcli "sigs.k8s.io/controller-runtime/pkg/client"
)

// Schedulable handles the provider state 'schedulable'
func (kp *k0supdate) Schedulable(ctx context.Context, planID string, cmd apv1beta2.PlanCommand, status *apv1beta2.PlanCommandStatus) (apv1beta2.PlanStateType, bool, error) {
	logger := kp.logger.WithField("state", "schedulable")
	logger.Info("Processing")

	recovered, err := kp.reconcilePendingSignaledTargets(ctx, logger, planID, status)
	if err != nil {
		logger.WithError(err).Warn("Unable to check pending signal nodes, retrying")
		return status.State, true, nil
	}
	if recovered {
		return appc.PlanSchedulableWait, false, nil
	}

	// Once in 'Schedulable', we find the first signal node in 'PendingSignal'. If there
	// are no other candidates, we're considered done.
	//
	// Controllers take priority and are selected before any workers. This implies that
	// all controllers need to be 'up-to-date' in order for any workers to get selected.

	nextForSignal, nextLabel, _ := findNextSchedulableTarget(logger, status.K0sUpdate)
	if nextForSignal == nil {
		// Nothing left to do with this reconciler.
		logger.Infof("All schedulable targets are completed")
		return appc.PlanCompleted, false, nil
	}

	// Lookup the signal node for this next target, and send it signaling

	signalNodeDelegate, ok := kp.controllerDelegateMap[nextLabel]
	if !ok {
		logger.Warnf("Missing signal delegate for '%s'", nextLabel)
		return appc.PlanIncompleteTargets, false, nil
	}

	nodeKey := signalNodeDelegate.CreateNamespacedName(nextForSignal.Name)
	signalNode := signalNodeDelegate.CreateObject()
	if err := kp.client.Get(ctx, nodeKey, signalNode); err != nil {
		logger.Warnf("Unable to find signal node '%s' for signal: %v", nodeKey, err)
		return appc.PlanIncompleteTargets, false, nil
	}

	// If the found signal node is not ready to accept an update, either complete this reconciliation
	// in order to move onto the next signal node candidate, or requeue if this is the last remaining
	// candidate.

	updateReadyStatus := signalNodeDelegate.K0sUpdateReady(ctx, *status.K0sUpdate, signalNode)
	if updateReadyStatus != apdel.CanUpdate {
		if updateReadyStatus == apdel.Incomplete {
			// If we're incomplete, there is nothing else we can do -- operator intervention
			// is now required.

			logger.Warn("Incomplete targets detected, unable to process.")
			return appc.PlanIncompleteTargets, false, nil
		}

		// Request a requeue with the current status
		return status.State, true, nil
	}

	logger.Infof("Sending signaling to node='%s'", nextForSignal.Name)

	// Add the signaling instructions to the nodes metadata.
	//
	// This has the possibility of ending reconciliation early if the node and plan platforms
	// disagree. This target state will move to `IncompleteTargets` in this case.

	signalNodeCopy := signalNodeDelegate.DeepCopy(signalNode)
	signalNodeCommandBuilder, err := signalNodeK0sUpdateCommandBuilder(signalNodeCopy, cmd, status)
	if err != nil {
		logger.Warnf("Unable to build signal node content: %v", err)
		return appc.PlanIncompleteTargets, false, nil
	}

	if err := appku.UpdateSignalNode(signalNodeCopy, planID, signalNodeCommandBuilder); err != nil {
		logger.Warnf("Unable to update signal node: %v", err)
		return appc.PlanIncompleteTargets, false, nil
	}

	// .. and update the node

	if err := kp.client.Update(ctx, signalNodeCopy, &crcli.UpdateOptions{}); err != nil {
		if apierrors.IsConflict(err) {
			logger.WithError(err).Warn("Conflict updating signal node to ", nextForSignal.Name, ", retrying")
			return status.State, true, nil
		}
		logger.Warnf("Unable to update signalnode with signaling: %v", err)
		return status.State, false, fmt.Errorf("unable to update signalnode with signaling: %w", err)
	}

	// Update the status of the node we sent the signal to

	updatePlanCommandTargetStatusByName(nextForSignal.Name, appc.SignalSent, status.K0sUpdate)

	return appc.PlanSchedulableWait, false, nil
}

// findNextSchedulableTarget searches through the plan status targets, searching for the
// first entry that has the status `PendingSignal`. The plan targets are either a 'controller',
// or a 'worker', and have a label indicating this. If none remain, nil is returned.
func findNextSchedulableTarget(logger *logrus.Entry, cmd *apv1beta2.PlanCommandK0sUpdateStatus) (*apv1beta2.PlanCommandTargetStatus, string, int) {
	var targets = []struct {
		nodes []apv1beta2.PlanCommandTargetStatus
		label string
	}{
		{cmd.Controllers, "controller"},
		{cmd.Workers, "worker"},
	}

	for _, target := range targets {
		pendingNodes := appku.FindPending(target.nodes)
		pendingNodeCount := len(pendingNodes)

		if pendingNodeCount > 0 {
			nextNode, err := appku.FindNextPendingRandom(pendingNodes)
			if err != nil {
				logger.Errorf("Unable to determine next random node: %v", err)
			}

			if nextNode != nil {
				return nextNode, target.label, pendingNodeCount
			}
		}
	}

	return nil, "", 0
}

func signalNodeK0sUpdateCommandBuilder(node crcli.Object, cmd apv1beta2.PlanCommand, cmdStatus *apv1beta2.PlanCommandStatus) (appku.SignalNodeCommandBuilder, error) {
	// Determine the platform identifier of the target signal node
	nodePlatformID, err := appku.SignalNodePlatformIdentifier(node)
	if err != nil {
		updatePlanCommandTargetStatusByName(node.GetName(), appc.SignalMissingPlatform, cmdStatus.K0sUpdate)
		return nil, err
	}

	updateContent, updateContentOk := cmd.K0sUpdate.Platforms[nodePlatformID]
	if !updateContentOk {
		updatePlanCommandTargetStatusByName(node.GetName(), appc.SignalMissingPlatform, cmdStatus.K0sUpdate)
		return nil, fmt.Errorf("for platform ID %s: %s", nodePlatformID, appc.SignalMissingPlatform)
	}

	return func() apsigv2.Command {
		return apsigv2.Command{
			ID: &cmdStatus.ID,
			K0sUpdate: &apsigv2.CommandK0sUpdate{
				URL:         updateContent.URL,
				Version:     cmd.K0sUpdate.Version,
				Sha256:      updateContent.Sha256,
				ForceUpdate: cmd.K0sUpdate.ForceUpdate,
			},
		}
	}, nil
}

// UpdatePlanCommandTargetStatusByName searches through nodes in the plan status, updating the
// status for the node with the provided name.
func updatePlanCommandTargetStatusByName(name string, status apv1beta2.PlanCommandTargetStateType, cmdStatus *apv1beta2.PlanCommandK0sUpdateStatus) {
	groups := [][]apv1beta2.PlanCommandTargetStatus{
		cmdStatus.Controllers,
		cmdStatus.Workers,
	}

	for _, group := range groups {
		if appku.UpdatePlanCommandTargetStatusByName(name, status, group) {
			return
		}
	}
}

func (kp *k0supdate) reconcilePendingSignaledTargets(ctx context.Context, logger *logrus.Entry, planID string, status *apv1beta2.PlanCommandStatus) (bool, error) {
	var targets []apv1beta2.PlanCommandTargetStatus
	var label string
	if !appku.IsCompleted(status.K0sUpdate.Controllers) {
		targets = status.K0sUpdate.Controllers
		label = "controller"
	} else {
		targets = status.K0sUpdate.Workers
		label = "worker"
	}

	delegate, ok := kp.controllerDelegateMap[label]
	if !ok {
		return false, nil
	}

	return appku.ReconcilePendingSignaledTargets(ctx, kp.apiReader, logger, planID, *status, delegate, targets)
}

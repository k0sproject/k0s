// SPDX-FileCopyrightText: 2022 k0s authors
// SPDX-License-Identifier: Apache-2.0

package utils

import (
	"context"
	"fmt"
	"time"

	apv1beta2 "github.com/k0sproject/k0s/pkg/apis/autopilot/v1beta2"
	apdel "github.com/k0sproject/k0s/pkg/autopilot/controller/delegate"
	appc "github.com/k0sproject/k0s/pkg/autopilot/controller/plans/core"
	apsigv2 "github.com/k0sproject/k0s/pkg/autopilot/signaling/v2"

	"github.com/sirupsen/logrus"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	crcli "sigs.k8s.io/controller-runtime/pkg/client"
)

type SignalNodeCommandBuilder func() apsigv2.Command

// UpdateSignalNode builds a signaling update request, and adds it to the provided node
func UpdateSignalNode(node crcli.Object, planID string, cb SignalNodeCommandBuilder) error {
	signalData := apsigv2.SignalData{
		PlanID:  planID,
		Created: time.Now().Format(time.RFC3339),
		Command: cb(),
	}

	if err := signalData.Validate(); err != nil {
		return fmt.Errorf("unable to validate signaling data: %w", err)
	}

	if node.GetAnnotations() == nil {
		node.SetAnnotations(make(map[string]string))
	}

	if err := signalData.Marshal(node.GetAnnotations()); err != nil {
		return fmt.Errorf("unable to marshal signaling data: %w", err)
	}

	return nil
}

func UpdatePlanCommandTargetStatusByName(name string, status apv1beta2.PlanCommandTargetStateType, pcts []apv1beta2.PlanCommandTargetStatus) bool {
	for idx, node := range pcts {
		if node.Name == name {
			pcts[idx].State = status
			pcts[idx].LastUpdatedTimestamp = metav1.Now()
			return true
		}
	}

	return false
}

// ReconcilePendingSignaledTargets checks all targets in SignalPending state and marks any
// that already carry signaling annotations for the given plan and command as SignalSent.
// It returns true if at least one target was updated, or an error if a non-NotFound
// error occurs while fetching a target node.
func ReconcilePendingSignaledTargets(
	ctx context.Context,
	reader crcli.Reader,
	logger *logrus.Entry,
	planID string,
	cmdStatus apv1beta2.PlanCommandStatus,
	delegate apdel.ControllerDelegate,
	targets []apv1beta2.PlanCommandTargetStatus,
) (bool, error) {
	recovered := false
	for i := range targets {
		if targets[i].State != appc.SignalPending {
			continue
		}

		key := delegate.CreateNamespacedName(targets[i].Name)
		signalNode := delegate.CreateObject()
		if err := reader.Get(ctx, key, signalNode); err != nil {
			if apierrors.IsNotFound(err) {
				logger.Warnf("Unable to find signal node '%s': %v", targets[i].Name, err)
				continue
			}
			return false, fmt.Errorf("unable to get signal node '%s': %w", targets[i].Name, err)
		}

		if IsSignalDataForCommand(signalNode.GetAnnotations(), planID, cmdStatus) {
			logger.Infof("Signal node '%s' already has signaling for plan '%s', marking as '%s'", targets[i].Name, planID, appc.SignalSent)
			targets[i].State = appc.SignalSent
			targets[i].LastUpdatedTimestamp = metav1.Now()
			recovered = true
		}
	}

	return recovered, nil
}

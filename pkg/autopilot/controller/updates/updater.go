//go:build unix

// SPDX-FileCopyrightText: 2021 k0s authors
// SPDX-License-Identifier: Apache-2.0

package updates

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/robfig/cron"
	"github.com/sirupsen/logrus"
	"k8s.io/apimachinery/pkg/api/errors"
	v1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	crcli "sigs.k8s.io/controller-runtime/pkg/client"

	apv1beta2 "github.com/k0sproject/k0s/pkg/apis/autopilot/v1beta2"
	apcli "github.com/k0sproject/k0s/pkg/autopilot/client"
	appc "github.com/k0sproject/k0s/pkg/autopilot/controller/plans/core"
	uc "github.com/k0sproject/k0s/pkg/autopilot/updater"
	"github.com/k0sproject/k0s/pkg/build"
)

type updater interface {
	// Run starts the updater
	Run() error
	// Stop stops the updater
	Stop()

	Config() *apv1beta2.UpdateConfig
}

const defaultCronSchedule = "@hourly"

type cronUpdater struct {
	ctx            context.Context
	cancel         context.CancelFunc
	log            *logrus.Entry
	updateClient   uc.Client
	updateConfig   apv1beta2.UpdateConfig
	k8sClient      crcli.Client
	cron           *cron.Cron
	updateSchedule string
	clusterID      string
	k0sVersion     string
}

var patchOpts = []crcli.PatchOption{
	crcli.FieldOwner("autopilot"),
	crcli.ForceOwnership,
}

func newUpdater(parentCtx context.Context, updateConfig apv1beta2.UpdateConfig, k8sClient crcli.Client, apClientFactory apcli.FactoryInterface, clusterID string, collector *ClusterInfoCollector, updateServerToken string) (updater, error) {
	updateClient, err := uc.NewClient(updateConfig.Spec.UpdateServer, updateServerToken)
	if err != nil {
		return nil, err
	}

	switch updateConfig.Spec.UpgradeStrategy.Type {
	case apv1beta2.UpdateStrategyTypeCron:
		return newCronUpdater(parentCtx, updateConfig, k8sClient, clusterID, updateClient), nil
	case apv1beta2.UpdateStrategyTypePeriodic:
		return newPeriodicUpdater(parentCtx, updateConfig, k8sClient, apClientFactory, collector, build.Version), nil
	default:
		return nil, fmt.Errorf("unknown update strategy type: %s", updateConfig.Spec.UpgradeStrategy.Type)
	}
}

func newCronUpdater(parentCtx context.Context, updateConfig apv1beta2.UpdateConfig, k8sClient crcli.Client, clusterID string, updateClient uc.Client) updater {
	schedule := updateConfig.Spec.UpgradeStrategy.Cron
	if schedule == "" {
		schedule = defaultCronSchedule
	}

	ctx, cancel := context.WithCancel(parentCtx)
	u := &cronUpdater{
		ctx:            ctx,
		cancel:         cancel,
		log:            logrus.WithField("controller", "update-checker-cron"),
		updateClient:   updateClient,
		updateConfig:   updateConfig,
		updateSchedule: schedule,
		k8sClient:      k8sClient,
		clusterID:      clusterID,
		k0sVersion:     build.Version,
	}

	return u
}

func (u *cronUpdater) Run() error {
	u.log.Info("running cron update checker")
	u.cron = cron.New()
	_ = u.cron.AddFunc(u.updateSchedule, u.checkUpdates)
	u.cron.Start()
	return nil
}

func (u *cronUpdater) Config() *apv1beta2.UpdateConfig {
	return &u.updateConfig
}

func (u *cronUpdater) checkUpdates() {
	u.log.Info("checking updates...")
	var curPlan apv1beta2.Plan
	err := u.k8sClient.Get(u.ctx, crcli.ObjectKey{Name: "autopilot"}, &curPlan)
	if err != nil && !errors.IsNotFound(err) {
		u.log.Errorf("failed to read last plan: %s", err)
		return
	}

	update, err := u.updateClient.GetUpdate(u.updateConfig.Spec.Channel, u.clusterID, curPlan.Status.State.String(), u.k0sVersion)
	if err != nil {
		u.log.Errorf("failed to read available update from update server: %s", err)
		return
	}

	logrus.Infof("Found next version to update to: %s", update.Version)
	if !needToUpdate(&curPlan, string(update.Version)) {
		u.log.Info("no need to update, existing plan has either matching version or in-progress already")
		return
	}

	plan := u.toPlan(update)

	if err := replacePlan(u.ctx, u.k8sClient, &curPlan, &plan); err != nil {
		u.log.WithError(err).Error("Failed to replace plan, will retry on next update check")
		return
	}
	u.log.Info("successfully updated plan")
}

func (u *cronUpdater) Stop() {
	u.cron.Stop()
	u.cancel()
}

// needToUpdate checks the need to update. we'll create the update Plan if:
// - there's no existing plan
// - the existing plan is completed and was for another version
//
// Recreating a completed plan for the same version would roll it out again on
// each update check.
func needToUpdate(existing *apv1beta2.Plan, version string) bool {
	if existing.Name == "" {
		return true
	}

	return existing.Status.State == appc.PlanCompleted && !slices.ContainsFunc(existing.Spec.Commands, func(cmd apv1beta2.PlanCommand) bool {
		return (cmd.K0sUpdate != nil && cmd.K0sUpdate.Version == version) ||
			(cmd.AirgapUpdate != nil && cmd.AirgapUpdate.Version == version)
	})
}

// replacePlan creates the given plan, deleting the existing one first, if any.
// Completed plans are never picked up again, not even if their spec changes.
func replacePlan(ctx context.Context, client crcli.Client, existing, plan *apv1beta2.Plan) error {
	if existing.Name != "" {
		err := client.Delete(ctx, existing, crcli.Preconditions{
			UID:             &existing.UID,
			ResourceVersion: &existing.ResourceVersion,
		})
		if err != nil && !errors.IsNotFound(err) {
			return fmt.Errorf("failed to delete existing plan: %w", err)
		}
	}

	if err := client.Patch(ctx, plan, crcli.Apply, patchOpts...); err != nil {
		return fmt.Errorf("failed to create plan: %w", err)
	}

	return nil
}

func (u *cronUpdater) toPlan(nextVersion *uc.Update) apv1beta2.Plan {
	p := apv1beta2.Plan{
		TypeMeta: v1.TypeMeta{
			Kind:       "Plan",
			APIVersion: "autopilot.k0sproject.io/v1beta2",
		},
		ObjectMeta: v1.ObjectMeta{
			Name: "autopilot",
		},
		Spec: apv1beta2.PlanSpec{},
	}

	platforms := make(apv1beta2.PlanPlatformResourceURLMap)
	for osArch, url := range nextVersion.DownloadURLs["k0s"] {
		platforms[osArch] = apv1beta2.PlanResourceURL{
			URL: url,
			// TODO: Sha256 of file
		}
	}
	airgapPlatforms := make(apv1beta2.PlanPlatformResourceURLMap)
	for osArch, url := range nextVersion.DownloadURLs["airgap"] {
		airgapPlatforms[osArch] = apv1beta2.PlanResourceURL{
			URL: url,
			// TODO: Sha256 of file
		}
	}

	p.Spec.ID = strconv.FormatInt(time.Now().Unix(), 10)
	p.Spec.Timestamp = strconv.FormatInt(time.Now().Unix(), 10)

	var updateCommandFound bool
	for _, cmd := range u.updateConfig.Spec.PlanSpec.Commands {
		if cmd.K0sUpdate != nil || cmd.AirgapUpdate != nil {
			updateCommandFound = true
			break
		}
	}

	// If update command is not specified, we add a default one to update all controller and workers in the cluster
	if !updateCommandFound {
		p.Spec.Commands = append(p.Spec.Commands, apv1beta2.PlanCommand{
			K0sUpdate: &apv1beta2.PlanCommandK0sUpdate{
				Version:   string(nextVersion.Version),
				Platforms: platforms,
				Targets: apv1beta2.PlanCommandTargets{
					Controllers: apv1beta2.PlanCommandTarget{
						Discovery: apv1beta2.PlanCommandTargetDiscovery{
							Selector: &apv1beta2.PlanCommandTargetDiscoverySelector{},
						},
					},
					Workers: apv1beta2.PlanCommandTarget{
						Discovery: apv1beta2.PlanCommandTargetDiscovery{
							Selector: &apv1beta2.PlanCommandTargetDiscoverySelector{},
						},
					},
				},
			},
		})
	} else {
		for _, cmd := range u.updateConfig.Spec.PlanSpec.Commands {
			planCmd := apv1beta2.PlanCommand{}
			if cmd.K0sUpdate != nil {
				planCmd.K0sUpdate = &apv1beta2.PlanCommandK0sUpdate{
					Version:     string(nextVersion.Version),
					ForceUpdate: cmd.K0sUpdate.ForceUpdate,
					Platforms:   platforms,
					Targets:     cmd.K0sUpdate.Targets,
				}
			}
			if cmd.AirgapUpdate != nil {
				planCmd.AirgapUpdate = &apv1beta2.PlanCommandAirgapUpdate{
					Version:   string(nextVersion.Version),
					Platforms: airgapPlatforms,
					Workers:   cmd.AirgapUpdate.Workers,
				}
			}
			p.Spec.Commands = append(p.Spec.Commands, planCmd)
		}
	}

	return p
}

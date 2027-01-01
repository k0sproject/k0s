// SPDX-FileCopyrightText: 2027 k0s authors
// SPDX-License-Identifier: Apache-2.0

package v1beta2_test

import (
	"io/fs"
	"testing"

	"github.com/k0sproject/k0s/pkg/apis/autopilot/v1beta2"
	"github.com/k0sproject/k0s/pkg/autopilot/controller/plans/core"
	"github.com/k0sproject/k0s/static"

	"k8s.io/apiextensions-apiserver/pkg/apis/apiextensions"
	"k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/install"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/validation"
	"k8s.io/apiextensions-apiserver/pkg/apiserver/schema"
	"k8s.io/apiextensions-apiserver/pkg/apiserver/schema/cel"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	celconfig "k8s.io/apiserver/pkg/apis/cel"
	"sigs.k8s.io/yaml"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPlanCRD_SpecUpdates(t *testing.T) {
	validateUpdate := newPlanUpdateValidator(t)

	specChanges := map[string]func(*v1beta2.PlanSpec){
		"version and URL": func(spec *v1beta2.PlanSpec) {
			spec.Commands[0].K0sUpdate.Version = "v99.99.100"
			spec.Commands[0].K0sUpdate.Platforms["linux-amd64"] = v1beta2.PlanResourceURL{URL: "https://k0s.example.com/v99.99.100"}
		},
		"concurrency limit": func(spec *v1beta2.PlanSpec) {
			spec.Commands[0].K0sUpdate.Targets.Workers.Limits.Concurrent = 99
		},
		"ID": func(spec *v1beta2.PlanSpec) {
			spec.ID = "other-id"
		},
		"added command": func(spec *v1beta2.PlanSpec) {
			spec.Commands = append(spec.Commands, *spec.Commands[0].DeepCopy())
		},
		"removed command": func(spec *v1beta2.PlanSpec) {
			spec.Commands = []v1beta2.PlanCommand{}
		},
	}

	for _, state := range []v1beta2.PlanStateType{core.PlanSchedulableWait, core.PlanSchedulable} {
		for name, change := range specChanges {
			t.Run("rejected in state "+state.String()+"/"+name, func(t *testing.T) {
				oldPlan := newTestPlan(state)
				newPlan := oldPlan.DeepCopy()
				change(&newPlan.Spec)

				assert.ErrorContains(t, validateUpdate(t, oldPlan, newPlan), "immutable", "Spec changes should be rejected while the plan is in progress")
			})
		}
	}

	for _, state := range []v1beta2.PlanStateType{
		"",
		core.PlanCompleted,
		core.PlanWarning,
		core.PlanIncompleteTargets,
		core.PlanRestricted,
		core.PlanApplyFailed,
	} {
		for name, change := range specChanges {
			t.Run("allowed in state "+state.String()+"/"+name, func(t *testing.T) {
				oldPlan := newTestPlan(state)
				newPlan := oldPlan.DeepCopy()
				change(&newPlan.Spec)

				assert.NoError(t, validateUpdate(t, oldPlan, newPlan), "Spec changes should be allowed if the plan is not in progress")
			})
		}
	}

	t.Run("status updates allowed", func(t *testing.T) {
		assert.NoError(t, validateUpdate(t, newTestPlan(""), newTestPlan(core.PlanSchedulableWait)), "Processing of a plan should be able to start")
		assert.NoError(t, validateUpdate(t, newTestPlan(core.PlanSchedulableWait), newTestPlan(core.PlanSchedulable)), "A plan should be able to progress")
		assert.NoError(t, validateUpdate(t, newTestPlan(core.PlanSchedulableWait), newTestPlan(core.PlanCompleted)), "A plan should be able to complete")
	})
}

func newTestPlan(state v1beta2.PlanStateType) *v1beta2.Plan {
	target := v1beta2.PlanCommandTarget{
		Discovery: v1beta2.PlanCommandTargetDiscovery{
			Static: &v1beta2.PlanCommandTargetDiscoveryStatic{Nodes: []string{"node-a", "node-b"}},
		},
		Limits: v1beta2.PlanCommandTargetLimits{Concurrent: 1},
	}

	plan := &v1beta2.Plan{
		TypeMeta:   metav1.TypeMeta{APIVersion: v1beta2.GroupVersion.String(), Kind: "Plan"},
		ObjectMeta: metav1.ObjectMeta{Name: "autopilot"},
		Spec: v1beta2.PlanSpec{
			ID:        "some-id",
			Timestamp: "some-timestamp",
			Commands: []v1beta2.PlanCommand{{
				K0sUpdate: &v1beta2.PlanCommandK0sUpdate{
					Version: "v99.99.99",
					Platforms: v1beta2.PlanPlatformResourceURLMap{
						"linux-amd64": {URL: "https://k0s.example.com/v99.99.99"},
					},
					Targets: v1beta2.PlanCommandTargets{Controllers: target, Workers: target},
				},
			}},
		},
	}

	if state != "" {
		plan.Status = v1beta2.PlanStatus{
			State:    state,
			Commands: []v1beta2.PlanCommandStatus{{ID: 0, State: state}},
		}
	}

	return plan
}

// Returns a function that evaluates the validation rules of the embedded Plan
// CRD in the same way as the API server does it for updates. Fails the test if
// the API server would refuse the CRD itself, e.g. because the estimated cost
// of its validation rules is too high.
func newPlanUpdateValidator(t *testing.T) func(t *testing.T, oldPlan, newPlan *v1beta2.Plan) error {
	data, err := fs.ReadFile(static.CRDs, "autopilot/autopilot.k0sproject.io_plans.yaml")
	require.NoError(t, err)
	var versionedCRD apiextensionsv1.CustomResourceDefinition
	require.NoError(t, yaml.UnmarshalStrict(data, &versionedCRD))

	scheme := runtime.NewScheme()
	install.Install(scheme)
	scheme.Default(&versionedCRD)
	// The API server sets this when a CRD is created.
	versionedCRD.Status.StoredVersions = []string{v1beta2.GroupVersion.Version}

	var crd apiextensions.CustomResourceDefinition
	require.NoError(t, scheme.Convert(&versionedCRD, &crd, nil))
	require.NoError(t, validation.ValidateCustomResourceDefinition(t.Context(), &crd).ToAggregate(), "The API server should accept the CRD")

	crdSchema, err := apiextensions.GetSchemaForVersion(&crd, v1beta2.GroupVersion.Version)
	require.NoError(t, err)
	structural, err := schema.NewStructural(crdSchema.OpenAPIV3Schema)
	require.NoError(t, err)
	validator := cel.NewValidator(structural, true, celconfig.PerCallLimit)

	toUnstructured := func(t *testing.T, plan *v1beta2.Plan) map[string]any {
		obj, err := runtime.DefaultUnstructuredConverter.ToUnstructured(plan)
		require.NoError(t, err)
		if plan.Status.State == "" {
			// The API server drops the status when a plan is created.
			delete(obj, "status")
		}
		return obj
	}

	return func(t *testing.T, oldPlan, newPlan *v1beta2.Plan) error {
		errs, _ := validator.Validate(t.Context(), nil, structural, toUnstructured(t, newPlan), toUnstructured(t, oldPlan), celconfig.RuntimeCELCostBudget)
		return errs.ToAggregate()
	}
}

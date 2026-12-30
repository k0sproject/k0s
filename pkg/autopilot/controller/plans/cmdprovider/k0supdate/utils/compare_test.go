// SPDX-FileCopyrightText: 2022 k0s authors
// SPDX-License-Identifier: Apache-2.0

package utils

import (
	"testing"

	apv1beta2 "github.com/k0sproject/k0s/pkg/apis/autopilot/v1beta2"
	apsigv2 "github.com/k0sproject/k0s/pkg/autopilot/signaling/v2"

	"github.com/stretchr/testify/assert"
)

// TestIsSignalDataSameCommand runs tests around the `isSignalDataSameCommand` function.
func TestIsSignalDataSameCommand(t *testing.T) {
	var tests = []struct {
		name       string
		command    apv1beta2.PlanCommandStatus
		signalData apsigv2.SignalData
		same       bool
	}{
		{
			"Same",
			apv1beta2.PlanCommandStatus{
				K0sUpdate: &apv1beta2.PlanCommandK0sUpdateStatus{},
			},
			apsigv2.SignalData{
				Command: apsigv2.Command{
					K0sUpdate: &apsigv2.CommandK0sUpdate{},
				},
			},
			true,
		},
		{
			"NotSameSignalDataNil",
			apv1beta2.PlanCommandStatus{
				K0sUpdate: &apv1beta2.PlanCommandK0sUpdateStatus{},
			},
			apsigv2.SignalData{
				Command: apsigv2.Command{},
			},
			false,
		},
		{
			"NotSameCommandNil",
			apv1beta2.PlanCommandStatus{},
			apsigv2.SignalData{
				Command: apsigv2.Command{
					K0sUpdate: &apsigv2.CommandK0sUpdate{},
				},
			},
			false,
		},
		{
			"NotSameSignalData",
			apv1beta2.PlanCommandStatus{
				K0sUpdate: &apv1beta2.PlanCommandK0sUpdateStatus{},
			},
			apsigv2.SignalData{
				Command: apsigv2.Command{
					AirgapUpdate: &apsigv2.CommandAirgapUpdate{},
				},
			},
			false,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			assert.Equal(t, test.same, IsSignalDataSameCommand(test.command, test.signalData))
		})
	}
}

// TestIsSignalDataStatusDifferent runs tests around the `isSignalDataStatusDifferent` function.
func TestIsSignalDataStatusDifferent(t *testing.T) {
	var tests = []struct {
		name             string
		signalNode       apv1beta2.PlanCommandTargetStatus
		signalDataStatus *apsigv2.Status
		different        bool
	}{
		{
			"Different",
			apv1beta2.PlanCommandTargetStatus{
				State: "foo",
			},
			&apsigv2.Status{
				Status: "oof",
			},
			true,
		},
		{
			"Same",
			apv1beta2.PlanCommandTargetStatus{
				State: "foo",
			},
			&apsigv2.Status{
				Status: "foo",
			},
			false,
		},
		{
			"NilStatus",
			apv1beta2.PlanCommandTargetStatus{
				State: "foo",
			},
			nil,
			false,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			assert.Equal(t, test.different, IsSignalDataStatusDifferent(test.signalNode, test.signalDataStatus))
		})
	}
}

func TestIsSignalDataForCommand(t *testing.T) {
	cmdID := 123
	otherCmdID := 456

	marshalSignal := func(t *testing.T, sd apsigv2.SignalData) map[string]string {
		t.Helper()
		ann := map[string]string{}
		assert.NoError(t, sd.Marshal(ann))
		return ann
	}

	k0sCmdStatus := apv1beta2.PlanCommandStatus{
		ID:        cmdID,
		K0sUpdate: &apv1beta2.PlanCommandK0sUpdateStatus{},
	}

	validK0sUpdate := &apsigv2.CommandK0sUpdate{
		URL:     "https://k0s.example.com/downloads/k0s-v99.99.99-theOS-theArch",
		Version: "v99.99.99",
		Sha256:  "1234567890abcdef1234567890abcdef1234567890abcdef1234567890abcdef",
	}
	validAirgapUpdate := &apsigv2.CommandAirgapUpdate{
		URL:     "https://k0s.example.com/downloads/k0s-v99.99.99-theOS-theArch",
		Version: "v99.99.99",
		Sha256:  "1234567890abcdef1234567890abcdef1234567890abcdef1234567890abcdef",
	}

	tests := []struct {
		name        string
		annotations map[string]string
		planID      string
		cmdStatus   apv1beta2.PlanCommandStatus
		expected    bool
	}{
		{
			name: "MatchingK0sUpdateAndCommandID",
			annotations: marshalSignal(t, apsigv2.SignalData{
				PlanID:  "plan-1",
				Created: "2026-01-01T00:00:00Z",
				Command: apsigv2.Command{
					ID:        &cmdID,
					K0sUpdate: validK0sUpdate,
				},
			}),
			planID:    "plan-1",
			cmdStatus: k0sCmdStatus,
			expected:  true,
		},
		{
			name: "MatchingAirgapUpdateAndCommandID",
			annotations: marshalSignal(t, apsigv2.SignalData{
				PlanID:  "plan-1",
				Created: "2026-01-01T00:00:00Z",
				Command: apsigv2.Command{
					ID:           &cmdID,
					AirgapUpdate: validAirgapUpdate,
				},
			}),
			planID: "plan-1",
			cmdStatus: apv1beta2.PlanCommandStatus{
				ID:           cmdID,
				AirgapUpdate: &apv1beta2.PlanCommandAirgapUpdateStatus{},
			},
			expected: true,
		},
		{
			name:        "NoSignalingAnnotations",
			annotations: nil,
			planID:      "plan-1",
			cmdStatus:   k0sCmdStatus,
			expected:    false,
		},
		{
			name: "MalformedSignalingAnnotations",
			annotations: map[string]string{
				"k0sproject.io/autopilot-signal-version": apsigv2.Version,
				"k0sproject.io/autopilot-signal-data":    "{not-valid-json",
			},
			planID:    "plan-1",
			cmdStatus: k0sCmdStatus,
			expected:  false,
		},
		{
			name: "DifferentPlanID",
			annotations: marshalSignal(t, apsigv2.SignalData{
				PlanID:  "other-plan",
				Created: "2026-01-01T00:00:00Z",
				Command: apsigv2.Command{
					ID:        &cmdID,
					K0sUpdate: validK0sUpdate,
				},
			}),
			planID:    "plan-1",
			cmdStatus: k0sCmdStatus,
			expected:  false,
		},
		{
			name: "DifferentCommandType",
			annotations: marshalSignal(t, apsigv2.SignalData{
				PlanID:  "plan-1",
				Created: "2026-01-01T00:00:00Z",
				Command: apsigv2.Command{
					ID:           &cmdID,
					AirgapUpdate: validAirgapUpdate,
				},
			}),
			planID:    "plan-1",
			cmdStatus: k0sCmdStatus,
			expected:  false,
		},
		{
			name: "DifferentCommandID",
			annotations: marshalSignal(t, apsigv2.SignalData{
				PlanID:  "plan-1",
				Created: "2026-01-01T00:00:00Z",
				Command: apsigv2.Command{
					ID:        &otherCmdID,
					K0sUpdate: validK0sUpdate,
				},
			}),
			planID:    "plan-1",
			cmdStatus: k0sCmdStatus,
			expected:  false,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			assert.Equal(t, test.expected, IsSignalDataForCommand(test.annotations, test.planID, test.cmdStatus))
		})
	}
}

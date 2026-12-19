// SPDX-FileCopyrightText: 2026 k0s authors
// SPDX-License-Identifier: Apache-2.0

package common

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/k0sproject/k0s/pkg/component/status"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/wait"
)

// WaitForCNICondition polls `k0s status` on the given controller until its
// CNIReady condition has the given status and reason. The condition goes
// through other states, e.g. False/NotFound, until the manifests are applied.
func (s *BootlooseSuite) WaitForCNICondition(idx int, want corev1.ConditionStatus, reason string) {
	ctx, cancel := context.WithTimeout(s.Context(), 2*time.Minute)
	defer cancel()

	var last string
	err := wait.PollUntilContextCancel(ctx, 1*time.Second, true, func(ctx context.Context) (bool, error) {
		out, err := s.RunCommandController(idx, s.K0sFullPath+" status -o json")
		if err != nil {
			last = err.Error()
			return false, nil
		}

		var info status.K0sStatus
		if err := json.Unmarshal([]byte(out), &info); err != nil {
			last = err.Error()
			return false, nil
		}

		for _, c := range info.Conditions {
			if c.Type == "CNIReady" {
				last = fmt.Sprintf("%s/%s: %s", c.Status, c.Reason, c.Message)
				return c.Status == want && c.Reason == reason, nil
			}
		}
		last = "no CNIReady condition"
		return false, nil
	})
	s.Require().NoError(err, "CNIReady never became %s/%s, last seen: %s", want, reason, last)
	s.T().Logf("CNIReady is %s/%s", want, reason)
}

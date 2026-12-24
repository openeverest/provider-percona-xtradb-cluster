// Copyright (C) 2026 The OpenEverest Contributors
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
// http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package provider

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestDefaultSpecSetsProbes guards against regressing to leaving the PXC and
// HAProxy probe fields unset. When unset, this provider's server-side apply
// never takes ownership of them, so a cluster adopted from Everest v1 (or
// any other previous owner) keeps whatever stale probe tuning that owner
// left behind — e.g. an observed v1 LivenessProbes.timeoutSeconds of 450s,
// which let a liveness probe poll a hung/still-starting mysqld for minutes
// instead of failing it quickly, turning a normally ~1 minute rollout into
// an outage of close to 12 minutes. Setting sane, non-zero values here every
// Sync ensures a stale inherited value is always overwritten.
func TestDefaultSpecSetsProbes(t *testing.T) {
	spec := defaultSpec()

	require.NotNil(t, spec.PXC)
	require.NotNil(t, spec.PXC.PodSpec)
	require.NotZero(t, spec.PXC.LivenessProbes.TimeoutSeconds, "PXC liveness probe timeout must be set so it can't inherit a stale value")
	require.NotZero(t, spec.PXC.LivenessProbes.InitialDelaySeconds)
	require.NotZero(t, spec.PXC.ReadinessProbes.TimeoutSeconds)
	require.NotZero(t, spec.PXC.ReadinessProbes.InitialDelaySeconds)

	require.NotNil(t, spec.HAProxy)
	require.NotZero(t, spec.HAProxy.LivenessProbes.TimeoutSeconds, "HAProxy liveness probe timeout must be set so it can't inherit a stale value")
	require.NotZero(t, spec.HAProxy.LivenessProbes.InitialDelaySeconds)
	require.NotZero(t, spec.HAProxy.ReadinessProbes.TimeoutSeconds)
	require.NotZero(t, spec.HAProxy.ReadinessProbes.InitialDelaySeconds)
}


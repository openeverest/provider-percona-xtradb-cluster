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
	"github.com/openeverest/openeverest/v2/provider-runtime/controller"
	pxcv1 "github.com/percona/percona-xtradb-cluster-operator/pkg/apis/pxc/v1"
)

// MaintenanceRollingRestart promises that connections merely blip and
// reconnect while nodes restart one at a time, with high availability
// preserved throughout (see api/core/v1alpha1.MaintenanceRollingRestart).
// That only holds when a second node is up to take over while the first one
// restarts. With a single running PXC node, or a single running proxy pod,
// that one instance restarting IS the outage: writes fail for as long as the
// pod takes to come back, which is exactly MaintenanceDowntime's "service
// unavailable for a window; writes pause until the action completes" -- so
// that is what gets reported instead, letting the owner weigh a real outage
// window rather than being told to expect a brief blip.
//
// The two functions below classify by what the action actually restarts,
// read off the live cluster (not the desired spec a Sync in progress hasn't
// applied yet, since that's what will actually be rolled if the action
// proceeds this pass):
//   - engineRestartSeverity: actions that roll only the PXC (engine) pods --
//     the mysqld_exporter sidecar image.
//   - crVersionSeverity: the crVersion bump, which the operator applies to
//     the PXC and the enabled proxy (HAProxy or ProxySQL) pods alike, so it
//     rolls the engine and (when enabled) the proxy together; either one
//     running a single replica turns it into an outage.

// engineRestartSeverity classifies an action that rolls only the PXC pods.
func engineRestartSeverity(live *pxcv1.PerconaXtraDBCluster) controller.MaintenanceSeverity {
	if engineSize(live) <= 1 {
		return controller.MaintenanceDowntime
	}
	return controller.MaintenanceRollingRestart
}

// crVersionSeverity classifies the crVersion bump, which rolls the PXC and
// (when enabled) the proxy pods together: either one running a single
// replica turns the bump into an outage for whatever it fronts.
func crVersionSeverity(live *pxcv1.PerconaXtraDBCluster) controller.MaintenanceSeverity {
	if engineSize(live) <= 1 {
		return controller.MaintenanceDowntime
	}
	if proxyEnabled(live) && proxySize(live) <= 1 {
		return controller.MaintenanceDowntime
	}
	return controller.MaintenanceRollingRestart
}

// engineSize returns the live cluster's PXC node count. Unset (no cluster
// yet, no PodSpec, or a zero/negative Size) counts as 1: Sync always sets
// this once the cluster exists, so unset means we cannot confirm HA holds,
// and the no-failover-target case must be assumed rather than the best one.
func engineSize(live *pxcv1.PerconaXtraDBCluster) int32 {
	if live == nil || live.Spec.PXC == nil || live.Spec.PXC.PodSpec == nil || live.Spec.PXC.Size <= 0 {
		return 1
	}
	return live.Spec.PXC.Size
}

// proxyEnabled reports whether the live cluster runs a proxy (HAProxy or
// ProxySQL).
func proxyEnabled(live *pxcv1.PerconaXtraDBCluster) bool {
	return live != nil && (live.Spec.HAProxyEnabled() || live.Spec.ProxySQLEnabled())
}

// proxySize returns the live cluster's enabled proxy pod count, unset
// counting as 1 for the same reason as engineSize. Callers must check
// proxyEnabled first: an unused action requested while the proxy is disabled
// would otherwise be misclassified by a stale/unset size.
func proxySize(live *pxcv1.PerconaXtraDBCluster) int32 {
	if live == nil {
		return 1
	}
	switch {
	case live.Spec.HAProxyEnabled():
		if live.Spec.HAProxy.Size <= 0 {
			return 1
		}
		return live.Spec.HAProxy.Size
	case live.Spec.ProxySQLEnabled():
		if live.Spec.ProxySQL.Size <= 0 {
			return 1
		}
		return live.Spec.ProxySQL.Size
	default:
		return 1
	}
}

// restartEffect words what a pod restart at severity means for the owner. The
// owner reads it when deciding whether to approve, so it must not promise a
// rolling restart when there is no failover target.
func restartEffect(severity controller.MaintenanceSeverity) string {
	if severity == controller.MaintenanceDowntime {
		return "causes downtime while the pods restart"
	}
	return "causes a brief rolling restart"
}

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

	corev1alpha1 "github.com/openeverest/openeverest/v2/api/core/v1alpha1"
	pxcv1 "github.com/percona/percona-xtradb-cluster-operator/pkg/apis/pxc/v1"
	"github.com/stretchr/testify/assert"
)

func pxcWithSizes(engineSize int32, haproxySize, proxySQLSize *int32) *pxcv1.PerconaXtraDBCluster {
	cluster := &pxcv1.PerconaXtraDBCluster{
		Spec: pxcv1.PerconaXtraDBClusterSpec{
			PXC: &pxcv1.PXCSpec{PodSpec: &pxcv1.PodSpec{Size: engineSize}},
		},
	}
	if haproxySize != nil {
		cluster.Spec.HAProxy = &pxcv1.HAProxySpec{PodSpec: pxcv1.PodSpec{Enabled: true, Size: *haproxySize}}
	}
	if proxySQLSize != nil {
		cluster.Spec.ProxySQL = &pxcv1.ProxySQLSpec{PodSpec: pxcv1.PodSpec{Enabled: true, Size: *proxySQLSize}}
	}
	return cluster
}

func int32p(v int32) *int32 { return &v }

func TestEngineRestartSeverity(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		live    *pxcv1.PerconaXtraDBCluster
		wantSev corev1alpha1.MaintenanceSeverity
	}{
		{name: "no cluster yet is treated as a single node", live: nil, wantSev: corev1alpha1.MaintenanceDowntime},
		{name: "single node has no failover target", live: pxcWithSizes(1, nil, nil), wantSev: corev1alpha1.MaintenanceDowntime},
		{name: "zero size has no failover target", live: pxcWithSizes(0, nil, nil), wantSev: corev1alpha1.MaintenanceDowntime},
		{name: "two nodes can fail over", live: pxcWithSizes(2, nil, nil), wantSev: corev1alpha1.MaintenanceRollingRestart},
		{name: "three nodes can fail over", live: pxcWithSizes(3, nil, nil), wantSev: corev1alpha1.MaintenanceRollingRestart},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := engineRestartSeverity(tt.live)
			assert.Equal(t, tt.wantSev, got)
		})
	}
}

func TestCrVersionSeverity(t *testing.T) {
	t.Parallel()

	t.Run("HA engine, HA HAProxy: rolling restart", func(t *testing.T) {
		t.Parallel()
		got := crVersionSeverity(pxcWithSizes(3, int32p(2), nil))
		assert.Equal(t, corev1alpha1.MaintenanceRollingRestart, got)
	})

	t.Run("single engine node: downtime, regardless of proxy", func(t *testing.T) {
		t.Parallel()
		got := crVersionSeverity(pxcWithSizes(1, int32p(2), nil))
		assert.Equal(t, corev1alpha1.MaintenanceDowntime, got)
	})

	t.Run("single HAProxy pod fronting an HA engine: downtime", func(t *testing.T) {
		t.Parallel()
		got := crVersionSeverity(pxcWithSizes(3, int32p(1), nil))
		assert.Equal(t, corev1alpha1.MaintenanceDowntime, got)
	})

	t.Run("single ProxySQL pod fronting an HA engine: downtime", func(t *testing.T) {
		t.Parallel()
		got := crVersionSeverity(pxcWithSizes(3, nil, int32p(1)))
		assert.Equal(t, corev1alpha1.MaintenanceDowntime, got)
	})

	t.Run("no proxy enabled does not force downtime on its own", func(t *testing.T) {
		t.Parallel()
		got := crVersionSeverity(pxcWithSizes(3, nil, nil))
		assert.Equal(t, corev1alpha1.MaintenanceRollingRestart, got)
	})
}


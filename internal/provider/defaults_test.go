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

	apicommon "github.com/openeverest/openeverest/v2/api/common/v1alpha1"
	corev1alpha1 "github.com/openeverest/openeverest/v2/api/core/v1alpha1"
	pxcv1 "github.com/percona/percona-xtradb-cluster-operator/pkg/apis/pxc/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/openeverest/provider-percona-xtradb-cluster/internal/common"
)

// resources returns limits of cpu and memory with no requests, parsed
// independently of the code under test.
func resources(cpu, memory string) corev1.ResourceRequirements {
	return corev1.ResourceRequirements{Limits: corev1.ResourceList{
		corev1.ResourceCPU:    resource.MustParse(cpu),
		corev1.ResourceMemory: resource.MustParse(memory),
	}}
}

// TestGAValues pins the values Sync uses for unset fields. They are frozen from
// this provider's first release built for v2.0.0 until the release that
// declares them as Provider defaults (spec 015, §4.13).
// TestDefaultSourcesAgree checks that topology.yaml carries the same ones.
func TestGAValues(t *testing.T) {
	t.Parallel()

	spec := defaultSpec()
	assert.Equal(t, int32(3), spec.PXC.Size, "engine replicas")
	assert.Equal(t, int32(3), spec.HAProxy.Size, "proxy replicas")
	assert.Equal(t, resource.MustParse("25Gi"),
		spec.PXC.VolumeSpec.PersistentVolumeClaim.Resources.Requests[corev1.ResourceStorage], "engine storage")

	assert.Equal(t, int32(3), defaultEngineReplicas)
	assert.Equal(t, int32(3), defaultProxyReplicas)
	assert.Equal(t, resources("1", "3Gi"), defaultEngineResources())
	assert.Equal(t, common.ProxyTypeHAProxy, defaultProxyType)
	assert.Equal(t, resources("200m", "200Mi"), defaultProxyResources(), "the same whatever the proxy type")
	assert.Equal(t, "2Gi", defaultProxySQLStorageSize)
}

func TestApplyEngineSizing(t *testing.T) {
	t.Parallel()

	gp3 := "gp3"
	tests := []struct {
		name          string
		engine        corev1alpha1.ComponentSpec
		wantResources corev1.ResourceRequirements
		wantSize      string
		wantClass     *string
	}{
		{
			name:          "unset resources and storage get the defaults",
			wantResources: resources("1", "3Gi"),
			wantSize:      "25Gi",
		},
		{
			// resources is defaultable: {} is a value, "no limits", that the
			// default never overrides.
			name:          "empty resources means no requests or limits",
			engine:        corev1alpha1.ComponentSpec{Resources: &corev1.ResourceRequirements{}},
			wantResources: corev1.ResourceRequirements{},
			wantSize:      "25Gi",
		},
		{
			name: "set resources are used verbatim",
			engine: corev1alpha1.ComponentSpec{Resources: &corev1.ResourceRequirements{
				Limits: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("8Gi")},
			}},
			wantResources: corev1.ResourceRequirements{
				Limits: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("8Gi")},
			},
			wantSize: "25Gi",
		},
		{
			// storage is defaulted per leaf: {} still gets the default size.
			name:          "empty storage gets the default size",
			engine:        corev1alpha1.ComponentSpec{Storage: &corev1alpha1.Storage{}},
			wantResources: resources("1", "3Gi"),
			wantSize:      "25Gi",
		},
		{
			name:          "storage with only a class gets the default size",
			engine:        corev1alpha1.ComponentSpec{Storage: &corev1alpha1.Storage{StorageClass: &gp3}},
			wantResources: resources("1", "3Gi"),
			wantSize:      "25Gi",
			wantClass:     &gp3,
		},
		{
			name:          "set storage size is used",
			engine:        corev1alpha1.ComponentSpec{Storage: &corev1alpha1.Storage{Size: resource.MustParse("100Gi")}},
			wantResources: resources("1", "3Gi"),
			wantSize:      "100Gi",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			pod := defaultSpec().PXC.PodSpec
			applyEngineSizing(pod, tt.engine)

			assert.Equal(t, tt.wantResources, pod.Resources)
			require.NotNil(t, pod.VolumeSpec)
			require.NotNil(t, pod.VolumeSpec.PersistentVolumeClaim)
			pvc := pod.VolumeSpec.PersistentVolumeClaim
			assert.Equal(t, resource.MustParse(tt.wantSize), pvc.Resources.Requests[corev1.ResourceStorage])
			assert.Equal(t, tt.wantClass, pvc.StorageClassName)
		})
	}
}

func TestProxyTypeOf(t *testing.T) {
	t.Parallel()

	assert.Equal(t, common.ProxyTypeHAProxy, proxyTypeOf(corev1alpha1.ComponentSpec{}))
	assert.Equal(t, common.ProxyTypeHAProxy, proxyTypeOf(corev1alpha1.ComponentSpec{Type: common.ProxyTypeHAProxy}))
	assert.Equal(t, common.ProxyTypeProxySQL, proxyTypeOf(corev1alpha1.ComponentSpec{Type: common.ProxyTypeProxySQL}))
}

func TestProxyResources(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		set  *corev1.ResourceRequirements
		want corev1.ResourceRequirements
	}{
		{
			name: "unset falls back to the default",
			want: resources("200m", "200Mi"),
		},
		{
			// resources is defaultable: {} means no requests or limits.
			name: "empty resources means no requests or limits",
			set:  &corev1.ResourceRequirements{},
			want: corev1.ResourceRequirements{},
		},
		{
			name: "Instance resources are used verbatim",
			set: &corev1.ResourceRequirements{
				Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1")},
				Limits:   corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("2")},
			},
			want: corev1.ResourceRequirements{
				Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1")},
				Limits:   corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("2")},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := proxyResources(corev1alpha1.ComponentSpec{Resources: tt.set})
			assert.Equal(t, tt.want, got)
		})
	}
}

// TestDefaultEngineSizing pins what the default engine resources size: the
// "small" my.cnf, as in v1, and the smallest PMM client.
func TestDefaultEngineSizing(t *testing.T) {
	t.Parallel()

	res := engineResources(corev1alpha1.ComponentSpec{})
	assert.Equal(t, pxcConfigSizeSmall, defaultConfigurationForEngine(defaultEngineReplicas, &res))

	pmm, err := pmmResources(&res, nil)
	require.NoError(t, err)
	assert.Equal(t, pmmRequestsSmall, pmm.Requests)
}

func TestApplyScheduling(t *testing.T) {
	t.Parallel()

	podLabels := map[string]string{"app.kubernetes.io/component": "pxc"}
	userAffinity := &corev1.Affinity{NodeAffinity: &corev1.NodeAffinity{}}
	spread := []corev1.TopologySpreadConstraint{{MaxSkew: 1, TopologyKey: corev1.LabelTopologyZone}}

	t.Run("unset gets v1's preferred anti-affinity, selecting the component's pods", func(t *testing.T) {
		t.Parallel()
		pod := &pxcv1.PodSpec{}
		applyScheduling(pod, nil, podLabels)

		require.NotNil(t, pod.Affinity)
		require.NotNil(t, pod.Affinity.Advanced)
		anti := pod.Affinity.Advanced.PodAntiAffinity
		require.NotNil(t, anti)
		assert.Empty(t, anti.RequiredDuringSchedulingIgnoredDuringExecution, "must schedule on a single node")
		require.Len(t, anti.PreferredDuringSchedulingIgnoredDuringExecution, 1)
		term := anti.PreferredDuringSchedulingIgnoredDuringExecution[0]
		assert.Equal(t, int32(1), term.Weight)
		assert.Equal(t, corev1.LabelHostname, term.PodAffinityTerm.TopologyKey)
		assert.Equal(t, podLabels, term.PodAffinityTerm.LabelSelector.MatchLabels)
		assert.Nil(t, pod.TopologySpreadConstraints)
	})

	t.Run("empty policy means no affinity", func(t *testing.T) {
		t.Parallel()
		pod := &pxcv1.PodSpec{}
		applyScheduling(pod, &apicommon.SchedulingPolicy{}, podLabels)

		require.NotNil(t, pod.Affinity)
		assert.Nil(t, pod.Affinity.Advanced)
		require.NotNil(t, pod.Affinity.TopologyKey)
		assert.Equal(t, pxcv1.AffinityTopologyKeyOff, *pod.Affinity.TopologyKey)
		assert.Nil(t, pod.TopologySpreadConstraints)
	})

	t.Run("a policy with only spread constraints replaces the default affinity", func(t *testing.T) {
		t.Parallel()
		pod := &pxcv1.PodSpec{}
		applyScheduling(pod, &apicommon.SchedulingPolicy{TopologySpreadConstraints: &spread}, podLabels)

		assert.Equal(t, pxcv1.AffinityTopologyKeyOff, *pod.Affinity.TopologyKey)
		require.Len(t, pod.TopologySpreadConstraints, 1)
	})

	t.Run("the user's affinity is used as is", func(t *testing.T) {
		t.Parallel()
		pod := &pxcv1.PodSpec{}
		applyScheduling(pod, &apicommon.SchedulingPolicy{Affinity: userAffinity}, podLabels)

		assert.Equal(t, userAffinity, pod.Affinity.Advanced)
	})
}

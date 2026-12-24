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

// TestShapeDefaults pins the values Sync uses for unset shape fields. They
// are frozen from this provider's first release built for v2.0.0.
// TestDefaultSourcesAgree checks that topology.yaml carries the same ones.
func TestShapeDefaults(t *testing.T) {
	t.Parallel()

	spec := defaultSpec()
	assert.Equal(t, int32(3), spec.PXC.Size, "engine replicas")
	assert.Equal(t, int32(3), spec.HAProxy.Size, "proxy replicas")
	assert.Empty(t, spec.PXC.VolumeSpec.PersistentVolumeClaim.Resources.Requests, "no default engine size")
	assert.Empty(t, spec.PXC.Resources, "no default engine resources")

	assert.Equal(t, int32(3), defaultEngineReplicas)
	assert.Equal(t, int32(3), defaultProxyReplicas)
	assert.Equal(t, common.ProxyTypeHAProxy, defaultProxyType)
	assert.Equal(t, "2Gi", defaultProxySQLStorageSize)
	assert.Equal(t, "6Gi", legacyEngineStorageSize, "the pre-GA fallback legacy Instances keep")
}

func TestApplyEngineSizing(t *testing.T) {
	t.Parallel()

	gp3 := "gp3"
	limits8Gi := &corev1.ResourceRequirements{Limits: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("8Gi")}}
	tests := []struct {
		name          string
		engine        corev1alpha1.ComponentSpec
		wantResources corev1.ResourceRequirements
		wantSize      string
		wantClass     *string
	}{
		{
			name:     "unset resources mean no requests or limits",
			engine:   corev1alpha1.ComponentSpec{Storage: &corev1alpha1.Storage{Size: resource.MustParse("25Gi")}},
			wantSize: "25Gi",
		},
		{
			name: "empty resources are the same as unset",
			engine: corev1alpha1.ComponentSpec{
				Resources: &corev1.ResourceRequirements{},
				Storage:   &corev1alpha1.Storage{Size: resource.MustParse("25Gi")},
			},
			wantSize: "25Gi",
		},
		{
			name: "set resources are used verbatim",
			engine: corev1alpha1.ComponentSpec{
				Resources: limits8Gi,
				Storage:   &corev1alpha1.Storage{Size: resource.MustParse("100Gi")},
			},
			wantResources: *limits8Gi,
			wantSize:      "100Gi",
		},
		{
			name: "the storage class is used",
			engine: corev1alpha1.ComponentSpec{
				Storage: &corev1alpha1.Storage{Size: resource.MustParse("25Gi"), StorageClass: &gp3},
			},
			wantSize:  "25Gi",
			wantClass: &gp3,
		},
		{
			// Only a legacy Instance has no size; Sync fills it from the
			// current volumes (legacyEngineStorage).
			name:      "no size is left for the legacy path",
			engine:    corev1alpha1.ComponentSpec{Storage: &corev1alpha1.Storage{StorageClass: &gp3}},
			wantClass: &gp3,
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
			size, ok := pvc.Resources.Requests[corev1.ResourceStorage]
			if tt.wantSize == "" {
				assert.False(t, ok, "no size")
			} else {
				assert.Equal(t, resource.MustParse(tt.wantSize), size)
			}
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
		{name: "unset means no requests or limits"},
		{
			name: "empty resources are the same as unset",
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

// TestUnsizedEngineConfiguration pins what an engine without resources gets,
// as before the provider stopped defaulting them: the "tiny" my.cnf (no
// memory limit to size it from) and the smallest PMM client.
func TestUnsizedEngineConfiguration(t *testing.T) {
	t.Parallel()

	res := engineResources(corev1alpha1.ComponentSpec{})
	assert.Equal(t, pxcConfigSizeTiny, defaultConfigurationForEngine(defaultEngineReplicas, &res))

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

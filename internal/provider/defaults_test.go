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
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/openeverest/provider-percona-xtradb-cluster/internal/common"
)

// resources returns requests and limits both set to cpu and memory, parsed
// independently of the code under test.
func resources(cpu, memory string) corev1.ResourceRequirements {
	return corev1.ResourceRequirements{
		Requests: corev1.ResourceList{
			corev1.ResourceCPU:    resource.MustParse(cpu),
			corev1.ResourceMemory: resource.MustParse(memory),
		},
		Limits: corev1.ResourceList{
			corev1.ResourceCPU:    resource.MustParse(cpu),
			corev1.ResourceMemory: resource.MustParse(memory),
		},
	}
}

// TestGAValues pins the values Sync uses for unset fields. They are frozen from
// v2.0.0 GA until the release that declares them as Provider defaults (spec
// 015, §4.13), and must equal the defaults: blocks and uiSchema defaultValues
// in definition/topologies/cluster/topology.yaml.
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
	assert.Equal(t, resources("200m", "200Mi"), defaultProxyResources(common.ProxyTypeHAProxy))
	assert.Equal(t, resources("600m", "1Gi"), defaultProxyResources(common.ProxyTypeProxySQL))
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
		name      string
		proxyType string
		set       *corev1.ResourceRequirements
		want      corev1.ResourceRequirements
	}{
		{
			name:      "unset falls back to the HAProxy default",
			proxyType: common.ProxyTypeHAProxy,
			want:      resources("200m", "200Mi"),
		},
		{
			name:      "unset falls back to the ProxySQL default",
			proxyType: common.ProxyTypeProxySQL,
			want:      resources("600m", "1Gi"),
		},
		{
			// resources is defaultable: {} means no requests or limits.
			name:      "empty resources means no requests or limits",
			proxyType: common.ProxyTypeHAProxy,
			set:       &corev1.ResourceRequirements{},
			want:      corev1.ResourceRequirements{},
		},
		{
			name:      "Instance resources are used verbatim",
			proxyType: common.ProxyTypeProxySQL,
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
			got := proxyResources(corev1alpha1.ComponentSpec{Resources: tt.set}, tt.proxyType)
			assert.Equal(t, tt.want, got)
		})
	}
}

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
	"context"
	"testing"

	corev1alpha1 "github.com/openeverest/openeverest/v2/api/core/v1alpha1"
	"github.com/openeverest/openeverest/v2/provider-runtime/controller"
	pxcv1 "github.com/percona/percona-xtradb-cluster-operator/pkg/apis/pxc/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

const (
	proxyResourcesTestInstance  = "db"
	proxyResourcesTestNamespace = "team-a"
)

// proxyResourcesContext returns the context of an Instance named
// proxyResourcesTestInstance; objs are what else the cluster holds, such as
// an existing PerconaXtraDBCluster.
func proxyResourcesContext(t *testing.T, objs ...client.Object) *controller.Context {
	t.Helper()

	scheme := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(scheme))
	require.NoError(t, appsv1.AddToScheme(scheme))
	require.NoError(t, corev1alpha1.AddToScheme(scheme))
	require.NoError(t, pxcv1.SchemeBuilder.AddToScheme(scheme))

	in := &corev1alpha1.Instance{
		ObjectMeta: metav1.ObjectMeta{Name: proxyResourcesTestInstance, Namespace: proxyResourcesTestNamespace, UID: "instance-uid"},
	}

	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(append(objs, in)...).Build()
	return controller.NewContext(context.Background(), cl, in, "percona-xtradb-cluster")
}

func existingPXCWithProxySQLVolume(volumeSpec *pxcv1.VolumeSpec) *pxcv1.PerconaXtraDBCluster {
	return &pxcv1.PerconaXtraDBCluster{
		ObjectMeta: metav1.ObjectMeta{Name: proxyResourcesTestInstance, Namespace: proxyResourcesTestNamespace},
		Spec: pxcv1.PerconaXtraDBClusterSpec{
			ProxySQL: &pxcv1.ProxySQLSpec{
				PodSpec: pxcv1.PodSpec{VolumeSpec: volumeSpec},
			},
		},
	}
}

func TestProxyResources(t *testing.T) {
	t.Parallel()

	t.Run("unset falls back to the provider default", func(t *testing.T) {
		t.Parallel()
		got := proxyResources(corev1alpha1.ComponentSpec{})
		assert.Equal(t, defaultProxyResources(), got)
	})

	t.Run("Instance resources are used verbatim", func(t *testing.T) {
		t.Parallel()
		want := &corev1.ResourceRequirements{
			Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1")},
			Limits:   corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("2")},
		}
		got := proxyResources(corev1alpha1.ComponentSpec{Resources: want})
		assert.Equal(t, *want, got)
	})
}

func TestBuildProxySQLPVC(t *testing.T) {
	t.Parallel()

	gp2 := "gp2"
	engineClass := "engine-class"
	noClass := ""

	tests := []struct {
		name               string
		storage            *corev1alpha1.Storage
		existing           *corev1.PersistentVolumeClaimSpec
		engineStorageClass *string
		wantSize           string
		wantClass          *string
	}{
		{
			name:     "new cluster defaults to 2Gi with no storage class",
			wantSize: "2Gi",
		},
		{
			name:               "new cluster falls back to the engine's storage class",
			engineStorageClass: &engineClass,
			wantSize:           "2Gi",
			wantClass:          &engineClass,
		},
		{
			name:      "an explicit proxy storage class wins over the engine's",
			storage:   &corev1alpha1.Storage{StorageClass: &gp2},
			wantSize:  "2Gi",
			wantClass: &gp2,
		},
		{
			name:     "an explicit size is honored",
			storage:  &corev1alpha1.Storage{Size: resource.MustParse("10Gi")},
			wantSize: "10Gi",
		},
		{
			name: "size can only grow",
			storage: &corev1alpha1.Storage{
				Size: resource.MustParse("1Gi"),
			},
			existing: &corev1.PersistentVolumeClaimSpec{
				Resources: corev1.VolumeResourceRequirements{
					Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("5Gi")},
				},
			},
			wantSize: "5Gi",
		},
		{
			name: "growing beyond the existing size is honored",
			storage: &corev1alpha1.Storage{
				Size: resource.MustParse("10Gi"),
			},
			existing: &corev1.PersistentVolumeClaimSpec{
				Resources: corev1.VolumeResourceRequirements{
					Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("5Gi")},
				},
			},
			wantSize: "10Gi",
		},
		{
			name:     "an existing claim with no class set ignores a new proxy class",
			storage:  &corev1alpha1.Storage{StorageClass: &gp2},
			existing: &corev1.PersistentVolumeClaimSpec{},
			wantSize: "2Gi",
		},
		{
			name:               "an existing claim with an explicitly empty class ignores the engine class",
			existing:           &corev1.PersistentVolumeClaimSpec{StorageClassName: &noClass},
			engineStorageClass: &engineClass,
			wantSize:           "2Gi",
			wantClass:          &noClass,
		},
		{
			name: "an existing storage class is never replaced",
			storage: &corev1alpha1.Storage{
				StorageClass: &gp2,
			},
			existing: &corev1.PersistentVolumeClaimSpec{
				StorageClassName: &engineClass,
			},
			wantSize:  "2Gi",
			wantClass: &engineClass,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := buildProxySQLPVC(tt.storage, tt.existing, tt.engineStorageClass)
			require.NotNil(t, got)
			gotSize := got.Resources.Requests[corev1.ResourceStorage]
			wantSize := resource.MustParse(tt.wantSize)
			assert.Zero(t, gotSize.Cmp(wantSize), "got %s, want %s", gotSize.String(), wantSize.String())
			if tt.wantClass == nil {
				assert.Nil(t, got.StorageClassName)
			} else {
				require.NotNil(t, got.StorageClassName)
				assert.Equal(t, *tt.wantClass, *got.StorageClassName)
			}
		})
	}
}

func TestProxySQLVolumeSpec(t *testing.T) {
	t.Parallel()

	t.Run("new cluster gets a PersistentVolumeClaim", func(t *testing.T) {
		t.Parallel()
		c := proxyResourcesContext(t)
		got, err := proxySQLVolumeSpec(c, corev1alpha1.ComponentSpec{}, nil)
		require.NoError(t, err)
		require.NotNil(t, got.PersistentVolumeClaim)
		assert.Nil(t, got.EmptyDir)
		size := got.PersistentVolumeClaim.Resources.Requests[corev1.ResourceStorage]
		assert.Equal(t, "2Gi", size.String())
	})

	t.Run("an existing emptyDir is kept", func(t *testing.T) {
		t.Parallel()
		existing := existingPXCWithProxySQLVolume(&pxcv1.VolumeSpec{EmptyDir: &corev1.EmptyDirVolumeSource{}})
		c := proxyResourcesContext(t, existing)

		storage := &corev1alpha1.Storage{Size: resource.MustParse("10Gi")}
		got, err := proxySQLVolumeSpec(c, corev1alpha1.ComponentSpec{Storage: storage}, nil)
		require.NoError(t, err)
		assert.Nil(t, got.PersistentVolumeClaim)
		require.NotNil(t, got.EmptyDir)
	})

	t.Run("an existing PersistentVolumeClaim keeps its type and only grows", func(t *testing.T) {
		t.Parallel()
		existing := existingPXCWithProxySQLVolume(&pxcv1.VolumeSpec{
			PersistentVolumeClaim: &corev1.PersistentVolumeClaimSpec{
				Resources: corev1.VolumeResourceRequirements{
					Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("5Gi")},
				},
			},
		})
		c := proxyResourcesContext(t, existing)

		storage := &corev1alpha1.Storage{Size: resource.MustParse("1Gi")}
		got, err := proxySQLVolumeSpec(c, corev1alpha1.ComponentSpec{Storage: storage}, nil)
		require.NoError(t, err)
		require.NotNil(t, got.PersistentVolumeClaim)
		size := got.PersistentVolumeClaim.Resources.Requests[corev1.ResourceStorage]
		assert.Equal(t, "5Gi", size.String())
	})
}

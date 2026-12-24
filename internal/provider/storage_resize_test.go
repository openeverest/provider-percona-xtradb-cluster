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
	"github.com/openeverest/openeverest/v2/provider-runtime/controller"
	pxcv1 "github.com/percona/percona-xtradb-cluster-operator/pkg/apis/pxc/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/openeverest/provider-percona-xtradb-cluster/internal/common"
)

// pxcWithStorage returns a PerconaXtraDBCluster asking for size, with the
// requested-storage annotation set to recorded unless it is empty.
func pxcWithStorage(size, recorded string) *pxcv1.PerconaXtraDBCluster {
	spec := defaultSpec()
	spec.PXC.VolumeSpec.PersistentVolumeClaim.Resources.Requests[corev1.ResourceStorage] = resource.MustParse(size)
	pxc := &pxcv1.PerconaXtraDBCluster{
		ObjectMeta: metav1.ObjectMeta{Name: tlsTestInstance, Namespace: tlsTestNamespace},
		Spec:       spec,
	}
	if recorded != "" {
		pxc.Annotations = map[string]string{annotationRequestedStorage: recorded}
	}
	return pxc
}

func requestedSize(t *testing.T, pxc *pxcv1.PerconaXtraDBCluster) string {
	t.Helper()
	size, ok := engineStorageRequest(pxc.Spec.PXC.PodSpec)
	require.True(t, ok)
	return size.String()
}

func TestBackOffRejectedResize(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		live     *pxcv1.PerconaXtraDBCluster
		want     string
		wantSize string
	}{
		{name: "new cluster asks for the size", want: "25Gi", wantSize: "25Gi"},
		{
			// An object written before this provider recorded sizes, such
			// as one of a cluster created by an older provider version.
			name:     "nothing recorded yet: ask for the size",
			live:     pxcWithStorage("6Gi", ""),
			want:     "25Gi",
			wantSize: "25Gi",
		},
		{
			name:     "the operator applied the size",
			live:     pxcWithStorage("25Gi", "25Gi"),
			want:     "25Gi",
			wantSize: "25Gi",
		},
		{
			name:     "the operator reverted the size: keep its size",
			live:     pxcWithStorage("6Gi", "25Gi"),
			want:     "25Gi",
			wantSize: "6Gi",
		},
		{
			name:     "a new size after a rejected one is tried",
			live:     pxcWithStorage("6Gi", "25Gi"),
			want:     "30Gi",
			wantSize: "30Gi",
		},
		{
			name:     "setting the kept size clears the rejection",
			live:     pxcWithStorage("6Gi", "25Gi"),
			want:     "6Gi",
			wantSize: "6Gi",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			desired := pxcWithStorage(tt.want, "")
			backOffRejectedResize(tt.live, desired)

			assert.Equal(t, tt.wantSize, requestedSize(t, desired))
			assert.Equal(t, tt.want, desired.Annotations[annotationRequestedStorage], "the asked size is always recorded")
		})
	}
}

func TestStorageResizeProblem(t *testing.T) {
	t.Parallel()

	t.Run("a reverted size is a terminal problem naming the size to set", func(t *testing.T) {
		t.Parallel()
		status := storageResizeProblem(pxcWithStorage("6Gi", "25Gi"), controller.Status{})
		require.Len(t, status.Problems, 1)
		assert.Equal(t, reasonStorageResizeRejected, status.Problems[0].Reason)
		assert.True(t, status.Problems[0].Terminal)
		assert.Contains(t, status.Problems[0].Message, "resized to 25Gi")
		assert.Contains(t, status.Problems[0].Message, "Set spec.components.engine.storage.size to 6Gi")
	})

	t.Run("no problem once the size is applied", func(t *testing.T) {
		t.Parallel()
		status := storageResizeProblem(pxcWithStorage("25Gi", "25Gi"), controller.Status{})
		assert.Empty(t, status.Problems)
	})

	t.Run("no problem while the operator resizes", func(t *testing.T) {
		t.Parallel()
		pxc := pxcWithStorage("6Gi", "25Gi")
		pxc.Annotations[pxcv1.AnnotationPVCResizeInProgress] = "2026-12-24T00:00:00Z"
		status := storageResizeProblem(pxc, controller.Status{})
		assert.Empty(t, status.Problems)
	})
}

func TestRoundUpGiB(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{"25Gi": "25Gi", "1G": "1Gi", "10241Mi": "11Gi"} {
		got := roundUpGiB(resource.MustParse(in))
		assert.Equal(t, 0, got.Cmp(resource.MustParse(want)), "%s rounds up to %s, got %s", in, want, got.String())
	}
}

// pxcDatadirStatefulSet returns the PXC StatefulSet the operator runs for pxc, with
// volumes of size.
func pxcDatadirStatefulSet(pxc *pxcv1.PerconaXtraDBCluster, size string) *appsv1.StatefulSet {
	return &appsv1.StatefulSet{
		ObjectMeta: metav1.ObjectMeta{
			Name:      pxc.Name + "-pxc",
			Namespace: pxc.Namespace,
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: pxcv1.SchemeGroupVersion.String(), Kind: "PerconaXtraDBCluster",
				Name: pxc.Name, UID: pxc.UID, Controller: new(true),
			}},
		},
		Spec: appsv1.StatefulSetSpec{
			VolumeClaimTemplates: []corev1.PersistentVolumeClaim{{
				ObjectMeta: metav1.ObjectMeta{Name: "datadir"},
				Spec: corev1.PersistentVolumeClaimSpec{Resources: corev1.VolumeResourceRequirements{
					Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse(size)},
				}},
			}},
		},
	}
}

func TestValidateEngineStorageShrink(t *testing.T) {
	t.Parallel()

	live := pxcWithStorage("25Gi", "25Gi")
	live.UID = "pxc-uid"

	tests := []struct {
		name    string
		storage *corev1alpha1.Storage
		objs    bool
		want    []string
	}{
		{name: "no cluster yet", storage: &corev1alpha1.Storage{Size: resource.MustParse("1Gi")}},
		{name: "the provisioned size", storage: &corev1alpha1.Storage{Size: resource.MustParse("25Gi")}, objs: true},
		{name: "larger", storage: &corev1alpha1.Storage{Size: resource.MustParse("30Gi")}, objs: true},
		{name: "a legacy Instance without a size keeps the provisioned one", objs: true},
		{
			name:    "smaller than provisioned",
			storage: &corev1alpha1.Storage{Size: resource.MustParse("10Gi")},
			objs:    true,
			want:    []string{"spec.components[engine].storage.size"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var c *controller.Context
			if tt.objs {
				c = tlsContext(t, "", live.DeepCopy(), pxcDatadirStatefulSet(live, "25Gi"))
			} else {
				c = tlsContext(t, "")
			}
			c.Instance().Spec.Components = map[string]corev1alpha1.ComponentSpec{
				common.ComponentEngine: {Storage: tt.storage},
			}

			errs, err := validateEngineStorageShrink(c)
			require.NoError(t, err)
			var got []string
			for _, e := range errs {
				got = append(got, e.Field)
			}
			assert.Equal(t, tt.want, got, "errors: %v", errs)
		})
	}
}

func TestLegacyEngineStorage(t *testing.T) {
	t.Parallel()

	live := pxcWithStorage("8Gi", "8Gi")
	live.UID = "pxc-uid"

	tests := []struct {
		name string
		live *pxcv1.PerconaXtraDBCluster
		sts  bool
		want string
	}{
		{name: "no cluster yet: the old fallback", want: "6Gi"},
		{name: "the cluster asks for a size", live: live, want: "8Gi"},
		{name: "the provisioned volumes win", live: live, sts: true, want: "10Gi"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var c *controller.Context
			if tt.sts {
				c = tlsContext(t, "", pxcDatadirStatefulSet(tt.live, "10Gi"))
			} else {
				c = tlsContext(t, "")
			}
			var in *pxcv1.PerconaXtraDBCluster
			if tt.live != nil {
				in = tt.live.DeepCopy()
			}
			got, err := legacyEngineStorage(c, in)
			require.NoError(t, err)
			assert.Equal(t, 0, got.Cmp(resource.MustParse(tt.want)), "want %s, got %s", tt.want, got.String())
		})
	}
}

func TestStorageSizeRequiredProblem(t *testing.T) {
	t.Parallel()

	sized := corev1alpha1.ComponentSpec{Storage: &corev1alpha1.Storage{Size: resource.MustParse("8Gi")}}

	t.Run("a legacy Instance is asked for the size its volumes keep", func(t *testing.T) {
		t.Parallel()
		status := storageSizeRequiredProblem(pxcWithStorage("8Gi", ""), corev1alpha1.ComponentSpec{}, controller.Status{})
		require.Len(t, status.Problems, 1)
		assert.Equal(t, reasonStorageSizeRequired, status.Problems[0].Reason)
		assert.False(t, status.Problems[0].Terminal, "the database keeps running")
		assert.Contains(t, status.Problems[0].Message, "Set spec.components.engine.storage.size to 8Gi")
	})

	t.Run("no problem once the size is set", func(t *testing.T) {
		t.Parallel()
		status := storageSizeRequiredProblem(pxcWithStorage("8Gi", ""), sized, controller.Status{})
		assert.Empty(t, status.Problems)
	})
}

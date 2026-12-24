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
	"errors"
	"testing"

	pxcv1 "github.com/percona/percona-xtradb-cluster-operator/pkg/apis/pxc/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	backupv1alpha1 "github.com/openeverest/openeverest/v2/api/backup/v1alpha1"
	apicommon "github.com/openeverest/openeverest/v2/api/common/v1alpha1"
	corev1alpha1 "github.com/openeverest/openeverest/v2/api/core/v1alpha1"
	"github.com/openeverest/openeverest/v2/provider-runtime/controller/validationtest"

	"github.com/openeverest/provider-percona-xtradb-cluster/internal/common"
)

// v1SmallPreset is the configuration OpenEverest v1 gives every PXC cluster
// below 8G of memory (pxcConfigSizeSmall in openeverest-operator), reduced
// to its buffer pool.
const v1SmallPreset = "[mysqld]\ninnodb_buffer_pool_size = 1398838681\n"

// runningPXC is a PerconaXtraDBCluster object named like the validate
// fixture, whose engine runs configuration under a memory limit of memory.
func runningPXC(name, configuration, memory string) *pxcv1.PerconaXtraDBCluster {
	return &pxcv1.PerconaXtraDBCluster{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "everest"},
		Spec: pxcv1.PerconaXtraDBClusterSpec{
			PXC: &pxcv1.PXCSpec{PodSpec: &pxcv1.PodSpec{
				Configuration: configuration,
				Resources: corev1.ResourceRequirements{
					Limits: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse(memory)},
				},
			}},
		},
	}
}

func bufferPoolScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	scheme := runtime.NewScheme()
	require.NoError(t, pxcv1.SchemeBuilder.AddToScheme(scheme))
	require.NoError(t, corev1alpha1.AddToScheme(scheme))
	require.NoError(t, backupv1alpha1.AddToScheme(scheme))
	return scheme
}

// TestValidateBufferPoolOfARunningCluster covers a buffer pool that does not
// fit the memory limit on an Instance named like a PerconaXtraDBCluster
// object that exists: the Instance that adopts a cluster from OpenEverest v1
// (#122), or one written before the check existed.
func TestValidateBufferPoolOfARunningCluster(t *testing.T) {
	t.Parallel()

	const field = "spec.components[engine].parameters.configuration"
	tests := []struct {
		name string
		// cluster is the PerconaXtraDBCluster object that exists, if any.
		cluster *pxcv1.PerconaXtraDBCluster
		// readErr fails every read of it.
		readErr       error
		configuration string
		memory        string
		wantErr       bool
		wantWarning   string
	}{
		{
			name:          "new Instance",
			configuration: v1SmallPreset,
			memory:        "1G",
			wantErr:       true,
		},
		{
			// The v1-to-v2 migration converts the cluster unchanged.
			name:          "adopts a cluster that runs it",
			cluster:       runningPXC("orders", v1SmallPreset, "1G"),
			configuration: v1SmallPreset,
			memory:        "1G",
			wantWarning:   "already runs with it",
		},
		{
			name:          "lowers the buffer pool of a cluster that runs one bigger",
			cluster:       runningPXC("orders", v1SmallPreset, "1G"),
			configuration: "[mysqld]\ninnodb_buffer_pool_size = 1100M\n",
			memory:        "1G",
			wantWarning:   "already runs with it",
		},
		{
			name:          "raises the memory limit of a cluster that runs a smaller one",
			cluster:       runningPXC("orders", v1SmallPreset, "1G"),
			configuration: v1SmallPreset,
			memory:        "1200M",
			wantWarning:   "already runs with it",
		},
		{
			name:          "raises the buffer pool beyond what the cluster runs",
			cluster:       runningPXC("orders", v1SmallPreset, "1G"),
			configuration: "[mysqld]\ninnodb_buffer_pool_size = 2G\n",
			memory:        "1G",
			wantErr:       true,
		},
		{
			name:          "lowers the memory limit below what the cluster runs",
			cluster:       runningPXC("orders", v1SmallPreset, "1G"),
			configuration: v1SmallPreset,
			memory:        "512M",
			wantErr:       true,
		},
		{
			name:          "makes the buffer pool of a cluster that fits not fit",
			cluster:       runningPXC("orders", "[mysqld]\ninnodb_buffer_pool_size = 128M\n", "1G"),
			configuration: v1SmallPreset,
			memory:        "1G",
			wantErr:       true,
		},
		{
			name: "cluster being deleted",
			cluster: func() *pxcv1.PerconaXtraDBCluster {
				pxc := runningPXC("orders", v1SmallPreset, "1G")
				pxc.DeletionTimestamp = new(metav1.Now())
				pxc.Finalizers = []string{"percona.com/delete-pxc-pods-in-order"}
				return pxc
			}(),
			configuration: v1SmallPreset,
			memory:        "1G",
			wantErr:       true,
		},
		{
			name:          "cluster of another name",
			cluster:       runningPXC("payments", v1SmallPreset, "1G"),
			configuration: v1SmallPreset,
			memory:        "1G",
			wantErr:       true,
		},
		{
			// Admitted with a warning, like the runtime admits an Instance it
			// cannot validate: the reconciler checks again before Sync.
			name:          "cluster cannot be read",
			readErr:       errors.New("cache not synced"),
			configuration: v1SmallPreset,
			memory:        "1G",
			wantWarning:   "could not read the PerconaXtraDBCluster",
		},
		{
			name:          "fits",
			cluster:       runningPXC("orders", v1SmallPreset, "1G"),
			configuration: v1SmallPreset,
			memory:        "2Gi",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			builder := fake.NewClientBuilder().WithScheme(bufferPoolScheme(t))
			if tt.cluster != nil {
				builder = builder.WithObjects(tt.cluster)
			}
			if tt.readErr != nil {
				builder = builder.WithInterceptorFuncs(interceptor.Funcs{
					Get: func(context.Context, client.WithWatch, client.ObjectKey, client.Object, ...client.GetOption) error {
						return tt.readErr
					},
				})
			}
			p := NewPXCProviderInterface()
			p.SetClient(builder.Build())
			v := validationtest.New(t, p, providerSpecPath)

			in := validationtest.Load(t, clusterFixture)
			in.Namespace = "everest"
			engineConfigAndMemory(tt.configuration, tt.memory)(in)

			res := v.Run(in, nil)

			var got []string
			for _, err := range res.Errors {
				got = append(got, err.Field)
			}
			if tt.wantErr {
				assert.Equal(t, []string{field}, got)
				assert.Empty(t, res.Warnings)
				return
			}
			assert.Empty(t, got, "errors: %v", res.Errors)
			if tt.wantWarning == "" {
				assert.Empty(t, res.Warnings)
				return
			}
			require.Len(t, res.Warnings, 1)
			assert.Contains(t, res.Warnings[0], field)
			assert.Contains(t, res.Warnings[0], tt.wantWarning)
		})
	}
}

// TestSyncRestoreRefusesABufferPoolThatDoesNotFit covers the restore into a
// cluster kept with a buffer pool that does not fit its memory limit: its
// prepare job would be OOMKilled and leave the cluster paused (#97), so the
// Restore fails before it is handed to the operator.
func TestSyncRestoreRefusesABufferPoolThatDoesNotFit(t *testing.T) {
	t.Parallel()

	instance := func() *corev1alpha1.Instance {
		return &corev1alpha1.Instance{
			ObjectMeta: metav1.ObjectMeta{Name: "pxc-prod", Namespace: "everest"},
			Spec: corev1alpha1.InstanceSpec{
				Backup: &corev1alpha1.InstanceBackupSpec{ClassRef: apicommon.ObjectRef{Name: "pxc"}},
				Components: map[string]corev1alpha1.ComponentSpec{
					common.ComponentEngine: {},
				},
			},
		}
	}
	restore := func(mutate ...func(*backupv1alpha1.Restore)) *backupv1alpha1.Restore {
		r := &backupv1alpha1.Restore{
			ObjectMeta: metav1.ObjectMeta{Name: "r1", Namespace: "everest"},
			Spec: backupv1alpha1.RestoreSpec{
				InstanceRef: apicommon.ObjectRef{Name: "pxc-prod"},
				DataSource: backupv1alpha1.DataSource{
					Type:   backupv1alpha1.DataSourceTypeBackup,
					Backup: &backupv1alpha1.DataSourceBackup{BackupRef: apicommon.ObjectRef{Name: "b1"}},
				},
			},
		}
		for _, m := range mutate {
			m(r)
		}
		return r
	}
	refusedBefore := func(r *backupv1alpha1.Restore) {
		r.Status.State = backupv1alpha1.RestoreStateFailed
		r.Status.Message = restoreBufferPoolRefused + " (1398838681) does not fit its memory limit (1G), ..."
	}

	t.Run("does not fit", func(t *testing.T) {
		t.Parallel()
		r := restore()
		c := testContextWithPXCBackupClass(t, instance(), r.DeepCopy(), runningPXC("pxc-prod", v1SmallPreset, "1G"))

		status, err := (&PXCProvider{}).SyncRestore(c, r)

		require.NoError(t, err)
		assert.Equal(t, backupv1alpha1.RestoreStateFailed, status.State)
		assert.Contains(t, status.Message, "innodb_buffer_pool_size (1398838681) does not fit its memory limit (1G)")
		assert.Contains(t, status.Message, "OOMKilled")
		opRestores := &pxcv1.PerconaXtraDBClusterRestoreList{}
		require.NoError(t, c.Client().List(context.Background(), opRestores))
		assert.Empty(t, opRestores.Items, "the restore must not reach the operator")
	})

	t.Run("refused once stays refused after a fix", func(t *testing.T) {
		t.Parallel()
		r := restore(refusedBefore)
		c := testContextWithPXCBackupClass(t, instance(), r.DeepCopy(), runningPXC("pxc-prod", v1SmallPreset, "2Gi"))

		status, err := (&PXCProvider{}).SyncRestore(c, r)

		require.NoError(t, err)
		assert.Equal(t, backupv1alpha1.RestoreStateFailed, status.State)
		assert.Equal(t, r.Status.Message, status.Message)
	})

	t.Run("fits", func(t *testing.T) {
		t.Parallel()
		r := restore()
		c := testContextWithPXCBackupClass(t, instance(), r.DeepCopy(), runningPXC("pxc-prod", v1SmallPreset, "2Gi"))

		status, err := (&PXCProvider{}).SyncRestore(c, r)

		require.NoError(t, err)
		// The source Backup does not exist: that, not the buffer pool, is
		// what holds the restore.
		assert.Equal(t, backupv1alpha1.RestoreStatePending, status.State)
		assert.NotContains(t, status.Message, "innodb_buffer_pool_size")
	})

	t.Run("already handed to the operator", func(t *testing.T) {
		t.Parallel()
		r := restore()
		opRestore := &pxcv1.PerconaXtraDBClusterRestore{
			ObjectMeta: metav1.ObjectMeta{Name: "r1", Namespace: "everest"},
			Spec:       pxcv1.PerconaXtraDBClusterRestoreSpec{PXCCluster: "pxc-prod", BackupName: "b1"},
			Status:     pxcv1.PerconaXtraDBClusterRestoreStatus{State: pxcv1.RestoreRestore},
		}
		c := testContextWithPXCBackupClass(t, instance(), r.DeepCopy(), runningPXC("pxc-prod", v1SmallPreset, "1G"), opRestore)

		problem, err := restoreBufferPoolProblem(c, r)

		require.NoError(t, err)
		assert.Empty(t, problem)
	})
}

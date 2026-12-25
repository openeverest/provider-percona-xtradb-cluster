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
	"fmt"
	"testing"

	backupv1alpha1 "github.com/openeverest/openeverest/v2/api/backup/v1alpha1"
	apicommon "github.com/openeverest/openeverest/v2/api/common/v1alpha1"
	corev1alpha1 "github.com/openeverest/openeverest/v2/api/core/v1alpha1"
	"github.com/openeverest/openeverest/v2/provider-runtime/controller"
	pxcv1 "github.com/percona/percona-xtradb-cluster-operator/pkg/apis/pxc/v1"
	"github.com/percona/percona-xtradb-cluster-operator/pkg/naming"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

func testContextForProxySQLResync(t *testing.T, objs ...client.Object) *controller.Context {
	t.Helper()
	scheme := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(scheme))
	require.NoError(t, pxcv1.SchemeBuilder.AddToScheme(scheme))
	k8sClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).Build()
	return controller.NewContext(context.Background(), k8sClient, nil, "percona-xtradb-cluster")
}

func TestResyncProxySQLAfterRestore(t *testing.T) {
	t.Parallel()

	pxc := &pxcv1.PerconaXtraDBCluster{
		ObjectMeta: metav1.ObjectMeta{Name: "pxc-prod", Namespace: "everest"},
		Spec: pxcv1.PerconaXtraDBClusterSpec{
			CRVersion: "1.19.1",
			ProxySQL:  &pxcv1.ProxySQLSpec{PodSpec: pxcv1.PodSpec{Enabled: true}},
		},
	}
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "pxc-prod-proxysql-0",
			Namespace: "everest",
			Labels:    naming.SelectorProxySQL(pxc),
		},
		Spec: corev1.PodSpec{
			Volumes: []corev1.Volume{{
				Name: "proxydata",
				VolumeSource: corev1.VolumeSource{
					PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "proxydata-pxc-prod-proxysql-0"},
				},
			}},
		},
	}
	pvc := &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{Name: "proxydata-pxc-prod-proxysql-0", Namespace: "everest"},
	}
	opRestore := &pxcv1.PerconaXtraDBClusterRestore{
		ObjectMeta: metav1.ObjectMeta{Name: "r1", Namespace: "everest"},
		Spec:       pxcv1.PerconaXtraDBClusterRestoreSpec{PXCCluster: "pxc-prod"},
	}

	c := testContextForProxySQLResync(t, pxc, pod, pvc, opRestore.DeepCopy())

	require.NoError(t, resyncProxySQLAfterRestore(c, opRestore))

	err := c.Client().Get(c.Context(), client.ObjectKeyFromObject(pod), &corev1.Pod{})
	assert.True(t, apierrors.IsNotFound(err), "ProxySQL pod should have been deleted")

	err = c.Client().Get(c.Context(), client.ObjectKeyFromObject(pvc), &corev1.PersistentVolumeClaim{})
	assert.True(t, apierrors.IsNotFound(err), "ProxySQL PersistentVolumeClaim should have been deleted")

	updated := &pxcv1.PerconaXtraDBClusterRestore{}
	require.NoError(t, c.Client().Get(c.Context(), client.ObjectKeyFromObject(opRestore), updated))
	assert.Equal(t, "true", updated.Annotations[proxySQLResyncAnnotation])
}

func TestResyncProxySQLAfterRestoreRunsOnce(t *testing.T) {
	t.Parallel()

	pxc := &pxcv1.PerconaXtraDBCluster{
		ObjectMeta: metav1.ObjectMeta{Name: "pxc-prod", Namespace: "everest"},
		Spec: pxcv1.PerconaXtraDBClusterSpec{
			CRVersion: "1.19.1",
			ProxySQL:  &pxcv1.ProxySQLSpec{PodSpec: pxcv1.PodSpec{Enabled: true}},
		},
	}
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "pxc-prod-proxysql-0",
			Namespace: "everest",
			Labels:    naming.SelectorProxySQL(pxc),
		},
	}
	opRestore := &pxcv1.PerconaXtraDBClusterRestore{
		ObjectMeta: metav1.ObjectMeta{
			Name:        "r1",
			Namespace:   "everest",
			Annotations: map[string]string{proxySQLResyncAnnotation: "true"},
		},
		Spec: pxcv1.PerconaXtraDBClusterRestoreSpec{PXCCluster: "pxc-prod"},
	}

	c := testContextForProxySQLResync(t, pxc, pod, opRestore.DeepCopy())

	require.NoError(t, resyncProxySQLAfterRestore(c, opRestore))

	// Already marked resynced: the pod must survive.
	require.NoError(t, c.Client().Get(c.Context(), client.ObjectKeyFromObject(pod), &corev1.Pod{}))
}

func TestResyncProxySQLAfterRestoreSkipsWithoutProxySQL(t *testing.T) {
	t.Parallel()

	pxc := &pxcv1.PerconaXtraDBCluster{
		ObjectMeta: metav1.ObjectMeta{Name: "pxc-prod", Namespace: "everest"},
	}
	opRestore := &pxcv1.PerconaXtraDBClusterRestore{
		ObjectMeta: metav1.ObjectMeta{Name: "r1", Namespace: "everest"},
		Spec:       pxcv1.PerconaXtraDBClusterRestoreSpec{PXCCluster: "pxc-prod"},
	}

	c := testContextForProxySQLResync(t, pxc, opRestore.DeepCopy())

	require.NoError(t, resyncProxySQLAfterRestore(c, opRestore))

	updated := &pxcv1.PerconaXtraDBClusterRestore{}
	require.NoError(t, c.Client().Get(c.Context(), client.ObjectKeyFromObject(opRestore), updated))
	assert.Equal(t, "true", updated.Annotations[proxySQLResyncAnnotation])
}

// TestSyncRestoreReportsSucceededEvenWhenProxySQLResyncIsForbidden guards
// against the exact regression reported against #119: the provider lacked
// RBAC to delete PersistentVolumeClaims, so recycleProxySQLPods failed with
// Forbidden, SyncRestore returned that error, and a successful operator
// restore never reported an outcome (the Restore stayed Running forever
// instead of reaching a terminal state). The resync is now best-effort: a
// failure is logged, not propagated, so the client still sees its restore
// succeed.
func TestSyncRestoreReportsSucceededEvenWhenProxySQLResyncIsForbidden(t *testing.T) {
	t.Parallel()

	scheme := runtime.NewScheme()
	require.NoError(t, backupv1alpha1.AddToScheme(scheme))
	require.NoError(t, corev1alpha1.AddToScheme(scheme))
	require.NoError(t, corev1.AddToScheme(scheme))
	require.NoError(t, pxcv1.SchemeBuilder.AddToScheme(scheme))

	instance := &corev1alpha1.Instance{
		ObjectMeta: metav1.ObjectMeta{Name: "pxc-prod", Namespace: "everest"},
	}
	pxc := &pxcv1.PerconaXtraDBCluster{
		ObjectMeta: metav1.ObjectMeta{Name: "pxc-prod", Namespace: "everest"},
		Spec: pxcv1.PerconaXtraDBClusterSpec{
			CRVersion: "1.19.1",
			ProxySQL:  &pxcv1.ProxySQLSpec{PodSpec: pxcv1.PodSpec{Enabled: true}},
		},
	}
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "pxc-prod-proxysql-0",
			Namespace: "everest",
			Labels:    naming.SelectorProxySQL(pxc),
		},
		Spec: corev1.PodSpec{
			Volumes: []corev1.Volume{{
				Name: "proxydata",
				VolumeSource: corev1.VolumeSource{
					PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "proxydata-pxc-prod-proxysql-0"},
				},
			}},
		},
	}
	pvc := &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{Name: "proxydata-pxc-prod-proxysql-0", Namespace: "everest"},
	}
	sourceBackup := &backupv1alpha1.Backup{
		ObjectMeta: metav1.ObjectMeta{Name: "b1", Namespace: "everest"},
		Spec:       backupv1alpha1.BackupSpec{Origin: backupv1alpha1.BackupOrigin{InstanceRef: &apicommon.ObjectRef{Name: "pxc-prod"}}},
	}
	opRestore := &pxcv1.PerconaXtraDBClusterRestore{
		ObjectMeta: metav1.ObjectMeta{Name: "r1", Namespace: "everest"},
		Spec:       pxcv1.PerconaXtraDBClusterRestoreSpec{PXCCluster: "pxc-prod", BackupName: "b1"},
		Status:     pxcv1.PerconaXtraDBClusterRestoreStatus{State: pxcv1.RestoreSucceeded},
	}
	restore := &backupv1alpha1.Restore{
		ObjectMeta: metav1.ObjectMeta{Name: "r1", Namespace: "everest"},
		Spec: backupv1alpha1.RestoreSpec{
			InstanceRef: apicommon.ObjectRef{Name: "pxc-prod"},
			DataSource: backupv1alpha1.DataSource{
				Type:   backupv1alpha1.DataSourceTypeBackup,
				Backup: &backupv1alpha1.DataSourceBackup{BackupRef: apicommon.ObjectRef{Name: "b1"}},
			},
		},
	}

	bc := loadPXCBackupClass(t)
	base := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(instance, bc, pxc, pod, pvc, sourceBackup, opRestore, restore.DeepCopy()).
		Build()

	// Simulate the missing RBAC grant: deleting a PersistentVolumeClaim is Forbidden.
	forbiddenClient := interceptor.NewClient(base, interceptor.Funcs{
		Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
			if _, ok := obj.(*corev1.PersistentVolumeClaim); ok {
				return apierrors.NewForbidden(
					schema.GroupResource{Resource: "persistentvolumeclaims"}, obj.GetName(),
					fmt.Errorf("user cannot delete resource \"persistentvolumeclaims\""))
			}
			return c.Delete(ctx, obj, opts...)
		},
	})

	c := controller.NewContext(context.Background(), forbiddenClient, instance, "percona-xtradb-cluster")

	status, err := (&PXCProvider{}).SyncRestore(c, restore)

	require.NoError(t, err, "a forbidden resync must not block reporting the restore's outcome")
	assert.Equal(t, backupv1alpha1.RestoreStateSucceeded, status.State)

	// The resync could not complete, so it must not have marked itself done:
	// the next reconcile of this Restore gets to retry it.
	updated := &pxcv1.PerconaXtraDBClusterRestore{}
	require.NoError(t, c.Client().Get(c.Context(), client.ObjectKeyFromObject(opRestore), updated))
	assert.Empty(t, updated.Annotations[proxySQLResyncAnnotation])

	// The pod survives too: recycleProxySQLPods returns before deleting it
	// once the PVC delete fails.
	require.NoError(t, c.Client().Get(c.Context(), client.ObjectKeyFromObject(pod), &corev1.Pod{}))
}


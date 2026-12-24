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

	"github.com/openeverest/openeverest/v2/provider-runtime/controller"
	pxcv1 "github.com/percona/percona-xtradb-cluster-operator/pkg/apis/pxc/v1"
	"github.com/percona/percona-xtradb-cluster-operator/pkg/naming"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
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

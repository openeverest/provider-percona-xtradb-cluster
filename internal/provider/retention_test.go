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

	backupv1alpha1 "github.com/openeverest/openeverest/v2/api/backup/v1alpha1"
	apicommon "github.com/openeverest/openeverest/v2/api/common/v1alpha1"
	corev1alpha1 "github.com/openeverest/openeverest/v2/api/core/v1alpha1"
	"github.com/openeverest/openeverest/v2/provider-runtime/controller"
	pxcv1 "github.com/percona/percona-xtradb-cluster-operator/pkg/apis/pxc/v1"
	"github.com/percona/percona-xtradb-cluster-operator/pkg/naming"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/openeverest/provider-percona-xtradb-cluster/internal/common"
)

func retentionContext(t *testing.T, policy string, objs ...client.Object) (*controller.Context, client.Client) {
	t.Helper()
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{
		corev1.AddToScheme, corev1alpha1.AddToScheme, backupv1alpha1.AddToScheme, pxcv1.SchemeBuilder.AddToScheme,
	} {
		require.NoError(t, add(scheme))
	}

	engine := corev1alpha1.ComponentSpec{}
	if policy != "" {
		engine.Parameters = &runtime.RawExtension{Raw: []byte(`{"storageReclaimPolicy":"` + policy + `"}`)}
	}
	instance := &corev1alpha1.Instance{
		ObjectMeta: metav1.ObjectMeta{Name: "db", Namespace: "ns"},
		Spec: corev1alpha1.InstanceSpec{
			Components: map[string]corev1alpha1.ComponentSpec{common.ComponentEngine: engine},
		},
	}
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).Build()
	return controller.NewContext(context.Background(), cl, instance, "percona-xtradb-cluster"), cl
}

func existingCluster(finalizers ...string) *pxcv1.PerconaXtraDBCluster {
	return &pxcv1.PerconaXtraDBCluster{
		ObjectMeta: metav1.ObjectMeta{Name: "db", Namespace: "ns", Finalizers: finalizers},
	}
}

func TestSyncPVCFinalizers(t *testing.T) {
	const pods, other = naming.FinalizerDeletePxcPodsInOrder, "example.com/other"
	tests := []struct {
		name   string
		policy string
		have   []string
		want   []string
	}{
		{name: "unset deletes", have: []string{pods, naming.FinalizerDeletePxcPvc}, want: []string{pods, naming.FinalizerDeletePxcPvc, naming.FinalizerDeleteProxysqlPvc}},
		{name: "Delete", policy: "Delete", have: []string{pods}, want: []string{pods, naming.FinalizerDeletePxcPvc, naming.FinalizerDeleteProxysqlPvc}},
		{name: "Retain drops foreign-owned ones", policy: "Retain", have: []string{naming.FinalizerDeleteProxysqlPvc, pods, naming.FinalizerDeletePxcPvc, other}, want: []string{pods, other}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, cl := retentionContext(t, tt.policy, existingCluster(tt.have...))

			require.NoError(t, CleanupPXC(c))

			// The finalizers hold the deleted object, as for the operator.
			got := &pxcv1.PerconaXtraDBCluster{}
			require.NoError(t, cl.Get(context.Background(), client.ObjectKey{Namespace: "ns", Name: "db"}, got))
			assert.False(t, got.DeletionTimestamp.IsZero())
			assert.Equal(t, tt.want, got.Finalizers)
		})
	}
}

func TestSyncWaitsForTerminatingCluster(t *testing.T) {
	cluster := existingCluster(naming.FinalizerDeletePxcPodsInOrder)
	cluster.DeletionTimestamp = &metav1.Time{Time: metav1.Now().Time}
	c, _ := retentionContext(t, "Delete", cluster)

	err := SyncPXC(c)

	assert.True(t, controller.IsWaitError(err), "got %v", err)
}

func TestRetainLeavesAnotherInstancesDeletionAlone(t *testing.T) {
	cluster := existingCluster(naming.FinalizerDeletePxcPvc)
	cluster.DeletionTimestamp = &metav1.Time{Time: metav1.Now().Time}
	c, cl := retentionContext(t, "Retain", cluster)

	err := SyncPXC(c)

	assert.True(t, controller.IsWaitError(err), "got %v", err)
	got := &pxcv1.PerconaXtraDBCluster{}
	require.NoError(t, cl.Get(context.Background(), client.ObjectKey{Namespace: "ns", Name: "db"}, got))
	assert.Equal(t, []string{naming.FinalizerDeletePxcPvc}, got.Finalizers)
}

func TestSyncAppliesPolicyDuringRestore(t *testing.T) {
	restore := &backupv1alpha1.Restore{
		ObjectMeta: metav1.ObjectMeta{Name: "restore", Namespace: "ns"},
		Spec:       backupv1alpha1.RestoreSpec{InstanceRef: apicommon.ObjectRef{Name: "db"}},
		Status:     backupv1alpha1.RestoreStatus{State: backupv1alpha1.RestoreStateRunning},
	}
	c, cl := retentionContext(t, "Retain", existingCluster(naming.FinalizerDeletePxcPvc), restore)

	require.NoError(t, SyncPXC(c))

	got := &pxcv1.PerconaXtraDBCluster{}
	require.NoError(t, cl.Get(context.Background(), client.ObjectKey{Namespace: "ns", Name: "db"}, got))
	assert.Empty(t, got.Finalizers)
}

func TestCheckRetainedCredentials(t *testing.T) {
	secret := func(name, root string) *corev1.Secret {
		return &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "ns"},
			Data:       map[string][]byte{"root": []byte(root)},
		}
	}
	target := secret("everest-secrets-db", "old")
	internal := secret("internal-db", "old")
	tests := []struct {
		name    string
		objs    []client.Object
		wantErr bool
	}{
		{name: "leftover with other passwords", objs: []client.Object{internal, secret("source", "new")}, wantErr: true},
		{name: "leftover with the same passwords", objs: []client.Object{internal, secret("source", "old")}},
		{name: "provisioned ahead of the Instance", objs: []client.Object{secret("source", "new")}},
		{name: "cluster already created", objs: []client.Object{internal, secret("source", "new"), existingCluster()}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, _ := retentionContext(t, "Retain", append(tt.objs, target.DeepCopy())...)
			c.Instance().Spec.DataSource = &backupv1alpha1.DataSource{Type: backupv1alpha1.DataSourceTypeBackup}
			c.Instance().Spec.UserSecretRef = &apicommon.SecretRef{Name: "source"}

			err := ensureDataSourceCredentials(c, target.Name)

			if tt.wantErr {
				assert.ErrorContains(t, err, "retained from an earlier instance")
				return
			}
			assert.NoError(t, err)
		})
	}
}

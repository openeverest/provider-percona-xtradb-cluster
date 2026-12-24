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
	"time"

	backupv1alpha1 "github.com/openeverest/openeverest/v2/api/backup/v1alpha1"
	common "github.com/openeverest/openeverest/v2/api/common/v1alpha1"
	corev1alpha1 "github.com/openeverest/openeverest/v2/api/core/v1alpha1"
	"github.com/openeverest/openeverest/v2/provider-runtime/controller"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

// pitrTestContext builds a controller.Context backed by a fake client indexed
// on spec.origin.instanceRef.name, as the real runtime indexes it for any
// provider implementing BackupProvider.
func pitrTestContext(t *testing.T, objs ...client.Object) *controller.Context {
	t.Helper()

	scheme := runtime.NewScheme()
	require.NoError(t, backupv1alpha1.AddToScheme(scheme))
	require.NoError(t, corev1alpha1.AddToScheme(scheme))

	cl := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(objs...).
		WithIndex(&backupv1alpha1.Backup{}, controller.IndexBackupInstanceName, func(obj client.Object) []string {
			b, ok := obj.(*backupv1alpha1.Backup)
			if !ok || b.Spec.Origin.InstanceRef == nil {
				return nil
			}
			return []string{b.Spec.Origin.InstanceRef.Name}
		}).
		Build()

	in := &corev1alpha1.Instance{ObjectMeta: metav1.ObjectMeta{Name: "db", Namespace: "team-a"}}
	return controller.NewContext(context.Background(), cl, in, "percona-xtradb-cluster")
}

func succeededBackup(name, instance, storage string, completedAt time.Time) *backupv1alpha1.Backup {
	t := metav1.NewTime(completedAt)
	return &backupv1alpha1.Backup{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "team-a"},
		Spec: backupv1alpha1.BackupSpec{
			Origin:     backupv1alpha1.BackupOrigin{Type: backupv1alpha1.BackupOriginTypeInstance, InstanceRef: &common.ObjectRef{Name: instance}},
			StorageRef: common.ObjectRef{Name: storage},
		},
		Status: backupv1alpha1.BackupStatus{
			State:       backupv1alpha1.BackupStateSucceeded,
			CompletedAt: &t,
		},
	}
}

func TestSelectPITRBaseBackup_PastTargetWithNoBaseFails(t *testing.T) {
	t.Parallel()

	c := pitrTestContext(t)
	target := time.Now().Add(-time.Hour)
	pitr := &backupv1alpha1.DataSourcePointInTime{
		RecoveryTarget: backupv1alpha1.RecoveryTargetDate,
		Date:           &metav1.Time{Time: target},
	}

	_, status := selectPITRBaseBackup(c, "team-a", "db", "s3-main", pitr, &common.TypedObjectRef{})
	require.NotNil(t, status)
	assert.Equal(t, backupv1alpha1.RestoreStateFailed, status.State,
		"a target in the past can never gain a base; the restore must fail, not stay Pending forever")
	assert.Contains(t, status.Message, "in the past")
}

func TestSelectPITRBaseBackup_FutureTargetWithNoBaseStaysPending(t *testing.T) {
	t.Parallel()

	c := pitrTestContext(t)
	target := time.Now().Add(time.Hour)
	pitr := &backupv1alpha1.DataSourcePointInTime{
		RecoveryTarget: backupv1alpha1.RecoveryTargetDate,
		Date:           &metav1.Time{Time: target},
	}

	_, status := selectPITRBaseBackup(c, "team-a", "db", "s3-main", pitr, &common.TypedObjectRef{})
	require.NotNil(t, status)
	assert.Equal(t, backupv1alpha1.RestoreStatePending, status.State,
		"a backup may still complete before a future target")
}

func TestSelectPITRBaseBackup_IgnoresOtherInstanceAndStorage(t *testing.T) {
	t.Parallel()

	now := time.Now()
	c := pitrTestContext(t,
		succeededBackup("other-instance", "other-db", "s3-main", now.Add(-2*time.Hour)),
		succeededBackup("other-storage", "db", "s3-secondary", now.Add(-2*time.Hour)),
	)

	_, status := selectPITRBaseBackup(c, "team-a", "db", "s3-main", &backupv1alpha1.DataSourcePointInTime{
		RecoveryTarget: backupv1alpha1.RecoveryTargetDate,
		Date:           &metav1.Time{Time: now.Add(-time.Hour)},
	}, &common.TypedObjectRef{})
	require.NotNil(t, status)
	assert.Equal(t, backupv1alpha1.RestoreStateFailed, status.State)
}

func TestSelectPITRBaseBackup_PicksNewestBackupAtOrBeforeTarget(t *testing.T) {
	t.Parallel()

	now := time.Now()
	c := pitrTestContext(t,
		succeededBackup("older", "db", "s3-main", now.Add(-3*time.Hour)),
		succeededBackup("newer", "db", "s3-main", now.Add(-time.Hour)),
		succeededBackup("after-target", "db", "s3-main", now.Add(time.Hour)),
	)

	name, status := selectPITRBaseBackup(c, "team-a", "db", "s3-main", &backupv1alpha1.DataSourcePointInTime{
		RecoveryTarget: backupv1alpha1.RecoveryTargetDate,
		Date:           &metav1.Time{Time: now.Add(-30 * time.Minute)},
	}, &common.TypedObjectRef{})
	require.Nil(t, status)
	assert.Equal(t, "newer", name)
}


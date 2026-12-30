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

	backupv1 "github.com/openeverest/openeverest/api/v2/backup/v1"
	common "github.com/openeverest/openeverest/api/v2/common/v1"
	oecorev1 "github.com/openeverest/openeverest/api/v2/core/v1"
	"github.com/openeverest/openeverest/provider-runtime/v2/controller"
	pxcv1 "github.com/percona/percona-xtradb-cluster-operator/pkg/apis/pxc/v1"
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
	require.NoError(t, backupv1.AddToScheme(scheme))
	require.NoError(t, oecorev1.AddToScheme(scheme))
	require.NoError(t, pxcv1.SchemeBuilder.AddToScheme(scheme))

	cl := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(objs...).
		WithIndex(&backupv1.Backup{}, controller.IndexBackupInstanceName, func(obj client.Object) []string {
			b, ok := obj.(*backupv1.Backup)
			if !ok || b.Spec.Origin.InstanceRef == nil {
				return nil
			}
			return []string{b.Spec.Origin.InstanceRef.Name}
		}).
		Build()

	in := &oecorev1.Instance{ObjectMeta: metav1.ObjectMeta{Name: "db", Namespace: "team-a"}}
	return controller.NewContext(context.Background(), cl, in, "percona-xtradb-cluster")
}

func succeededBackup(name, instance, storage string, completedAt time.Time) *backupv1.Backup {
	t := metav1.NewTime(completedAt)
	return &backupv1.Backup{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "team-a"},
		Spec: backupv1.BackupSpec{
			Origin:     backupv1.BackupOrigin{Type: backupv1.BackupOriginTypeInstance, InstanceRef: &common.ObjectRef{Name: instance}},
			StorageRef: common.ObjectRef{Name: storage},
		},
		Status: backupv1.BackupStatus{
			State:       backupv1.BackupStateSucceeded,
			CompletedAt: &t,
		},
	}
}

func TestSelectPITRBaseBackup_PastTargetWithNoBaseFails(t *testing.T) {
	t.Parallel()

	c := pitrTestContext(t)
	target := time.Now().Add(-time.Hour)
	pitr := &backupv1.DataSourcePointInTime{
		RecoveryTarget: backupv1.RecoveryTargetDate,
		Date:           &metav1.Time{Time: target},
	}

	_, status := selectPITRBaseBackup(c, "team-a", "db", "s3-main", pitr, &common.TypedObjectRef{})
	require.NotNil(t, status)
	assert.Equal(t, backupv1.RestoreStateFailed, status.State,
		"a target in the past can never gain a base; the restore must fail, not stay Pending forever")
	assert.Contains(t, status.Message, "in the past")
}

func TestSelectPITRBaseBackup_FutureTargetWithNoBaseStaysPending(t *testing.T) {
	t.Parallel()

	c := pitrTestContext(t)
	target := time.Now().Add(time.Hour)
	pitr := &backupv1.DataSourcePointInTime{
		RecoveryTarget: backupv1.RecoveryTargetDate,
		Date:           &metav1.Time{Time: target},
	}

	_, status := selectPITRBaseBackup(c, "team-a", "db", "s3-main", pitr, &common.TypedObjectRef{})
	require.NotNil(t, status)
	assert.Equal(t, backupv1.RestoreStatePending, status.State,
		"a backup may still complete before a future target")
}

func TestSelectPITRBaseBackup_IgnoresOtherInstanceAndStorage(t *testing.T) {
	t.Parallel()

	now := time.Now()
	c := pitrTestContext(t,
		succeededBackup("other-instance", "other-db", "s3-main", now.Add(-2*time.Hour)),
		succeededBackup("other-storage", "db", "s3-secondary", now.Add(-2*time.Hour)),
	)

	_, status := selectPITRBaseBackup(c, "team-a", "db", "s3-main", &backupv1.DataSourcePointInTime{
		RecoveryTarget: backupv1.RecoveryTargetDate,
		Date:           &metav1.Time{Time: now.Add(-time.Hour)},
	}, &common.TypedObjectRef{})
	require.NotNil(t, status)
	assert.Equal(t, backupv1.RestoreStateFailed, status.State)
}

func TestSelectPITRBaseBackup_PicksNewestBackupAtOrBeforeTarget(t *testing.T) {
	t.Parallel()

	now := time.Now()
	c := pitrTestContext(t,
		succeededBackup("older", "db", "s3-main", now.Add(-3*time.Hour)),
		succeededBackup("newer", "db", "s3-main", now.Add(-time.Hour)),
		succeededBackup("after-target", "db", "s3-main", now.Add(time.Hour)),
	)

	base, status := selectPITRBaseBackup(c, "team-a", "db", "s3-main", &backupv1.DataSourcePointInTime{
		RecoveryTarget: backupv1.RecoveryTargetDate,
		Date:           &metav1.Time{Time: now.Add(-30 * time.Minute)},
	}, &common.TypedObjectRef{})
	require.Nil(t, status)
	assert.Equal(t, "newer", base.Name)
}

func operatorRestore(name, cluster string, createdAt time.Time) *pxcv1.PerconaXtraDBClusterRestore {
	return &pxcv1.PerconaXtraDBClusterRestore{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "team-a", CreationTimestamp: metav1.NewTime(createdAt)},
		Spec:       pxcv1.PerconaXtraDBClusterRestoreSpec{PXCCluster: cluster},
	}
}

func TestPITRStreamBroken(t *testing.T) {
	t.Parallel()

	now := time.Now().Truncate(time.Second)
	backupAt := now.Add(-3 * time.Hour)
	restoredAt := now.Add(-2 * time.Hour)

	latest := backupv1.DataSourcePointInTime{RecoveryTarget: backupv1.RecoveryTargetLatest}
	date := func(d time.Time) backupv1.DataSourcePointInTime {
		return backupv1.DataSourcePointInTime{
			RecoveryTarget: backupv1.RecoveryTargetDate, Date: &metav1.Time{Time: d},
		}
	}

	tests := []struct {
		name     string
		restores []client.Object
		pitr     backupv1.DataSourcePointInTime
		broken   bool
	}{
		{"no earlier restore", nil, latest, false},
		{"latest after a restore", []client.Object{operatorRestore("r1", "db", restoredAt)}, latest, true},
		{"date after a restore", []client.Object{operatorRestore("r1", "db", restoredAt)}, date(restoredAt.Add(time.Minute)), true},
		{"date before the restore", []client.Object{operatorRestore("r1", "db", restoredAt)}, date(restoredAt.Add(-time.Minute)), true},
		{"restore older than the backup", []client.Object{operatorRestore("r1", "db", backupAt.Add(-time.Minute))}, latest, false},
		{"restore of another instance", []client.Object{operatorRestore("r1", "other", restoredAt)}, latest, false},
		{"already started, with a later restore", []client.Object{
			operatorRestore("this", "db", now), operatorRestore("later", "db", now.Add(time.Minute)),
		}, latest, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			restore := &backupv1.Restore{
				ObjectMeta: metav1.ObjectMeta{Name: "this", Namespace: "team-a"},
				Spec: backupv1.RestoreSpec{DataSource: backupv1.DataSource{
					Type: backupv1.DataSourceTypePointInTime, PointInTime: &tt.pitr,
				}},
			}
			broken, err := pitrStreamBroken(pitrTestContext(t, tt.restores...), restore, "db",
				succeededBackup("base", "db", "s3-main", backupAt))
			require.NoError(t, err)
			assert.Equal(t, tt.broken, broken != nil)
		})
	}
}

// TestResolvePointInTimeSourceRestoreType checks that the recovery target
// reaches the PXC operator in its recoverer's spelling: it fails a restore of
// type "Date" with "undefined pitr restore type".
func TestResolvePointInTimeSourceRestoreType(t *testing.T) {
	t.Parallel()

	completed := time.Date(2026, 12, 21, 13, 0, 0, 0, time.UTC)
	target := metav1.NewTime(time.Date(2026, 12, 21, 15, 30, 0, 0, time.FixedZone("CET", 3600)))
	opBackup := &pxcv1.PerconaXtraDBClusterBackup{
		ObjectMeta: metav1.ObjectMeta{Name: "base", Namespace: "team-a"},
		Status:     pxcv1.PXCBackupStatus{State: pxcv1.BackupSucceeded},
	}
	restore := func(rt backupv1.RecoveryTarget, date *metav1.Time) *backupv1.Restore {
		return &backupv1.Restore{
			ObjectMeta: metav1.ObjectMeta{Name: "r", Namespace: "team-a"},
			Spec: backupv1.RestoreSpec{
				InstanceRef: common.ObjectRef{Name: "db"},
				DataSource: backupv1.DataSource{
					Type: backupv1.DataSourceTypePointInTime,
					PointInTime: &backupv1.DataSourcePointInTime{
						Source:         backupv1.StreamSource{StorageRef: common.ObjectRef{Name: "s1"}},
						RecoveryTarget: rt,
						Date:           date,
					},
				},
			},
		}
	}

	tests := []struct {
		name     string
		target   backupv1.RecoveryTarget
		date     *metav1.Time
		wantType string
		wantDate string
	}{
		{name: "Date", target: backupv1.RecoveryTargetDate, date: &target, wantType: "date", wantDate: "2026-12-21 14:30:00"},
		{name: "Latest", target: backupv1.RecoveryTargetLatest, wantType: "latest"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			c := pitrTestContext(t, succeededBackup("base", "db", "s1", completed), opBackup.DeepCopy())
			name, pitr, status, err := resolvePointInTimeSource(c, restore(tt.target, tt.date), nil)
			require.NoError(t, err)
			require.Nil(t, status)
			assert.Equal(t, "base", name)
			require.NotNil(t, pitr)
			assert.Equal(t, tt.wantType, pitr.Type)
			assert.Equal(t, tt.wantDate, pitr.Date)
		})
	}

	t.Run("unknown target fails the restore", func(t *testing.T) {
		t.Parallel()
		c := pitrTestContext(t, succeededBackup("base", "db", "s1", completed), opBackup.DeepCopy())
		_, pitr, status, err := resolvePointInTimeSource(c, restore("Earliest", nil), nil)
		require.NoError(t, err)
		assert.Nil(t, pitr)
		require.NotNil(t, status)
		assert.Equal(t, backupv1.RestoreStateFailed, status.State)
		assert.Contains(t, status.Message, `"Earliest"`)
	})
}

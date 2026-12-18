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
	"time"

	backupv1alpha1 "github.com/openeverest/openeverest/v2/api/backup/v1alpha1"
	apicommon "github.com/openeverest/openeverest/v2/api/common/v1alpha1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func testImport() *backupv1alpha1.BackupImport {
	return &backupv1alpha1.BackupImport{
		ObjectMeta: metav1.ObjectMeta{Name: "imp", Namespace: "team-a"},
		Spec: backupv1alpha1.BackupImportSpec{
			ClassRef:   apicommon.ObjectRef{Name: "pxc"},
			StorageRef: apicommon.ObjectRef{Name: "my-s3"},
		},
	}
}

// fullBackupObjects returns the storage-prefix-relative object keys the PXC
// backup job writes for a single full xtrabackup backup at name: its data
// files, the sst_info directory and both checksums.
func fullBackupObjects(name string, startedAt, completedAt time.Time) []s3Object {
	return []s3Object{
		{key: name + "/xtrabackup_info", lastModified: startedAt},
		{key: name + "/ibdata1", lastModified: startedAt.Add(time.Second)},
		{key: name + ".sst_info/00000000000000000000000000000000.qp.lz4", lastModified: startedAt.Add(2 * time.Second)},
		{key: name + ".sst_info.md5", lastModified: completedAt},
		{key: name + ".md5", lastModified: completedAt},
	}
}

func TestDiscoverXtrabackupBackups(t *testing.T) {
	t.Parallel()

	t.Run("a full xtrabackup backup is recognised by its md5 and sst_info", func(t *testing.T) {
		t.Parallel()

		started := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
		completed := started.Add(5 * time.Minute)
		objects := fullBackupObjects("mycluster-2026-10-01-12:00:00-full", started, completed)

		backups := discoverXtrabackupBackups(testImport(), objects)

		require.Len(t, backups, 1)
		b := backups[0]
		assert.Equal(t, backupv1alpha1.BackupOriginTypeExternal, b.Spec.Origin.Type)
		assert.Equal(t, "mycluster-2026-10-01-12:00:00-full", b.Spec.Origin.External.Path)
		assert.Equal(t, metav1.NewTime(started), b.Spec.Origin.External.StartedAt)
		assert.Equal(t, metav1.NewTime(completed), b.Spec.Origin.External.CompletedAt)
		assert.Equal(t, "full", b.Spec.Origin.External.SourceMetadata.BackupType)
		assert.Equal(t, "pxc", b.Spec.ClassRef.Name)
		assert.Equal(t, "my-s3", b.Spec.StorageRef.Name)
		assert.Equal(t, backupv1alpha1.BackupDeletionPolicyRetain, b.Spec.DeletionPolicy)
		assert.Equal(t, "team-a", b.Namespace)
		assert.Equal(t, importBackupName("my-s3", "mycluster-2026-10-01-12:00:00-full"), b.Name)
	})

	t.Run("OpenEverest v1's layout nests the backup under cluster name/UID", func(t *testing.T) {
		t.Parallel()

		started := time.Date(2026, 9, 1, 8, 0, 0, 0, time.UTC)
		completed := started.Add(time.Minute)
		name := "mycluster/5e39a7e2-7d2d-4c1a-9a9a-000000000000/mycluster-2026-09-01-08:00:00-full"
		objects := fullBackupObjects(name, started, completed)

		backups := discoverXtrabackupBackups(testImport(), objects)

		require.Len(t, backups, 1)
		assert.Equal(t, name, backups[0].Spec.Origin.External.Path)
	})

	t.Run("an incremental backup is typed accordingly", func(t *testing.T) {
		t.Parallel()

		started := time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
		completed := started.Add(time.Minute)
		name := "mycluster-2026-10-01-12:00:00-full.incr/mycluster-2026-10-02-12:00:00-incr"
		objects := fullBackupObjects(name, started, completed)

		backups := discoverXtrabackupBackups(testImport(), objects)

		require.Len(t, backups, 1)
		assert.Equal(t, "incremental", backups[0].Spec.Origin.External.SourceMetadata.BackupType)
	})

	t.Run("a checksum without a matching sst_info directory is not a backup", func(t *testing.T) {
		t.Parallel()

		objects := []s3Object{
			{key: "not-a-backup.md5", lastModified: time.Now()},
			{key: "not-a-backup/somefile", lastModified: time.Now()},
		}

		backups := discoverXtrabackupBackups(testImport(), objects)

		assert.Empty(t, backups)
	})

	t.Run("an sst_info directory without its own backup md5 is not a backup", func(t *testing.T) {
		t.Parallel()

		objects := []s3Object{
			{key: "orphan.sst_info/data.qp.lz4", lastModified: time.Now()},
			{key: "orphan.sst_info.md5", lastModified: time.Now()},
		}

		backups := discoverXtrabackupBackups(testImport(), objects)

		assert.Empty(t, backups)
	})

	t.Run("multiple backups are returned sorted by name", func(t *testing.T) {
		t.Parallel()

		now := time.Now()
		var objects []s3Object
		objects = append(objects, fullBackupObjects("b-backup", now, now)...)
		objects = append(objects, fullBackupObjects("a-backup", now, now)...)

		backups := discoverXtrabackupBackups(testImport(), objects)

		require.Len(t, backups, 2)
		assert.Equal(t, "a-backup", backups[0].Spec.Origin.External.Path)
		assert.Equal(t, "b-backup", backups[1].Spec.Origin.External.Path)
	})
}

func TestEarliestDataObjectTime(t *testing.T) {
	t.Parallel()

	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	objects := []s3Object{
		{key: "backup1/file2", lastModified: t0.Add(time.Minute)},
		{key: "backup1/file1", lastModified: t0},
		{key: "backup1.md5", lastModified: t0.Add(5 * time.Minute)},
		{key: "backup2/file1", lastModified: t0.Add(time.Hour)},
	}

	earliest := earliestDataObjectTime(objects, []string{"backup1", "backup2"})

	assert.Equal(t, t0, earliest["backup1"])
	assert.Equal(t, t0.Add(time.Hour), earliest["backup2"])
}

func TestImportBackupName_DeterministicAndDistinct(t *testing.T) {
	t.Parallel()

	a1 := importBackupName("storage-a", "mycluster/uid/20261001-120000-full")
	a2 := importBackupName("storage-a", "mycluster/uid/20261001-120000-full")
	assert.Equal(t, a1, a2, "same inputs must yield the same name")

	b := importBackupName("storage-b", "mycluster/uid/20261001-120000-full")
	assert.NotEqual(t, a1, b, "different storages must yield different names")

	c := importBackupName("storage-a", "mycluster/uid/20261002-120000-full")
	assert.NotEqual(t, a1, c, "different paths must yield different names")
}

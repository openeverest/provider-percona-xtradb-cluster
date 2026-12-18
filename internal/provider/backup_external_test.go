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

	backupv1alpha1 "github.com/openeverest/openeverest/v2/api/backup/v1alpha1"
	apicommon "github.com/openeverest/openeverest/v2/api/common/v1alpha1"
	pxcv1 "github.com/percona/percona-xtradb-cluster-operator/pkg/apis/pxc/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

// externalBackup returns an External-origin Backup CR on storage, whose
// xtrabackup repo-relative path is encoded in path (as ImportBackups lays it
// out).
func externalBackup(name, storage, path string) *backupv1alpha1.Backup {
	return &backupv1alpha1.Backup{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: bsTestNamespace},
		Spec: backupv1alpha1.BackupSpec{
			Origin: backupv1alpha1.BackupOrigin{
				Type:     backupv1alpha1.BackupOriginTypeExternal,
				External: &backupv1alpha1.BackupOriginExternal{Path: path},
			},
			ClassRef:       apicommon.ObjectRef{Name: "pxc"},
			StorageRef:     apicommon.ObjectRef{Name: storage},
			DeletionPolicy: backupv1alpha1.BackupDeletionPolicyRetain,
		},
	}
}

func mkRestore(instanceName, backupName string) *backupv1alpha1.Restore {
	return &backupv1alpha1.Restore{
		ObjectMeta: metav1.ObjectMeta{Name: "r1", Namespace: bsTestNamespace},
		Spec: backupv1alpha1.RestoreSpec{
			InstanceRef: apicommon.ObjectRef{Name: instanceName},
			DataSource: backupv1alpha1.DataSource{
				Type:   backupv1alpha1.DataSourceTypeBackup,
				Backup: &backupv1alpha1.DataSourceBackup{BackupRef: apicommon.ObjectRef{Name: backupName}},
			},
		},
	}
}

func TestResolveExternalBackupSource(t *testing.T) {
	t.Parallel()

	t.Run("builds a PXCBackupStatus pointing straight at the storage", func(t *testing.T) {
		t.Parallel()

		backup := externalBackup("ext1", "main", "mycluster/cluster-uid/mycluster-2026-10-01-12:00:00-full")
		objs := append(bsSecrets(), bsStorage("main", true, bsTestS3, nil), backup)
		c := backupContext(t, nil, interceptor.Funcs{}, objs...)

		status, pending, err := resolveExternalBackupSource(c, backup, nil)

		require.NoError(t, err)
		require.Nil(t, pending)
		require.NotNil(t, status)
		assert.Equal(t, pxcv1.BackupStorageS3, status.StorageType)
		require.NotNil(t, status.S3)
		assert.Equal(t, "acme-backups/pxc", status.S3.Bucket)
		assert.Equal(t, bsTestCredentials, status.S3.CredentialsSecret)
		assert.Equal(t, "us-east-1", status.S3.Region)
		assert.Equal(t, "https://s3.us-east-1.amazonaws.com", status.S3.EndpointURL)
		assert.Equal(t,
			pxcv1.PXCBackupDestination("s3://acme-backups/pxc/mycluster/cluster-uid/mycluster-2026-10-01-12:00:00-full"),
			status.Destination,
		)
		assert.Nil(t, status.VerifyTLS)
	})

	t.Run("skipping certificate verification turns verifyTLS off", func(t *testing.T) {
		t.Parallel()

		backup := externalBackup("ext1", "main", "mycluster/uid/backup-full")
		tls := &apicommon.TLSConfig{InsecureSkipVerify: true}
		objs := append(bsSecrets(), bsStorage("main", true, bsTestS3, tls), backup)
		c := backupContext(t, nil, interceptor.Funcs{}, objs...)

		status, pending, err := resolveExternalBackupSource(c, backup, nil)

		require.NoError(t, err)
		require.Nil(t, pending)
		require.NotNil(t, status.VerifyTLS)
		assert.False(t, *status.VerifyTLS)
	})

	t.Run("a custom CA is read from the storage's Secret", func(t *testing.T) {
		t.Parallel()

		backup := externalBackup("ext1", "main", "mycluster/uid/backup-full")
		tls := &apicommon.TLSConfig{CA: &apicommon.CABundleSource{
			SecretKeyRef: &apicommon.SecretKeyRef{Name: bsTestCA, Key: "ca.crt"},
		}}
		objs := append(bsSecrets(), bsStorage("main", true, bsTestS3, tls), backup)
		c := backupContext(t, nil, interceptor.Funcs{}, objs...)

		status, pending, err := resolveExternalBackupSource(c, backup, nil)

		require.NoError(t, err)
		require.Nil(t, pending)
		require.NotNil(t, status.S3.CABundle)
		assert.Equal(t, bsTestCA, status.S3.CABundle.Name)
		assert.Equal(t, "ca.crt", status.S3.CABundle.Key)
	})

	t.Run("missing origin.external.path fails", func(t *testing.T) {
		t.Parallel()

		backup := &backupv1alpha1.Backup{
			ObjectMeta: metav1.ObjectMeta{Name: "ext1", Namespace: bsTestNamespace},
			Spec: backupv1alpha1.BackupSpec{
				Origin:     backupv1alpha1.BackupOrigin{Type: backupv1alpha1.BackupOriginTypeExternal},
				StorageRef: apicommon.ObjectRef{Name: "main"},
			},
		}
		c := backupContext(t, nil, interceptor.Funcs{}, bsSecrets()...)

		status, pending, err := resolveExternalBackupSource(c, backup, nil)

		require.NoError(t, err)
		require.Nil(t, status)
		require.NotNil(t, pending)
		assert.Equal(t, backupv1alpha1.RestoreStateFailed, pending.State)
	})

	t.Run("missing BackupStorage waits", func(t *testing.T) {
		t.Parallel()

		backup := externalBackup("ext1", "gone", "mycluster/uid/backup-full")
		c := backupContext(t, nil, interceptor.Funcs{}, bsSecrets()...)

		status, pending, err := resolveExternalBackupSource(c, backup, nil)

		require.NoError(t, err)
		require.Nil(t, status)
		require.NotNil(t, pending)
		assert.Equal(t, backupv1alpha1.RestoreStatePending, pending.State)
	})
}

func TestResolveBackupSource_External(t *testing.T) {
	t.Parallel()

	t.Run("an external source Backup resolves to a backupSource, not an operator backup name", func(t *testing.T) {
		t.Parallel()

		backup := externalBackup("ext1", "main", "mycluster/uid/backup-full")
		objs := append(bsSecrets(), bsStorage("main", true, bsTestS3, nil), backup)
		c := backupContext(t, nil, interceptor.Funcs{}, objs...)

		name, backupSource, pending, err := resolveBackupSource(c, mkRestore(bsTestInstance, "ext1"), nil)

		require.NoError(t, err)
		require.Nil(t, pending)
		assert.Empty(t, name)
		require.NotNil(t, backupSource)
		assert.Equal(t, pxcv1.BackupStorageS3, backupSource.StorageType)
	})

	t.Run("a failed source Backup is rejected", func(t *testing.T) {
		t.Parallel()

		backup := externalBackup("ext1", "main", "mycluster/uid/backup-full")
		backup.Status.State = backupv1alpha1.BackupStateFailed
		objs := append(bsSecrets(), bsStorage("main", true, bsTestS3, nil), backup)
		c := backupContext(t, nil, interceptor.Funcs{}, objs...)

		_, _, pending, err := resolveBackupSource(c, mkRestore(bsTestInstance, "ext1"), nil)

		require.NoError(t, err)
		require.NotNil(t, pending)
		assert.Equal(t, backupv1alpha1.RestoreStateFailed, pending.State)
	})

	t.Run("an Instance-origin source Backup still resolves by name", func(t *testing.T) {
		t.Parallel()

		backup := &backupv1alpha1.Backup{
			ObjectMeta: metav1.ObjectMeta{Name: "inst1", Namespace: bsTestNamespace},
			Spec: backupv1alpha1.BackupSpec{
				Origin: backupv1alpha1.BackupOrigin{
					Type:        backupv1alpha1.BackupOriginTypeInstance,
					InstanceRef: &apicommon.ObjectRef{Name: bsTestInstance},
				},
				StorageRef: apicommon.ObjectRef{Name: "main"},
			},
		}
		c := backupContext(t, nil, interceptor.Funcs{}, backup)

		name, backupSource, pending, err := resolveBackupSource(c, mkRestore(bsTestInstance, "inst1"), nil)

		require.NoError(t, err)
		require.Nil(t, pending)
		assert.Equal(t, "inst1", name)
		assert.Nil(t, backupSource)
	})
}

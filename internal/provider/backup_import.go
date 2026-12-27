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
	"hash/fnv"
	"sort"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/log"

	backupv1alpha1 "github.com/openeverest/openeverest/api/v2/backup/v1alpha1"
	"github.com/openeverest/openeverest/provider-runtime/v2/controller"

	"github.com/openeverest/provider-percona-xtradb-cluster/internal/openeverestcompat"
)

// Compile-time interface check.
var _ controller.BackupImporter = (*PXCProvider)(nil)

const (
	// xtrabackupMD5Suffix is the object-key suffix of the checksum file the
	// backup job writes next to every xtrabackup backup it takes, whether a
	// full or an incremental one (see removeBackupObjects in the operator's
	// pxcbackup controller, which deletes it alongside the backup itself).
	xtrabackupMD5Suffix = ".md5"
	// xtrabackupSSTInfoDir is the directory suffix of the sst_info metadata
	// the backup job writes alongside the backup's own data, next to
	// xtrabackupMD5Suffix. Its presence, together with the backup's own
	// ".md5" object, is what tells an xtrabackup backup apart from any other
	// object sitting in the storage.
	xtrabackupSSTInfoDir = ".sst_info"
	// xtrabackupSSTInfoMD5Suffix is the sst_info directory's own checksum
	// object, not a backup's: "<name>.sst_info.md5". A plain suffix match on
	// xtrabackupMD5Suffix would otherwise mistake it for a backup named
	// "<name>.sst_info".
	xtrabackupSSTInfoMD5Suffix = xtrabackupSSTInfoDir + xtrabackupMD5Suffix
)

// s3Object is one object-storage entry discovered while listing a
// BackupStorage's bucket: its storage-prefix-relative key and the time S3
// recorded it was last written.
type s3Object struct {
	key          string
	lastModified time.Time
}

// ImportBackups implements controller.BackupImporter. It lists storage,
// recognises each xtrabackup backup by the "<name>.md5" checksum object and
// the "<name>.sst_info/" directory the operator's backup job writes next to
// it (see removeBackupObjects in the pxcbackup controller), and returns one
// External Backup per backup found. Because this looks only for that
// layout, it also discovers backups written by OpenEverest v1 (under
// "<cluster name>/<cluster UID>/") and by any other tool or cluster that
// wrote the same xtrabackup layout into the storage.
func (p *PXCProvider) ImportBackups(
	ctx context.Context,
	imp *backupv1alpha1.BackupImport,
	storage *backupv1alpha1.BackupStorage,
) (controller.BackupImportExecutionStatus, error) {
	l := log.FromContext(ctx).WithValues("backupImport", imp.Name, "storage", storage.Name)

	s3c, err := openeverestcompat.NewS3Client(ctx, p.client, storage)
	if err != nil {
		return controller.BackupImportExecutionStatus{}, fmt.Errorf("build S3 client: %w", err)
	}

	bucket := storage.Spec.Location.ObjectStore.Bucket
	// Backup paths are relative to the storage's location.
	var prefix string
	if storage.Spec.Location.ObjectStore.Prefix != "" {
		prefix = storage.Spec.Location.ObjectStore.Prefix + "/"
	}

	objects, err := listAllObjects(ctx, s3c, bucket, prefix)
	if err != nil {
		return controller.BackupImportExecutionStatus{}, fmt.Errorf("list objects in bucket %q: %w", bucket, err)
	}

	backups := discoverXtrabackupBackups(imp, objects)

	l.Info("discovered xtrabackup backups", "count", len(backups))
	return controller.BackupImportExecutionStatus{
		Backups: backups,
		State:   backupv1alpha1.BackupImportStateSucceeded,
	}, nil
}

// listAllObjects lists every object under prefix in bucket, returning keys
// relative to prefix.
func listAllObjects(ctx context.Context, s3c *s3.Client, bucket, prefix string) ([]s3Object, error) {
	var objects []s3Object

	paginator := s3.NewListObjectsV2Paginator(s3c, &s3.ListObjectsV2Input{
		Bucket: aws.String(bucket),
		Prefix: aws.String(prefix),
	})
	for paginator.HasMorePages() {
		page, err := paginator.NextPage(ctx)
		if err != nil {
			return nil, err
		}
		for _, obj := range page.Contents {
			objects = append(objects, s3Object{
				key:          strings.TrimPrefix(aws.ToString(obj.Key), prefix),
				lastModified: aws.ToTime(obj.LastModified),
			})
		}
	}

	return objects, nil
}

// discoverXtrabackupBackups finds every xtrabackup backup among objects
// (storage-prefix-relative keys) and builds the corresponding External
// Backup CRs, sorted by name for a deterministic result.
func discoverXtrabackupBackups(imp *backupv1alpha1.BackupImport, objects []s3Object) []*backupv1alpha1.Backup {
	md5LastModified := map[string]time.Time{}
	hasSSTInfo := map[string]bool{}

	for _, obj := range objects {
		switch {
		case strings.HasSuffix(obj.key, xtrabackupSSTInfoMD5Suffix):
			// The sst_info directory's own checksum, not a backup's.
			continue
		case strings.HasSuffix(obj.key, xtrabackupMD5Suffix):
			md5LastModified[strings.TrimSuffix(obj.key, xtrabackupMD5Suffix)] = obj.lastModified
		default:
			if idx := strings.Index(obj.key, xtrabackupSSTInfoDir+"/"); idx >= 0 {
				hasSSTInfo[obj.key[:idx]] = true
			}
		}
	}

	var names []string
	for name := range md5LastModified {
		if hasSSTInfo[name] {
			names = append(names, name)
		}
	}
	sort.Strings(names)

	startedAt := earliestDataObjectTime(objects, names)

	backups := make([]*backupv1alpha1.Backup, 0, len(names))
	for _, name := range names {
		completedAt := md5LastModified[name]
		started := completedAt
		if t, ok := startedAt[name]; ok {
			started = t
		}
		backups = append(backups, buildImportedBackup(imp, name, started, completedAt))
	}

	return backups
}

// earliestDataObjectTime returns, for every name in names, the earliest
// LastModified timestamp among the objects stored under "<name>/" — the
// backup's own data directory — approximating when the backup started.
// xtrabackup backup.info files carry no timestamps of their own (see
// BackupMeta in the operator's xtrabackup sidecar), so object-storage
// timestamps are the only signal available, generically, for data written
// by any tool.
func earliestDataObjectTime(objects []s3Object, names []string) map[string]time.Time {
	earliest := make(map[string]time.Time, len(names))
	for _, obj := range objects {
		for _, name := range names {
			if !strings.HasPrefix(obj.key, name+"/") {
				continue
			}
			if t, ok := earliest[name]; !ok || obj.lastModified.Before(t) {
				earliest[name] = obj.lastModified
			}
		}
	}
	return earliest
}

// buildImportedBackup builds the External Backup CR for the xtrabackup
// backup at path name, carrying the import's classRef/storageRef and a
// deterministic name so re-running discovery never duplicates.
func buildImportedBackup(imp *backupv1alpha1.BackupImport, name string, startedAt, completedAt time.Time) *backupv1alpha1.Backup {
	backupType := "full"
	if strings.HasSuffix(name, "-incr") {
		backupType = "incremental"
	}

	return &backupv1alpha1.Backup{
		ObjectMeta: metav1.ObjectMeta{
			Name:      importBackupName(imp.Spec.StorageRef.Name, name),
			Namespace: imp.Namespace,
		},
		Spec: backupv1alpha1.BackupSpec{
			Origin: backupv1alpha1.BackupOrigin{
				Type: backupv1alpha1.BackupOriginTypeExternal,
				External: &backupv1alpha1.BackupOriginExternal{
					Path:        name,
					StartedAt:   metav1.NewTime(startedAt),
					CompletedAt: metav1.NewTime(completedAt),
					SourceMetadata: &backupv1alpha1.BackupSourceMetadata{
						BackupType: backupType,
					},
				},
			},
			ClassRef:       imp.Spec.ClassRef,
			StorageRef:     imp.Spec.StorageRef,
			DeletionPolicy: backupv1alpha1.BackupDeletionPolicyRetain,
		},
	}
}

// importBackupName derives a deterministic Backup CR name from the (storage,
// path) pair so re-running discovery never creates duplicates. The name is
// "import-" followed by a 64-bit FNV-1a hash rendered as 16 hex digits, which
// is stable, DNS-safe, and collision-resistant for practical bucket sizes.
func importBackupName(storageName, path string) string {
	h := fnv.New64a()
	_, _ = h.Write([]byte(storageName))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(path))
	return fmt.Sprintf("import-%016x", h.Sum64())
}

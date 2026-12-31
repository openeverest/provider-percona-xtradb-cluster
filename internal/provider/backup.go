package provider

import (
	"context"
	"fmt"
	"path"
	"strings"
	"time"

	backupv1 "github.com/openeverest/openeverest/api/v2/backup/v1"
	common "github.com/openeverest/openeverest/api/v2/common/v1"
	s3class "github.com/openeverest/openeverest/backupstorageclasses/v2/s3"
	"github.com/openeverest/openeverest/provider-runtime/v2/controller"
	"github.com/openeverest/provider-percona-xtradb-cluster/definition/backupclasses"
	"github.com/openeverest/provider-percona-xtradb-cluster/internal/openeverestcompat"
	pxcv1 "github.com/percona/percona-xtradb-cluster-operator/pkg/apis/pxc/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

const (
	pxcBackupDeleteDataFinalizer = "percona.com/delete-backup"
	instanceNameLabelKey         = "instanceName"
)

type pxcPITRConfig struct {
	TimeBetweenUploads *float64 `json:"timeBetweenUploads,omitempty"`
	TimeoutSeconds     *float64 `json:"timeoutSeconds,omitempty"`
}

// Compile-time interface checks.
var _ controller.BackupProvider = (*PXCProvider)(nil)
var _ controller.BackupWatcher = (*PXCProvider)(nil)
var _ controller.RestoreWatcher = (*PXCProvider)(nil)

// SyncBackup creates or updates the operator's backup resource, sets a controller
// reference from the Backup CR to enable owner-based watches, and maps operator
// status to OpenEverest states.
func (p *PXCProvider) SyncBackup(c *controller.Context, backup *backupv1.Backup) (controller.BackupExecutionStatus, error) {
	l := log.FromContext(c.Context())
	l.Info("Syncing backup", "name", backup.Name)

	if backup.Labels == nil {
		backup.Labels = map[string]string{}
	}
	if backup.Labels[instanceNameLabelKey] != backup.Spec.Origin.InstanceRef.Name {
		origBackupCR := backup.DeepCopy()
		backup.Labels[instanceNameLabelKey] = backup.Spec.Origin.InstanceRef.Name
		if err := c.Client().Patch(c.Context(), backup, client.MergeFrom(origBackupCR)); err != nil {
			return controller.BackupExecutionStatus{}, fmt.Errorf("patch Backup %q labels: %w", backup.Name, err)
		}
	}

	opRef := &common.TypedObjectRef{
		Group: pxcv1.SchemeGroupVersion.Group,
		Kind:  "PerconaXtraDBClusterBackup",
		Name:  backup.Name,
	}

	backupClass, err := c.BackupClassForInstance()
	if err != nil {
		return controller.BackupExecutionStatus{}, fmt.Errorf("get backup class for instance %q: %w", backup.Spec.Origin.InstanceRef.Name, err)
	}
	if err := validateBackupParameters(backupClass, backup.Spec.Parameters); err != nil {
		return controller.BackupExecutionStatus{
			State:             backupv1.BackupStateFailed,
			Message:           fmt.Sprintf("spec.parameters: %v", err),
			OperatorBackupRef: opRef,
		}, nil
	}

	managedByRuntime := backup.Spec.ScheduleName == ""
	ensureBackupControllerReference := func(opBackup *pxcv1.PerconaXtraDBClusterBackup) error {
		if err := controllerutil.SetControllerReference(backup, opBackup, c.Client().Scheme()); err != nil {
			return fmt.Errorf("set backup controller reference: %w", err)
		}
		return nil
	}

	opBackup := &pxcv1.PerconaXtraDBClusterBackup{}
	err = c.Client().Get(c.Context(), client.ObjectKey{Namespace: backup.Namespace, Name: backup.Name}, opBackup)
	if err != nil {
		if !apierrors.IsNotFound(err) {
			return controller.BackupExecutionStatus{}, fmt.Errorf("get PerconaXtraDBClusterBackup %q: %w", backup.Name, err)
		}

		if !managedByRuntime {
			return controller.BackupExecutionStatus{
				State:             backupv1.BackupStatePending,
				Message:           "Waiting for operator scheduled backup",
				OperatorBackupRef: opRef,
			}, nil
		}

		pxc := &pxcv1.PerconaXtraDBCluster{}
		if err := c.Client().Get(c.Context(), client.ObjectKey{Namespace: backup.Namespace, Name: backup.Spec.Origin.InstanceRef.Name}, pxc); err != nil {
			if apierrors.IsNotFound(err) {
				return controller.BackupExecutionStatus{
					State:             backupv1.BackupStatePending,
					Message:           "Waiting for PerconaXtraDBCluster",
					OperatorBackupRef: opRef,
				}, nil
			}
			return controller.BackupExecutionStatus{}, fmt.Errorf("get PerconaXtraDBCluster %q: %w", backup.Spec.Origin.InstanceRef.Name, err)
		}

		// The Instance reconciler is what registers storages on the
		// PerconaXtraDBCluster CR, so a Backup created before (or concurrently
		// with) that write legitimately observes them missing. Wait instead of
		// failing: BackupStateFailed is terminal in the runtime, which would
		// turn a startup race into a permanently failed backup.
		storages := map[string]*pxcv1.BackupStorageSpec{}
		if pxc.Spec.Backup != nil {
			storages = pxc.Spec.Backup.Storages
		}
		if _, ok := storages[backup.Spec.StorageRef.Name]; !ok {
			return controller.BackupExecutionStatus{
				State:             backupv1.BackupStatePending,
				Message:           fmt.Sprintf("Waiting for storage %q to be registered on PXC cluster", backup.Spec.StorageRef.Name),
				OperatorBackupRef: opRef,
			}, nil
		}

		opBackup = &pxcv1.PerconaXtraDBClusterBackup{
			ObjectMeta: metav1.ObjectMeta{
				Name:      backup.Name,
				Namespace: backup.Namespace,
			},
			Spec: pxcv1.PXCBackupSpec{
				PXCCluster:  backup.Spec.Origin.InstanceRef.Name,
				StorageName: backup.Spec.StorageRef.Name,
			},
		}
		if !c.ShouldRetainBackupData(backup) {
			opBackup.Finalizers = []string{pxcBackupDeleteDataFinalizer}
		}
		if err := ensureBackupControllerReference(opBackup); err != nil {
			return controller.BackupExecutionStatus{}, err
		}
		if err := c.Client().Create(c.Context(), opBackup); err != nil {
			if !apierrors.IsAlreadyExists(err) {
				return controller.BackupExecutionStatus{}, fmt.Errorf("create PerconaXtraDBClusterBackup %q: %w", backup.Name, err)
			}
			if err := c.Client().Get(c.Context(), client.ObjectKey{Namespace: backup.Namespace, Name: backup.Name}, opBackup); err != nil {
				return controller.BackupExecutionStatus{}, fmt.Errorf("get PerconaXtraDBClusterBackup %q after AlreadyExists: %w", backup.Name, err)
			}
		}
	}

	if managedByRuntime {
		origBackup := opBackup.DeepCopy()
		if immutableChangeMsg := immutableBackupSpecChangeMessage(opBackup, backup); immutableChangeMsg != "" {
			immutableErr := fmt.Errorf("cannot change immutable backup spec")
			l.Error(
				immutableErr,
				"failed to reconcile backup CR",
				"backup", backup.Name,
				"requestedInstanceName", backup.Spec.Origin.InstanceRef.Name,
				"existingInstanceName", opBackup.Spec.PXCCluster,
				"requestedStorageName", backup.Spec.StorageRef.Name,
				"existingStorageName", opBackup.Spec.StorageName,
				"reason", immutableChangeMsg,
			)
		}
		if c.ShouldRetainBackupData(backup) {
			controllerutil.RemoveFinalizer(opBackup, pxcBackupDeleteDataFinalizer)
		} else {
			controllerutil.AddFinalizer(opBackup, pxcBackupDeleteDataFinalizer)
		}
		if err := ensureBackupControllerReference(opBackup); err != nil {
			return controller.BackupExecutionStatus{}, err
		}
		if err := c.Client().Patch(c.Context(), opBackup, client.MergeFrom(origBackup)); err != nil {
			return controller.BackupExecutionStatus{}, fmt.Errorf("patch PerconaXtraDBClusterBackup %q: %w", backup.Name, err)
		}
	}

	exec := controller.BackupExecutionStatus{
		OperatorBackupRef: opRef,
		Message:           string(opBackup.Status.State),
	}

	if !opBackup.CreationTimestamp.IsZero() {
		t := opBackup.CreationTimestamp
		exec.StartedAt = &t
	}

	switch opBackup.Status.State {
	case pxcv1.BackupFailed:
		exec.State = backupv1.BackupStateFailed
		if opBackup.Status.Error != "" {
			exec.Message = opBackup.Status.Error
		}
	case pxcv1.BackupSucceeded:
		exec.State = backupv1.BackupStateSucceeded
		exec.CompletedAt = opBackup.Status.CompletedAt
		exec.Message = "Backup completed"
	case pxcv1.BackupRunning, pxcv1.BackupStarting:
		exec.State = backupv1.BackupStateRunning
		exec.Message = "Backup is running"
	default:
		exec.State = backupv1.BackupStatePending
		exec.Message = "Backup is pending"
	}

	return exec, nil
}

// SyncRestore resolves the source Backup CR, creates or updates the operator's
// restore resource with a controller reference, and maps operator status to
// OpenEverest states.
func (p *PXCProvider) SyncRestore(c *controller.Context, restore *backupv1.Restore) (controller.RestoreExecutionStatus, error) {
	l := log.FromContext(c.Context())
	l.Info("Syncing restore", "name", restore.Name)

	if restore.Labels == nil {
		restore.Labels = map[string]string{}
	}
	if restore.Labels[instanceNameLabelKey] != restore.Spec.InstanceRef.Name {
		origRestoreCR := restore.DeepCopy()
		restore.Labels[instanceNameLabelKey] = restore.Spec.InstanceRef.Name
		if err := c.Client().Patch(c.Context(), restore, client.MergeFrom(origRestoreCR)); err != nil {
			return controller.RestoreExecutionStatus{}, fmt.Errorf("patch Restore %q labels: %w", restore.Name, err)
		}
	}

	if finished, err := finishedRestoreStatus(c, restore); err != nil {
		return controller.RestoreExecutionStatus{}, err
	} else if finished != nil {
		return *finished, nil
	}

	opRef := &common.TypedObjectRef{
		Group: pxcv1.SchemeGroupVersion.Group,
		Kind:  "PerconaXtraDBClusterRestore",
		Name:  restore.Name,
	}

	restoreClass, err := c.BackupClassForInstance()
	if err != nil {
		return controller.RestoreExecutionStatus{}, fmt.Errorf("get backup class for instance %q: %w", restore.Spec.InstanceRef.Name, err)
	}
	if err := validateRestoreParameters(restoreClass, restore.Spec.Parameters); err != nil {
		return controller.RestoreExecutionStatus{
			State:              backupv1.RestoreStateFailed,
			Message:            fmt.Sprintf("spec.parameters: %v", err),
			OperatorRestoreRef: opRef,
		}, nil
	}

	problem, err := restoreBufferPoolProblem(c, restore)
	if err != nil {
		return controller.RestoreExecutionStatus{}, err
	}
	if problem != "" {
		return controller.RestoreExecutionStatus{
			State:              backupv1.RestoreStateFailed,
			Message:            problem,
			OperatorRestoreRef: opRef,
		}, nil
	}

	opBackupName, backupSource, desiredPITR, pending, err := resolveRestoreSource(c, restore, opRef)
	if err != nil {
		return controller.RestoreExecutionStatus{}, err
	}
	if pending != nil {
		return *pending, nil
	}

	opRestore := &pxcv1.PerconaXtraDBClusterRestore{}
	err = c.Client().Get(c.Context(), client.ObjectKey{Namespace: restore.Namespace, Name: restore.Name}, opRestore)
	if err != nil {
		if !apierrors.IsNotFound(err) {
			return controller.RestoreExecutionStatus{}, fmt.Errorf("get PerconaXtraDBClusterRestore %q: %w", restore.Name, err)
		}

		opRestore = &pxcv1.PerconaXtraDBClusterRestore{
			ObjectMeta: metav1.ObjectMeta{Name: restore.Name, Namespace: restore.Namespace},
			Spec: pxcv1.PerconaXtraDBClusterRestoreSpec{
				PXCCluster:   restore.Spec.InstanceRef.Name,
				BackupName:   opBackupName,
				BackupSource: backupSource,
				PITR:         desiredPITR,
			},
		}

		if err := controllerutil.SetControllerReference(restore, opRestore, c.Client().Scheme()); err != nil {
			return controller.RestoreExecutionStatus{}, fmt.Errorf("set restore controller reference: %w", err)
		}
		if err := c.Client().Create(c.Context(), opRestore); err != nil {
			if !apierrors.IsAlreadyExists(err) {
				return controller.RestoreExecutionStatus{}, fmt.Errorf("create PerconaXtraDBClusterRestore %q: %w", restore.Name, err)
			}
			if err := c.Client().Get(c.Context(), client.ObjectKey{Namespace: restore.Namespace, Name: restore.Name}, opRestore); err != nil {
				return controller.RestoreExecutionStatus{}, fmt.Errorf("get PerconaXtraDBClusterRestore %q after AlreadyExists: %w", restore.Name, err)
			}
		}
	}

	origRestore := opRestore.DeepCopy()
	if err := controllerutil.SetControllerReference(restore, opRestore, c.Client().Scheme()); err != nil {
		return controller.RestoreExecutionStatus{}, fmt.Errorf("set restore controller reference: %w", err)
	}
	if err := c.Client().Patch(c.Context(), opRestore, client.MergeFrom(origRestore)); err != nil {
		return controller.RestoreExecutionStatus{}, fmt.Errorf("patch PerconaXtraDBClusterRestore %q: %w", restore.Name, err)
	}

	out := controller.RestoreExecutionStatus{
		OperatorRestoreRef: opRef,
		Message:            string(opRestore.Status.State),
	}

	if !opRestore.CreationTimestamp.IsZero() {
		t := opRestore.CreationTimestamp
		out.StartedAt = &t
	}

	switch opRestore.Status.State {
	case pxcv1.RestoreFailed:
		out.State = backupv1.RestoreStateFailed
		if opRestore.Status.Comments != "" {
			out.Message = opRestore.Status.Comments
		}
	case pxcv1.RestoreSucceeded:
		out.State = backupv1.RestoreStateSucceeded
		out.CompletedAt = opRestore.Status.CompletedAt
		out.Message = "Restore completed"
		// Best-effort: the operator has already restored the data, which is
		// the outcome the client asked for. Recycling ProxySQL mitigates a
		// separate, pre-existing race (#102); failing it would turn a
		// successful restore into one that never reports an outcome (#102
		// again, this time permanently, and worse - see the issue history).
		// The annotation resyncProxySQLAfterRestore sets only on success
		// means a failure here is retried the next time this Restore is
		// reconciled for any other reason.
		if err := resyncProxySQLAfterRestore(c, opRestore); err != nil {
			l.Error(err, "resync ProxySQL after restore", "restore", opRestore.Name)
		}
	case pxcv1.RestoreStarting, pxcv1.RestoreStopCluster, pxcv1.RestoreRestore, pxcv1.RestoreStartCluster, pxcv1.RestorePITR, pxcv1.RestorePrepareCluster:
		out.State = backupv1.RestoreStateRunning
		out.Message = "Restore is running"
	default:
		out.State = backupv1.RestoreStatePending
		out.Message = "Restore is pending"
	}

	return out, nil
}

// finishedRestoreStatus returns the recorded outcome of a finished Restore that
// has no PerconaXtraDBClusterRestore, and nil for any other Restore.
//
// Every Restore is synced again when the provider restarts. One that was refused
// before anything ran would otherwise run once its source becomes usable, and
// roll back data written since.
func finishedRestoreStatus(c *controller.Context, restore *backupv1.Restore) (*controller.RestoreExecutionStatus, error) {
	switch restore.Status.State {
	case backupv1.RestoreStateSucceeded, backupv1.RestoreStateFailed:
	default:
		return nil, nil
	}
	err := c.Get(&pxcv1.PerconaXtraDBClusterRestore{}, restore.Name)
	if err == nil {
		return nil, nil
	}
	if !apierrors.IsNotFound(err) {
		return nil, fmt.Errorf("get PerconaXtraDBClusterRestore %q: %w", restore.Name, err)
	}
	return &controller.RestoreExecutionStatus{State: restore.Status.State, Message: restore.Status.Message}, nil
}

// restoreBufferPoolRefused opens the message of a Restore that
// restoreBufferPoolProblem failed, which is how a later call recognises its
// own verdict.
const restoreBufferPoolRefused = "Not started: the cluster's innodb_buffer_pool_size"

// restoreBufferPoolProblem returns why the restore must not start, or "":
// the cluster it restores into has an innodb_buffer_pool_size that does not
// fit its memory limit. Validate refuses that configuration on a new
// Instance, but keeps it on one that adopts a cluster already running with
// it (see validateEngineConfiguration). The operator's restore runs a
// prepare job with the cluster's own configuration and memory limit, and
// that job allocates the buffer pool upfront: it would be OOMKilled on every
// attempt, the restore would fail anyway, and the operator would leave the
// cluster paused (see reasonPausedAfterFailedRestore). Failing the Restore
// before handing it to the operator leaves the cluster running instead.
//
// Only a restore not yet handed to the operator is checked: one already
// running is the operator's to finish. The verdict sticks once given, so a
// Restore failed for this never starts later, after a fix, by surprise.
func restoreBufferPoolProblem(c *controller.Context, restore *backupv1.Restore) (string, error) {
	opRestore := &pxcv1.PerconaXtraDBClusterRestore{}
	err := c.Client().Get(c.Context(), client.ObjectKey{Namespace: restore.Namespace, Name: restore.Name}, opRestore)
	if err == nil {
		return "", nil
	}
	if !apierrors.IsNotFound(err) {
		return "", fmt.Errorf("get PerconaXtraDBClusterRestore %q: %w", restore.Name, err)
	}
	if restore.Status.State == backupv1.RestoreStateFailed && strings.HasPrefix(restore.Status.Message, restoreBufferPoolRefused) {
		return restore.Status.Message, nil
	}

	pxc := &pxcv1.PerconaXtraDBCluster{}
	if err := c.Client().Get(c.Context(), client.ObjectKey{Namespace: restore.Namespace, Name: restore.Spec.InstanceRef.Name}, pxc); err != nil {
		if apierrors.IsNotFound(err) {
			return "", nil
		}
		return "", fmt.Errorf("get PerconaXtraDBCluster %q: %w", restore.Spec.InstanceRef.Name, err)
	}
	if pxc.Spec.PXC == nil || pxc.Spec.PXC.PodSpec == nil {
		return "", nil
	}
	size, mem, tooBig := validateBufferPoolSize(pxc.Spec.PXC.Configuration, &pxc.Spec.PXC.Resources)
	if !tooBig {
		return "", nil
	}
	return fmt.Sprintf(
		restoreBufferPoolRefused+" (%s) does not fit its memory limit (%s), "+
			"and the restore's prepare job allocates the buffer pool upfront, so it would be OOMKilled and leave the cluster paused. "+
			"Lower innodb_buffer_pool_size in the engine's configuration or raise its memory limit, then create a new Restore.",
		size.String(), mem.String(),
	), nil
}

// resolveRestoreSource translates the Restore's data source into the operator
// inputs: either the name of the PerconaXtraDBClusterBackup to restore from
// (opBackupName) or, for a Backup with origin.type External, the
// PXCBackupStatus the operator restores straight off a BackupStorage
// (backupSource); the two are mutually exclusive, matching
// PerconaXtraDBClusterRestoreSpec's own CheckNsetDefaults. desiredPITR is
// the PITR block when rolling a binlog stream forward.
//
// A non-nil RestoreExecutionStatus means the source is not usable yet (or at
// all) and the caller should surface that status verbatim.
func resolveRestoreSource(
	c *controller.Context,
	restore *backupv1.Restore,
	opRef *common.TypedObjectRef,
) (string, *pxcv1.PXCBackupStatus, *pxcv1.PITR, *controller.RestoreExecutionStatus, error) {
	switch restore.Spec.DataSource.Type {
	case backupv1.DataSourceTypeBackup:
		name, backupSource, pending, err := resolveBackupSource(c, restore, opRef)
		return name, backupSource, nil, pending, err
	case backupv1.DataSourceTypePointInTime:
		name, pitr, pending, err := resolvePointInTimeSource(c, restore, opRef)
		return name, nil, pitr, pending, err
	default:
		return "", nil, nil, &controller.RestoreExecutionStatus{
			State:              backupv1.RestoreStateFailed,
			Message:            fmt.Sprintf("Unsupported dataSource type %q", restore.Spec.DataSource.Type),
			OperatorRestoreRef: opRef,
		}, nil
	}
}

// resolveBackupSource restores the state captured by a named Backup CR.
// A Backup with origin.type Instance mirrors an operator backup of the same
// name, named by the returned opBackupName. A Backup with origin.type
// External has no operator backup to resolve: resolveExternalBackupSource
// builds a backupSource that restores straight off its BackupStorage.
func resolveBackupSource(
	c *controller.Context,
	restore *backupv1.Restore,
	opRef *common.TypedObjectRef,
) (string, *pxcv1.PXCBackupStatus, *controller.RestoreExecutionStatus, error) {
	ref := restore.Spec.DataSource.Backup
	if ref == nil || ref.BackupRef.Name == "" {
		return "", nil, &controller.RestoreExecutionStatus{
			State:              backupv1.RestoreStateFailed,
			Message:            "Restore dataSource.backup.backupRef.name is required",
			OperatorRestoreRef: opRef,
		}, nil
	}

	sourceBackup := &backupv1.Backup{}
	if err := c.Client().Get(c.Context(),
		client.ObjectKey{Namespace: restore.Namespace, Name: ref.BackupRef.Name}, sourceBackup); err != nil {
		if apierrors.IsNotFound(err) {
			return "", nil, &controller.RestoreExecutionStatus{
				State:              backupv1.RestoreStatePending,
				Message:            "Waiting for source Backup",
				OperatorRestoreRef: opRef,
			}, nil
		}
		return "", nil, nil, fmt.Errorf("get source Backup %q: %w", ref.BackupRef.Name, err)
	}

	if sourceBackup.Status.State == backupv1.BackupStateFailed {
		return "", nil, &controller.RestoreExecutionStatus{
			State:              backupv1.RestoreStateFailed,
			Message:            "Source Backup failed; cannot restore",
			OperatorRestoreRef: opRef,
		}, nil
	}

	if sourceBackup.Spec.Origin.Type == backupv1.BackupOriginTypeExternal {
		backupSource, pending, err := resolveExternalBackupSource(c, sourceBackup, opRef)
		return "", backupSource, pending, err
	}

	return sourceBackup.Name, nil, nil, nil
}

// resolveExternalBackupSource builds the operator's PXCBackupStatus ("backupSource")
// that restores a Backup with origin.type External directly from the
// BackupStorage it lives in, without any PerconaXtraDBClusterBackup object:
// its destination (bucket + origin.external.path, as ImportBackups laid it
// out) and the storage's own S3 connection settings.
func resolveExternalBackupSource(
	c *controller.Context,
	sourceBackup *backupv1.Backup,
	opRef *common.TypedObjectRef,
) (*pxcv1.PXCBackupStatus, *controller.RestoreExecutionStatus, error) {
	external := sourceBackup.Spec.Origin.External
	if external == nil || external.Path == "" {
		return nil, &controller.RestoreExecutionStatus{
			State:              backupv1.RestoreStateFailed,
			Message:            "External source Backup is missing origin.external.path",
			OperatorRestoreRef: opRef,
		}, nil
	}

	bs, err := c.BackupStorage(sourceBackup.Spec.StorageRef.Name)
	if err != nil {
		if apierrors.IsNotFound(err) {
			return nil, &controller.RestoreExecutionStatus{
				State:              backupv1.RestoreStatePending,
				Message:            fmt.Sprintf("Waiting for BackupStorage %q", sourceBackup.Spec.StorageRef.Name),
				OperatorRestoreRef: opRef,
			}, nil
		}
		return nil, nil, fmt.Errorf("get BackupStorage %q: %w", sourceBackup.Spec.StorageRef.Name, err)
	}
	if bs.Spec.Location.ObjectStore == nil {
		return nil, &controller.RestoreExecutionStatus{
			State:              backupv1.RestoreStateFailed,
			Message:            fmt.Sprintf("BackupStorage %q has no objectStore location", bs.Name),
			OperatorRestoreRef: opRef,
		}, nil
	}
	credRef := bs.Spec.Authentication.CredentialsSecretRef
	if credRef == nil {
		return nil, &controller.RestoreExecutionStatus{
			State:              backupv1.RestoreStateFailed,
			Message:            fmt.Sprintf("BackupStorage %q has no credentials secret", bs.Name),
			OperatorRestoreRef: opRef,
		}, nil
	}

	s3params, _, err := openeverestcompat.BackupStorageS3(c, bs)
	if err != nil {
		return nil, &controller.RestoreExecutionStatus{
			State:              backupv1.RestoreStateFailed,
			Message:            fmt.Sprintf("backup storage %q cannot be used: %v", bs.Name, err),
			OperatorRestoreRef: opRef,
		}, nil
	}
	tls, err := c.BackupStorageTLS(bs, backupclasses.TLSSupport(backupClassName, s3class.ClassName))
	if err != nil {
		return nil, &controller.RestoreExecutionStatus{
			State:              backupv1.RestoreStateFailed,
			Message:            fmt.Sprintf("backup storage %q cannot be used: %v", bs.Name, err),
			OperatorRestoreRef: opRef,
		}, nil
	}

	// Mirrors how renderBackupStorage folds the storage's prefix into a
	// single Bucket field: the operator parses both back out (BucketAndPrefix).
	fullBucket := path.Join(bs.Spec.Location.ObjectStore.Bucket, bs.Spec.Location.ObjectStore.Prefix)

	s3Spec := &pxcv1.BackupStorageS3Spec{
		Bucket:            fullBucket,
		CredentialsSecret: credRef.Name,
		Region:            s3params.Region,
		EndpointURL:       s3params.EndpointURL,
	}
	if ref := tls.CASecretKeyRef; ref != nil {
		s3Spec.CABundle = &corev1.SecretKeySelector{
			LocalObjectReference: corev1.LocalObjectReference{Name: ref.Name},
			Key:                  ref.Key,
		}
	}

	status := &pxcv1.PXCBackupStatus{
		StorageType: pxcv1.BackupStorageS3,
		S3:          s3Spec,
	}
	status.Destination.SetS3Destination(fullBucket, external.Path)
	if tls.InsecureSkipVerify {
		status.VerifyTLS = ptrTo(false)
	}

	return status, nil, nil
}

// resolvePointInTimeSource rolls a binlog stream forward to a recovery target.
//
// The client names the stream (source Instance + storage) and the target, never
// a backup: PXC needs a base backup to restore before replaying binlogs, and
// selecting it is engine knowledge. The base is the newest Succeeded backup on
// the stream that completed at or before the target.
func resolvePointInTimeSource(
	c *controller.Context,
	restore *backupv1.Restore,
	opRef *common.TypedObjectRef,
) (string, *pxcv1.PITR, *controller.RestoreExecutionStatus, error) {
	pitr := restore.Spec.DataSource.PointInTime
	if pitr == nil {
		return "", nil, &controller.RestoreExecutionStatus{
			State:              backupv1.RestoreStateFailed,
			Message:            "Restore dataSource.pointInTime is required when type is \"PointInTime\"",
			OperatorRestoreRef: opRef,
		}, nil
	}
	// A schema rule already enforces this; repeated for paths that bypass
	// admission.
	if pitr.RecoveryTarget == backupv1.RecoveryTargetDate && pitr.Date == nil {
		return "", nil, &controller.RestoreExecutionStatus{
			State:              backupv1.RestoreStateFailed,
			Message:            "Restore dataSource.pointInTime.date is required when recoveryTarget is \"Date\"",
			OperatorRestoreRef: opRef,
		}, nil
	}

	sourceInstance := restore.Spec.InstanceRef.Name
	if pitr.Source.InstanceRef != nil {
		sourceInstance = pitr.Source.InstanceRef.Name
	}
	storageName := pitr.Source.StorageRef.Name

	base, pending := selectPITRBaseBackup(c, restore.Namespace, sourceInstance, storageName, pitr, opRef)
	if pending != nil {
		return "", nil, pending, nil
	}
	broken, err := pitrStreamBroken(c, restore, sourceInstance, base)
	if err != nil {
		return "", nil, nil, err
	}
	if broken != nil {
		return "", nil, &controller.RestoreExecutionStatus{
			State: backupv1.RestoreStateFailed,
			Message: fmt.Sprintf(
				"The newest usable backup %q is older than the restore of instance %q at %s; it is no longer a base for point-in-time recovery. Take a new backup, or restore this one without point-in-time recovery",
				base.Name, sourceInstance, broken.UTC().Format(time.RFC3339)),
			OperatorRestoreRef: opRef,
		}, nil
	}

	opBackup := &pxcv1.PerconaXtraDBClusterBackup{}
	if err := c.Client().Get(c.Context(),
		client.ObjectKey{Namespace: restore.Namespace, Name: base.Name}, opBackup); err != nil {
		if apierrors.IsNotFound(err) {
			return "", nil, &controller.RestoreExecutionStatus{
				State:              backupv1.RestoreStatePending,
				Message:            "Waiting for operator backup",
				OperatorRestoreRef: opRef,
			}, nil
		}
		return "", nil, nil, fmt.Errorf("get operator backup %q: %w", base.Name, err)
	}

	if opBackup.Status.State == pxcv1.BackupFailed {
		message := "Operator backup failed; cannot run PITR"
		if opBackup.Status.Error != "" {
			message = opBackup.Status.Error
		}
		return "", nil, &controller.RestoreExecutionStatus{
			State:              backupv1.RestoreStateFailed,
			Message:            message,
			OperatorRestoreRef: opRef,
		}, nil
	}
	if opBackup.Status.State != pxcv1.BackupSucceeded {
		return "", nil, &controller.RestoreExecutionStatus{
			State:              backupv1.RestoreStatePending,
			Message:            "Waiting for operator backup to complete",
			OperatorRestoreRef: opRef,
		}, nil
	}

	pitrType, ok := pxcPITRType(pitr.RecoveryTarget)
	if !ok {
		return "", nil, &controller.RestoreExecutionStatus{
			State:              backupv1.RestoreStateFailed,
			Message:            fmt.Sprintf("Restore dataSource.pointInTime.recoveryTarget %q is not supported", pitr.RecoveryTarget),
			OperatorRestoreRef: opRef,
		}, nil
	}
	out := &pxcv1.PITR{
		// The binlog stream lives alongside the base backup: both are keyed by
		// the storage the client named, so the backup's resolved status carries
		// the right storage configuration.
		BackupSource: &opBackup.Status,
		Type:         pitrType,
	}
	if pitr.Date != nil {
		// PXC parses this as node-local time, so normalise to UTC first.
		out.Date = pitr.Date.UTC().Format("2006-01-02 15:04:05")
	}

	return base.Name, out, nil, nil
}

// pxcPITRType maps a recovery target to the type the PXC operator's binlog
// recoverer reads. The two are spelled differently ("Date" and "date"), and
// the recoverer fails a restore whose type it does not know.
func pxcPITRType(target backupv1.RecoveryTarget) (string, bool) {
	switch target {
	case backupv1.RecoveryTargetDate:
		return "date", true
	case backupv1.RecoveryTargetLatest:
		return "latest", true
	default:
		return "", false
	}
}

// selectPITRBaseBackup returns the newest Succeeded Backup on the given stream
// that completed at or before the recovery target. Binlogs are replayed forward
// from it, so a base completed *after* the target cannot be used.
func selectPITRBaseBackup(
	c *controller.Context,
	namespace, instanceName, storageName string,
	pitr *backupv1.DataSourcePointInTime,
	opRef *common.TypedObjectRef,
) (*backupv1.Backup, *controller.RestoreExecutionStatus) {
	list := &backupv1.BackupList{}
	if err := c.Client().List(c.Context(), list,
		client.InNamespace(namespace),
		client.MatchingFields{controller.IndexBackupInstanceName: instanceName},
	); err != nil {
		return nil, &controller.RestoreExecutionStatus{
			State:              backupv1.RestoreStatePending,
			Message:            fmt.Sprintf("Listing backups for instance %q: %v", instanceName, err),
			OperatorRestoreRef: opRef,
		}
	}

	var best *backupv1.Backup
	for i := range list.Items {
		b := &list.Items[i]
		if b.Spec.StorageRef.Name != storageName ||
			b.Status.State != backupv1.BackupStateSucceeded ||
			b.Status.CompletedAt == nil {
			continue
		}
		if pitr.Date != nil && b.Status.CompletedAt.After(pitr.Date.Time) {
			continue
		}
		if best == nil || b.Status.CompletedAt.After(best.Status.CompletedAt.Time) {
			best = b
		}
	}

	if best == nil {
		msg := fmt.Sprintf("No Succeeded backup of instance %q on storage %q to recover from", instanceName, storageName)
		if pitr.Date != nil {
			msg = fmt.Sprintf("%s at or before %s", msg, pitr.Date.UTC().Format(time.RFC3339))
		}

		// A target in the past can never gain a base: any backup that
		// completes from now on completes after it, so "at or before target"
		// can never become true. Without this, a restore with no base at
		// admission time (e.g. a target before an Instance's first backup, or
		// before a v1-to-v2 migration's handover) stays Pending forever
		// instead of ever reporting an outcome.
		if pitr.Date != nil && pitr.Date.Time.Before(time.Now()) {
			return nil, &controller.RestoreExecutionStatus{
				State:              backupv1.RestoreStateFailed,
				Message:            msg + "; the target is in the past and no backup can ever complete at or before it",
				OperatorRestoreRef: opRef,
			}
		}

		return nil, &controller.RestoreExecutionStatus{
			State:              backupv1.RestoreStatePending,
			Message:            msg,
			OperatorRestoreRef: opRef,
		}
	}

	return best, nil
}

// pitrStreamBroken returns when the first restore of the source Instance after
// the base backup began, nil when there was none. The operator would report a
// recovery from such a base as Succeeded with writes missing; see
// operatorRestoreStarts.
func pitrStreamBroken(
	c *controller.Context,
	restore *backupv1.Restore,
	sourceInstance string,
	base *backupv1.Backup,
) (*metav1.Time, error) {
	// This runs on every reconcile; once the operator has the restore, neither
	// that restore nor a later one says anything about its source.
	err := c.Client().Get(c.Context(), client.ObjectKeyFromObject(restore), &pxcv1.PerconaXtraDBClusterRestore{})
	if err == nil {
		return nil, nil
	}
	if !apierrors.IsNotFound(err) {
		return nil, fmt.Errorf("get PerconaXtraDBClusterRestore %q: %w", restore.Name, err)
	}

	starts, err := operatorRestoreStarts(c, restore.Namespace, sourceInstance)
	if err != nil {
		return nil, err
	}
	return restoredSince(starts, base.Status.CompletedAt), nil
}

// CleanupBackup deletes the operator backup resource. For DeletionPolicy: Retain,
// remove storage-protection finalizers before deletion to preserve backup data.
// Return true only when fully deleted, false to requeue.
func (p *PXCProvider) CleanupBackup(c *controller.Context, backup *backupv1.Backup) (bool, error) {
	l := log.FromContext(c.Context())
	l.Info("Cleaning up backup", "name", backup.Name)

	name := backup.Name

	opBackup := &pxcv1.PerconaXtraDBClusterBackup{}
	err := c.Client().Get(c.Context(), client.ObjectKey{Namespace: backup.Namespace, Name: name}, opBackup)
	if err != nil {
		if apierrors.IsNotFound(err) {
			return true, nil
		}
		return false, fmt.Errorf("get PerconaXtraDBClusterBackup %q: %w", name, err)
	}

	if c.ShouldRetainBackupData(backup) {
		if controllerutil.ContainsFinalizer(opBackup, pxcBackupDeleteDataFinalizer) {
			controllerutil.RemoveFinalizer(opBackup, pxcBackupDeleteDataFinalizer)
			if err := c.Client().Update(c.Context(), opBackup); err != nil {
				return false, fmt.Errorf("remove backup finalizer on %q: %w", name, err)
			}
			return false, nil
		}
	}

	if opBackup.DeletionTimestamp.IsZero() {
		if err := c.Client().Delete(c.Context(), opBackup); err != nil && !apierrors.IsNotFound(err) {
			return false, fmt.Errorf("delete PerconaXtraDBClusterBackup %q: %w", name, err)
		}
	}

	return false, nil
}

// CleanupRestore deletes the operator restore resource. Return true when fully
// deleted, false to requeue.
func (p *PXCProvider) CleanupRestore(c *controller.Context, restore *backupv1.Restore) (bool, error) {
	l := log.FromContext(c.Context())
	l.Info("Cleaning up restore", "name", restore.Name)

	name := restore.Name

	opRestore := &pxcv1.PerconaXtraDBClusterRestore{}
	err := c.Client().Get(c.Context(), client.ObjectKey{Namespace: restore.Namespace, Name: restore.Name}, opRestore)
	if err != nil {
		if apierrors.IsNotFound(err) {
			return true, nil
		}
		return false, fmt.Errorf("get PerconaXtraDBClusterRestore %q: %w", name, err)
	}

	if opRestore.DeletionTimestamp.IsZero() {
		if err := c.Client().Delete(c.Context(), opRestore); err != nil && !apierrors.IsNotFound(err) {
			return false, fmt.Errorf("delete PerconaXtraDBClusterRestore %q: %w", name, err)
		}
	}

	return false, nil
}

// BackupWatches implements controller.BackupWatcher. Register watches so operator
// backup status changes trigger reconciliation. Use WatchOwned for resources with
// controller references set by SyncBackup.
func (p *PXCProvider) BackupWatches() []controller.WatchConfig {
	return []controller.WatchConfig{
		controller.WatchExternal(
			&pxcv1.PerconaXtraDBClusterBackup{},
			handler.EnqueueRequestsFromMapFunc(func(_ context.Context, obj client.Object) []reconcile.Request {
				return []reconcile.Request{{NamespacedName: client.ObjectKeyFromObject(obj)}}
			}),
			controller.ResourceVersionChangedPredicate,
		),
	}
}

// hasActiveRestoreForInstance reports whether the namespace has at least one
// non-terminal Restore for the given instance.
func hasActiveRestoreForInstance(c *controller.Context, namespace, instanceName string) (bool, error) {
	restores, err := activeRestores(c, namespace, instanceName)
	return len(restores) > 0, err
}

// activeRestores returns the Restores for the given instance that have not
// reached a terminal state.
func activeRestores(c *controller.Context, namespace, instanceName string) ([]backupv1.Restore, error) {
	restoreList := &backupv1.RestoreList{}
	if err := c.Client().List(
		c.Context(),
		restoreList,
		client.InNamespace(namespace),
	); err != nil {
		return nil, fmt.Errorf("list Restore resources for instance %q: %w", instanceName, err)
	}

	var active []backupv1.Restore
	for i := range restoreList.Items {
		r := restoreList.Items[i]
		if r.Spec.InstanceRef.Name != instanceName || !r.DeletionTimestamp.IsZero() {
			continue
		}
		switch r.Status.State {
		case backupv1.RestoreStateSucceeded, backupv1.RestoreStateFailed:
			continue
		default:
			active = append(active, r)
		}
	}

	return active, nil
}

// enqueueRestoreInstance maps a Restore event to a reconcile request for the
// Instance it targets, so the Instance's status tracks the restore's lifecycle.
func enqueueRestoreInstance() func(ctx context.Context, obj client.Object) []reconcile.Request {
	return func(_ context.Context, obj client.Object) []reconcile.Request {
		r, ok := obj.(*backupv1.Restore)
		if !ok || r.Spec.InstanceRef.Name == "" {
			return nil
		}
		return []reconcile.Request{{
			NamespacedName: types.NamespacedName{
				Namespace: r.Namespace,
				Name:      r.Spec.InstanceRef.Name,
			},
		}}
	}
}

// RestoreWatches implements controller.RestoreWatcher. Register watches so operator
// restore status changes trigger reconciliation. Use WatchOwned for resources with
// controller references set by SyncRestore.
func (p *PXCProvider) RestoreWatches() []controller.WatchConfig {
	return []controller.WatchConfig{
		controller.WatchExternal(
			&pxcv1.PerconaXtraDBClusterRestore{},
			handler.EnqueueRequestsFromMapFunc(func(_ context.Context, obj client.Object) []reconcile.Request {
				return []reconcile.Request{{NamespacedName: client.ObjectKeyFromObject(obj)}}
			}),
			controller.ResourceVersionChangedPredicate,
		),
	}
}

func ptrTo[T any](v T) *T {
	return &v
}

func immutableBackupSpecChangeMessage(opBackup *pxcv1.PerconaXtraDBClusterBackup, backup *backupv1.Backup) string {
	if backup.Spec.Origin.InstanceRef.Name != opBackup.Spec.PXCCluster {
		return fmt.Sprintf(
			"cannot change backup spec.origin.instanceRef.name after creation (requested %q, existing %q)",
			backup.Spec.Origin.InstanceRef.Name,
			opBackup.Spec.PXCCluster,
		)
	}
	if backup.Spec.StorageRef.Name != opBackup.Spec.StorageName {
		return fmt.Sprintf(
			"cannot change backup spec.storageRef.name after creation (requested %q, existing %q)",
			backup.Spec.StorageRef.Name,
			opBackup.Spec.StorageName,
		)
	}

	return ""
}

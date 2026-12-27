package provider

import (
	"context"
	"fmt"
	"sort"

	backupv1alpha1 "github.com/openeverest/openeverest/api/v2/backup/v1alpha1"
	corev1alpha1 "github.com/openeverest/openeverest/api/v2/core/v1alpha1"
	"github.com/openeverest/openeverest/provider-runtime/v2/controller"
	pxcv1 "github.com/percona/percona-xtradb-cluster-operator/pkg/apis/pxc/v1"
	"github.com/percona/percona-xtradb-cluster-operator/pkg/naming"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

// Reasons published on InstanceBackupStoragePITRStatus.
const (
	pitrReasonWindowAvailable       = "WindowAvailable"
	pitrReasonNoBackups             = "NoRestorableBackup"
	pitrReasonBinlogGap             = "BinlogGapDetected"
	pitrReasonCollectorCrashLooping = "CollectorCrashLooping"
	// pitrReasonBackupRequired: no backup has completed since the last in-place
	// restore.
	pitrReasonBackupRequired = "BackupRequired"
)

// pitrCollectorContainerName is the container the operator's binlog-collector
// Deployment runs the collector in (see binlogcollector.GetDeployment
// upstream).
const pitrCollectorContainerName = "pitr"

var _ controller.InstanceBackupStatusReporter = (*PXCProvider)(nil)

// BackupStorageStatuses publishes the point-in-time recovery window observed on
// each PITR-enabled storage of the Instance.
func (p *PXCProvider) BackupStorageStatuses(c *controller.Context) ([]corev1alpha1.InstanceBackupStorageStatus, error) {
	in := c.Instance()
	if in.Spec.Backup == nil || len(in.Spec.Backup.Storages) == 0 {
		return nil, nil
	}

	opBackups := &pxcv1.PerconaXtraDBClusterBackupList{}
	if err := c.Client().List(c.Context(), opBackups, client.InNamespace(in.Namespace)); err != nil {
		return nil, fmt.Errorf("list PerconaXtraDBClusterBackups: %w", err)
	}

	// The same population selectPITRBaseBackup (backup.go) draws a restore
	// base from: v2 Backups of this Instance. Unlike the operator's own
	// PerconaXtraDBClusterBackups, which are keyed by cluster+storage name and
	// so still include a v1 cluster's pre-adoption backups after a v1 to v2
	// migration, these are only ever backups this Instance (v2) took.
	v2Backups, err := c.BackupsForInstance()
	if err != nil {
		return nil, fmt.Errorf("list Backups for instance: %w", err)
	}

	restoreStarts, err := operatorRestoreStarts(c, in.Namespace, in.Name)
	if err != nil {
		return nil, err
	}

	var crashLoop *corev1alpha1.InstanceBackupStoragePITRStatus
	if pitrEnabledOnAnyStorage(in.Spec.Backup.Storages) {
		pods := &corev1.PodList{}
		cr := &pxcv1.PerconaXtraDBCluster{ObjectMeta: metav1.ObjectMeta{Name: in.Name}}
		if err := c.Client().List(c.Context(), pods, client.InNamespace(in.Namespace), client.MatchingLabels(naming.LabelsPITR(cr))); err != nil {
			return nil, fmt.Errorf("list binlog collector pods: %w", err)
		}
		crashLoop = collectorCrashLoopStatus(pods.Items)
	}

	out := make([]corev1alpha1.InstanceBackupStorageStatus, 0, len(in.Spec.Backup.Storages))
	for _, storage := range in.Spec.Backup.Storages {
		entry := corev1alpha1.InstanceBackupStorageStatus{Name: storage.StorageRef.Name}
		if storage.PITR != nil && storage.PITR.Enabled {
			switch {
			case crashLoop != nil:
				entry.PITR = crashLoop
			default:
				earliestBase := earliestInstanceBackup(v2Backups, storage.StorageRef.Name)
				entry.PITR = pitrWindow(collectStorageBackups(opBackups.Items, in.Name, storage.StorageRef.Name), earliestBase, restoreStarts)
			}
		}
		out = append(out, entry)
	}
	return out, nil
}

// pitrEnabledOnAnyStorage reports whether at least one storage has PITR
// enabled, so BackupStorageStatuses only lists the binlog collector's pods
// when it would use the result.
func pitrEnabledOnAnyStorage(storages []corev1alpha1.InstanceBackupStorage) bool {
	for _, storage := range storages {
		if storage.PITR != nil && storage.PITR.Enabled {
			return true
		}
	}
	return false
}

// collectorCrashLoopStatus reports a crash-looping pitr collector container
// among pods (the operator's binlog-collector Deployment, which the Instance
// shares across its PITR-enabled storage, since PXC only ever runs PITR on
// one), or nil when none of them has one.
//
// A crash-looping collector uploads no new binlogs: status.latestRestorableTime
// on the operator's backups then simply stops advancing, so pitrWindow would
// go on reporting a window that looks healthy, just increasingly stale,
// without this check.
func collectorCrashLoopStatus(pods []corev1.Pod) *corev1alpha1.InstanceBackupStoragePITRStatus {
	for i := range pods {
		pod := &pods[i]
		for _, cs := range pod.Status.ContainerStatuses {
			if cs.Name != pitrCollectorContainerName || cs.State.Waiting == nil || cs.State.Waiting.Reason != "CrashLoopBackOff" {
				continue
			}
			return &corev1alpha1.InstanceBackupStoragePITRStatus{
				State:  corev1alpha1.PITRStateUnavailable,
				Reason: pitrReasonCollectorCrashLooping,
				Message: fmt.Sprintf(
					"The pitr binlog collector pod %s is crash looping (%d restarts); binlog uploads have stopped",
					pod.Name, cs.RestartCount,
				),
			}
		}
	}
	return nil
}

// earliestInstanceBackup returns the completion time of the oldest Succeeded
// v2 Backup of this Instance on the given storage -- the same population
// selectPITRBaseBackup (backup.go) selects a restore base from. nil means no
// such backup exists yet, so no point on the storage is restorable by time
// regardless of what the operator's own (adoption-polluted) backups show.
func earliestInstanceBackup(backups []backupv1alpha1.Backup, storage string) *metav1.Time {
	var earliest *metav1.Time
	for i := range backups {
		b := &backups[i]
		if b.Spec.StorageRef.Name != storage ||
			b.Status.State != backupv1alpha1.BackupStateSucceeded ||
			b.Status.CompletedAt == nil {
			continue
		}
		if earliest == nil || b.Status.CompletedAt.Before(earliest) {
			earliest = b.Status.CompletedAt
		}
	}
	return earliest
}

// operatorRestoreStarts returns when each in-place restore of the cluster began,
// oldest first.
//
// A restored cluster writes under a new Galera UUID, while the operator's
// recovery job replays only the binlogs that contain the UUID of the backup. It
// skips the writes made after the restore, and can stop early at the first
// binlog of the new history when the target is before the restore. It reports
// success either way, so a backup is no base for recovery once a restore began
// after it.
func operatorRestoreStarts(c *controller.Context, namespace, cluster string) ([]metav1.Time, error) {
	list := &pxcv1.PerconaXtraDBClusterRestoreList{}
	if err := c.Client().List(c.Context(), list, client.InNamespace(namespace)); err != nil {
		return nil, fmt.Errorf("list PerconaXtraDBClusterRestores: %w", err)
	}
	var out []metav1.Time
	for i := range list.Items {
		if list.Items[i].Spec.PXCCluster == cluster {
			out = append(out, list.Items[i].CreationTimestamp)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Before(&out[j]) })
	return out, nil
}

// restoredSince returns when the first restore after t began, nil when there is
// none.
func restoredSince(restoreStarts []metav1.Time, t *metav1.Time) *metav1.Time {
	for i := range restoreStarts {
		if t.Before(&restoreStarts[i]) {
			return &restoreStarts[i]
		}
	}
	return nil
}

// enqueueOperatorBackupInstance maps a PerconaXtraDBClusterBackup event to a
// reconcile request for the Instance named by spec.pxcCluster, so that status
// the operator stamps on its backups reaches instance.status.backup.storages.
func enqueueOperatorBackupInstance() func(ctx context.Context, obj client.Object) []reconcile.Request {
	return func(_ context.Context, obj client.Object) []reconcile.Request {
		b, ok := obj.(*pxcv1.PerconaXtraDBClusterBackup)
		if !ok || b.Spec.PXCCluster == "" {
			return nil
		}
		return []reconcile.Request{{
			NamespacedName: types.NamespacedName{
				Namespace: b.Namespace,
				Name:      b.Spec.PXCCluster,
			},
		}}
	}
}

// collectStorageBackups returns the Succeeded backups of one cluster on one
// storage, oldest first.
func collectStorageBackups(all []pxcv1.PerconaXtraDBClusterBackup, cluster, storage string) []pxcv1.PerconaXtraDBClusterBackup {
	var out []pxcv1.PerconaXtraDBClusterBackup
	for i := range all {
		b := all[i]
		if b.Spec.PXCCluster != cluster ||
			b.Spec.StorageName != storage ||
			b.Status.State != pxcv1.BackupSucceeded ||
			b.Status.CompletedAt == nil {
			continue
		}
		out = append(out, b)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].Status.CompletedAt.Before(out[j].Status.CompletedAt)
	})
	return out
}

// pitrWindow derives the recovery window from the operator's backups,
// constrained to never start before earliestBase: the oldest v2 Backup of
// this Instance on the storage, i.e. the oldest backup selectPITRBaseBackup
// (backup.go) could ever pick as a restore base. Without that constraint, an
// adopted v1 cluster's pre-migration operator backups -- sharing the v1
// cluster's name and storage, but not importable as a PITR base -- would
// widen the reported window into a span nothing can actually restore into.
//
// earliestBase nil means this Instance has no v2 Backup on the storage yet,
// so no point is restorable regardless of what the operator reports.
//
// PXC does not report a window. It reports the end of one --
// status.latestRestorableTime on the newest backup -- and it flags
// discontinuities by setting PITRReady=False on a backup, meaning "the binlog
// stream is broken *after* this backup". The start has to be inferred.
//
// Three properties of the upstream implementation constrain how the flag can be
// read: only the backup that was latest when detection ran is ever marked;
// nothing ever sets the condition back to True, so absence means "not checked"
// rather than "verified healthy"; and detection re-runs against each new latest
// backup, so an unmarked backup *newer* than a marked one is positive evidence
// that the collector stopped reporting a gap.
//
// That yields the only safe rule available from the CRD surface:
//
//	earliest = oldest backup newer than every marked backup
//
// The inverse rule -- oldest backup without the mark -- is unsafe: by the first
// property it returns the oldest backup overall and advertises a window
// spanning the gap.
//
// This discards any restorable segment before the gap. Under-reporting is the
// safe direction: a client reading only the window must never be offered a
// point it cannot restore. Restoring a specific Backup from before the gap is
// unaffected -- only roll-forward is withdrawn.
//
// An in-place restore breaks the stream too, and the operator does not flag it
// (see operatorRestoreStarts). The window starts at the first backup since.
func pitrWindow(
	backups []pxcv1.PerconaXtraDBClusterBackup,
	earliestBase *metav1.Time,
	restoreStarts []metav1.Time,
) *corev1alpha1.InstanceBackupStoragePITRStatus {
	if len(backups) == 0 || earliestBase == nil {
		return &corev1alpha1.InstanceBackupStoragePITRStatus{
			State:   corev1alpha1.PITRStateUnavailable,
			Reason:  pitrReasonNoBackups,
			Message: "No Succeeded backup of this Instance on this storage yet",
		}
	}

	// Index of the newest backup carrying a gap mark, if any.
	lastMarked := -1
	var gapMessage string
	for i := range backups {
		if cond := gapCondition(&backups[i]); cond != nil {
			lastMarked = i
			gapMessage = cond.Message
		}
	}

	if lastMarked == len(backups)-1 {
		msg := "A binlog gap was detected and no backup has completed since"
		if gapMessage != "" {
			msg = fmt.Sprintf("%s: %s", msg, gapMessage)
		}
		return &corev1alpha1.InstanceBackupStoragePITRStatus{
			State:   corev1alpha1.PITRStateUnavailable,
			Reason:  pitrReasonBinlogGap,
			Message: msg,
		}
	}

	clean := backups[lastMarked+1:]
	for len(clean) > 0 && restoredSince(restoreStarts, clean[0].Status.CompletedAt) != nil {
		clean = clean[1:]
	}
	if len(clean) == 0 {
		return &corev1alpha1.InstanceBackupStoragePITRStatus{
			State:   corev1alpha1.PITRStateUnavailable,
			Reason:  pitrReasonBackupRequired,
			Message: "No backup has completed since the last restore. Take a new backup to resume point-in-time recovery",
		}
	}
	earliest := clean[0].Status.CompletedAt
	var truncatedAtBase bool
	if earliest.Before(earliestBase) {
		earliest = earliestBase
		truncatedAtBase = true
	}
	window := &corev1alpha1.InstanceBackupStoragePITRStatus{
		EarliestRestorableTime: earliest,
		LatestRestorableTime:   clean[len(clean)-1].Status.LatestRestorableTime,
		State:                  corev1alpha1.PITRStateAvailable,
		Reason:                 pitrReasonWindowAvailable,
	}
	switch {
	case lastMarked >= 0:
		window.Message = "Window truncated at a detected binlog gap; earlier backups are still restorable individually"
	case truncatedAtBase:
		window.Message = "Window truncated to this Instance's own backups; earlier backups on this storage belong to a different cluster and cannot be used as a PITR base"
	}

	// The operator has not published an end for the stream yet, so nothing is
	// restorable by time even though a base exists.
	if window.LatestRestorableTime == nil {
		return &corev1alpha1.InstanceBackupStoragePITRStatus{
			State:   corev1alpha1.PITRStateUnavailable,
			Reason:  pitrReasonNoBackups,
			Message: "Waiting for the binlog collector to report a restorable time",
		}
	}

	// Clamping earliest to earliestBase can push it past the reported end of
	// the stream (e.g. right after adoption, before v2's first full backup).
	// No point is restorable yet in that case.
	if window.LatestRestorableTime.Before(window.EarliestRestorableTime) {
		return &corev1alpha1.InstanceBackupStoragePITRStatus{
			State:   corev1alpha1.PITRStateUnavailable,
			Reason:  pitrReasonNoBackups,
			Message: "Waiting for a restorable point at or after this Instance's first backup",
		}
	}

	return window
}

// gapCondition returns the PITRReady=False condition on a backup, or nil when
// no gap has been flagged.
func gapCondition(b *pxcv1.PerconaXtraDBClusterBackup) *metav1.Condition {
	for i := range b.Status.Conditions {
		cond := &b.Status.Conditions[i]
		if cond.Type == pxcv1.BackupConditionPITRReady && cond.Status == metav1.ConditionFalse {
			return cond
		}
	}
	return nil
}

package provider

import (
	"testing"
	"time"

	pxcv1 "github.com/percona/percona-xtradb-cluster-operator/pkg/apis/pxc/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	corev1alpha1 "github.com/openeverest/openeverest/v2/api/core/v1alpha1"
)

var pitrBase = time.Date(2026, 7, 30, 12, 0, 0, 0, time.UTC)

// mkOpBackup builds a Succeeded operator backup completed at base+offset.
// restorable sets status.latestRestorableTime; gap marks PITRReady=False.
func mkOpBackup(name string, offset time.Duration, restorable bool, gap bool) pxcv1.PerconaXtraDBClusterBackup {
	completed := metav1.NewTime(pitrBase.Add(offset))
	b := pxcv1.PerconaXtraDBClusterBackup{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "everest"},
		Spec: pxcv1.PXCBackupSpec{
			PXCCluster:  "pxc-prod",
			StorageName: "minio-primary",
		},
		Status: pxcv1.PXCBackupStatus{
			State:       pxcv1.BackupSucceeded,
			CompletedAt: &completed,
		},
	}
	if restorable {
		t := metav1.NewTime(pitrBase.Add(offset + time.Hour))
		b.Status.LatestRestorableTime = &t
	}
	if gap {
		b.Status.Conditions = append(b.Status.Conditions, metav1.Condition{
			Type:    pxcv1.BackupConditionPITRReady,
			Status:  metav1.ConditionFalse,
			Reason:  "BinlogGapDetected",
			Message: "missing GTID set 1a2b:5-9",
		})
	}
	return b
}

func TestPITRWindow_NoBackups(t *testing.T) {
	t.Parallel()

	got := pitrWindow(nil, nil, nil)
	require.NotNil(t, got)
	assert.Equal(t, corev1alpha1.PITRStateUnavailable, got.State)
	assert.Equal(t, pitrReasonNoBackups, got.Reason)
	assert.Nil(t, got.EarliestRestorableTime)
}

func TestPITRWindow_NoInstanceBaseBackup(t *testing.T) {
	t.Parallel()

	// Operator backups exist (e.g. a v1 cluster's pre-adoption backups), but
	// this Instance has no v2 Backup of its own on the storage yet: nothing
	// selectPITRBaseBackup could ever use as a base.
	got := pitrWindow([]pxcv1.PerconaXtraDBClusterBackup{
		mkOpBackup("b1", 0, true, false),
	}, nil, nil)
	require.NotNil(t, got)
	assert.Equal(t, corev1alpha1.PITRStateUnavailable, got.State)
	assert.Equal(t, pitrReasonNoBackups, got.Reason)
	assert.Nil(t, got.EarliestRestorableTime)
}

func TestPITRWindow_NoGapSpansAllBackups(t *testing.T) {
	t.Parallel()

	earliestBase := metav1.NewTime(pitrBase)
	got := pitrWindow([]pxcv1.PerconaXtraDBClusterBackup{
		mkOpBackup("b1", 0, true, false),
		mkOpBackup("b2", time.Hour, true, false),
		mkOpBackup("b3", 2*time.Hour, true, false),
	}, &earliestBase, nil)

	require.NotNil(t, got)
	assert.Equal(t, corev1alpha1.PITRStateAvailable, got.State)
	// Earliest is the oldest backup; latest comes from the newest.
	assert.Equal(t, pitrBase, got.EarliestRestorableTime.Time)
	assert.Equal(t, pitrBase.Add(3*time.Hour), got.LatestRestorableTime.Time)
	assert.Empty(t, got.Message)
}

func TestPITRWindow_TruncatesAtGap(t *testing.T) {
	t.Parallel()

	earliestBase := metav1.NewTime(pitrBase)
	// b2 is marked: the stream broke after it. Only b3 onwards can be trusted.
	got := pitrWindow([]pxcv1.PerconaXtraDBClusterBackup{
		mkOpBackup("b1", 0, true, false),
		mkOpBackup("b2", time.Hour, true, true),
		mkOpBackup("b3", 2*time.Hour, true, false),
		mkOpBackup("b4", 3*time.Hour, true, false),
	}, &earliestBase, nil)

	require.NotNil(t, got)
	assert.Equal(t, corev1alpha1.PITRStateAvailable, got.State)
	assert.Equal(t, pitrBase.Add(2*time.Hour), got.EarliestRestorableTime.Time,
		"earliest must be the oldest backup newer than the gap, not the oldest overall")
	assert.NotEmpty(t, got.Message, "truncation should be explained")
}

func TestPITRWindow_NewestBackupMarkedIsUnavailable(t *testing.T) {
	t.Parallel()

	earliestBase := metav1.NewTime(pitrBase)
	got := pitrWindow([]pxcv1.PerconaXtraDBClusterBackup{
		mkOpBackup("b1", 0, true, false),
		mkOpBackup("b2", time.Hour, true, true),
	}, &earliestBase, nil)

	require.NotNil(t, got)
	assert.Equal(t, corev1alpha1.PITRStateUnavailable, got.State)
	assert.Equal(t, pitrReasonBinlogGap, got.Reason)
	assert.Nil(t, got.EarliestRestorableTime)
	assert.Nil(t, got.LatestRestorableTime)
	assert.Contains(t, got.Message, "missing GTID set")
}

// Only the backup that was latest when detection ran is ever marked, so an
// older unmarked backup is not evidence of a healthy stream.
func TestPITRWindow_OlderUnmarkedBackupsDoNotWidenWindow(t *testing.T) {
	t.Parallel()

	earliestBase := metav1.NewTime(pitrBase)
	got := pitrWindow([]pxcv1.PerconaXtraDBClusterBackup{
		mkOpBackup("b1", 0, true, false),
		mkOpBackup("b2", time.Hour, true, false),
		mkOpBackup("b3", 2*time.Hour, true, true),
		mkOpBackup("b4", 3*time.Hour, true, false),
	}, &earliestBase, nil)

	require.NotNil(t, got)
	assert.Equal(t, pitrBase.Add(3*time.Hour), got.EarliestRestorableTime.Time)
}

func TestPITRWindow_NoRestorableTimeYet(t *testing.T) {
	t.Parallel()

	earliestBase := metav1.NewTime(pitrBase)
	got := pitrWindow([]pxcv1.PerconaXtraDBClusterBackup{
		mkOpBackup("b1", 0, false, false),
	}, &earliestBase, nil)

	require.NotNil(t, got)
	assert.Equal(t, corev1alpha1.PITRStateUnavailable, got.State)
	assert.Nil(t, got.LatestRestorableTime)
}

// After a v1-to-v2 adoption, the operator's own backups still include v1's
// pre-adoption backups (same cluster+storage names). Those aren't a valid
// PITR base, so the window must start no earlier than this Instance's own
// first v2 Backup, even if that pushes the start past backups the operator
// reports as clean.
func TestPITRWindow_ClampsToInstanceBaseAfterAdoption(t *testing.T) {
	t.Parallel()

	// v1's backup completed before the handover; the v2 Instance's own base
	// only exists from +2h on.
	earliestBase := metav1.NewTime(pitrBase.Add(2 * time.Hour))
	got := pitrWindow([]pxcv1.PerconaXtraDBClusterBackup{
		mkOpBackup("v1-backup", 0, true, false),
		mkOpBackup("v2-backup", 2*time.Hour, true, false),
	}, &earliestBase, nil)

	require.NotNil(t, got)
	assert.Equal(t, corev1alpha1.PITRStateAvailable, got.State)
	assert.Equal(t, earliestBase.Time, got.EarliestRestorableTime.Time)
	assert.NotEmpty(t, got.Message)
}

// Right after the handover, before v2's first full backup completes, no
// point is restorable at all: the clamp can push earliest past the stream's
// reported end.
func TestPITRWindow_NoInstanceBackupCompletedWithinStream(t *testing.T) {
	t.Parallel()

	earliestBase := metav1.NewTime(pitrBase.Add(10 * time.Hour))
	got := pitrWindow([]pxcv1.PerconaXtraDBClusterBackup{
		mkOpBackup("v1-backup", 0, true, false),
	}, &earliestBase, nil)

	require.NotNil(t, got)
	assert.Equal(t, corev1alpha1.PITRStateUnavailable, got.State)
	assert.Equal(t, pitrReasonNoBackups, got.Reason)
}

func mkCollectorPod(name string, waitingReason string, restarts int32) corev1.Pod {
	cs := corev1.ContainerStatus{Name: pitrCollectorContainerName, RestartCount: restarts}
	if waitingReason != "" {
		cs.State = corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: waitingReason}}
	}
	return corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "everest"},
		Status:     corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{cs}},
	}
}

func TestCollectorCrashLoopStatus_NoPods(t *testing.T) {
	t.Parallel()

	assert.Nil(t, collectorCrashLoopStatus(nil))
}

func TestCollectorCrashLoopStatus_HealthyPod(t *testing.T) {
	t.Parallel()

	got := collectorCrashLoopStatus([]corev1.Pod{mkCollectorPod("pxc-pitr-abc", "", 0)})
	assert.Nil(t, got)
}

func TestCollectorCrashLoopStatus_OtherWaitingReasonIsIgnored(t *testing.T) {
	t.Parallel()

	got := collectorCrashLoopStatus([]corev1.Pod{mkCollectorPod("pxc-pitr-abc", "ContainerCreating", 0)})
	assert.Nil(t, got)
}

func TestCollectorCrashLoopStatus_CrashLoopBackOff(t *testing.T) {
	t.Parallel()

	got := collectorCrashLoopStatus([]corev1.Pod{mkCollectorPod("pxc-pitr-abc", "CrashLoopBackOff", 3)})
	require.NotNil(t, got)
	assert.Equal(t, corev1alpha1.PITRStateUnavailable, got.State)
	assert.Equal(t, pitrReasonCollectorCrashLooping, got.Reason)
	assert.Contains(t, got.Message, "pxc-pitr-abc")
	assert.Contains(t, got.Message, "3 restarts")
}

func TestCollectStorageBackups_FiltersAndSorts(t *testing.T) {
	t.Parallel()

	other := mkOpBackup("other-cluster", 0, true, false)
	other.Spec.PXCCluster = "pxc-staging"

	otherStorage := mkOpBackup("other-storage", 0, true, false)
	otherStorage.Spec.StorageName = "minio-secondary"

	running := mkOpBackup("running", 0, true, false)
	running.Status.State = pxcv1.BackupRunning

	got := collectStorageBackups([]pxcv1.PerconaXtraDBClusterBackup{
		mkOpBackup("newer", time.Hour, true, false),
		other,
		otherStorage,
		running,
		mkOpBackup("older", 0, true, false),
	}, "pxc-prod", "minio-primary")

	require.Len(t, got, 2)
	assert.Equal(t, "older", got[0].Name, "results must be oldest first")
	assert.Equal(t, "newer", got[1].Name)
}

func TestPITRWindow_AfterInPlaceRestore(t *testing.T) {
	t.Parallel()

	at := func(d time.Duration) metav1.Time { return metav1.NewTime(pitrBase.Add(d)) }
	earliestBase := at(0)
	before := mkOpBackup("before", 0, true, false)
	// The operator keeps moving this forward after the restore.
	before.Status.LatestRestorableTime = &metav1.Time{Time: pitrBase.Add(5 * time.Hour)}

	t.Run("unavailable until a new backup completes", func(t *testing.T) {
		t.Parallel()
		got := pitrWindow([]pxcv1.PerconaXtraDBClusterBackup{before}, &earliestBase, []metav1.Time{at(time.Hour), at(2 * time.Hour)})
		require.NotNil(t, got)
		assert.Equal(t, corev1alpha1.PITRStateUnavailable, got.State)
		assert.Equal(t, pitrReasonBackupRequired, got.Reason)
	})

	t.Run("starts at the first backup after the restore", func(t *testing.T) {
		t.Parallel()
		got := pitrWindow([]pxcv1.PerconaXtraDBClusterBackup{
			before, mkOpBackup("after", 2*time.Hour, true, false), mkOpBackup("later", 3*time.Hour, true, false),
		}, &earliestBase, []metav1.Time{at(time.Hour)})
		require.NotNil(t, got)
		assert.Equal(t, corev1alpha1.PITRStateAvailable, got.State)
		assert.True(t, got.EarliestRestorableTime.Time.Equal(pitrBase.Add(2*time.Hour)))
	})
}

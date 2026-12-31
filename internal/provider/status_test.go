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
	"maps"
	"testing"
	"time"

	backupv1 "github.com/openeverest/openeverest/api/v2/backup/v1"
	commonv1 "github.com/openeverest/openeverest/api/v2/common/v1"
	oecorev1 "github.com/openeverest/openeverest/api/v2/core/v1"
	"github.com/openeverest/openeverest/provider-runtime/v2/controller"
	"github.com/openeverest/provider-percona-xtradb-cluster/internal/common"
	pxcv1 "github.com/percona/percona-xtradb-cluster-operator/pkg/apis/pxc/v1"
	"github.com/percona/percona-xtradb-cluster-operator/pkg/naming"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

const (
	statusTestName      = "my-pxc"
	statusTestNamespace = "db"
	statusTestUID       = types.UID("6f0c5a3e-cluster")
	statusTestImage     = "percona/percona-xtradb-cluster:8.4.8"
	statusTestHost      = "my-pxc-haproxy.db"
)

// statusContext builds a context for an Instance named my-pxc and seeds the
// cluster with objs, plus the users Secret the connection details are read
// from.
func statusContext(t *testing.T, spec oecorev1.InstanceSpec, objs ...client.Object) *controller.Context {
	t.Helper()

	scheme := runtime.NewScheme()
	require.NoError(t, oecorev1.AddToScheme(scheme))
	require.NoError(t, backupv1.AddToScheme(scheme))
	require.NoError(t, corev1.AddToScheme(scheme))
	require.NoError(t, appsv1.AddToScheme(scheme))
	require.NoError(t, pxcv1.SchemeBuilder.AddToScheme(scheme))

	// The size every cluster fixture provisions, as a new Instance must set.
	if engine, ok := spec.Components[common.ComponentEngine]; ok && engine.Storage == nil {
		engine.Storage = &oecorev1.Storage{Size: resource.MustParse("20Gi")}
		spec.Components = maps.Clone(spec.Components)
		spec.Components[common.ComponentEngine] = engine
	}
	in := &oecorev1.Instance{
		ObjectMeta: metav1.ObjectMeta{Name: statusTestName, Namespace: statusTestNamespace},
		Spec:       spec,
	}
	users := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: statusTestName + "-credentials", Namespace: statusTestNamespace},
		Data:       map[string][]byte{"root": []byte("secret")},
	}

	cl := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(append(objs, in, users)...).
		Build()

	return controller.NewContext(context.Background(), cl, in, "percona-xtradb-cluster")
}

// readyCluster returns a three-node cluster behind two HAProxy pods that the
// operator reports ready for its latest generation. Tests change what they
// are about.
func readyCluster(changes ...func(*pxcv1.PerconaXtraDBCluster)) *pxcv1.PerconaXtraDBCluster {
	pxc := &pxcv1.PerconaXtraDBCluster{
		ObjectMeta: metav1.ObjectMeta{
			Name:       statusTestName,
			Namespace:  statusTestNamespace,
			UID:        statusTestUID,
			Generation: 3,
		},
		Spec: pxcv1.PerconaXtraDBClusterSpec{
			TLS: &pxcv1.TLSSpec{Enabled: ptrTo(true)},
			PXC: &pxcv1.PXCSpec{PodSpec: &pxcv1.PodSpec{
				Size:  3,
				Image: statusTestImage,
				VolumeSpec: &pxcv1.VolumeSpec{PersistentVolumeClaim: &corev1.PersistentVolumeClaimSpec{
					Resources: corev1.VolumeResourceRequirements{Requests: corev1.ResourceList{
						corev1.ResourceStorage: resource.MustParse("20Gi"),
					}},
				}},
			}},
			HAProxy: &pxcv1.HAProxySpec{PodSpec: pxcv1.PodSpec{Enabled: true, Size: 2}},
		},
		Status: pxcv1.PerconaXtraDBClusterStatus{
			Status:             pxcv1.AppStateReady,
			ObservedGeneration: 3,
			Host:               statusTestHost,
			PXC: pxcv1.AppStatus{
				ComponentStatus: pxcv1.ComponentStatus{Status: pxcv1.AppStateReady, Image: statusTestImage, Version: "8.4.8-8.1"},
				Size:            3,
				Ready:           3,
			},
			HAProxy: pxcv1.AppStatus{
				ComponentStatus: pxcv1.ComponentStatus{Status: pxcv1.AppStateReady},
				Size:            2,
				Ready:           2,
			},
			Size:  5,
			Ready: 5,
			Conditions: []pxcv1.ClusterCondition{
				{Type: naming.ConditionTLS, Status: pxcv1.ConditionStatus(naming.ConditionTLSStateEnabled)},
				{Type: pxcv1.AppStateReady, Status: pxcv1.ConditionTrue},
			},
		},
	}
	for _, change := range changes {
		change(pxc)
	}
	return pxc
}

// proxySQLCluster switches the cluster from HAProxy to ProxySQL.
func proxySQLCluster(pxc *pxcv1.PerconaXtraDBCluster) {
	pxc.Spec.HAProxy = nil
	pxc.Spec.ProxySQL = &pxcv1.ProxySQLSpec{PodSpec: pxcv1.PodSpec{Enabled: true, Size: 2}}
	pxc.Status.HAProxy = pxcv1.AppStatus{}
	pxc.Status.ProxySQL = pxcv1.AppStatus{
		ComponentStatus: pxcv1.ComponentStatus{Status: pxcv1.AppStateReady},
		Size:            2,
		Ready:           2,
	}
	pxc.Status.Host = "my-pxc-proxysql.db"
}

func state(state pxcv1.AppState) func(*pxcv1.PerconaXtraDBCluster) {
	return func(pxc *pxcv1.PerconaXtraDBCluster) { pxc.Status.Status = state }
}

// nodes changes what the operator publishes about the PXC nodes.
func nodes(change func(*pxcv1.AppStatus)) func(*pxcv1.PerconaXtraDBCluster) {
	return func(pxc *pxcv1.PerconaXtraDBCluster) { change(&pxc.Status.PXC) }
}

// failing puts the cluster in the state the operator leaves it in when a pass
// over it has just failed: the error comes after what its last complete pass
// said about the pods.
func failing(message string) func(*pxcv1.PerconaXtraDBCluster) {
	return failingFor(message, 0)
}

// failingFor puts the cluster in the state the operator leaves it in when its
// passes over it have been failing for d: it stamps an error condition with
// the time of the first failing pass, and records that pass's error.
func failingFor(message string, d time.Duration) func(*pxcv1.PerconaXtraDBCluster) {
	return func(pxc *pxcv1.PerconaXtraDBCluster) {
		pxc.Status.Status = pxcv1.AppStateError
		pxc.Status.Conditions = append(pxc.Status.Conditions, pxcv1.ClusterCondition{
			Type:               pxcv1.AppStateError,
			Status:             pxcv1.ConditionTrue,
			Reason:             "ErrorReconcile",
			Message:            message,
			LastTransitionTime: metav1.NewTime(time.Now().Add(-d).Truncate(time.Second)),
		})
		pxc.Status.Messages = append(pxc.Status.Messages, "Error: "+message)
	}
}

// paused sets spec.pause and the state the operator reports once every pod
// is gone.
func paused(pxc *pxcv1.PerconaXtraDBCluster) {
	pxc.Spec.Pause = true
	pxc.Status.Status = pxcv1.AppStatePaused
	pxc.Status.PXC = pxcv1.AppStatus{ComponentStatus: pxcv1.ComponentStatus{Status: pxcv1.AppStatePaused, Image: statusTestImage}, Size: 3}
	pxc.Status.HAProxy = pxcv1.AppStatus{ComponentStatus: pxcv1.ComponentStatus{Status: pxcv1.AppStatePaused}, Size: 2}
}

// rolledOut returns one of the cluster's StatefulSets with every pod ready
// and running its latest template.
func rolledOut(component string, changes ...func(*appsv1.StatefulSet)) *appsv1.StatefulSet {
	set := &appsv1.StatefulSet{
		ObjectMeta: metav1.ObjectMeta{
			Name:       statusTestName + "-" + component,
			Namespace:  statusTestNamespace,
			Generation: 2,
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: pxcv1.SchemeGroupVersion.String(),
				Kind:       "PerconaXtraDBCluster",
				Name:       statusTestName,
				UID:        statusTestUID,
				Controller: ptrTo(true),
			}},
		},
		Spec: appsv1.StatefulSetSpec{
			Replicas:       ptrTo(int32(3)),
			UpdateStrategy: appsv1.StatefulSetUpdateStrategy{Type: appsv1.OnDeleteStatefulSetStrategyType},
		},
		Status: appsv1.StatefulSetStatus{
			ObservedGeneration: 2,
			Replicas:           3,
			ReadyReplicas:      3,
			UpdatedReplicas:    3,
			// With OnDelete the controller never moves currentRevision.
			CurrentRevision: statusTestName + "-" + component + "-1",
			UpdateRevision:  statusTestName + "-" + component + "-2",
		},
	}
	for _, change := range changes {
		change(set)
	}
	return set
}

// haproxySet is the HAProxy StatefulSet with two pods, rolled out.
func haproxySet(changes ...func(*appsv1.StatefulSet)) *appsv1.StatefulSet {
	return rolledOut("haproxy", append([]func(*appsv1.StatefulSet){func(set *appsv1.StatefulSet) {
		set.Spec.Replicas = ptrTo(int32(2))
		set.Spec.UpdateStrategy = appsv1.StatefulSetUpdateStrategy{Type: appsv1.RollingUpdateStatefulSetStrategyType}
		set.Status.Replicas, set.Status.ReadyReplicas, set.Status.UpdatedReplicas = 2, 2, 2
	}}, changes...)...)
}

func restoreInState(name string, state backupv1.RestoreState) *backupv1.Restore {
	return &backupv1.Restore{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: statusTestNamespace},
		Spec:       backupv1.RestoreSpec{InstanceRef: commonv1.ObjectRef{Name: statusTestName}},
		Status:     backupv1.RestoreStatus{State: state},
	}
}

func operatorRestoreInState(name, cluster string, state pxcv1.RestoreState) *pxcv1.PerconaXtraDBClusterRestore {
	return &pxcv1.PerconaXtraDBClusterRestore{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: statusTestNamespace},
		Spec:       pxcv1.PerconaXtraDBClusterRestoreSpec{PXCCluster: cluster, BackupName: "nightly"},
		Status:     pxcv1.PerconaXtraDBClusterRestoreStatus{State: state},
	}
}

func TestStatus(t *testing.T) {
	t.Parallel()

	seededSpec := oecorev1.InstanceSpec{DataSource: &backupv1.DataSource{
		Type:   backupv1.DataSourceTypeBackup,
		Backup: &backupv1.DataSourceBackup{BackupRef: commonv1.ObjectRef{Name: "nightly"}},
	}}

	tests := []struct {
		name string
		spec oecorev1.InstanceSpec
		// cluster is the PerconaXtraDBCluster object; nil when it does not
		// exist.
		cluster *pxcv1.PerconaXtraDBCluster
		// sets are the cluster's StatefulSets; nil stands for the PXC and
		// HAProxy StatefulSets, rolled out.
		sets []*appsv1.StatefulSet
		// others are more objects in the namespace.
		others []client.Object

		converged bool
		// message is what the provider waits for, in part.
		message string
		// available, availableReason and availableMessage (in part) say
		// whether clients can connect.
		available        controller.Availability
		availableReason  string
		availableMessage string
		// problems are the reported problems, messages in part.
		problems []controller.Problem
		// operations are the reported operations, as "Type/Reason".
		operations []string
	}{
		{
			name:    "the cluster object does not exist yet",
			cluster: nil,
			message: "Waiting for the PerconaXtraDBCluster object to be created",
			// The provider cannot tell, so it leaves the answer to the runtime.
			available: controller.AvailabilityUnreported,
		},
		{
			name: "a new cluster the operator has not picked up",
			cluster: readyCluster(func(pxc *pxcv1.PerconaXtraDBCluster) {
				pxc.Generation = 1
				pxc.Status = pxcv1.PerconaXtraDBClusterStatus{}
			}),
			sets:      []*appsv1.StatefulSet{},
			message:   "Waiting for the operator to start creating the cluster",
			available: controller.AvailabilityUnreported,
		},
		{
			name: "a new cluster coming up",
			cluster: readyCluster(state(pxcv1.AppStateInit), nodes(func(st *pxcv1.AppStatus) {
				st.Status, st.Ready = pxcv1.AppStateInit, 1
			}), func(pxc *pxcv1.PerconaXtraDBCluster) {
				pxc.Status.HAProxy.Status, pxc.Status.HAProxy.Ready = pxcv1.AppStateInit, 0
			}),
			sets: []*appsv1.StatefulSet{
				rolledOut("pxc", func(set *appsv1.StatefulSet) {
					set.Status.Replicas, set.Status.ReadyReplicas, set.Status.UpdatedReplicas = 2, 1, 2
				}),
				haproxySet(func(set *appsv1.StatefulSet) { set.Status.ReadyReplicas = 0 }),
			},
			message:          "Waiting for PXC nodes (1 of 3 ready); HAProxy (0 of 2 ready)",
			available:        controller.Unavailable,
			availableReason:  reasonNoProxyReady,
			availableMessage: "No HAProxy pod is ready",
		},
		{
			name: "a new cluster with no node ready",
			cluster: readyCluster(state(pxcv1.AppStateInit), nodes(func(st *pxcv1.AppStatus) {
				st.Status, st.Ready, st.Image = pxcv1.AppStateInit, 0, ""
			})),
			sets: []*appsv1.StatefulSet{
				rolledOut("pxc", func(set *appsv1.StatefulSet) { set.Status.ReadyReplicas = 0 }),
				haproxySet(),
			},
			message:          "Waiting for PXC nodes (0 of 3 ready)",
			available:        controller.Unavailable,
			availableReason:  reasonNoNodeReady,
			availableMessage: "No PXC node is ready",
		},
		{
			name:      "ready and caught up",
			cluster:   readyCluster(),
			converged: true,
			available: controller.Available,
		},
		{
			name:    "ready behind ProxySQL",
			cluster: readyCluster(proxySQLCluster),
			sets: []*appsv1.StatefulSet{
				rolledOut("pxc"),
				rolledOut("proxysql", func(set *appsv1.StatefulSet) {
					set.Spec.Replicas = ptrTo(int32(2))
					set.Status.Replicas, set.Status.ReadyReplicas, set.Status.UpdatedReplicas = 2, 2, 2
				}),
			},
			converged: true,
			available: controller.Available,
		},
		{
			name: "no ProxySQL pod ready",
			cluster: readyCluster(proxySQLCluster, state(pxcv1.AppStateInit), func(pxc *pxcv1.PerconaXtraDBCluster) {
				pxc.Status.ProxySQL.Status, pxc.Status.ProxySQL.Ready = pxcv1.AppStateInit, 0
			}),
			sets:             []*appsv1.StatefulSet{rolledOut("pxc")},
			message:          "Waiting for ProxySQL (0 of 2 ready)",
			available:        controller.Unavailable,
			availableReason:  reasonNoProxyReady,
			availableMessage: "No ProxySQL pod is ready",
		},
		{
			name: "ready but the operator has not seen the latest generation",
			cluster: readyCluster(func(pxc *pxcv1.PerconaXtraDBCluster) {
				pxc.Generation = 4
			}),
			message:   "Waiting for the operator to apply the latest configuration",
			available: controller.Available,
		},
		{
			name:    "ready but a StatefulSet has not picked up its new pod template",
			cluster: readyCluster(),
			sets: []*appsv1.StatefulSet{
				haproxySet(),
				rolledOut("pxc", func(set *appsv1.StatefulSet) { set.Generation = 3 }),
			},
			message:   "Waiting for StatefulSet my-pxc-pxc to pick up its new pod template",
			available: controller.Available,
		},
		{
			name:    "ready but the rolling restart has not finished",
			cluster: readyCluster(),
			sets: []*appsv1.StatefulSet{
				rolledOut("pxc", func(set *appsv1.StatefulSet) { set.Status.UpdatedReplicas = 1 }),
				haproxySet(),
			},
			message:   "Waiting for StatefulSet my-pxc-pxc to roll out (1 of 3 pods updated)",
			available: controller.Available,
		},
		{
			name:    "ready but a proxy pod is not ready yet",
			cluster: readyCluster(),
			sets: []*appsv1.StatefulSet{
				rolledOut("pxc"),
				haproxySet(func(set *appsv1.StatefulSet) { set.Status.ReadyReplicas = 1 }),
			},
			message:   "Waiting for StatefulSet my-pxc-haproxy to become ready (1 of 2 pods ready)",
			available: controller.Available,
		},
		{
			name: "a rolling update before the first node has restarted",
			// The operator counts only the nodes on the latest pod template.
			cluster: readyCluster(state(pxcv1.AppStateInit), nodes(func(st *pxcv1.AppStatus) {
				st.Status, st.Ready = pxcv1.AppStateInit, 0
			})),
			sets: []*appsv1.StatefulSet{
				rolledOut("pxc", func(set *appsv1.StatefulSet) {
					set.Status.UpdatedReplicas, set.Status.ReadyReplicas = 0, 2
				}),
				haproxySet(),
			},
			message:          "Waiting for StatefulSet my-pxc-pxc to roll out (0 of 3 pods updated)",
			available:        controller.AvailabilityUnknown,
			availableReason:  reasonReadyNodesNotCounted,
			availableMessage: "none does yet",
		},
		{
			name: "a rolling update past its first node",
			cluster: readyCluster(state(pxcv1.AppStateInit), nodes(func(st *pxcv1.AppStatus) {
				st.Status, st.Ready = pxcv1.AppStateInit, 1
			})),
			sets: []*appsv1.StatefulSet{
				rolledOut("pxc", func(set *appsv1.StatefulSet) { set.Status.UpdatedReplicas = 1 }),
				haproxySet(),
			},
			message:   "Waiting for StatefulSet my-pxc-pxc to roll out (1 of 3 pods updated)",
			available: controller.Available,
		},
		{
			name: "the operator reports why a pod cannot start",
			cluster: readyCluster(state(pxcv1.AppStateInit), nodes(func(st *pxcv1.AppStatus) {
				st.Status, st.Ready = pxcv1.AppStateInit, 2
				st.Message = "0/3 nodes are available: 3 Insufficient memory.; "
			})),
			message:   "Waiting for PXC nodes (0/3 nodes are available: 3 Insufficient memory.)",
			available: controller.Available,
		},
		{
			name: "ready but the load balancer has no address yet",
			cluster: readyCluster(state(pxcv1.AppStateInit), func(pxc *pxcv1.PerconaXtraDBCluster) {
				pxc.Status.Host = ""
			}),
			message:   "Waiting for the operator to report the cluster ready (it reports initializing)",
			available: controller.Available,
		},
		{
			name: "a pod that restarts slowly fails the operator's pass",
			cluster: readyCluster(failing(
				"pxc upgrade error: smart update: failed to apply changes: failed to wait pod: reach pod wait limit")),
			message:   "Waiting for a pod to restart",
			available: controller.Available,
		},
		{
			name: "a write conflict fails the operator's pass",
			cluster: readyCluster(failing(
				`reconcile users: update internal secret: Operation cannot be fulfilled on secrets "internal-my-pxc": ` +
					"the object has been modified; please apply your changes to the latest version and try again")),
			message:   "Waiting for the operator to retry a conflicting write",
			available: controller.Available,
		},
		{
			name: "an exec into a binlog collector pod that is being replaced fails the operator's pass",
			cluster: readyCluster(failing("exec binlog collector pod my-pxc-pitr-58c9747c5c-67bdw: " +
				`failed to execute command in pod: unable to upgrade connection: container not found ("pitr")`)),
			message:   "Waiting for the binlog collector to restart",
			available: controller.Available,
		},
		{
			name: "an exec into the binlog collector pod that fails otherwise is an error",
			cluster: readyCluster(failing("exec binlog collector pod my-pxc-pitr-58c9747c5c-67bdw: " +
				`failed to execute command in pod: pods "my-pxc-pitr-58c9747c5c-67bdw" is forbidden`)),
			message:   "The operator reports an error: exec binlog collector pod",
			available: controller.Available,
			problems: []controller.Problem{{
				Reason:  oecorev1.ReasonEngineError,
				Message: "is forbidden",
			}},
		},
		{
			name: "HAProxy being replaced refuses the smart update's connection",
			cluster: readyCluster(failing("pxc upgrade error: smart update: get primary pod: failed to get proxy connection: "+
				"dial tcp 10.96.110.223:3306: connect: connection refused")),
			message:   "Waiting for the proxy pods to restart",
			available: controller.Available,
		},
		{
			name: "ProxySQL being replaced leaves the smart update no address to connect to",
			cluster: readyCluster(proxySQLCluster, failing("pxc upgrade error: smart update: get primary pod: failed to get proxy connection: "+
				"dial tcp: lookup my-pxc-proxysql-unready.db on 10.96.0.10:53: no such host")),
			sets:      []*appsv1.StatefulSet{rolledOut("pxc"), rolledOut("proxysql")},
			message:   "Waiting for the proxy pods to restart",
			available: controller.Available,
		},
		{
			name: "a proxy that rejects the operator's credentials is no restart",
			cluster: readyCluster(failing("pxc upgrade error: smart update: get primary pod: failed to get proxy connection: "+
				"Error 1045 (28000): Access denied for user 'monitor'@'10.42.0.12' (using password: YES)")),
			message:   "The operator reports an error",
			available: controller.Available,
			problems: []controller.Problem{{
				Reason:  reasonAuthenticationFailed,
				Message: "Access denied for user 'monitor'",
			}},
		},
		{
			name: "a refused connection to a PXC node is an error",
			cluster: readyCluster(failing("manage sys users: get pxc users: connect to pxc: " +
				"dial tcp 10.42.0.15:33062: connect: connection refused")),
			message:   "The operator reports an error: manage sys users",
			available: controller.Available,
			problems: []controller.Problem{{
				Reason:  oecorev1.ReasonEngineError,
				Message: "connect: connection refused",
			}},
		},
		{
			name: "an error that is usually no failure is one once it lasts",
			cluster: readyCluster(failingFor("pxc upgrade error: smart update: get primary pod: failed to get proxy connection: "+
				"dial tcp 10.96.110.223:3306: connect: connection refused", transientErrorLimit+time.Minute)),
			message:   "The operator reports an error: pxc upgrade error",
			available: controller.Available,
			problems: []controller.Problem{{
				Reason:  oecorev1.ReasonEngineError,
				Message: "connect: connection refused",
			}},
		},
		{
			name:      "upstream error",
			cluster:   readyCluster(failing("PXC service upgrade error: create service: services is forbidden")),
			message:   "The operator reports an error: PXC service upgrade error",
			available: controller.Available,
			problems: []controller.Problem{{
				Reason:  oecorev1.ReasonEngineError,
				Message: "PXC service upgrade error: create service: services is forbidden",
			}},
		},
		{
			name: "upstream error after messages about the pods",
			cluster: readyCluster(func(pxc *pxcv1.PerconaXtraDBCluster) {
				pxc.Status.Messages = []string{"pxc: pxc: back-off 5m0s restarting failed container; "}
			}, failing("failed to deploy pxc: updatePod for pxc: reconcile config: get configmap: timeout")),
			message:   "The operator reports an error: failed to deploy pxc",
			available: controller.Available,
			problems: []controller.Problem{{
				Reason:  oecorev1.ReasonEngineError,
				Message: "failed to deploy pxc: updatePod for pxc: reconcile config: get configmap: timeout",
			}},
		},
		{
			name: "upstream error from rejected credentials",
			cluster: readyCluster(failing("manage sys users: get pxc users: connect to pxc: " +
				"Error 1045 (28000): Access denied for user 'operator'@'10.42.0.12' (using password: YES)")),
			message:   "The operator reports an error",
			available: controller.Available,
			problems: []controller.Problem{{
				Reason:  reasonAuthenticationFailed,
				Message: "Access denied for user 'operator'",
			}},
		},
		{
			name: "upstream error on a generation the operator has not caught up with",
			cluster: readyCluster(failing("check safe defaults: PXC size must be at least 3. "+
				"Set spec.unsafeFlags.pxcSize to true to disable this check"),
				func(pxc *pxcv1.PerconaXtraDBCluster) { pxc.Generation = 4 }),
			message:   "The operator reports an error: check safe defaults",
			available: controller.Available,
			problems: []controller.Problem{{
				Reason:  reasonConfigurationRejected,
				Message: "PXC size must be at least 3",
			}},
		},
		{
			name: "upstream error about certificates",
			cluster: readyCluster(failing(`create ssl with cert manager create certificate: issuers.cert-manager.io "corp-ca" not found`),
				nodes(func(st *pxcv1.AppStatus) { st.Ready = 0 })),
			sets:             []*appsv1.StatefulSet{},
			message:          "The operator reports an error: create ssl with cert manager",
			available:        controller.Unavailable,
			availableReason:  reasonNoNodeReady,
			availableMessage: "No PXC node is ready",
			problems: []controller.Problem{{
				Reason:  reasonTLSCertificatesNotReady,
				Message: `"corp-ca" not found`,
			}},
		},
		{
			name: "volumes that could not be resized",
			cluster: readyCluster(failing("datadir-my-pxc-pxc-0 pvc resize failed: VolumeResizeFailed: " +
				"resize volume failed: storage class does not support expansion")),
			message:   "The operator reports an error",
			available: controller.Available,
			problems: []controller.Problem{{
				Reason:  oecorev1.ReasonStorageResizeFailed,
				Message: "pvc resize failed: VolumeResizeFailed",
			}},
		},
		{
			name:      "a crash loop during a rolling update",
			cluster:   readyCluster(failing("pxc upgrade error: smart update: failed to apply changes: failed to wait pod: pod my-pxc-pxc-2 is in CrashLoopBackOff state")),
			message:   "The operator reports an error",
			available: controller.Available,
			problems: []controller.Problem{{
				Reason:  oecorev1.ReasonCrashLoopBackOff,
				Message: "pod my-pxc-pxc-2 is in CrashLoopBackOff state",
			}},
		},
		{
			name:    "paused upstream",
			cluster: readyCluster(paused),
			sets: []*appsv1.StatefulSet{
				rolledOut("pxc", func(set *appsv1.StatefulSet) {
					set.Spec.Replicas = ptrTo(int32(0))
					set.Status.Replicas, set.Status.ReadyReplicas, set.Status.UpdatedReplicas = 0, 0, 0
				}),
			},
			message:          "The cluster is paused on its PerconaXtraDBCluster object",
			available:        controller.Unavailable,
			availableReason:  reasonPaused,
			availableMessage: "The cluster is paused",
			problems: []controller.Problem{{
				Reason:   reasonPausedOutsideOpenEverest,
				Message:  "spec.pause is set on its PerconaXtraDBCluster object",
				Terminal: true,
			}},
		},
		{
			name: "pause requested upstream, pods still running",
			cluster: readyCluster(func(pxc *pxcv1.PerconaXtraDBCluster) {
				pxc.Spec.Pause = true
				pxc.Generation = 4
			}),
			message:         "The cluster is paused on its PerconaXtraDBCluster object",
			available:       controller.Unavailable,
			availableReason: reasonPaused,
			problems: []controller.Problem{{
				Reason:   reasonPausedOutsideOpenEverest,
				Message:  "Unset it to start the database again",
				Terminal: true,
			}},
		},
		{
			// A restore's prepare job failed (e.g. OOMKilled) after already
			// pausing the cluster: the operator never clears spec.pause on
			// failure, and RestoreFailed is not a running restore, so
			// nothing else would explain the pause.
			name:    "paused by a restore whose prepare job failed",
			cluster: readyCluster(paused),
			others: []client.Object{
				operatorRestoreInState(statusTestName, statusTestName, pxcv1.RestoreFailed),
			},
			message:          "The cluster is paused on its PerconaXtraDBCluster object",
			available:        controller.Unavailable,
			availableReason:  reasonPaused,
			availableMessage: "The cluster is paused",
			problems: []controller.Problem{{
				Reason:   reasonPausedAfterFailedRestore,
				Message:  fmt.Sprintf("Restore %q failed", statusTestName),
				Terminal: true,
			}},
		},
		{
			name: "paused by the operator to turn TLS off",
			cluster: readyCluster(paused, func(pxc *pxcv1.PerconaXtraDBCluster) {
				pxc.Spec.TLS.Enabled = ptrTo(false)
			}),
			sets:             []*appsv1.StatefulSet{},
			message:          "Waiting for the operator to restart the cluster with TLS disabled",
			available:        controller.Unavailable,
			availableReason:  reasonPaused,
			availableMessage: "The operator paused the cluster to restart it with TLS disabled",
		},
		{
			name: "starting again after a pause",
			cluster: readyCluster(state(pxcv1.AppStatePaused), nodes(func(st *pxcv1.AppStatus) {
				st.Status, st.Ready = pxcv1.AppStatePaused, 0
			})),
			sets:             []*appsv1.StatefulSet{},
			message:          "Waiting for PXC nodes (0 of 3 ready)",
			available:        controller.Unavailable,
			availableReason:  reasonPaused,
			availableMessage: "The cluster is starting again after a pause",
		},
		{
			name:             "a restore running",
			cluster:          readyCluster(paused),
			sets:             []*appsv1.StatefulSet{},
			others:           []client.Object{restoreInState("nightly", backupv1.RestoreStateRunning)},
			message:          "Restore nightly is running",
			available:        controller.Unavailable,
			availableReason:  reasonRestoring,
			availableMessage: "A restore is replacing the data",
			operations:       []string{"Restoring/Restoring"},
		},
		{
			name: "a restore running while the operator cannot reach the nodes",
			cluster: readyCluster(failing("manage sys users: get pxc users: connect to pxc: dial tcp: connection refused"),
				func(pxc *pxcv1.PerconaXtraDBCluster) { pxc.Spec.Pause = true }),
			others:          []client.Object{restoreInState("nightly", backupv1.RestoreStatePending)},
			message:         "Restore nightly is running",
			available:       controller.Unavailable,
			availableReason: reasonRestoring,
			operations:      []string{"Restoring/Restoring"},
		},
		{
			name:    "restores that have ended",
			cluster: readyCluster(),
			others: []client.Object{
				restoreInState("nightly", backupv1.RestoreStateSucceeded),
				restoreInState("weekly", backupv1.RestoreStateFailed),
				operatorRestoreInState("nightly", statusTestName, pxcv1.RestoreSucceeded),
				operatorRestoreInState("weekly", statusTestName, pxcv1.RestoreFailed),
			},
			converged: true,
			available: controller.Available,
		},
		{
			name:             "a restore created on the operator directly",
			cluster:          readyCluster(paused),
			sets:             []*appsv1.StatefulSet{},
			others:           []client.Object{operatorRestoreInState("by-hand", statusTestName, pxcv1.RestoreRestore)},
			message:          "PerconaXtraDBClusterRestore by-hand is running",
			available:        controller.Unavailable,
			availableReason:  reasonRestoring,
			availableMessage: "A restore is replacing the data",
			operations:       []string{"Restoring/Restoring"},
		},
		{
			name:    "operator restores that have not started, or are for another cluster",
			cluster: readyCluster(),
			others: []client.Object{
				operatorRestoreInState("queued", statusTestName, pxcv1.RestoreNew),
				operatorRestoreInState("elsewhere", "other-pxc", pxcv1.RestoreRestore),
			},
			converged: true,
			available: controller.Available,
		},
		{
			// The runtime reports the seeding of a new Instance itself.
			name:            "a new instance being seeded",
			spec:            seededSpec,
			cluster:         readyCluster(paused),
			sets:            []*appsv1.StatefulSet{},
			others:          []client.Object{restoreInState("my-pxc-datasource", backupv1.RestoreStateRunning)},
			message:         "Restore my-pxc-datasource is loading the data source",
			available:       controller.Unavailable,
			availableReason: reasonRestoring,
		},
		{
			name:      "a new instance that has been seeded",
			spec:      seededSpec,
			cluster:   readyCluster(),
			others:    []client.Object{restoreInState("my-pxc-datasource", backupv1.RestoreStateSucceeded)},
			converged: true,
			available: controller.Available,
		},
		{
			name: "a new engine image rolling out",
			cluster: readyCluster(state(pxcv1.AppStateInit), func(pxc *pxcv1.PerconaXtraDBCluster) {
				pxc.Spec.PXC.Image = "percona/percona-xtradb-cluster:8.4.9"
			}),
			sets: []*appsv1.StatefulSet{
				rolledOut("pxc", func(set *appsv1.StatefulSet) { set.Status.UpdatedReplicas = 1 }),
				haproxySet(),
			},
			message:    "Waiting for StatefulSet my-pxc-pxc to roll out (1 of 3 pods updated)",
			available:  controller.Available,
			operations: []string{"Upgrading/RollingOutImage"},
		},
		{
			name: "volumes being resized",
			cluster: readyCluster(state(pxcv1.AppStateInit), func(pxc *pxcv1.PerconaXtraDBCluster) {
				pxc.Annotations = map[string]string{pxcv1.AnnotationPVCResizeInProgress: "2026-11-19T10:00:00Z"}
			}),
			message:    "Waiting for the volumes of the PXC nodes to be resized to 20Gi",
			available:  controller.Available,
			operations: []string{"StorageResizing/ExpansionTriggered"},
		},
		{
			name:    "StatefulSets of another cluster are ignored",
			cluster: readyCluster(),
			sets: []*appsv1.StatefulSet{
				rolledOut("pxc"),
				haproxySet(),
				rolledOut("other", func(set *appsv1.StatefulSet) {
					set.OwnerReferences[0].UID = "another-cluster"
					set.Status.UpdatedReplicas = 0
				}),
			},
			converged: true,
			available: controller.Available,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			objs := append([]client.Object{}, tt.others...)
			if tt.cluster != nil {
				objs = append(objs, tt.cluster)
			}
			sets := tt.sets
			if sets == nil {
				sets = []*appsv1.StatefulSet{rolledOut("pxc"), haproxySet()}
			}
			for _, set := range sets {
				objs = append(objs, set)
			}

			got, err := StatusPXC(statusContext(t, tt.spec, objs...))
			require.NoError(t, err)

			assert.Equal(t, tt.converged, got.Converged, "converged; message: %s", got.Message)
			if tt.message == "" {
				assert.Empty(t, got.Message)
			} else {
				assert.Contains(t, got.Message, tt.message)
			}

			assert.Equal(t, tt.available, got.Available, "available: %s", got.AvailableMessage)
			assert.Equal(t, tt.availableReason, got.AvailableReason)
			if tt.availableMessage == "" && tt.available != controller.Unavailable {
				assert.Empty(t, got.AvailableMessage)
			} else {
				assert.Contains(t, got.AvailableMessage, tt.availableMessage)
			}

			require.Len(t, got.Problems, len(tt.problems), "problems: %v", got.Problems)
			for i, want := range tt.problems {
				assert.Equal(t, want.Reason, got.Problems[i].Reason)
				assert.Equal(t, want.Terminal, got.Problems[i].Terminal, "terminal")
				assert.Contains(t, got.Problems[i].Message, want.Message)
			}

			var operations []string
			for _, op := range got.Operations {
				operations = append(operations, op.Type+"/"+op.Reason)
				assert.NotEmpty(t, op.Message)
			}
			assert.Equal(t, tt.operations, operations)

			// Connection details are reported while clients can connect,
			// converged or not, and never for a database that is down.
			if tt.converged || (tt.available == controller.Available && tt.cluster.Status.Host != "") {
				assert.Equal(t, "mysql", got.ConnectionDetails.Type)
				assert.Equal(t, tt.cluster.Status.Host, got.ConnectionDetails.Host)
				assert.Equal(t, "root", got.ConnectionDetails.Username)
			} else {
				assert.True(t, got.ConnectionDetails.IsEmpty())
			}
		})
	}
}

// TestStatusWithoutUsersSecret covers a cluster clients can connect to before
// its users Secret can be read: the provider fails the pass so that the
// runtime retries it, since nothing else would.
func TestStatusWithoutUsersSecret(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		cluster *pxcv1.PerconaXtraDBCluster
		wantErr bool
	}{
		{name: "ready", cluster: readyCluster(), wantErr: true},
		{name: "available while a change rolls out", cluster: readyCluster(state(pxcv1.AppStateInit)), wantErr: true},
		{
			name:    "not available",
			cluster: readyCluster(state(pxcv1.AppStateInit), nodes(func(st *pxcv1.AppStatus) { st.Ready = 0 })),
		},
		{
			name: "available but the operator has not published a host",
			cluster: readyCluster(state(pxcv1.AppStateInit), func(pxc *pxcv1.PerconaXtraDBCluster) {
				pxc.Status.Host = ""
			}),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			c := statusContext(t, oecorev1.InstanceSpec{}, tt.cluster, rolledOut("pxc"), haproxySet())
			users := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: statusTestName + "-credentials", Namespace: statusTestNamespace}}
			require.NoError(t, c.Client().Delete(context.Background(), users))

			got, err := StatusPXC(c)
			if tt.wantErr {
				require.ErrorContains(t, err, "build connection details")
				return
			}
			require.NoError(t, err)
			assert.True(t, got.ConnectionDetails.IsEmpty())
		})
	}
}

// TestUpstreamErrorTransience covers which operator errors are no failure,
// and for how long.
func TestUpstreamErrorTransience(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.December, 24, 12, 0, 0, 0, time.UTC)
	const (
		collectorExec = "exec binlog collector pod my-pxc-pitr-79c8f8b4d8-xfw5b: failed to execute command in pod: " +
			`unable to upgrade connection: container not found ("pitr")`
		haproxyRefused = "pxc upgrade error: smart update: get primary pod: failed to get proxy connection: " +
			"dial tcp 10.96.110.223:3306: connect: connection refused"
		proxySQLUnresolved = "pxc upgrade error: smart update: get primary pod: failed to get proxy connection: " +
			"dial tcp: lookup my-pxc-proxysql-unready.db on 10.96.0.10:53: no such host"
		podWaitLimit = "pxc upgrade error: smart update: failed to apply changes: failed to wait pod: reach pod wait limit"
		conflict     = `reconcile users: update internal secret: Operation cannot be fulfilled on secrets "internal-my-pxc"`
	)
	// erroring returns a cluster whose passes have failed with message since
	// the given time, as the operator records it.
	erroring := func(message string, since time.Time) *pxcv1.PerconaXtraDBCluster {
		return readyCluster(func(pxc *pxcv1.PerconaXtraDBCluster) {
			pxc.Status.Status = pxcv1.AppStateError
			pxc.Status.Conditions = append(pxc.Status.Conditions, pxcv1.ClusterCondition{
				Type:               pxcv1.AppStateError,
				Status:             pxcv1.ConditionTrue,
				LastTransitionTime: metav1.NewTime(since),
			})
			pxc.Status.Messages = []string{"Error: " + message}
		})
	}

	tests := []struct {
		name    string
		cluster *pxcv1.PerconaXtraDBCluster
		// wait is what the cluster waits for; "" when the error is a
		// failure, which every error here reports as EngineError.
		wait string
	}{
		{name: "binlog collector being replaced", cluster: erroring(collectorExec, now.Add(-time.Minute)), wait: "Waiting for the binlog collector to restart"},
		{name: "HAProxy being replaced", cluster: erroring(haproxyRefused, now.Add(-time.Minute)), wait: "Waiting for the proxy pods to restart"},
		{name: "ProxySQL being replaced", cluster: erroring(proxySQLUnresolved, now.Add(-time.Minute)), wait: "Waiting for the proxy pods to restart"},
		{name: "pod wait limit", cluster: erroring(podWaitLimit, now.Add(-time.Minute)), wait: "Waiting for a pod to restart"},
		{name: "write conflict", cluster: erroring(conflict, now.Add(-time.Minute)), wait: "Waiting for the operator to retry a conflicting write"},
		{
			name:    "just within the limit",
			cluster: erroring(collectorExec, now.Add(-transientErrorLimit+time.Second)),
			wait:    "Waiting for the binlog collector to restart",
		},
		{name: "binlog collector error that lasts", cluster: erroring(collectorExec, now.Add(-transientErrorLimit))},
		{name: "HAProxy error that lasts", cluster: erroring(haproxyRefused, now.Add(-transientErrorLimit-time.Hour))},
		{name: "ProxySQL error that lasts", cluster: erroring(proxySQLUnresolved, now.Add(-transientErrorLimit))},
		{name: "pod wait limit that lasts", cluster: erroring(podWaitLimit, now.Add(-transientErrorLimit))},
		{name: "write conflict that lasts", cluster: erroring(conflict, now.Add(-transientErrorLimit))},
		{
			name: "an error the operator does not date",
			cluster: readyCluster(func(pxc *pxcv1.PerconaXtraDBCluster) {
				pxc.Status.Status = pxcv1.AppStateError
				pxc.Status.Conditions = nil
				pxc.Status.Messages = []string{"Error: " + collectorExec}
			}),
			wait: "Waiting for the binlog collector to restart",
		},
		{
			name: "an error condition from an earlier run of failing passes does not date the error",
			cluster: readyCluster(func(pxc *pxcv1.PerconaXtraDBCluster) {
				pxc.Status.Status = pxcv1.AppStateError
				pxc.Status.Conditions = []pxcv1.ClusterCondition{
					{Type: pxcv1.AppStateError, Status: pxcv1.ConditionTrue, LastTransitionTime: metav1.NewTime(now.Add(-time.Hour))},
					{Type: pxcv1.AppStateReady, Status: pxcv1.ConditionTrue, LastTransitionTime: metav1.NewTime(now.Add(-30 * time.Minute))},
				}
				pxc.Status.Messages = []string{"Error: " + collectorExec}
			}),
			wait: "Waiting for the binlog collector to restart",
		},
		{
			name: "exec into the collector refused",
			cluster: erroring("exec binlog collector pod my-pxc-pitr-79c8f8b4d8-xfw5b: failed to execute command in pod: "+
				`pods "my-pxc-pitr-79c8f8b4d8-xfw5b" is forbidden`, now.Add(-time.Minute)),
		},
		{
			name:    "container not found outside the binlog collector",
			cluster: erroring(`reconcile users: exec my-pxc-pxc-0: container not found ("pxc")`, now.Add(-time.Minute)),
		},
		{
			name: "proxy connection failing otherwise",
			cluster: erroring("pxc upgrade error: smart update: get primary pod: failed to get proxy connection: "+
				"dial tcp 10.96.110.223:3306: i/o timeout", now.Add(-time.Minute)),
		},
		{
			name: "connection refused outside the proxy connection",
			cluster: erroring("manage sys users: get pxc users: connect to pxc: dial tcp 10.42.0.15:33062: connect: connection refused",
				now.Add(-time.Minute)),
		},
		{
			name: "no such host outside the proxy connection",
			cluster: erroring("reconcile backups: get storage: dial tcp: lookup minio.db on 10.96.0.10:53: no such host",
				now.Add(-time.Minute)),
		},
		{name: "unrelated error", cluster: erroring("PXC service upgrade error: create service: services is forbidden", now.Add(-time.Minute))},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			message, wait := upstreamError(tt.cluster, now)
			require.NotEmpty(t, message)
			assert.Equal(t, tt.wait, wait)

			got := observe(tt.cluster, nil, nil, "", now)
			if tt.wait != "" {
				assert.Empty(t, got.Problems)
				assert.Equal(t, tt.wait, got.Message)
				return
			}
			require.Len(t, got.Problems, 1)
			assert.Equal(t, oecorev1.ReasonEngineError, got.Problems[0].Reason)
			assert.Equal(t, message, got.Problems[0].Message)
			assert.Equal(t, "The operator reports an error: "+message, got.Message)
		})
	}
}

func TestUpstreamErrorNone(t *testing.T) {
	t.Parallel()

	message, wait := upstreamError(readyCluster(), time.Now())
	assert.Empty(t, message)
	assert.Empty(t, wait)
}

func TestUpstreamErrorReason(t *testing.T) {
	t.Parallel()

	tests := map[string]string{
		"manage sys users: Error 1045 (28000): Access denied for user 'root'@'localhost' (using password: YES)":    reasonAuthenticationFailed,
		"validate cr: spec.pxc section is not specified. Please check my-pxc cluster settings":                     reasonConfigurationRejected,
		"check safe defaults: PXC size must be an odd number. Set spec.unsafeFlags.pxcSize to true":                reasonConfigurationRejected,
		"pxc config: resources.limits[memory] should be specified for template usage in configuration":             reasonConfigurationRejected,
		"haproxy config: parse template: unexpected token":                                                         reasonConfigurationRejected,
		"proxySQL config: parse template: unexpected token":                                                        reasonConfigurationRejected,
		"requested storage (10Gi) is less than actual storage (20Gi)":                                              reasonConfigurationRejected,
		"create ssl internally: create CA certificate: key too short":                                              reasonTLSCertificatesNotReady,
		`create ssl with cert manager timeout: can't get tls certificates from certmanager, [my-pxc-ssl]`:          reasonTLSCertificatesNotReady,
		"datadir-my-pxc-pxc-1 pvc resize failed: ExceededQuota: PVC resize failed":                                 oecorev1.ReasonStorageQuotaExceeded,
		"datadir-my-pxc-pxc-1 pvc resize failed: StorageClassNotSupportResize: PVC resize failed":                  oecorev1.ReasonStorageResizeFailed,
		"smart update: failed to apply changes: failed to wait pod: pod my-pxc-pxc-1 is in CrashLoopBackOff state": oecorev1.ReasonCrashLoopBackOff,
		"smart update: failed to apply changes: failed to wait pod: pod my-pxc-pxc-1 is in ErrImagePull state":     oecorev1.ReasonImagePullBackOff,
		"smart update: failed to apply changes: failed to wait pod: pod my-pxc-pxc-1 is in ImagePullBackOff state": oecorev1.ReasonImagePullBackOff,
		"smart update: failed to apply changes: failed to wait pod: pod my-pxc-pxc-1 is not scheduled: 0/3 nodes":  oecorev1.ReasonUnschedulable,
		"reconcile backups: create cronjob: forbidden":                                                             oecorev1.ReasonEngineError,
		"": oecorev1.ReasonEngineError,
	}
	for message, want := range tests {
		t.Run(want+"/"+message, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, want, upstreamErrorReason(message))
		})
	}
}

func TestRolloutWait(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		sets []*appsv1.StatefulSet
		// rollout is what rolloutWait says, pods what podsWait says.
		rollout, pods string
	}{
		{name: "no StatefulSets"},
		{
			name: "every pod runs the latest template",
			sets: []*appsv1.StatefulSet{rolledOut("pxc"), haproxySet()},
		},
		{
			name:    "the controller has not seen the latest template",
			sets:    []*appsv1.StatefulSet{rolledOut("pxc", func(set *appsv1.StatefulSet) { set.Generation = 3 })},
			rollout: "StatefulSet my-pxc-pxc to pick up its new pod template",
		},
		{
			name:    "pods on the previous template",
			sets:    []*appsv1.StatefulSet{rolledOut("pxc", func(set *appsv1.StatefulSet) { set.Status.UpdatedReplicas = 0 })},
			rollout: "StatefulSet my-pxc-pxc to roll out (0 of 3 pods updated)",
		},
		{
			name: "scaling up",
			sets: []*appsv1.StatefulSet{rolledOut("pxc", func(set *appsv1.StatefulSet) { set.Spec.Replicas = ptrTo(int32(5)) })},
			pods: "StatefulSet my-pxc-pxc to scale to 5 pods (it has 3)",
		},
		{
			name: "a pod not ready",
			sets: []*appsv1.StatefulSet{rolledOut("pxc", func(set *appsv1.StatefulSet) { set.Status.ReadyReplicas = 2 })},
			pods: "StatefulSet my-pxc-pxc to become ready (2 of 3 pods ready)",
		},
		{
			name: "one being removed",
			sets: []*appsv1.StatefulSet{rolledOut("proxysql", func(set *appsv1.StatefulSet) {
				now := metav1.Now()
				set.DeletionTimestamp = &now
				set.Status.ReadyReplicas, set.Status.UpdatedReplicas = 0, 0
			})},
		},
		{
			name: "replicas unset",
			sets: []*appsv1.StatefulSet{rolledOut("pxc", func(set *appsv1.StatefulSet) {
				set.Spec.Replicas = nil
				set.Status.Replicas, set.Status.ReadyReplicas, set.Status.UpdatedReplicas = 1, 1, 1
			})},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			sets := make([]appsv1.StatefulSet, 0, len(tt.sets))
			for _, set := range tt.sets {
				sets = append(sets, *set)
			}
			assert.Equal(t, tt.rollout, rolloutWait(sets))
			assert.Equal(t, tt.pods, podsWait(sets))
		})
	}
}

func TestEnqueueStatefulSetInstance(t *testing.T) {
	t.Parallel()

	controllerRef := func(apiVersion, kind string) []metav1.OwnerReference {
		return []metav1.OwnerReference{{APIVersion: apiVersion, Kind: kind, Name: statusTestName, Controller: ptrTo(true)}}
	}

	tests := []struct {
		name   string
		owners []metav1.OwnerReference
		want   []reconcile.Request
	}{
		{
			name:   "a StatefulSet of a cluster",
			owners: controllerRef(pxcv1.SchemeGroupVersion.String(), "PerconaXtraDBCluster"),
			want: []reconcile.Request{{
				NamespacedName: types.NamespacedName{Namespace: statusTestNamespace, Name: statusTestName},
			}},
		},
		{
			name:   "a StatefulSet something else controls",
			owners: controllerRef("apps.example.com/v1", "PerconaXtraDBCluster"),
		},
		{
			name: "a StatefulSet the cluster owns without controlling it",
			owners: []metav1.OwnerReference{{
				APIVersion: pxcv1.SchemeGroupVersion.String(), Kind: "PerconaXtraDBCluster", Name: statusTestName,
			}},
		},
		{name: "a StatefulSet without owners"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			set := &appsv1.StatefulSet{
				ObjectMeta: metav1.ObjectMeta{Name: "some-set", Namespace: statusTestNamespace, OwnerReferences: tt.owners},
			}
			assert.Equal(t, tt.want, enqueueStatefulSetInstance()(context.Background(), set))
		})
	}
}

// TestStatusDesiredReplicas covers how many pods the provider reports each
// component will have: worked out from the Instance with the provider's
// defaults, whatever the PerconaXtraDBCluster object runs for now.
func TestStatusDesiredReplicas(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		spec    oecorev1.InstanceSpec
		cluster *pxcv1.PerconaXtraDBCluster
		want    map[string]int32
	}{
		{
			name: "replicas unset",
			spec: oecorev1.InstanceSpec{Components: map[string]oecorev1.ComponentSpec{
				common.ComponentEngine: {},
				common.ComponentProxy:  {Type: common.ProxyTypeHAProxy},
				common.ComponentBackup: {},
			}},
			cluster: readyCluster(),
			want:    map[string]int32{common.ComponentEngine: defaultEngineReplicas, common.ComponentProxy: defaultProxyReplicas},
		},
		{
			name: "scaling from 3 to 5 nodes and from 2 to 3 proxies",
			spec: oecorev1.InstanceSpec{Components: map[string]oecorev1.ComponentSpec{
				common.ComponentEngine: {Replicas: ptrTo(int32(5))},
				common.ComponentProxy:  {Type: common.ProxyTypeProxySQL, Replicas: ptrTo(int32(3))},
			}},
			cluster: readyCluster(),
			want:    map[string]int32{common.ComponentEngine: 5, common.ComponentProxy: 3},
		},
		{
			name: "single node",
			spec: oecorev1.InstanceSpec{Components: map[string]oecorev1.ComponentSpec{
				common.ComponentEngine: {Replicas: ptrTo(int32(1))},
				common.ComponentProxy:  {Type: common.ProxyTypeHAProxy, Replicas: ptrTo(int32(1))},
			}},
			cluster: readyCluster(),
			want:    map[string]int32{common.ComponentEngine: 1, common.ComponentProxy: 1},
		},
		{
			name: "no proxy component",
			spec: oecorev1.InstanceSpec{Components: map[string]oecorev1.ComponentSpec{
				common.ComponentEngine: {},
			}},
			cluster: readyCluster(),
			want:    map[string]int32{common.ComponentEngine: defaultEngineReplicas},
		},
		{
			name: "paused on the PerconaXtraDBCluster object",
			spec: oecorev1.InstanceSpec{Components: map[string]oecorev1.ComponentSpec{
				common.ComponentEngine: {},
				common.ComponentProxy:  {Type: common.ProxyTypeHAProxy},
			}},
			cluster: readyCluster(paused),
			want:    map[string]int32{common.ComponentEngine: defaultEngineReplicas, common.ComponentProxy: defaultProxyReplicas},
		},
		{
			name: "resized by a point-in-time restore",
			spec: oecorev1.InstanceSpec{Components: map[string]oecorev1.ComponentSpec{
				common.ComponentEngine: {},
				common.ComponentProxy:  {Type: common.ProxyTypeHAProxy},
			}},
			// The operator runs one node and no proxy while it replays the
			// binary logs.
			cluster: readyCluster(func(pxc *pxcv1.PerconaXtraDBCluster) {
				pxc.Spec.PXC.Size = 1
				pxc.Spec.HAProxy.Size = 0
			}),
			want: map[string]int32{common.ComponentEngine: defaultEngineReplicas, common.ComponentProxy: defaultProxyReplicas},
		},
		{
			name: "PerconaXtraDBCluster object not created yet",
			spec: oecorev1.InstanceSpec{Components: map[string]oecorev1.ComponentSpec{
				common.ComponentEngine: {Replicas: ptrTo(int32(5))},
				common.ComponentProxy:  {Type: common.ProxyTypeHAProxy},
			}},
			want: map[string]int32{common.ComponentEngine: 5, common.ComponentProxy: defaultProxyReplicas},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var objs []client.Object
			if tt.cluster != nil {
				objs = append(objs, tt.cluster)
			}
			c := statusContext(t, tt.spec, objs...)

			got, err := StatusPXC(c)
			require.NoError(t, err)

			desired := make(map[string]int32, len(got.DesiredReplicas))
			for _, r := range got.DesiredReplicas {
				desired[r.Component] = r.Desired
			}
			assert.Equal(t, tt.want, desired)
			assert.Len(t, got.DesiredReplicas, len(tt.want), "each component is reported once")

			// Sync sizes the cluster with the same helpers.
			assert.Equal(t, tt.want[common.ComponentEngine], engineReplicas(c))
			if want, ok := tt.want[common.ComponentProxy]; ok {
				assert.Equal(t, want, proxyReplicas(c))
			}
		})
	}
}

// TestStatusLegacyWithoutSize checks that a legacy Instance without an engine
// storage size reports no problem: it stays Ready, and Validate warns.
func TestStatusLegacyWithoutSize(t *testing.T) {
	t.Parallel()

	cluster := readyCluster()
	spec := oecorev1.InstanceSpec{Components: map[string]oecorev1.ComponentSpec{
		common.ComponentEngine: {Storage: &oecorev1.Storage{}},
		common.ComponentProxy:  {},
	}}
	got, err := StatusPXC(statusContext(t, spec, cluster, rolledOut("pxc"), haproxySet()))
	require.NoError(t, err)

	assert.Empty(t, got.Problems)
	assert.Equal(t, controller.Available, got.Available)
}

// withDatadir gives a StatefulSet a datadir volume claim template of size.
func withDatadir(size string) func(*appsv1.StatefulSet) {
	return func(set *appsv1.StatefulSet) {
		set.Spec.VolumeClaimTemplates = []corev1.PersistentVolumeClaim{{
			ObjectMeta: metav1.ObjectMeta{Name: "datadir"},
			Spec: corev1.PersistentVolumeClaimSpec{Resources: corev1.VolumeResourceRequirements{
				Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse(size)},
			}},
		}}
	}
}

// TestStatusStorageSize covers the size the provider reports the volumes of
// the PXC nodes have: the size in the PXC StatefulSet's volume claim
// template, whatever the Instance or the PerconaXtraDBCluster asks for.
func TestStatusStorageSize(t *testing.T) {
	t.Parallel()

	engine := func(size string) oecorev1.ComponentSpec {
		if size == "" {
			return oecorev1.ComponentSpec{Storage: &oecorev1.Storage{}}
		}
		return oecorev1.ComponentSpec{Storage: &oecorev1.Storage{Size: resource.MustParse(size)}}
	}
	asking := func(size string) func(*pxcv1.PerconaXtraDBCluster) {
		return func(pxc *pxcv1.PerconaXtraDBCluster) {
			pxc.Spec.PXC.VolumeSpec.PersistentVolumeClaim.Resources.Requests[corev1.ResourceStorage] = resource.MustParse(size)
		}
	}

	tests := []struct {
		name   string
		engine oecorev1.ComponentSpec
		objs   []client.Object
		want   string
	}{
		{
			name:   "the provisioned size",
			engine: engine("20Gi"),
			objs:   []client.Object{readyCluster(), rolledOut("pxc", withDatadir("20Gi")), haproxySet()},
			want:   "20Gi",
		},
		{
			name:   "a resize that has not grown every volume yet",
			engine: engine("30Gi"),
			objs:   []client.Object{readyCluster(asking("30Gi")), rolledOut("pxc", withDatadir("20Gi")), haproxySet()},
			want:   "20Gi",
		},
		{
			name:   "a legacy Instance without a size",
			engine: engine(""),
			objs:   []client.Object{readyCluster(), rolledOut("pxc", withDatadir("8Gi")), haproxySet()},
			want:   "8Gi",
		},
		{
			name:   "no PXC StatefulSet yet",
			engine: engine("20Gi"),
			objs:   []client.Object{readyCluster()},
		},
		{
			name:   "no PerconaXtraDBCluster object yet",
			engine: engine("20Gi"),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			spec := oecorev1.InstanceSpec{Components: map[string]oecorev1.ComponentSpec{
				common.ComponentEngine: tt.engine,
				common.ComponentProxy:  {Type: common.ProxyTypeHAProxy},
			}}
			got, err := StatusPXC(statusContext(t, spec, tt.objs...))
			require.NoError(t, err)

			if tt.want == "" {
				assert.Empty(t, got.StorageSizes)
				return
			}
			require.Len(t, got.StorageSizes, 1, "only the engine has volumes it reports")
			assert.Equal(t, common.ComponentEngine, got.StorageSizes[0].Component)
			assert.Equal(t, 0, got.StorageSizes[0].Size.Cmp(resource.MustParse(tt.want)),
				"want %s, got %s", tt.want, got.StorageSizes[0].Size.String())
		})
	}
}

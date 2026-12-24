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
	"fmt"

	"github.com/openeverest/openeverest/v2/provider-runtime/controller"
	pxcv1 "github.com/percona/percona-xtradb-cluster-operator/pkg/apis/pxc/v1"
	"github.com/percona/percona-xtradb-cluster-operator/pkg/naming"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// proxySQLResyncAnnotation marks a PerconaXtraDBClusterRestore on which
// resyncProxySQLAfterRestore has already run, so it recycles ProxySQL's
// pods at most once per restore.
const proxySQLResyncAnnotation = "percona.com/proxysql-resynced-after-restore"

// resyncProxySQLAfterRestore clears ProxySQL's persisted state once a
// restore that stopped and restarted the cluster has succeeded.
//
// A restore does not wipe ProxySQL's own PersistentVolumeClaim: ProxySQL
// restarts from the proxysql.db it had already written for the cluster as it
// was before the restore (for a new Instance seeded from a backup, that is
// the cluster's very first few seconds, before the restore replaced its
// data). The operator's periodic user sync can then fail against that stale
// state - sometimes for the entire remaining lifetime of the cluster - and
// ProxySQL goes on rejecting credentials PXC itself accepts
// (openeverest/provider-percona-xtradb-cluster#102).
//
// Deleting ProxySQL's pods and the PersistentVolumeClaims they mount has the
// StatefulSet recreate both: ProxySQL starts with a fresh, empty
// proxysql.db, which the operator must configure for the cluster as it
// actually is now, the same way it does for a cluster that never had one.
func resyncProxySQLAfterRestore(c *controller.Context, opRestore *pxcv1.PerconaXtraDBClusterRestore) error {
	if opRestore.Annotations[proxySQLResyncAnnotation] == "true" {
		return nil
	}

	pxc := &pxcv1.PerconaXtraDBCluster{}
	err := c.Client().Get(c.Context(), client.ObjectKey{Namespace: opRestore.Namespace, Name: opRestore.Spec.PXCCluster}, pxc)
	switch {
	case apierrors.IsNotFound(err):
		return nil
	case err != nil:
		return fmt.Errorf("get PerconaXtraDBCluster %q: %w", opRestore.Spec.PXCCluster, err)
	}

	if pxc.ProxySQLEnabled() {
		if err := recycleProxySQLPods(c, pxc); err != nil {
			return err
		}
	}

	orig := opRestore.DeepCopy()
	if opRestore.Annotations == nil {
		opRestore.Annotations = map[string]string{}
	}
	opRestore.Annotations[proxySQLResyncAnnotation] = "true"
	if err := c.Client().Patch(c.Context(), opRestore, client.MergeFrom(orig)); err != nil {
		return fmt.Errorf("mark PerconaXtraDBClusterRestore %q resynced: %w", opRestore.Name, err)
	}
	return nil
}

// recycleProxySQLPods deletes every ProxySQL pod of the cluster along with
// the PersistentVolumeClaims it mounts, so the StatefulSet recreates both
// from scratch.
func recycleProxySQLPods(c *controller.Context, pxc *pxcv1.PerconaXtraDBCluster) error {
	pods := &corev1.PodList{}
	if err := c.Client().List(c.Context(), pods,
		client.InNamespace(pxc.Namespace), client.MatchingLabels(naming.SelectorProxySQL(pxc))); err != nil {
		return fmt.Errorf("list ProxySQL pods of cluster %q: %w", pxc.Name, err)
	}

	for i := range pods.Items {
		pod := &pods.Items[i]
		for _, vol := range pod.Spec.Volumes {
			if vol.PersistentVolumeClaim == nil {
				continue
			}
			pvc := &corev1.PersistentVolumeClaim{}
			pvc.Namespace, pvc.Name = pod.Namespace, vol.PersistentVolumeClaim.ClaimName
			if err := c.Client().Delete(c.Context(), pvc); err != nil && !apierrors.IsNotFound(err) {
				return fmt.Errorf("delete ProxySQL PersistentVolumeClaim %q: %w", pvc.Name, err)
			}
		}
		if err := c.Client().Delete(c.Context(), pod); err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("delete ProxySQL pod %q: %w", pod.Name, err)
		}
	}
	return nil
}

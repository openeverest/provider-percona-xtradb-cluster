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
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	corev1alpha1 "github.com/openeverest/openeverest/v2/api/core/v1alpha1"
	"github.com/openeverest/openeverest/v2/provider-runtime/controller"
	pxcv1 "github.com/percona/percona-xtradb-cluster-operator/pkg/apis/pxc/v1"
	"github.com/percona/percona-xtradb-cluster-operator/pkg/naming"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/openeverest/provider-percona-xtradb-cluster/definition/components"
	"github.com/openeverest/provider-percona-xtradb-cluster/internal/common"
)

// pvcFinalizers make the operator delete the cluster's volumes along with it.
// delete-pxc-pvc also deletes the users and internal Secrets, without which
// retained data cannot be started again.
var pvcFinalizers = []string{naming.FinalizerDeletePxcPvc, naming.FinalizerDeleteProxysqlPvc}

// deletesVolumes reports whether the Instance's volumes are deleted with it:
// unless it asks to retain them. A value that cannot be read keeps the data.
func deletesVolumes(instance *corev1alpha1.Instance) bool {
	raw := instance.Spec.Components[common.ComponentEngine].Parameters
	if raw == nil {
		return true
	}
	params := components.PXCParameters{}
	if err := json.Unmarshal(raw.Raw, &params); err != nil {
		return false
	}
	return params.StorageReclaimPolicy == "" ||
		strings.EqualFold(params.StorageReclaimPolicy, common.StorageReclaimPolicyDelete)
}

// clusterFinalizers are the finalizers the provider applies to the cluster.
func clusterFinalizers(deleteVolumes bool) []string {
	finalizers := []string{naming.FinalizerDeletePxcPodsInOrder}
	if deleteVolumes {
		finalizers = append(finalizers, pvcFinalizers...)
	}
	return finalizers
}

// syncPVCFinalizers brings the running cluster's volume finalizers in line with
// the Instance. Sync's apply is not enough: it is skipped during restores and
// deletion, and cannot remove finalizers another field manager owns, as on a
// cluster adopted from Everest v1. It returns the cluster, nil when there is
// none.
func syncPVCFinalizers(c *controller.Context) (*pxcv1.PerconaXtraDBCluster, error) {
	pxc := &pxcv1.PerconaXtraDBCluster{}
	if err := c.Get(pxc, c.Name()); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("get PerconaXtraDBCluster: %w", err)
	}

	remove := !deletesVolumes(c.Instance())
	// A cluster being deleted takes no new finalizers, and only its own
	// Instance may still call the deletion of its volumes off: a new one of
	// the same name must not.
	if !pxc.DeletionTimestamp.IsZero() && (!remove || !metav1.IsControlledBy(pxc, c.Instance())) {
		return pxc, nil
	}

	base := pxc.DeepCopy()
	if !remove {
		for _, f := range pvcFinalizers {
			if !slices.Contains(pxc.Finalizers, f) {
				pxc.Finalizers = append(pxc.Finalizers, f)
			}
		}
	} else {
		pxc.Finalizers = slices.DeleteFunc(pxc.Finalizers, func(f string) bool {
			return slices.Contains(pvcFinalizers, f)
		})
	}
	if slices.Equal(base.Finalizers, pxc.Finalizers) {
		return pxc, nil
	}

	patch := client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{})
	if err := c.Client().Patch(c.Context(), pxc, patch); err != nil {
		return nil, fmt.Errorf("set PerconaXtraDBCluster finalizers: %w", err)
	}
	return pxc, nil
}

// checkRetainedCredentials refuses to seed a new cluster on top of credentials
// an earlier Instance of the same name left behind, when the data source's
// passwords differ from them: the restored database would reject them.
func checkRetainedCredentials(c *controller.Context, target *corev1.Secret) error {
	err := c.Get(&pxcv1.PerconaXtraDBCluster{}, c.Name())
	if err == nil {
		return nil
	}
	if !apierrors.IsNotFound(err) {
		return fmt.Errorf("get PerconaXtraDBCluster: %w", err)
	}
	// Only the operator creates this Secret, so it tells a leftover apart from
	// a users Secret provisioned ahead of the Instance.
	internal := "internal-" + c.Name()
	if err := c.Get(&corev1.Secret{}, internal); err != nil {
		return client.IgnoreNotFound(err)
	}

	sourceName, err := dataSourceSecretName(c)
	if err != nil || sourceName == "" {
		return err
	}
	source := &corev1.Secret{}
	if err := c.Get(source, sourceName); err != nil {
		return client.IgnoreNotFound(err)
	}
	for user, password := range source.Data {
		if bytes.Equal(target.Data[user], password) {
			continue
		}
		message := fmt.Sprintf(
			"secrets %q and %q were retained from an earlier instance of this name and do not match the data source; "+
				"delete them and its volumes, or use another name", target.Name, internal)
		c.SetDataSourceStatus(controller.DataSourceStatus{
			Done:    true,
			State:   controller.DataSourceStateFailed,
			Reason:  corev1alpha1.ReasonDataSourceFailed,
			Message: message,
		})
		return &controller.DataSourceConfigError{
			Reason:  corev1alpha1.ReasonDataSourceFailed,
			Message: message,
		}
	}
	return nil
}

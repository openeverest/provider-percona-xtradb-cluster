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

	oecorev1 "github.com/openeverest/openeverest/api/v2/core/v1"
	"github.com/openeverest/openeverest/provider-runtime/v2/controller"
	pxcv1 "github.com/percona/percona-xtradb-cluster-operator/pkg/apis/pxc/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
)

// proxySQLVolumeSpec returns the VolumeSpec for ProxySQL's pods.
//
// A new cluster gets a PersistentVolumeClaim sized from
// spec.components.proxy.storage: 2Gi by default, on the engine's storage
// class unless the proxy sets its own. An existing cluster keeps the volume
// type its ProxySQL StatefulSet already has — a PersistentVolumeClaim grown
// (never shrunk) to the requested size, or an emptyDir left untouched —
// since a StatefulSet's volume claim templates are immutable once created.
// That emptyDir case covers both clusters created by an older version of
// this provider (which always used one) and v1 clusters this provider
// adopted whose PerconaXtraDBCluster the provider's field manager does not
// own spec.proxysql.volumeSpec on.
func proxySQLVolumeSpec(c *controller.Context, proxy oecorev1.ComponentSpec, engineStorage *oecorev1.Storage) (*pxcv1.VolumeSpec, error) {
	current := &pxcv1.PerconaXtraDBCluster{}
	err := c.Get(current, c.Name())
	if err != nil && !apierrors.IsNotFound(err) {
		return nil, fmt.Errorf("get current PerconaXtraDBCluster: %w", err)
	}

	var existing *pxcv1.VolumeSpec
	if err == nil && current.Spec.ProxySQL != nil {
		existing = current.Spec.ProxySQL.VolumeSpec
	}
	if existing != nil && existing.EmptyDir != nil {
		return &pxcv1.VolumeSpec{EmptyDir: &corev1.EmptyDirVolumeSource{}}, nil
	}

	var existingPVC *corev1.PersistentVolumeClaimSpec
	if existing != nil {
		existingPVC = existing.PersistentVolumeClaim
	}
	var engineStorageClass *string
	if engineStorage != nil {
		engineStorageClass = engineStorage.StorageClass
	}

	return &pxcv1.VolumeSpec{
		PersistentVolumeClaim: buildProxySQLPVC(proxy.Storage, existingPVC, engineStorageClass),
	}, nil
}

// buildProxySQLPVC computes the desired PersistentVolumeClaimSpec for
// ProxySQL from the Instance's requested storage, any existing claim (whose
// size and storage class can't shrink or change), and the engine's storage
// class as a fallback for an unset proxy storage class.
func buildProxySQLPVC(storage *oecorev1.Storage, existing *corev1.PersistentVolumeClaimSpec, engineStorageClass *string) *corev1.PersistentVolumeClaimSpec {
	pvc := &corev1.PersistentVolumeClaimSpec{}
	if existing != nil {
		pvc = existing.DeepCopy()
	}
	if pvc.Resources.Requests == nil {
		pvc.Resources.Requests = corev1.ResourceList{}
	}

	size := resource.MustParse(defaultProxySQLStorageSize)
	if storage != nil && !storage.Size.IsZero() {
		size = storage.Size
	}
	if existingSize, ok := pvc.Resources.Requests[corev1.ResourceStorage]; ok && existingSize.Cmp(size) > 0 {
		// Size can only grow.
		size = existingSize
	}
	pvc.Resources.Requests[corev1.ResourceStorage] = size

	// An existing claim template must keep even a nil or explicitly empty class.
	if existing == nil {
		switch {
		case storage != nil && storage.StorageClass != nil && *storage.StorageClass != "":
			pvc.StorageClassName = storage.StorageClass
		case engineStorageClass != nil && *engineStorageClass != "":
			pvc.StorageClassName = engineStorageClass
		}
	}

	return pvc
}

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
	"math"

	corev1alpha1 "github.com/openeverest/openeverest/v2/api/core/v1alpha1"
	"github.com/openeverest/openeverest/v2/provider-runtime/controller"
	pxcv1 "github.com/percona/percona-xtradb-cluster-operator/pkg/apis/pxc/v1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/util/validation/field"

	"github.com/openeverest/provider-percona-xtradb-cluster/internal/common"
)

// annotationRequestedStorage records, on the PerconaXtraDBCluster object, the
// PXC volume size the Instance asks for. The operator never changes the
// requested size itself, except to revert it when it rejects a resize: the
// StorageClass can't expand volumes, a quota is exceeded, or the size is
// below the provisioned one. A requested size that differs from this
// annotation is therefore a rejected resize.
const annotationRequestedStorage = "pxc.provider.openeverest.io/requested-storage"

// reasonStorageResizeRejected is the status word of an Instance whose engine
// storage size the operator could not apply.
const reasonStorageResizeRejected = "StorageResizeRejected"

// engineStorageRequest returns the volume size a PXC pod spec asks for.
func engineStorageRequest(pod *pxcv1.PodSpec) (resource.Quantity, bool) {
	if pod == nil || pod.VolumeSpec == nil || pod.VolumeSpec.PersistentVolumeClaim == nil {
		return resource.Quantity{}, false
	}
	size, ok := pod.VolumeSpec.PersistentVolumeClaim.Resources.Requests[corev1.ResourceStorage]
	return size, ok
}

// rejectedResize reports whether the operator reverted the requested size
// recorded on live: it then returns the size the Instance asked for and the
// size the operator kept.
func rejectedResize(live *pxcv1.PerconaXtraDBCluster) (asked, kept resource.Quantity, rejected bool) {
	if live == nil || live.Spec.PXC == nil {
		return resource.Quantity{}, resource.Quantity{}, false
	}
	recorded, ok := live.Annotations[annotationRequestedStorage]
	if !ok {
		return resource.Quantity{}, resource.Quantity{}, false
	}
	asked, err := resource.ParseQuantity(recorded)
	if err != nil {
		return resource.Quantity{}, resource.Quantity{}, false
	}
	kept, ok = engineStorageRequest(live.Spec.PXC.PodSpec)
	if !ok || kept.Cmp(asked) == 0 {
		return resource.Quantity{}, resource.Quantity{}, false
	}
	return asked, kept, true
}

// backOffRejectedResize records on desired the size it asks for, and backs
// off a resize the operator rejected: while the Instance still asks for the
// size the operator reverted, desired keeps the size the operator kept,
// instead of asking again on every pass and having the operator revert it
// again. A different size, including the kept one, is tried as usual.
func backOffRejectedResize(live, desired *pxcv1.PerconaXtraDBCluster) {
	want, ok := engineStorageRequest(desired.Spec.PXC.PodSpec)
	if !ok {
		return
	}
	if desired.Annotations == nil {
		desired.Annotations = map[string]string{}
	}
	desired.Annotations[annotationRequestedStorage] = want.String()

	asked, kept, rejected := rejectedResize(live)
	if rejected && asked.Cmp(want) == 0 {
		desired.Spec.PXC.VolumeSpec.PersistentVolumeClaim.Resources.Requests[corev1.ResourceStorage] = kept
	}
}

// storageResizeProblem reports a resize the provider backs off from, naming
// the size the user can set to clear it.
func storageResizeProblem(pxc *pxcv1.PerconaXtraDBCluster, status controller.Status) controller.Status {
	asked, kept, rejected := rejectedResize(pxc)
	if !rejected || pxc.PVCResizeInProgress() {
		return status
	}
	return status.WithTerminalProblem(reasonStorageResizeRejected, fmt.Sprintf(
		"The volumes of the PXC nodes could not be resized to %s and stay at %s: the StorageClass may not "+
			"allow volume expansion, a quota may be exceeded, or the size is below the provisioned one. "+
			"Set spec.components.engine.storage.size to %s to keep the current size, or to another size to try again.",
		asked.String(), kept.String(), kept.String()))
}

// validateEngineStorageShrink rejects an engine storage size below the size
// the PXC volumes are provisioned with: volumes can't shrink, and the
// operator would revert the change. It compares with the provisioned volumes,
// not with the Instance's previous size, which may be unset.
func validateEngineStorageShrink(c *controller.Context) (field.ErrorList, error) {
	live := &pxcv1.PerconaXtraDBCluster{}
	if err := c.Get(live, c.Name()); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("get PerconaXtraDBCluster %q: %w", c.Name(), err)
	}
	provisioned, ok, err := provisionedEngineStorage(c, live)
	if err != nil || !ok {
		return nil, err
	}

	engine := c.Instance().Spec.Components[common.ComponentEngine]
	if !hasEngineStorageSize(engine) {
		// A legacy Instance keeps its provisioned size; see
		// legacyEngineStorage.
		return nil, nil
	}
	want := engine.Storage.Size
	if rounded := roundUpGiB(want); rounded.Cmp(provisioned) >= 0 {
		return nil, nil
	}

	path := field.NewPath("spec", "components").Key(common.ComponentEngine).Child("storage", "size")
	return field.ErrorList{field.Invalid(path, want.String(), fmt.Sprintf(
		"must be at least %s, the size the PXC volumes are provisioned with: volumes can't shrink",
		provisioned.String()))}, nil
}

// provisionedEngineStorage returns the size of the PXC volumes: the size in
// the volume claim template of the PXC StatefulSet, which the operator
// updates only once every volume has grown.
func provisionedEngineStorage(c *controller.Context, pxc *pxcv1.PerconaXtraDBCluster) (resource.Quantity, bool, error) {
	sets, err := clusterStatefulSets(c, pxc)
	if err != nil {
		return resource.Quantity{}, false, err
	}
	size, ok := engineVolumeSize(pxc, sets)
	return size, ok, nil
}

// engineVolumeSize returns the size in the volume claim template of the PXC
// StatefulSet among sets, the cluster's StatefulSets.
func engineVolumeSize(pxc *pxcv1.PerconaXtraDBCluster, sets []appsv1.StatefulSet) (resource.Quantity, bool) {
	set := statefulSet(sets, pxc.Name+"-pxc")
	if set == nil {
		return resource.Quantity{}, false
	}
	return datadirSize(set)
}

// datadirSize returns the size in a StatefulSet's datadir volume claim
// template.
func datadirSize(set *appsv1.StatefulSet) (resource.Quantity, bool) {
	for _, vct := range set.Spec.VolumeClaimTemplates {
		if vct.Name == "datadir" {
			size, ok := vct.Spec.Resources.Requests[corev1.ResourceStorage]
			return size, ok
		}
	}
	return resource.Quantity{}, false
}

// roundUpGiB rounds a size up to a whole GiB, as the operator does before it
// compares sizes.
func roundUpGiB(q resource.Quantity) resource.Quantity {
	const gib = int64(1) << 30
	n := int64(math.Ceil(float64(q.Value()) / float64(gib)))
	return *resource.NewQuantity(n*gib, resource.BinarySI)
}

// hasEngineStorageSize reports whether the engine sets its storage size.
func hasEngineStorageSize(engine corev1alpha1.ComponentSpec) bool {
	return engine.Storage != nil && !engine.Storage.Size.IsZero()
}

// legacyEngineStorage returns the volume size for an Instance that sets no
// engine storage size, which only an Instance created before the size was
// required can do: the size its volumes already have, so that nothing is
// resized. That is the provisioned size when the cluster exists, else what
// the PerconaXtraDBCluster asks for, else the old fallback. Validate rejects
// such an Instance, but the runtime keeps applying a generation it synced
// before (openeverest/openeverest#4099) and reports the error as a
// SpecOutdated notice, so the Instance stays Ready until its owner writes
// the size.
//
// LEGACY: remove with legacyEngineStorageSize once Release.minUpgradableFrom
// passes the last release built before v2.0.0.
func legacyEngineStorage(c *controller.Context, live *pxcv1.PerconaXtraDBCluster) (resource.Quantity, error) {
	if live != nil {
		provisioned, ok, err := provisionedEngineStorage(c, live)
		if err != nil {
			return resource.Quantity{}, err
		}
		if ok {
			return provisioned, nil
		}
		if live.Spec.PXC != nil {
			if size, ok := engineStorageRequest(live.Spec.PXC.PodSpec); ok {
				return size, nil
			}
		}
	}
	return resource.MustParse(legacyEngineStorageSize), nil
}

// reasonStorageSizeRequired names what a legacy Instance without an engine
// storage size is missing, in the provider's log; see legacyEngineStorage.
const reasonStorageSizeRequired = "StorageSizeRequired"

// storageSizeRequiredMessage is Validate's error for an Instance without an
// engine storage size. On a legacy Instance the runtime reports it as the
// SpecOutdated notice, so it says what happens to one too.
func storageSizeRequiredMessage() string {
	return "set the size of the PXC volumes, for example 25Gi: there is no default, since it depends on your data. " +
		"The default preset (pxc-cluster) carries one. An Instance created before the size was required keeps " +
		"the size its volumes have, shown in status.components[engine].storage.size, but a change to it is " +
		"applied only once it sets the size"
}

// legacyStorageSizeMessage is what Sync logs for a legacy Instance: the size
// its volumes keep, to write into the Instance.
//
// LEGACY: remove with legacyEngineStorage.
func legacyStorageSizeMessage(size string) string {
	return fmt.Sprintf("%s: spec.components.engine.storage.size is unset. This Instance was created before the "+
		"size was required, so the PXC volumes keep %s and are never resized. Set "+
		"spec.components.engine.storage.size to %s.", reasonStorageSizeRequired, size, size)
}

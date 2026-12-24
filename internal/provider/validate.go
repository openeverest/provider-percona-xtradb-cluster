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
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	pxcv1 "github.com/percona/percona-xtradb-cluster-operator/pkg/apis/pxc/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"sigs.k8s.io/controller-runtime/pkg/client"

	oecorev1 "github.com/openeverest/openeverest/api/v2/core/v1"
	"github.com/openeverest/openeverest/provider-runtime/v2/controller"

	"github.com/openeverest/provider-percona-xtradb-cluster/definition/components"
	"github.com/openeverest/provider-percona-xtradb-cluster/internal/common"
)

// Validate checks the rules about the Instance alone. The runtime runs it once
// the Instance matches the topologies, components, versions and parameter
// schemas the Provider declares.
func (p *PXCProvider) Validate(in controller.ValidationInput) controller.ValidationResult {
	instance := in.Instance
	componentsPath := field.NewPath("spec", "components")

	var errs field.ErrorList
	var warnings []string
	enginePath := componentsPath.Key(common.ComponentEngine)
	if engine, ok := instance.Spec.Components[common.ComponentEngine]; !ok {
		errs = append(errs, field.Required(enginePath, ""))
	} else {
		if engine.Replicas != nil && *engine.Replicas < 1 {
			errs = append(errs, field.Invalid(enginePath.Child("replicas"), *engine.Replicas, "must be at least 1"))
		}
		errs = append(errs, validateEngineResources(engine.Resources, enginePath.Child("resources"))...)
		cfgErrs, cfgWarnings := p.validateEngineConfiguration(instance, engine, enginePath)
		errs = append(errs, cfgErrs...)
		warnings = append(warnings, cfgWarnings...)
		errs = append(errs, validateStorageReclaimPolicy(engine, enginePath)...)
		if !hasEngineStorageSize(engine) {
			errs = append(errs, field.Required(enginePath.Child("storage", "size"), storageSizeRequiredMessage()))
		}
	}

	proxyPath := componentsPath.Key(common.ComponentProxy)
	if proxy, ok := instance.Spec.Components[common.ComponentProxy]; !ok {
		errs = append(errs, field.Required(proxyPath, ""))
	} else {
		switch proxy.Type {
		// An unset type gets the provider's default, haproxy; see proxyTypeOf.
		case "", common.ProxyTypeHAProxy, common.ProxyTypeProxySQL:
		default:
			errs = append(errs, field.NotSupported(proxyPath.Child("type"), proxy.Type,
				[]string{common.ProxyTypeHAProxy, common.ProxyTypeProxySQL},
			))
		}
		if proxy.Replicas != nil && *proxy.Replicas < 1 {
			errs = append(errs, field.Invalid(proxyPath.Child("replicas"), *proxy.Replicas, "must be at least 1"))
		}
		errs = append(errs, validateRequestsWithinLimits(proxy.Resources, proxyPath.Child("resources"))...)
		if proxy.Type == common.ProxyTypeProxySQL {
			errs = append(errs, validateProxySQLResources(proxy, proxyPath.Child("resources"))...)
		}
		// proxy.Storage is accepted regardless of proxy type: the UI wizard's
		// topology has no way to hide the "ProxySQL disk" field only when
		// another field (proxy type) has a given value, so it always sends
		// proxy.storage, even with the default HAProxy type, which holds no
		// data. Sync ignores it for HAProxy; see proxySQLVolumeSpec.
	}

	errs = append(errs, validatePITR(instance.Spec.Backup)...)
	errs = append(errs, validateBackupScheduleNames(instance.Spec.Backup)...)

	tls, err := tlsParameters(instance)
	if err != nil {
		errs = append(errs, field.Invalid(
			field.NewPath("spec", "parameters", "tls"), field.OmitValueType{}, err.Error(),
		))
	} else {
		errs = append(errs, validateTLSParameters(tls, field.NewPath("spec", "parameters", "tls"))...)
	}

	return controller.ValidationResult{Errors: errs, Warnings: warnings}
}

var _ controller.ReferenceValidator = (*PXCProvider)(nil)

// ValidateReferences checks the rules that read other objects: the TLS
// certificate Secrets, the running PerconaXtraDBCluster, and each backup
// schedule's Parameters against the resolved BackupClass's parametersSchema
// (a class-dependent check Validate cannot make, since it gets no Context).
func (p *PXCProvider) ValidateReferences(c *controller.Context) (field.ErrorList, error) {
	tls, err := tlsParameters(c.Instance())
	if err != nil {
		return nil, err
	}

	var errs field.ErrorList
	tlsErrs, err := validateCertificateSecretsAndChange(c, tls, field.NewPath("spec", "parameters", "tls"))
	if err != nil {
		return nil, err
	}
	errs = append(errs, tlsErrs...)

	shrinkErrs, err := validateEngineStorageShrink(c)
	if err != nil {
		return nil, err
	}
	errs = append(errs, shrinkErrs...)

	scheduleErrs, err := validateBackupScheduleParameters(c)
	if err != nil {
		return nil, err
	}
	errs = append(errs, scheduleErrs...)

	return errs, nil
}

// proxySQLMinMemory is the least memory a ProxySQL pod may have when its
// memory is bounded at all: v1's 1G (decimal). It catches HAProxy's sizing,
// such as the default preset's 200Mi, carried over to ProxySQL.
var proxySQLMinMemory = resource.MustParse("1G")

// validateEngineResources checks the engine's resources when the Instance
// sets any: resources that set only requests or a CPU limit would leave the
// PXC nodes without a memory limit, most likely by mistake.
func validateEngineResources(resources *corev1.ResourceRequirements, path *field.Path) field.ErrorList {
	if resources == nil || len(resources.Limits)+len(resources.Requests) == 0 {
		// Unset and {} both mean no requests or limits.
		return nil
	}
	errs := validateRequestsWithinLimits(resources, path)
	if _, ok := resources.Limits[corev1.ResourceMemory]; !ok {
		errs = append(errs, field.Required(path.Child("limits").Key(string(corev1.ResourceMemory)),
			"set a memory limit for the PXC nodes: with resources set but no memory limit, the nodes run "+
				"with unbounded memory, which is rarely meant. Leave resources unset, or set {}, for no limits at all"))
	}
	return errs
}

// validateRequestsWithinLimits checks that no request exceeds the limit set
// for the same resource: Kubernetes would refuse the pods.
func validateRequestsWithinLimits(resources *corev1.ResourceRequirements, path *field.Path) field.ErrorList {
	if resources == nil {
		return nil
	}
	var errs field.ErrorList
	for _, name := range slices.Sorted(maps.Keys(resources.Requests)) {
		request := resources.Requests[name]
		if limit, ok := resources.Limits[name]; ok && request.Cmp(limit) > 0 {
			errs = append(errs, field.Invalid(path.Child("requests").Key(string(name)), request.String(),
				fmt.Sprintf("must not exceed the %s limit, %s", name, limit.String())))
		}
	}
	return errs
}

// validateProxySQLResources checks that a ProxySQL proxy whose memory is
// bounded has at least proxySQLMinMemory: its memory limit if it sets one,
// else its memory request. Without either, as with no resources or {},
// ProxySQL may use what it needs.
func validateProxySQLResources(proxy oecorev1.ComponentSpec, path *field.Path) field.ErrorList {
	resources := proxyResources(proxy)
	memPath := path.Child("limits").Key(string(corev1.ResourceMemory))
	memory, ok := resources.Limits[corev1.ResourceMemory]
	if !ok {
		memPath = path.Child("requests").Key(string(corev1.ResourceMemory))
		if memory, ok = resources.Requests[corev1.ResourceMemory]; !ok {
			return nil
		}
	}
	if memory.Cmp(proxySQLMinMemory) >= 0 {
		return nil
	}

	return field.ErrorList{field.Invalid(memPath, memory.String(), fmt.Sprintf(
		"ProxySQL needs at least %s of memory: raise it in components.proxy.resources. "+
			"HAProxy's sizing, such as the default preset's, is too small for ProxySQL",
		proxySQLMinMemory.String()))}
}

// validatePITR checks the PITR parameters of each storage, and that at most
// one storage enables PITR.
func validatePITR(backup *oecorev1.InstanceBackupSpec) field.ErrorList {
	if backup == nil || !backup.Enabled {
		return nil
	}

	path := field.NewPath("spec", "backup", "storages")
	var errs field.ErrorList
	var enabled []string
	for i, s := range backup.Storages {
		if s.PITR == nil || !s.PITR.Enabled {
			continue
		}
		enabled = append(enabled, s.StorageRef.Name)

		var raw []byte
		if s.PITR.Parameters != nil {
			raw = s.PITR.Parameters.Raw
		}
		if _, err := decodeAndValidatePITRConfig(s.StorageRef.Name, raw); err != nil {
			errs = append(errs, field.Invalid(path.Index(i).Child("pitr", "parameters"), field.OmitValueType{}, err.Error()))
		}
	}
	if len(enabled) > 1 {
		errs = append(errs, field.Invalid(path, field.OmitValueType{}, fmt.Sprintf(
			"PXC supports PITR on at most one storage, got %d: %s", len(enabled), strings.Join(enabled, ", "),
		)))
	}

	return errs
}

func validateStorageReclaimPolicy(engine oecorev1.ComponentSpec, path *field.Path) field.ErrorList {
	if engine.Parameters == nil {
		return nil
	}
	params := components.PXCParameters{}
	// Decoding errors are reported by validateEngineConfiguration.
	_ = json.Unmarshal(engine.Parameters.Raw, &params)
	supported := []string{common.StorageReclaimPolicyRetain, common.StorageReclaimPolicyDelete}
	policy := params.StorageReclaimPolicy
	if policy == "" || slices.ContainsFunc(supported, func(s string) bool { return strings.EqualFold(s, policy) }) {
		return nil
	}
	return field.ErrorList{field.NotSupported(path.Child("parameters", "storageReclaimPolicy"), policy, supported)}
}

// validateEngineConfiguration reports an explicit engine configuration whose
// innodb_buffer_pool_size does not fit the engine's own memory limit (or
// request, absent a limit). The provider's own default configuration always
// fits (see defaultConfigurationForEngine), so this only ever fires for a
// configuration the Instance carries explicitly — including one adopted
// unchanged from an Everest v1 Instance, which picked its preset from a
// different rule and pairs a 1.3Gi buffer pool with every memory limit
// below 8Gi. Nothing stops that cluster from running: InnoDB only grows into
// the buffer pool lazily. It is a later restore, whose prepare job allocates
// the buffer pool upfront under the same memory limit, that gets OOMKilled
// by it.
//
// So a buffer pool that does not fit is refused unless the cluster already
// runs it: when the PerconaXtraDBCluster object of the Instance's name
// already has a buffer pool at least as big under a memory limit no bigger,
// the Instance describes nothing worse than what runs, and refusing it would
// only keep the provider from adopting (or, for an Instance written before
// this check, from managing) a cluster that is up. That is admitted with a
// warning instead, which the runtime also records as a Warning Event on the
// Instance, and SyncRestore refuses to start a restore into that cluster
// (see restoreBufferPoolProblem). A new Instance, or a change that makes the
// buffer pool bigger or the memory limit smaller than what runs, is still
// refused, at admission and before Sync alike, so the provider never
// introduces such a configuration itself.
func (p *PXCProvider) validateEngineConfiguration(
	instance *oecorev1.Instance,
	engine oecorev1.ComponentSpec,
	path *field.Path,
) (field.ErrorList, []string) {
	cfgPath := path.Child("parameters", "configuration")
	cfg, err := engineConfigurationFromComponent(engine)
	if err != nil {
		return field.ErrorList{field.Invalid(cfgPath, field.OmitValueType{}, err.Error())}, nil
	}
	if cfg == "" {
		return nil, nil
	}

	size, mem, tooBig := validateBufferPoolSize(cfg, engine.Resources)
	if !tooBig {
		return nil, nil
	}
	doesNotFit := fmt.Sprintf("innodb_buffer_pool_size (%s) does not fit the memory limit (%s)", size.String(), mem.String())

	running, err := p.runningEngine(instance.Namespace, instance.Name)
	if err != nil {
		// Admitted rather than refused on a read that failed: the runtime
		// itself admits an Instance it cannot validate, the reconciler
		// checks again before Sync, and SyncRestore still refuses a restore
		// that would be OOMKilled.
		return nil, []string{fmt.Sprintf(
			"%s: %s; could not read the PerconaXtraDBCluster to tell whether it already runs with it: %v",
			cfgPath, doesNotFit, err,
		)}
	}
	if running != nil && alreadyRunsBufferPool(running, size, mem) {
		return nil, []string{fmt.Sprintf(
			"%s: %s. The PerconaXtraDBCluster already runs with it, so it is kept, but a restore's prepare job "+
				"allocates the buffer pool upfront and would be OOMKilled by it: restores into this cluster are refused "+
				"until innodb_buffer_pool_size is lowered or the memory limit raised",
			cfgPath, doesNotFit,
		)}
	}

	return field.ErrorList{field.Invalid(cfgPath, field.OmitValueType{}, doesNotFit+"; "+
		"a restore's prepare job allocates the buffer pool upfront and would be OOMKilled by this. "+
		"Lower innodb_buffer_pool_size or raise the memory limit",
	)}, nil
}

// runningClusterReadTimeout bounds runningEngine's read. Validate has no
// context of its own, and at admission the cache may still be syncing.
const runningClusterReadTimeout = 5 * time.Second

// runningEngine returns the engine spec of the PerconaXtraDBCluster object
// named like the Instance, or nil if there is none (or it is being deleted).
// Validate gets no Context, so it reads through the client SetClient
// injected; a provider built without one, as in unit tests, sees no cluster.
func (p *PXCProvider) runningEngine(namespace, name string) (*pxcv1.PodSpec, error) {
	if p.client == nil {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), runningClusterReadTimeout)
	defer cancel()

	pxc := &pxcv1.PerconaXtraDBCluster{}
	if err := p.client.Get(ctx, client.ObjectKey{Namespace: namespace, Name: name}, pxc); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("get PerconaXtraDBCluster %q: %w", name, err)
	}
	if !pxc.DeletionTimestamp.IsZero() || pxc.Spec.PXC == nil || pxc.Spec.PXC.PodSpec == nil {
		return nil, nil
	}
	return pxc.Spec.PXC.PodSpec, nil
}

// alreadyRunsBufferPool reports whether running, the engine of an existing
// PerconaXtraDBCluster, already runs a buffer pool of at least size under a
// memory limit (or request) of at most mem: whether a buffer pool of size
// under mem is no worse than what the cluster runs.
func alreadyRunsBufferPool(running *pxcv1.PodSpec, size, mem resource.Quantity) bool {
	runningSize, ok := bufferPoolSize(running.Configuration)
	if !ok {
		return false
	}
	runningMem := memoryLimitOrRequest(&running.Resources)
	if runningMem.IsZero() {
		return false
	}
	return size.Cmp(runningSize) <= 0 && mem.Cmp(runningMem) >= 0
}

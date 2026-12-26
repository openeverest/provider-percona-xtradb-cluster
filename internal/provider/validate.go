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
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/util/validation/field"

	corev1alpha1 "github.com/openeverest/openeverest/v2/api/core/v1alpha1"
	"github.com/openeverest/openeverest/v2/provider-runtime/controller"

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
		errs = append(errs, validateEngineConfiguration(engine, enginePath)...)
		errs = append(errs, validateStorageReclaimPolicy(engine, enginePath)...)
		if !hasEngineStorageSize(engine) {
			if legacyWithoutSize(in) {
				// The runtime records this warning as a Warning Event at
				// reconcile, and returns it to the client at admission.
				warnings = append(warnings, storageSizeRequiredMessage(fmt.Sprintf(
					"the size its volumes have (kubectl get perconaxtradbcluster %s -n %s -o "+
						"jsonpath='{.spec.pxc.volumeSpec.persistentVolumeClaim.resources.requests.storage}')",
					in.Instance.Name, in.Instance.Namespace)))
			} else {
				errs = append(errs, field.Required(enginePath.Child("storage", "size"),
					"set the size of the PXC volumes, for example 25Gi: there is no default, since it "+
						"depends on your data. The default preset (pxc-cluster) carries one"))
			}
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

// legacyWithoutSize reports whether an Instance without an engine storage
// size may keep going without one: an Instance created before the size was
// required (spec 015, E6). Rejecting it at reconcile would stop reconciling a
// running database, so instead Sync keeps its volumes at the size they have
// (legacyEngineStorage), and Validate warns with StorageSizeRequired, which
// the runtime records as a Warning Event. The Instance stays Ready.
//
// The runtime calls Validate with no old Instance both at create and at
// reconcile; only a stored Instance has a resourceVersion. At an update, the
// size may stay unset only if the stored Instance lacked it already: an
// update that removes it is rejected, so a legacy Instance only ever loses
// the exemption.
//
// LEGACY: remove with legacyEngineStorageSize once Release.minUpgradableFrom
// passes this provider's last release built before v2.0.0.
//
// TODO(pxc#117): after the core bump, drop this skip and rely on core's
// reconcile ratchet (openeverest/openeverest#4099), which keeps syncing a
// previously synced generation and reports the validation error as a
// non-blocking SpecOutdated notice.
func legacyWithoutSize(in controller.ValidationInput) bool {
	if in.Old == nil {
		return in.Instance.ResourceVersion != ""
	}
	return !hasEngineStorageSize(in.Old.Spec.Components[common.ComponentEngine])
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
func validateProxySQLResources(proxy corev1alpha1.ComponentSpec, path *field.Path) field.ErrorList {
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
func validatePITR(backup *corev1alpha1.InstanceBackupSpec) field.ErrorList {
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

// validateEngineConfiguration reports an explicit engine configuration whose
// innodb_buffer_pool_size does not fit the engine's own memory limit (or
// request, absent a limit). The provider's own default configuration always
// fits (see defaultConfigurationForEngine), so this only ever fires for a
// configuration the Instance carries explicitly — including one adopted
// unchanged from an Everest v1 Instance, which picked its preset from a
// different rule and can pair a 1.3Gi buffer pool with a 1Gi memory limit.
// Nothing stops that cluster from running: InnoDB only grows into the
// buffer pool lazily. It is a later restore, whose prepare job allocates the
// buffer pool upfront under the same memory limit, that gets OOMKilled by
// it.
func validateStorageReclaimPolicy(engine corev1alpha1.ComponentSpec, path *field.Path) field.ErrorList {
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

func validateEngineConfiguration(engine corev1alpha1.ComponentSpec, path *field.Path) field.ErrorList {
	cfg, err := engineConfigurationFromComponent(engine)
	if err != nil {
		return field.ErrorList{field.Invalid(
			path.Child("parameters", "configuration"), field.OmitValueType{}, err.Error(),
		)}
	}
	if cfg == "" {
		return nil
	}

	size, mem, tooBig := validateBufferPoolSize(cfg, engine.Resources)
	if !tooBig {
		return nil
	}
	return field.ErrorList{field.Invalid(
		path.Child("parameters", "configuration"), field.OmitValueType{}, fmt.Sprintf(
			"innodb_buffer_pool_size (%s) does not fit the memory limit (%s); "+
				"a restore's prepare job allocates the buffer pool upfront and would be OOMKilled by this. "+
				"Lower innodb_buffer_pool_size or raise the memory limit",
			size.String(), mem.String(),
		),
	)}
}

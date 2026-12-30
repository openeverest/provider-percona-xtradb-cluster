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
	corev1alpha1 "github.com/openeverest/openeverest/v2/api/core/v1alpha1"
	corev1 "k8s.io/api/core/v1"

	"github.com/openeverest/provider-percona-xtradb-cluster/internal/common"
)

// What Sync does with a field the Instance leaves unset (spec 015, round 8).
// The server never picks capacity for the user's workload: CPU, memory and
// the engine's storage size come from the Instance, which clients fill from
// the default preset (charts/.../values.yaml, presets). Only shape and
// documented constants are defaulted here. They are frozen from this
// provider's first release built for v2.0.0, and the replicas and proxy type
// are also the defaults: blocks and uiSchema defaultValues in
// definition/topologies/cluster/topology.yaml (TestDefaultSourcesAgree checks
// they agree).
//
// How each core-typed group reads when unset or {}:
//   - resources (engine, proxy): no requests or limits; {} is the same as
//     unset. A set group must include limits.memory on the engine, and no
//     request may exceed its limit;
//   - schedulingPolicy (engine, proxy): unset gets the provider's documented
//     placement, a preferred anti-affinity on kubernetes.io/hostname; {}
//     means no affinity and no spread constraints;
//   - storage: the engine requires storage.size. The proxy's is ProxySQL's
//     volume, defaultProxySQLStorageSize unless set; HAProxy ignores it.
const (
	defaultEngineReplicas int32 = 3
	// defaultProxyReplicas is v1's value for its default 3-node cluster (v1
	// set as many proxies as engine nodes; a default can't depend on
	// another field).
	defaultProxyReplicas int32 = 3

	defaultProxyType = common.ProxyTypeHAProxy

	// defaultProxySQLStorageSize is ProxySQL's volume when the Instance sets
	// no proxy storage size: a documented constant, the 2Gi the operator's
	// default custom resource and v1 use. It holds ProxySQL's configuration,
	// not the user's data.
	defaultProxySQLStorageSize = "2Gi"

	// legacyEngineStorageSize is the engine volume size of an Instance
	// created before storage.size was required, which it got from the old
	// fallback.
	//
	// LEGACY: only Instances created before this provider's first release
	// built for v2.0.0 lack a size. Remove this, with the legacy path in
	// legacyEngineStorage, once Release.minUpgradableFrom passes that
	// release.
	legacyEngineStorageSize = "6Gi"
)

// engineResources returns the Instance's resources for the engine component:
// none when it sets none.
func engineResources(engine corev1alpha1.ComponentSpec) corev1.ResourceRequirements {
	if engine.Resources != nil {
		return *engine.Resources
	}
	return corev1.ResourceRequirements{}
}

// proxyTypeOf returns the proxy type the Instance asks for, the provider's
// default when it does not say.
func proxyTypeOf(proxy corev1alpha1.ComponentSpec) string {
	if proxy.Type != "" {
		return proxy.Type
	}
	return defaultProxyType
}

// proxyResources returns the Instance's resources for the proxy component:
// none when it sets none.
func proxyResources(proxy corev1alpha1.ComponentSpec) corev1.ResourceRequirements {
	if proxy.Resources != nil {
		return *proxy.Resources
	}
	return corev1.ResourceRequirements{}
}

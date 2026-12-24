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
	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/openeverest/provider-percona-xtradb-cluster/internal/common"
)

// The values Sync uses for a field the Instance leaves unset (spec 015,
// §4.13). Each one is also the uiSchema defaultValue and the defaults: block
// in definition/topologies/cluster/topology.yaml (TestDefaultSourcesAgree
// checks that the three agree), and follows what a v1 user got from the
// wizard's pre-selected "small" size. Resources are limits only: Kubernetes
// sets a missing request to its limit.
//
// They are frozen from this provider's first release built for v2.0.0 until
// the release that declares them as Provider defaults: an Instance created
// before then holds none of them in its spec, so changing one here would
// resize every running database that relied on it.
//
// How {} reads for each core-typed group, which never changes between
// releases:
//   - resources (engine, proxy) and schedulingPolicy (engine, proxy) are
//     defaultable: unset gets the default, and {} means none (no limits, no
//     affinity or spread constraints), which the default never overrides;
//   - storage (engine, proxy) is defaulted per leaf: storage: {}, or a
//     storage that sets only a class, gets the default size.
const (
	defaultEngineReplicas int32 = 3
	// defaultProxyReplicas is v1's value for its default 3-node cluster (v1
	// set as many proxies as engine nodes; a default can't depend on
	// another field).
	defaultProxyReplicas int32 = 3

	defaultEngineCPU         = "1"
	defaultEngineMemory      = "3Gi"
	defaultEngineStorageSize = "25Gi"

	defaultProxyType = common.ProxyTypeHAProxy

	// The proxy has one resources default, HAProxy's, whatever its type:
	// a declared default can't depend on another field. ProxySQL needs more
	// memory, so Validate requires a ProxySQL proxy to have at least
	// proxySQLMinMemory.
	defaultProxyCPU    = "200m"
	defaultProxyMemory = "200Mi"

	// defaultProxySQLStorageSize is the ProxySQL PVC size when the Instance
	// sets none: the same 2Gi the operator's default custom resource and v1
	// use. HAProxy holds no data and ignores it.
	defaultProxySQLStorageSize = "2Gi"
)

// limits returns resources limited to cpu and memory, with no requests.
func limits(cpu, memory string) corev1.ResourceRequirements {
	return corev1.ResourceRequirements{Limits: corev1.ResourceList{
		corev1.ResourceCPU:    resource.MustParse(cpu),
		corev1.ResourceMemory: resource.MustParse(memory),
	}}
}

// defaultEngineResources are the CPU and memory of each PXC node when the
// Instance sets no engine resources.
func defaultEngineResources() corev1.ResourceRequirements {
	return limits(defaultEngineCPU, defaultEngineMemory)
}

// engineResources returns the Instance's resources for the engine component,
// or the provider's default when it sets none. resources is defaultable: an
// explicit {} is a value meaning "no requests or limits", which the default
// never overrides.
func engineResources(engine corev1alpha1.ComponentSpec) corev1.ResourceRequirements {
	if engine.Resources != nil {
		return *engine.Resources
	}
	return defaultEngineResources()
}

// defaultProxyResources are the CPU and memory limits of the proxy pods when
// the Instance sets none, so a proxy is never left unbounded. They are
// HAProxy's v1 values; Validate rejects a ProxySQL proxy left with them.
func defaultProxyResources() corev1.ResourceRequirements {
	return limits(defaultProxyCPU, defaultProxyMemory)
}

// proxyTypeOf returns the proxy type the Instance asks for, the provider's
// default when it does not say.
func proxyTypeOf(proxy corev1alpha1.ComponentSpec) string {
	if proxy.Type != "" {
		return proxy.Type
	}
	return defaultProxyType
}

// proxyResources returns the Instance's resources for the proxy component, or
// the provider's default when it sets none. Like the engine's, resources is
// defaultable: {} means "no requests or limits".
func proxyResources(proxy corev1alpha1.ComponentSpec) corev1.ResourceRequirements {
	if proxy.Resources != nil {
		return *proxy.Resources
	}
	return defaultProxyResources()
}

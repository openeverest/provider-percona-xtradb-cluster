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
// in definition/topologies/cluster/topology.yaml, and follows what a v1 user
// got from the wizard's pre-selected "small" size, with requests equal to
// limits.
//
// They are frozen from v2.0.0 GA until the release that declares them as
// Provider defaults: an Instance created before then holds none of them in its
// spec, so changing one here would resize every running database that relied
// on it.
const (
	defaultEngineReplicas int32 = 3
	// defaultProxyReplicas equals the engine replicas, as in v1.
	defaultProxyReplicas int32 = 3

	defaultEngineCPU         = "1"
	defaultEngineMemory      = "3Gi"
	defaultEngineStorageSize = "25Gi"

	defaultProxyType = common.ProxyTypeHAProxy

	defaultHAProxyCPU    = "200m"
	defaultHAProxyMemory = "200Mi"

	defaultProxySQLCPU    = "600m"
	defaultProxySQLMemory = "1Gi"
	// defaultProxySQLStorageSize is the ProxySQL PVC size when the Instance
	// sets none: the same 2Gi the operator's default custom resource and v1
	// use.
	defaultProxySQLStorageSize = "2Gi"
)

// equalRequestsAndLimits returns requests and limits both set to cpu and
// memory.
func equalRequestsAndLimits(cpu, memory string) corev1.ResourceRequirements {
	list := func() corev1.ResourceList {
		return corev1.ResourceList{
			corev1.ResourceCPU:    resource.MustParse(cpu),
			corev1.ResourceMemory: resource.MustParse(memory),
		}
	}
	return corev1.ResourceRequirements{Requests: list(), Limits: list()}
}

// defaultEngineResources are the CPU and memory of each PXC node when the
// Instance sets no engine resources.
func defaultEngineResources() corev1.ResourceRequirements {
	return equalRequestsAndLimits(defaultEngineCPU, defaultEngineMemory)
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

// defaultProxyResources are the CPU and memory requests and limits applied to
// HAProxy or ProxySQL pods when the Instance sets none, so a proxy is never
// left unbounded. Fixed per proxy type, rather than scaled to the engine size
// as the v1 operator did when the v1 UI sent none.
func defaultProxyResources(proxyType string) corev1.ResourceRequirements {
	if proxyType == common.ProxyTypeProxySQL {
		return equalRequestsAndLimits(defaultProxySQLCPU, defaultProxySQLMemory)
	}
	return equalRequestsAndLimits(defaultHAProxyCPU, defaultHAProxyMemory)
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
// the default for proxyType when it sets none. Like the engine's, resources
// is defaultable: {} means "no requests or limits".
func proxyResources(proxy corev1alpha1.ComponentSpec, proxyType string) corev1.ResourceRequirements {
	if proxy.Resources != nil {
		return *proxy.Resources
	}
	return defaultProxyResources(proxyType)
}

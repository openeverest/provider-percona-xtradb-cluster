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
	"os"
	"strings"
	"testing"

	corev1alpha1 "github.com/openeverest/openeverest/v2/api/core/v1alpha1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"sigs.k8s.io/yaml"

	"github.com/openeverest/provider-percona-xtradb-cluster/internal/common"
)

// topologyFile is read from the source: the generator drops the defaults:
// blocks from the generated Provider spec.
const topologyFile = "../../definition/topologies/cluster/topology.yaml"

type topologySource struct {
	Config struct {
		Components map[string]struct {
			Defaults corev1alpha1.ComponentSpec `json:"defaults"`
		} `json:"components"`
	} `json:"config"`
	UI map[string]any `json:"ui"`
}

func loadTopologySource(t *testing.T) topologySource {
	t.Helper()
	raw, err := os.ReadFile(topologyFile)
	require.NoError(t, err)
	var src topologySource
	require.NoError(t, yaml.Unmarshal(raw, &src))
	return src
}

// goDefaults returns, by Instance path, the value Sync uses when the path is
// unset.
func goDefaults() map[string]string {
	engine := defaultEngineResources()
	proxy := defaultProxyResources()
	return map[string]string{
		"spec.components.engine.replicas":               fmt.Sprint(defaultEngineReplicas),
		"spec.components.engine.resources.limits.cpu":    engine.Limits.Cpu().String(),
		"spec.components.engine.resources.limits.memory": engine.Limits.Memory().String(),
		"spec.components.engine.storage.size":            defaultEngineStorageSize,
		"spec.components.proxy.type":                     defaultProxyType,
		"spec.components.proxy.replicas":                 fmt.Sprint(defaultProxyReplicas),
		"spec.components.proxy.resources.limits.cpu":     proxy.Limits.Cpu().String(),
		"spec.components.proxy.resources.limits.memory":  proxy.Limits.Memory().String(),
		"spec.components.proxy.storage.size":             defaultProxySQLStorageSize,
		// Unset deletes the volumes with the Instance; see deletesVolumes.
		"spec.components.engine.parameters.storageReclaimPolicy": common.StorageReclaimPolicyDelete,
	}
}

// uiDefaults collects every uiSchema field with a path and a defaultValue,
// with the value written as the API receives it (quantity fields append their
// unit).
func uiDefaults(t *testing.T, node any, out map[string]string) {
	t.Helper()
	switch n := node.(type) {
	case map[string]any:
		if path, ok := n["path"].(string); ok {
			if params, ok := n["fieldParams"].(map[string]any); ok {
				if value, ok := params["defaultValue"]; ok {
					written := fmt.Sprint(value)
					if unit, ok := params["unit"].(string); ok && n["uiType"] == "quantity" {
						written += unit
					}
					out[path] = written
				}
			}
		}
		for _, child := range n {
			uiDefaults(t, child, out)
		}
	case []any:
		for _, child := range n {
			uiDefaults(t, child, out)
		}
	}
}

// sameValue compares two values as quantities when both parse as one, and as
// strings otherwise.
func sameValue(a, b string) bool {
	qa, errA := resource.ParseQuantity(a)
	qb, errB := resource.ParseQuantity(b)
	if errA == nil && errB == nil {
		return qa.Cmp(qb) == 0
	}
	return a == b
}

// TestDefaultSourcesAgree checks that the three places a default is written
// carry one value per field (spec 015, §4.13): the Go fallback, the uiSchema
// defaultValue and the topology's defaults: block.
func TestDefaultSourcesAgree(t *testing.T) {
	t.Parallel()
	src := loadTopologySource(t)
	want := goDefaults()

	t.Run("uiSchema defaultValues", func(t *testing.T) {
		t.Parallel()
		got := map[string]string{}
		uiDefaults(t, src.UI, got)
		for path, value := range want {
			ui, ok := got[path]
			if assert.True(t, ok, "%s has no uiSchema defaultValue", path) {
				assert.True(t, sameValue(value, ui), "%s: Go %s, uiSchema %s", path, value, ui)
			}
		}
		for path := range got {
			assert.NotContains(t, path, ".resources.requests.", "defaults are limits only: %s", path)
			if strings.HasPrefix(path, "spec.components.") && !strings.HasSuffix(path, ".serviceType") {
				_, ok := want[path]
				assert.True(t, ok, "%s has a uiSchema defaultValue but no Go fallback", path)
			}
		}
	})

	t.Run("defaults blocks", func(t *testing.T) {
		t.Parallel()
		for _, name := range []string{common.ComponentEngine, common.ComponentProxy} {
			defaults := src.Config.Components[name].Defaults
			prefix := "spec.components." + name + "."

			if typ, ok := want[prefix+"type"]; ok {
				assert.Equal(t, typ, defaults.Type, "%s type", name)
			}
			if assert.NotNil(t, defaults.Replicas, "%s replicas", name) {
				assert.Equal(t, want[prefix+"replicas"], fmt.Sprint(*defaults.Replicas), "%s replicas", name)
			}
			if assert.NotNil(t, defaults.Resources, "%s resources", name) {
				assert.Empty(t, defaults.Resources.Requests, "%s: defaults are limits only", name)
				assert.Len(t, defaults.Resources.Limits, 2, "%s limits", name)
				for res, path := range map[corev1.ResourceName]string{
					corev1.ResourceCPU:    prefix + "resources.limits.cpu",
					corev1.ResourceMemory: prefix + "resources.limits.memory",
				} {
					limit := defaults.Resources.Limits[res]
					assert.True(t, sameValue(want[path], limit.String()), "%s: Go %s, defaults: %s", path, want[path], limit.String())
				}
			}
			if assert.NotNil(t, defaults.Storage, "%s storage", name) {
				assert.True(t, sameValue(want[prefix+"storage.size"], defaults.Storage.Size.String()),
					"%s storage.size: Go %s, defaults: %s", name, want[prefix+"storage.size"], defaults.Storage.Size.String())
				assert.Nil(t, defaults.Storage.StorageClass, "%s: storageClass is never defaulted", name)
			}
			assert.Nil(t, defaults.SchedulingPolicy, "%s: the default schedulingPolicy is not declared yet", name)
		}
	})
}

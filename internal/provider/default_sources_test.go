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
	"maps"
	"os"
	"strings"
	"testing"

	corev1alpha1 "github.com/openeverest/openeverest/api/v2/core/v1alpha1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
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

// chartValues is the provider chart's values file, which ships the presets.
const chartValues = "../../charts/provider-percona-xtradb-cluster/values.yaml"

type chartPreset struct {
	Name    string                                 `json:"name"`
	Enabled bool                                   `json:"enabled"`
	Default bool                                   `json:"default"`
	Spec    corev1alpha1.ClusterInstancePresetSpec `json:"spec"`
}

// defaultPreset returns the enabled preset the chart's values mark default
// for the cluster topology, checking that there is exactly one.
func defaultPreset(t *testing.T) corev1alpha1.ClusterInstancePresetSpec {
	t.Helper()
	raw, err := os.ReadFile(chartValues)
	require.NoError(t, err)
	var values struct {
		Presets []chartPreset `json:"presets"`
	}
	require.NoError(t, yaml.Unmarshal(raw, &values))

	var found []corev1alpha1.ClusterInstancePresetSpec
	for _, p := range values.Presets {
		if !p.Enabled || !p.Default {
			continue
		}
		require.NotNil(t, p.Spec.Topology, "default preset %s names its topology", p.Name)
		require.NotEmpty(t, p.Spec.Topology.Type, "default preset %s names its topology", p.Name)
		if p.Spec.Topology.Type == "cluster" {
			found = append(found, p.Spec)
		}
	}
	require.Len(t, found, 1, "exactly one default preset for the cluster topology")
	return found[0]
}

// shapeDefaults returns, by Instance path, the value Sync uses when the path
// is unset: shape, documented constants and documented absences only, never
// capacity.
func shapeDefaults() map[string]string {
	return map[string]string{
		"spec.components.engine.replicas":    fmt.Sprint(defaultEngineReplicas),
		"spec.components.proxy.type":         defaultProxyType,
		"spec.components.proxy.replicas":     fmt.Sprint(defaultProxyReplicas),
		"spec.components.proxy.storage.size": defaultProxySQLStorageSize,
		// Unset deletes the volumes with the Instance; see deletesVolumes.
		"spec.components.engine.parameters.storageReclaimPolicy": common.StorageReclaimPolicyDelete,
	}
}

// presetValues returns, by Instance path, the capacity and shape the default
// preset writes into a new Instance.
func presetValues(t *testing.T, preset corev1alpha1.ClusterInstancePresetSpec) map[string]string {
	t.Helper()
	engine := preset.Components[common.ComponentEngine]
	proxy := preset.Components[common.ComponentProxy]
	require.NotNil(t, engine.Resources)
	require.NotNil(t, engine.Storage)
	require.NotNil(t, proxy.Resources)
	require.NotNil(t, engine.Replicas)
	require.NotNil(t, proxy.Replicas)
	assert.Empty(t, engine.Resources.Requests, "the preset sets limits only")
	assert.Empty(t, proxy.Resources.Requests, "the preset sets limits only")
	return map[string]string{
		"spec.components.engine.replicas":                fmt.Sprint(*engine.Replicas),
		"spec.components.engine.resources.limits.cpu":    engine.Resources.Limits.Cpu().String(),
		"spec.components.engine.resources.limits.memory": engine.Resources.Limits.Memory().String(),
		"spec.components.engine.storage.size":            engine.Storage.Size.String(),
		"spec.components.proxy.type":                     proxy.Type,
		"spec.components.proxy.replicas":                 fmt.Sprint(*proxy.Replicas),
		"spec.components.proxy.resources.limits.cpu":     proxy.Resources.Limits.Cpu().String(),
		"spec.components.proxy.resources.limits.memory":  proxy.Resources.Limits.Memory().String(),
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

// uiRequired collects every uiSchema field with a path that the form marks
// required, in any mode.
func uiRequired(t *testing.T, node any, out map[string]bool) {
	t.Helper()
	switch n := node.(type) {
	case map[string]any:
		if path, ok := n["path"].(string); ok {
			if validation, ok := n["validation"].(map[string]any); ok {
				rules := []any{validation}
				if modes, ok := validation["modes"].(map[string]any); ok {
					for _, mode := range modes {
						rules = append(rules, mode)
					}
				}
				for _, rule := range rules {
					if r, ok := rule.(map[string]any); ok && r["required"] == true {
						out[path] = true
					}
				}
			}
		}
		for _, child := range n {
			uiRequired(t, child, out)
		}
	case []any:
		for _, child := range n {
			uiRequired(t, child, out)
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

// TestDefaultSourcesAgree checks that a value written in several places
// agrees (spec 015, round 8): the Go shape defaults with the defaults: blocks
// and uiSchema, and the uiSchema capacity pre-fills with the default preset.
// The form must also not require the resources or the storage class, whose
// absence is documented.
func TestDefaultSourcesAgree(t *testing.T) {
	t.Parallel()
	src := loadTopologySource(t)
	shape := shapeDefaults()
	preset := presetValues(t, defaultPreset(t))

	t.Run("preset shape matches the Go shape defaults", func(t *testing.T) {
		t.Parallel()
		for _, path := range []string{"spec.components.engine.replicas", "spec.components.proxy.type", "spec.components.proxy.replicas"} {
			assert.Equal(t, shape[path], preset[path], path)
		}
	})

	t.Run("uiSchema defaultValues", func(t *testing.T) {
		t.Parallel()
		got := map[string]string{}
		uiDefaults(t, src.UI, got)
		want := map[string]string{}
		maps.Copy(want, preset)
		maps.Copy(want, shape)
		for path, value := range want {
			ui, ok := got[path]
			if assert.True(t, ok, "%s has no uiSchema defaultValue", path) {
				assert.True(t, sameValue(value, ui), "%s: want %s, uiSchema %s", path, value, ui)
			}
		}
		for path := range got {
			assert.NotContains(t, path, ".resources.requests.", "pre-fills are limits only: %s", path)
			if strings.HasPrefix(path, "spec.components.") && !strings.HasSuffix(path, ".service.type") {
				_, ok := want[path]
				assert.True(t, ok, "%s has a uiSchema defaultValue but neither a Go default nor a preset value", path)
			}
		}
	})

	t.Run("uiSchema requires no field that may be absent", func(t *testing.T) {
		t.Parallel()
		// Absent resources ask for no limits, and an absent storage class
		// is the cluster's default. A required field would also keep the
		// form from editing an Instance without them.
		required := map[string]bool{}
		uiRequired(t, src.UI, required)
		require.NotEmpty(t, required)
		for path := range required {
			assert.False(t, strings.Contains(path, ".resources.") || strings.HasSuffix(path, ".storage.storageClass"),
				"%s may be absent, so the form must not require it", path)
		}
	})

	t.Run("defaults blocks carry shape only", func(t *testing.T) {
		t.Parallel()
		for _, name := range []string{common.ComponentEngine, common.ComponentProxy} {
			defaults := src.Config.Components[name].Defaults
			prefix := "spec.components." + name + "."

			if typ, ok := shape[prefix+"type"]; ok {
				assert.Equal(t, typ, defaults.Type, "%s type", name)
			}
			if assert.NotNil(t, defaults.Replicas, "%s replicas", name) {
				assert.Equal(t, shape[prefix+"replicas"], fmt.Sprint(*defaults.Replicas), "%s replicas", name)
			}
			assert.Nil(t, defaults.Resources, "%s: capacity is never defaulted", name)
			assert.Nil(t, defaults.Storage, "%s: capacity is never defaulted", name)
			assert.Nil(t, defaults.SchedulingPolicy, "%s: the placement is not declared yet", name)
		}
	})
}

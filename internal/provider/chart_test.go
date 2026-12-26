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
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	corev1alpha1 "github.com/openeverest/openeverest/v2/api/core/v1alpha1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"sigs.k8s.io/yaml"
)

const chartDir = "../../charts/provider-percona-xtradb-cluster"

// renderChart runs helm template on the chart for one of its templates,
// with the presets given, or the chart's own when presets is nil. It returns
// the YAML documents rendered, or helm's error output.
func renderChart(t *testing.T, template string, presets []map[string]any) ([]string, string, error) {
	t.Helper()
	helm, err := exec.LookPath("helm")
	if err != nil {
		t.Skip("helm is not installed")
	}
	args := []string{"template", "pxc", chartDir, "--show-only", "templates/" + template}
	if presets != nil {
		raw, err := yaml.Marshal(map[string]any{"presets": presets})
		require.NoError(t, err)
		values := filepath.Join(t.TempDir(), "values.yaml")
		require.NoError(t, os.WriteFile(values, raw, 0o600))
		args = append(args, "--values", values)
	}
	var stdout, stderr bytes.Buffer
	cmd := exec.Command(helm, args...)
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return nil, stderr.String(), err
	}
	var docs []string
	for doc := range strings.SplitSeq(stdout.String(), "\n---") {
		if strings.TrimSpace(doc) != "" {
			docs = append(docs, doc)
		}
	}
	return docs, stderr.String(), nil
}

// renderedProvider renders the Provider with the presets given and returns
// its spec. It is read as plain YAML: the core API this provider builds
// against has no Topology.DefaultPreset yet (openeverest/openeverest#4094).
func renderedProvider(t *testing.T, presets []map[string]any) map[string]any {
	t.Helper()
	docs, stderr, err := renderChart(t, "provider.yaml", presets)
	require.NoError(t, err, stderr)
	require.Len(t, docs, 1)
	var provider struct {
		Kind string         `json:"kind"`
		Spec map[string]any `json:"spec"`
	}
	require.NoError(t, yaml.Unmarshal([]byte(docs[0]), &provider))
	require.Equal(t, "Provider", provider.Kind)
	return provider.Spec
}

// topology returns the named topology of a Provider spec.
func topology(t *testing.T, spec map[string]any, name string) map[string]any {
	t.Helper()
	topologies, ok := spec["topologies"].(map[string]any)
	require.True(t, ok, "the Provider has topologies")
	topology, ok := topologies[name].(map[string]any)
	require.True(t, ok, "the Provider has topology %s", name)
	return topology
}

// preset is a chart preset of the cluster topology, or of none when
// topology is empty.
func preset(name, topology string, isDefault bool) map[string]any {
	spec := map[string]any{"providerRef": map[string]any{"name": "percona-xtradb-cluster"}}
	if topology != "" {
		spec["topology"] = map[string]any{"type": topology}
	}
	return map[string]any{"name": name, "enabled": true, "default": isDefault, "spec": spec}
}

// TestChartDefaultPreset checks that the rendered Provider names, for each
// topology, the ClusterInstancePreset the chart renders for the preset
// marked default: true, and that moving the mark moves the name.
func TestChartDefaultPreset(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		presets []map[string]any
		want    string
	}{
		{name: "the chart's values", want: "pxc-cluster"},
		{
			name: "the default moved to another preset",
			presets: []map[string]any{
				preset("cluster", "cluster", false),
				preset("large", "cluster", true),
			},
			want: "pxc-large",
		},
		{
			name: "a disabled default preset",
			presets: []map[string]any{
				preset("cluster", "cluster", false),
				func() map[string]any { p := preset("large", "cluster", true); p["enabled"] = false; return p }(),
			},
		},
		{name: "no default preset", presets: []map[string]any{preset("cluster", "cluster", false)}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cluster := topology(t, renderedProvider(t, tt.presets), "cluster")
			if tt.want == "" {
				assert.NotContains(t, cluster, "defaultPreset")
				return
			}
			assert.Equal(t, tt.want, cluster["defaultPreset"])

			docs, stderr, err := renderChart(t, "clusterinstancepresets.yaml", tt.presets)
			require.NoError(t, err, stderr)
			var names []string
			for _, doc := range docs {
				var p corev1alpha1.ClusterInstancePreset
				require.NoError(t, yaml.Unmarshal([]byte(doc), &p))
				names = append(names, p.Name)
			}
			assert.Contains(t, names, tt.want, "the Provider names a preset the chart renders")
		})
	}
}

// TestChartProviderSpec checks that the rendered Provider's spec is the
// generated one, with only the default preset added.
func TestChartProviderSpec(t *testing.T) {
	t.Parallel()

	raw, err := os.ReadFile(providerSpecPath)
	require.NoError(t, err)
	var generated struct {
		Spec map[string]any `json:"spec"`
	}
	require.NoError(t, yaml.Unmarshal(raw, &generated))
	topology(t, generated.Spec, "cluster")["defaultPreset"] = "pxc-cluster"

	assert.Equal(t, generated.Spec, renderedProvider(t, nil))
}

// TestChartDefaultPresetRules checks that the chart refuses default presets
// clients could not pick by provider and topology.
func TestChartDefaultPresetRules(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		presets []map[string]any
		want    string
	}{
		{
			name:    "two defaults for one topology",
			presets: []map[string]any{preset("cluster", "cluster", true), preset("large", "cluster", true)},
			want:    `presets cluster and large are both the default for topology "cluster"`,
		},
		{
			name:    "a default without a topology",
			presets: []map[string]any{preset("cluster", "", true)},
			want:    "preset cluster is a default preset but sets no spec.topology.type",
		},
		{
			name:    "a default for a topology the provider does not have",
			presets: []map[string]any{preset("sharded", "sharded", true)},
			want:    `the default preset pxc-sharded is for topology "sharded", which the provider does not have (it has: cluster)`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, stderr, err := renderChart(t, "provider.yaml", tt.presets)
			require.Error(t, err)
			assert.Contains(t, stderr, tt.want)
		})
	}
}

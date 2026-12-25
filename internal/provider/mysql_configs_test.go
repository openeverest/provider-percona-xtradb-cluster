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
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
)

func TestDefaultConfigurationForEngine(t *testing.T) {
	t.Parallel()

	mem := func(q string) *corev1.ResourceRequirements {
		return &corev1.ResourceRequirements{
			Limits: corev1.ResourceList{
				corev1.ResourceMemory: resource.MustParse(q),
			},
		}
	}

	assert.Equal(t, withSingleNodeSuspectTimeout(pxcConfigSizeTiny), defaultConfigurationForEngine(1, mem("512Mi")))
	assert.Equal(t, withSingleNodeSuspectTimeout(pxcConfigSizeTiny), defaultConfigurationForEngine(1, mem("1Gi")))
	assert.Equal(t, withSingleNodeSuspectTimeout(pxcConfigSizeSmall), defaultConfigurationForEngine(1, mem("2Gi")))
	assert.Equal(t, pxcConfigSizeSmall, defaultConfigurationForEngine(3, mem("4G")))
	assert.Equal(t, pxcConfigSizeMedium, defaultConfigurationForEngine(3, mem("8Gi")))
	assert.Equal(t, pxcConfigSizeLarge, defaultConfigurationForEngine(5, mem("32Gi")))
	assert.Equal(t, withSingleNodeSuspectTimeout(pxcConfigSizeTiny), defaultConfigurationForEngine(1, nil))
}

func TestWithSingleNodeSuspectTimeout(t *testing.T) {
	t.Parallel()

	for _, cfg := range []string{pxcConfigSizeSmall, pxcConfigSizeMedium, pxcConfigSizeLarge, pxcConfigSizeTiny} {
		out := withSingleNodeSuspectTimeout(cfg)
		assert.Contains(t, out, "evs.suspect_timeout=PT5S")
		assert.NotContains(t, out, "evs.suspect_timeout=PT45S")
		assert.NotContains(t, out, "evs.suspect_timeout=PT60S")
		// Applying it twice must not duplicate the option.
		assert.Equal(t, 1, strings.Count(out, "evs.suspect_timeout="))
		out2 := withSingleNodeSuspectTimeout(out)
		assert.Equal(t, out, out2)
	}

	t.Run("v1-style explicit configuration carrying its own PT45S", func(t *testing.T) {
		t.Parallel()
		// What an Instance adopted from an Everest v1 Instance carries as
		// its explicit engine configuration: v1's own preset, picked by a
		// different rule than this provider's, but still an ini-style
		// my.cnf with a wsrep-provider-options line.
		v1Cfg := "[mysqld]\nmax_connections = 100\n" +
			"wsrep-provider-options = gcache.size=128M;evs.suspect_timeout=PT45S;pc.recovery=true;\n"
		out := withSingleNodeSuspectTimeout(v1Cfg)
		assert.Contains(t, out, "evs.suspect_timeout=PT5S")
		assert.NotContains(t, out, "evs.suspect_timeout=PT45S")
		assert.Contains(t, out, "gcache.size=128M")
	})

	t.Run("no wsrep-provider-options line at all", func(t *testing.T) {
		t.Parallel()
		out := withSingleNodeSuspectTimeout("[mysqld]\nmax_connections = 100\n")
		assert.Contains(t, out, "wsrep-provider-options = evs.suspect_timeout=PT5S;")
		assert.Contains(t, out, "max_connections = 100")
	})
}

func TestBufferPoolSize(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		cfg  string
		want string
		ok   bool
	}{
		{name: "plain bytes", cfg: "[mysqld]\ninnodb_buffer_pool_size = 1398838681\n", want: "1398838681", ok: true},
		{name: "K suffix", cfg: "innodb_buffer_pool_size = 512K", want: "512Ki", ok: true},
		{name: "M suffix", cfg: "innodb_buffer_pool_size = 128M", want: "128Mi", ok: true},
		{name: "G suffix", cfg: "innodb_buffer_pool_size = 2G", want: "2Gi", ok: true},
		{name: "lowercase suffix", cfg: "innodb_buffer_pool_size = 128m", want: "128Mi", ok: true},
		{name: "B appended to the suffix", cfg: "innodb_buffer_pool_size = 128MB", want: "128Mi", ok: true},
		{name: "absent", cfg: "[mysqld]\nmax_connections = 100\n", ok: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, ok := bufferPoolSize(tt.cfg)
			require.Equal(t, tt.ok, ok)
			if ok {
				want := resource.MustParse(tt.want)
				assert.Equal(t, want.Value(), got.Value())
			}
		})
	}
}

func TestValidateBufferPoolSize(t *testing.T) {
	t.Parallel()

	mem := func(q string) *corev1.ResourceRequirements {
		return &corev1.ResourceRequirements{
			Limits: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse(q)},
		}
	}

	t.Run("bigger than the memory limit", func(t *testing.T) {
		t.Parallel()
		size, limit, tooBig := validateBufferPoolSize("innodb_buffer_pool_size = 1398838681", mem("1Gi"))
		require.True(t, tooBig)
		assert.Equal(t, int64(1398838681), size.Value())
		oneGi := resource.MustParse("1Gi")
		assert.Equal(t, oneGi.Value(), limit.Value())
	})

	t.Run("fits the memory limit", func(t *testing.T) {
		t.Parallel()
		_, _, tooBig := validateBufferPoolSize("innodb_buffer_pool_size = 1398838681", mem("2Gi"))
		assert.False(t, tooBig)
	})

	t.Run("no innodb_buffer_pool_size configured", func(t *testing.T) {
		t.Parallel()
		_, _, tooBig := validateBufferPoolSize("[mysqld]\nmax_connections = 100", mem("1Mi"))
		assert.False(t, tooBig)
	})

	t.Run("no memory limit or request set", func(t *testing.T) {
		t.Parallel()
		_, _, tooBig := validateBufferPoolSize("innodb_buffer_pool_size = 1398838681", nil)
		assert.False(t, tooBig)
	})

	t.Run("every shipped preset fits its own dimension", func(t *testing.T) {
		t.Parallel()
		for _, tt := range []struct {
			cfg string
			mem string
		}{
			{pxcConfigSizeTiny, "1Gi"},
			{pxcConfigSizeSmall, "2Gi"},
			{pxcConfigSizeMedium, "8Gi"},
			{pxcConfigSizeLarge, "32Gi"},
		} {
			_, _, tooBig := validateBufferPoolSize(tt.cfg, mem(tt.mem))
			assert.False(t, tooBig, "cfg should fit %s", tt.mem)
		}
	})
}



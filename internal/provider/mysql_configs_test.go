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
	"time"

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

// galeraOption returns the value of the wsrep provider option key in cfg.
func galeraOption(t *testing.T, cfg, key string) (string, bool) {
	t.Helper()
	m := wsrepOptionPattern(key).FindAllStringSubmatch(cfg, -1)
	if len(m) == 0 {
		return "", false
	}
	require.Len(t, m, 1, "%s is set more than once", key)
	return m[0][2], true
}

// TestSingleNodeConfigurationsStartGalera checks every single-node
// configuration against the ranges Galera enforces at startup
// (gcomm/src/evs_proto.cpp): evs.inactive_check_period at most half of
// evs.suspect_timeout, evs.keepalive_period at most a third.
func TestSingleNodeConfigurationsStartGalera(t *testing.T) {
	t.Parallel()

	v1Cfg := "[mysqld]\nwsrep-provider-options = evs.suspect_timeout=PT45S;evs.join_retrans_period=PT3S;" +
		"evs.inactive_check_period=PT3S;evs.stats_report_period=PT1M;\n"
	for name, cfg := range map[string]string{
		"tiny": pxcConfigSizeTiny, "small": pxcConfigSizeSmall, "medium": pxcConfigSizeMedium,
		"large": pxcConfigSizeLarge, "v1": v1Cfg,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			out := withSingleNodeSuspectTimeout(cfg)
			suspect, ok := galeraOption(t, out, "evs.suspect_timeout")
			require.True(t, ok)
			suspectD, ok := parseGaleraPeriod(suspect)
			require.True(t, ok)
			if v, set := galeraOption(t, out, "evs.inactive_check_period"); set {
				d, ok := parseGaleraPeriod(v)
				require.True(t, ok)
				assert.LessOrEqual(t, d, suspectD/2, "evs.inactive_check_period=%s", v)
			}
			if v, set := galeraOption(t, out, "evs.keepalive_period"); set {
				d, ok := parseGaleraPeriod(v)
				require.True(t, ok)
				assert.LessOrEqual(t, d, suspectD/3, "evs.keepalive_period=%s", v)
			}
		})
	}
}

func TestWithSingleNodeSuspectTimeoutBoundsPeriods(t *testing.T) {
	t.Parallel()

	line := func(opts string) string {
		return "[mysqld]\nmax_connections = 100\nwsrep-provider-options = " + opts + "\n[sst]\nxbstream-opts=--decompress\n"
	}
	tests := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "Small preset's PT3S check period is lowered",
			in:   line("evs.suspect_timeout=PT45S;evs.inactive_check_period=PT3S;pc.recovery=true;"),
			want: line("evs.suspect_timeout=PT5S;evs.inactive_check_period=PT1S;pc.recovery=true;"),
		},
		{
			name: "a check period within range is kept",
			in:   line("evs.inactive_check_period=PT2S;evs.suspect_timeout=PT45S;"),
			want: line("evs.inactive_check_period=PT2S;evs.suspect_timeout=PT5S;"),
		},
		{
			name: "half the timeout exactly is within range",
			in:   line("evs.inactive_check_period=PT2.5S;evs.suspect_timeout=PT45S;"),
			want: line("evs.inactive_check_period=PT2.5S;evs.suspect_timeout=PT5S;"),
		},
		{
			name: "a check period in minutes is lowered",
			in:   line("evs.suspect_timeout=PT45S;evs.inactive_check_period=PT1M;"),
			want: line("evs.suspect_timeout=PT5S;evs.inactive_check_period=PT1S;"),
		},
		{
			name: "a value that cannot be read is replaced",
			in:   line("evs.suspect_timeout=PT45S;evs.inactive_check_period=3;"),
			want: line("evs.suspect_timeout=PT5S;evs.inactive_check_period=PT1S;"),
		},
		{
			name: "last option without a semicolon, spaces around the equals sign",
			in:   line("evs.suspect_timeout=PT45S; evs.inactive_check_period = PT3S"),
			want: line("evs.suspect_timeout=PT5S; evs.inactive_check_period=PT1S;"),
		},
		{
			name: "a keepalive period above a third of the timeout is lowered",
			in:   line("evs.suspect_timeout=PT45S;evs.keepalive_period=PT2S;evs.causal_keepalive_period=PT3S;"),
			want: line("evs.suspect_timeout=PT5S;evs.keepalive_period=PT1S;evs.causal_keepalive_period=PT3S;"),
		},
		{
			name: "a keepalive period within range is kept",
			in:   line("evs.suspect_timeout=PT45S;evs.keepalive_period=PT1.5S;"),
			want: line("evs.suspect_timeout=PT5S;evs.keepalive_period=PT1.5S;"),
		},
		{
			name: "unset periods stay unset",
			in:   line("gcache.size=32M;"),
			want: line("evs.suspect_timeout=PT5S;gcache.size=32M;"),
		},
		{
			name: "quoted value with the underscore spelling",
			in:   "[mysqld]\nwsrep_provider_options=\"evs.inactive_check_period=PT3S\"\n",
			want: "[mysqld]\nwsrep_provider_options=\"evs.inactive_check_period=PT1S;\"\nwsrep-provider-options = evs.suspect_timeout=PT5S;\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			out := withSingleNodeSuspectTimeout(tt.in)
			assert.Equal(t, tt.want, out)
			assert.Equal(t, out, withSingleNodeSuspectTimeout(out), "not idempotent")
		})
	}
}

func TestParseGaleraPeriod(t *testing.T) {
	t.Parallel()

	tests := []struct {
		in   string
		want time.Duration
		ok   bool
	}{
		{in: "PT5S", want: 5 * time.Second, ok: true},
		{in: "PT0.5S", want: 500 * time.Millisecond, ok: true},
		{in: "PT1M", want: time.Minute, ok: true},
		{in: "PT1H2M3S", want: time.Hour + 2*time.Minute + 3*time.Second, ok: true},
		{in: "PT"},
		{in: "P1D"},
		{in: "3"},
		{in: ""},
	}
	for _, tt := range tests {
		d, ok := parseGaleraPeriod(tt.in)
		assert.Equal(t, tt.ok, ok, tt.in)
		assert.Equal(t, tt.want, d, tt.in)
	}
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



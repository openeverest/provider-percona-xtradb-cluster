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
	"regexp"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
)

const (
	// A pxcConfigSizeSmall is the configuration for PXC cluster with the dimension of 1 vCPU and 2GB RAM.
	//nolint:lll
	pxcConfigSizeSmall = `[mysqld]
binlog_cache_size = 131072
binlog_expire_logs_seconds = 604800
binlog_format = ROW
binlog_stmt_cache_size = 131072
global-connection-memory-limit = 18446744073709551615
global-connection-memory-tracking = false
innodb_adaptive_hash_index = True
innodb_buffer_pool_chunk_size = 2097152
innodb_buffer_pool_instances = 1
innodb_buffer_pool_size = 1398838681
innodb_ddl_threads = 2
innodb_flush_log_at_trx_commit = 2
innodb_flush_method = O_DIRECT
innodb_io_capacity_max = 1800
innodb_monitor_enable = ALL
innodb_page_cleaners = 1
innodb_parallel_read_threads = 1
innodb_purge_threads = 4
innodb_redo_log_capacity = 415269664
join_buffer_size = 524288
max_connections = 152
max_heap_table_size = 16777216
read_rnd_buffer_size = 393216
replica_compressed_protocol = 1
replica_exec_mode = STRICT
replica_parallel_type = LOGICAL_CLOCK
replica_parallel_workers = 4
replica_preserve_commit_order = ON
sort_buffer_size = 524288
sql_mode = 'ONLY_FULL_GROUP_BY,STRICT_TRANS_TABLES,NO_ZERO_IN_DATE,NO_ZERO_DATE,ERROR_FOR_DIVISION_BY_ZERO,NO_ENGINE_SUBSTITUTION,TRADITIONAL,STRICT_ALL_TABLES'
sync_binlog = 1
table_definition_cache = 4096
table_open_cache = 4096
table_open_cache_instances = 4
tablespace_definition_cache = 512
thread_cache_size = 11
thread_pool_size = 4
thread_stack = 1048576
tmp_table_size = 16777216
wsrep_slave_threads = 1
wsrep_sync_wait = 3
wsrep_trx_fragment_size = 1048576
wsrep_trx_fragment_unit = bytes
wsrep-provider-options = evs.delayed_keep_period=PT545S;evs.inactive_timeout=PT90S;gmcast.peer_timeout=PT11S;gmcast.time_wait=PT13S;pc.linger=PT45S;evs.delay_margin=PT22S;evs.suspect_timeout=PT45S;gcs.fc_limit=96;gcs.max_packet_size=98304;evs.send_window=768;evs.user_send_window=768;evs.join_retrans_period=PT3S;evs.inactive_check_period=PT3S;evs.stats_report_period=PT1M;evs.max_install_timeouts=3;pc.announce_timeout=PT45S;pc.recovery=true;gcache.size=477560113;gcache.recover=yes;
    `
	// A pxcConfigSizeMedium is the configuration for PXC cluster with the dimension of 4 vCPU and 8GB RAM.
	//nolint:lll
	pxcConfigSizeMedium = `[mysqld]
binlog_cache_size = 131072
binlog_expire_logs_seconds = 604800
binlog_format = ROW
binlog_stmt_cache_size = 131072
global-connection-memory-limit = 18446744073709551615
global-connection-memory-tracking = false
innodb_adaptive_hash_index = True
innodb_buffer_pool_chunk_size = 2097152
innodb_buffer_pool_instances = 6
innodb_buffer_pool_size = 5512928528
innodb_flush_log_at_trx_commit = 2
innodb_flush_method = O_DIRECT
innodb_io_capacity_max = 1800
innodb_monitor_enable = ALL
innodb_page_cleaners = 6
innodb_parallel_read_threads = 3
innodb_purge_threads = 4
innodb_redo_log_capacity = 1710392192
join_buffer_size = 524288
max_connections = 802
max_heap_table_size = 16777216
read_rnd_buffer_size = 393216
replica_compressed_protocol = 1
replica_exec_mode = STRICT
replica_parallel_type = LOGICAL_CLOCK
replica_parallel_workers = 4
replica_preserve_commit_order = ON
sort_buffer_size = 524288
sql_mode = 'ONLY_FULL_GROUP_BY,STRICT_TRANS_TABLES,NO_ZERO_IN_DATE,NO_ZERO_DATE,ERROR_FOR_DIVISION_BY_ZERO,NO_ENGINE_SUBSTITUTION,TRADITIONAL,STRICT_ALL_TABLES'
sync_binlog = 1
table_definition_cache = 4096
table_open_cache = 4096
table_open_cache_instances = 4
tablespace_definition_cache = 512
thread_cache_size = 24
thread_pool_size = 6
thread_stack = 1048576
tmp_table_size = 16777216
wsrep_slave_threads = 1
wsrep_sync_wait = 3
wsrep_trx_fragment_size = 1048576
wsrep_trx_fragment_unit = bytes
wsrep-provider-options = evs.suspect_timeout=PT45S;gcs.max_packet_size=98365;evs.delay_margin=PT22S;evs.inactive_timeout=PT90S;evs.join_retrans_period=PT3S;gmcast.peer_timeout=PT11S;gcache.size=1966951020;evs.send_window=768;evs.user_send_window=768;evs.max_install_timeouts=3;pc.linger=PT45S;evs.stats_report_period=PT1M;gcs.fc_limit=96;gmcast.time_wait=PT13S;evs.inactive_check_period=PT3S;pc.announce_timeout=PT45S;pc.recovery=true;gcache.recover=yes;evs.delayed_keep_period=PT545S;
	`
	// A pxcConfigSizeLarge is the configuration for PXC cluster with the dimension of 8 vCPU and 32GB RAM.
	//nolint:lll
	pxcConfigSizeLarge = `[mysqld]
binlog_cache_size = 131072
binlog_expire_logs_seconds = 604800
binlog_format = ROW
binlog_stmt_cache_size = 131072
global-connection-memory-limit = 18446744073709551615
global-connection-memory-tracking = false
innodb_adaptive_hash_index = True
innodb_buffer_pool_chunk_size = 2097152
innodb_buffer_pool_instances = 6
innodb_buffer_pool_size = 23154566817
innodb_flush_log_at_trx_commit = 2
innodb_flush_method = O_DIRECT
innodb_io_capacity_max = 1800
innodb_monitor_enable = ALL
innodb_page_cleaners = 6
innodb_parallel_read_threads = 3
innodb_purge_threads = 4
innodb_redo_log_capacity = 7816840704
join_buffer_size = 524288
max_connections = 1602
max_heap_table_size = 16777216
read_rnd_buffer_size = 393216
replica_compressed_protocol = 1
replica_exec_mode = STRICT
replica_parallel_type = LOGICAL_CLOCK
replica_parallel_workers = 4
replica_preserve_commit_order = ON
sort_buffer_size = 524288
sql_mode = 'ONLY_FULL_GROUP_BY,STRICT_TRANS_TABLES,NO_ZERO_IN_DATE,NO_ZERO_DATE,ERROR_FOR_DIVISION_BY_ZERO,NO_ENGINE_SUBSTITUTION,TRADITIONAL,STRICT_ALL_TABLES'
sync_binlog = 1
table_definition_cache = 4096
table_open_cache = 4096
table_open_cache_instances = 4
tablespace_definition_cache = 512
thread_cache_size = 40
thread_pool_size = 6
thread_stack = 1048576
tmp_table_size = 16777216
wsrep_slave_threads = 1
wsrep_sync_wait = 3
wsrep_trx_fragment_size = 1048576
wsrep_trx_fragment_unit = bytes
wsrep-provider-options = evs.delayed_keep_period=PT560S;evs.stats_report_period=PT1M;gcs.fc_limit=128;gmcast.peer_timeout=PT15S;gmcast.time_wait=PT18S;evs.max_install_timeouts=5;pc.recovery=true;gcache.recover=yes;gcache.size=8989366809;evs.delay_margin=PT30S;evs.user_send_window=1024;evs.inactive_check_period=PT5S;evs.join_retrans_period=PT5S;evs.suspect_timeout=PT60S;gcs.max_packet_size=131072;pc.linger=PT60S;evs.send_window=1024;evs.inactive_timeout=PT120S;pc.announce_timeout=PT60S;
	`
	// pxcConfigSizeTiny is for pods smaller than 2Gi (e.g. CI). Image defaults
	// still use a 128M gcache and can OOM or fill a small PVC.
	pxcConfigSizeTiny = `[mysqld]
binlog_format = ROW
innodb_buffer_pool_size = 128M
innodb_buffer_pool_instances = 1
innodb_buffer_pool_chunk_size = 2097152
innodb_redo_log_capacity = 32M
max_connections = 50
wsrep-provider-options = gcache.size=32M;gcache.recover=yes;
`
)

var (
	pxcMemSmall  = resource.MustParse("2Gi")
	pxcMemMedium = resource.MustParse("8Gi")
	pxcMemLarge  = resource.MustParse("32Gi")
)

// singleNodeSuspectTimeout is the evs.suspect_timeout applied to single-node
// clusters, overriding the (much larger) per-size default below. On a
// multi-node cluster a long suspect_timeout avoids evicting a node over a
// transient network blip; on a single-node cluster there is no other node to
// weigh against, so the only effect of a long timeout is that writes stay
// blocked until a dead peer (e.g. a backup Job's garbd, which joins the
// cluster to take the SST and can crash on exit) is evicted from the view.
// PT5S is Galera's own upstream default for evs.suspect_timeout, so it is
// known-valid and keeps any such outage down to a few seconds instead of up
// to a minute.
const singleNodeSuspectTimeout = "PT5S"

var suspectTimeoutPattern = regexp.MustCompile(`evs\.suspect_timeout=PT[0-9.]+S;?`)

// Galera checks two other periods against evs.suspect_timeout and refuses
// to start when either is out of range (gcomm/src/evs_proto.cpp, e.g.
// "parameter 'evs.inactive_check_period' value PT3S is out of range
// [P,PT2.5S)"): evs.inactive_check_period must be at most half of it, and
// evs.keepalive_period at most a third. The Small and Large presets, and
// the configuration of an Instance adopted from v1, set an
// evs.inactive_check_period of PT3S or PT5S, valid next to their own long
// timeout but not next to singleNodeSuspectTimeout.
//
// singleNodeBoundedPeriod replaces a period that would be out of range.
// PT1S is within both limits; it is Galera's default evs.keepalive_period,
// and newer Galera lowers an evs.inactive_check_period above the
// keepalive period to it anyway. A period left unset takes Galera's
// default (PT0.5S and PT1S), which is within range, so it stays unset.
const singleNodeBoundedPeriod = "PT1S"

var (
	singleNodeMaxInactiveCheckPeriod = mustGaleraPeriod(singleNodeSuspectTimeout) / 2
	singleNodeMaxKeepalivePeriod     = mustGaleraPeriod(singleNodeSuspectTimeout) / 3

	inactiveCheckPeriodPattern = wsrepOptionPattern("evs.inactive_check_period")
	keepalivePeriodPattern     = wsrepOptionPattern("evs.keepalive_period")
)

// wsrepOptionPattern matches the wsrep provider option key and its value in
// a my.cnf. Submatch 1 is the delimiter before the key, so that
// evs.keepalive_period does not match inside evs.causal_keepalive_period;
// submatch 2 is the value.
func wsrepOptionPattern(key string) *regexp.Regexp {
	return regexp.MustCompile(`(^|[\s;="'])` + regexp.QuoteMeta(key) + `[ \t]*=[ \t]*([^\s;"']*)[ \t]*;?`)
}

// galeraPeriodPattern matches the ISO 8601 durations Galera options are
// usually written in, down to hours. Anything else (days, plain seconds) is
// not read, and is treated as out of range.
var galeraPeriodPattern = regexp.MustCompile(`^PT(?:([0-9]+)H)?(?:([0-9]+)M)?(?:([0-9]+(?:\.[0-9]+)?)S)?$`)

func parseGaleraPeriod(s string) (time.Duration, bool) {
	m := galeraPeriodPattern.FindStringSubmatch(s)
	if m == nil || s == "PT" {
		return 0, false
	}
	var d time.Duration
	if m[1] != "" {
		h, err := strconv.ParseInt(m[1], 10, 64)
		if err != nil {
			return 0, false
		}
		d += time.Duration(h) * time.Hour
	}
	if m[2] != "" {
		mins, err := strconv.ParseInt(m[2], 10, 64)
		if err != nil {
			return 0, false
		}
		d += time.Duration(mins) * time.Minute
	}
	if m[3] != "" {
		secs, err := strconv.ParseFloat(m[3], 64)
		if err != nil {
			return 0, false
		}
		d += time.Duration(secs * float64(time.Second))
	}
	return d, true
}

func mustGaleraPeriod(s string) time.Duration {
	d, ok := parseGaleraPeriod(s)
	if !ok {
		panic("invalid Galera period " + s)
	}
	return d
}

// withBoundedPeriod replaces every value of the option pattern matches that
// is above maxPeriod, or that cannot be read, with singleNodeBoundedPeriod.
// A value within range is the user's choice and is kept.
func withBoundedPeriod(cfg string, pattern *regexp.Regexp, key string, maxPeriod time.Duration) string {
	return pattern.ReplaceAllStringFunc(cfg, func(match string) string {
		m := pattern.FindStringSubmatch(match)
		if d, ok := parseGaleraPeriod(m[2]); ok && d <= maxPeriod {
			return match
		}
		return m[1] + key + "=" + singleNodeBoundedPeriod + ";"
	})
}

// withSingleNodeSuspectTimeout rewrites (or, if absent, injects) the
// evs.suspect_timeout wsrep provider option in cfg to singleNodeSuspectTimeout,
// and brings the periods Galera checks against it back into range.
// cfg need not come from one of this file's own presets: it may equally be
// an explicit engine configuration carried by the Instance, including one
// adopted unchanged from an Everest v1 Instance.
func withSingleNodeSuspectTimeout(cfg string) string {
	cfg = withBoundedPeriod(cfg, inactiveCheckPeriodPattern, "evs.inactive_check_period", singleNodeMaxInactiveCheckPeriod)
	cfg = withBoundedPeriod(cfg, keepalivePeriodPattern, "evs.keepalive_period", singleNodeMaxKeepalivePeriod)
	if suspectTimeoutPattern.MatchString(cfg) {
		return suspectTimeoutPattern.ReplaceAllString(cfg, "evs.suspect_timeout="+singleNodeSuspectTimeout+";")
	}
	if strings.Contains(cfg, "wsrep-provider-options = ") {
		return strings.Replace(cfg, "wsrep-provider-options = ", "wsrep-provider-options = evs.suspect_timeout="+singleNodeSuspectTimeout+";", 1)
	}
	// No wsrep-provider-options line at all: append one rather than leave
	// the engine's (or Galera's own, much larger) default in effect.
	cfg = strings.TrimRight(cfg, "\n")
	return cfg + "\nwsrep-provider-options = evs.suspect_timeout=" + singleNodeSuspectTimeout + ";\n"
}

func memoryLimitOrRequest(resources *corev1.ResourceRequirements) resource.Quantity {
	if resources == nil {
		return resource.Quantity{}
	}
	if q, ok := resources.Limits[corev1.ResourceMemory]; ok && !q.IsZero() {
		return q
	}
	if q, ok := resources.Requests[corev1.ResourceMemory]; ok {
		return q
	}
	return resource.Quantity{}
}

// defaultConfigurationForEngine picks a my.cnf preset from replica count and
// engine memory. Small/medium/large assume 2Gi / 8Gi / 32Gi; anything smaller
// gets tiny so the buffer pool fits the pod. For single-node clusters the
// evs.suspect_timeout is additionally shortened: a backup's garbd joins and
// then leaves the cluster to take its SST, and if it crashes on exit instead
// of leaving cleanly (a known upstream Galera arbitrator issue), the sole PXC
// node blocks writes until it times the dead peer out of its view.
func defaultConfigurationForEngine(replicas int32, resources *corev1.ResourceRequirements) string {
	mem := memoryLimitOrRequest(resources)
	var cfg string
	switch {
	case replicas != 1 && replicas != 3 && mem.Cmp(pxcMemLarge) >= 0:
		cfg = pxcConfigSizeLarge
	case replicas == 3 && mem.Cmp(pxcMemMedium) >= 0:
		cfg = pxcConfigSizeMedium
	case mem.Cmp(pxcMemSmall) >= 0:
		cfg = pxcConfigSizeSmall
	default:
		cfg = pxcConfigSizeTiny
	}
	if replicas == 1 {
		cfg = withSingleNodeSuspectTimeout(cfg)
	}
	return cfg
}

// bufferPoolSizePattern matches an innodb_buffer_pool_size assignment in a
// my.cnf-style configuration, regardless of which section it is under:
// MySQL itself does not require the option under [mysqld], only that the
// program reading the file looks there, and this just extracts the value.
var bufferPoolSizePattern = regexp.MustCompile(`(?i)innodb_buffer_pool_size\s*=\s*([0-9]+)\s*([KMGT]?)B?\b`)

// bufferPoolSize returns the innodb_buffer_pool_size configured in cfg, and
// whether the key was found at all. MySQL accepts the value as a plain byte
// count or suffixed with K, M, G or T (optionally followed by B), each one
// factor of 1024 bigger than the last: the suffixes are binary, not the
// decimal ones resource.ParseQuantity would assume for the same letters.
func bufferPoolSize(cfg string) (resource.Quantity, bool) {
	m := bufferPoolSizePattern.FindStringSubmatch(cfg)
	if m == nil {
		return resource.Quantity{}, false
	}
	n, err := strconv.ParseInt(m[1], 10, 64)
	if err != nil {
		return resource.Quantity{}, false
	}
	const ki = 1024
	switch strings.ToUpper(m[2]) {
	case "K":
		n *= ki
	case "M":
		n *= ki * ki
	case "G":
		n *= ki * ki * ki
	case "T":
		n *= ki * ki * ki * ki
	}
	return *resource.NewQuantity(n, resource.BinarySI), true
}

// validateBufferPoolSize reports whether cfg configures an
// innodb_buffer_pool_size that does not fit resources' memory limit (or
// request, absent a limit). A restore runs the operator's prepare job with
// the cluster's own resources and this same configuration, and a buffer
// pool close to or above the memory available OOMKills that job: unlike the
// cluster's own pods, which fill the buffer pool lazily and so can run for
// a long time without ever using all of it, the prepare job allocates it
// upfront. size and mem are only valid (and the call returns true) once
// innodb_buffer_pool_size is both present and too big.
func validateBufferPoolSize(cfg string, resources *corev1.ResourceRequirements) (size, mem resource.Quantity, tooBig bool) {
	size, ok := bufferPoolSize(cfg)
	if !ok {
		return resource.Quantity{}, resource.Quantity{}, false
	}
	mem = memoryLimitOrRequest(resources)
	if mem.IsZero() || size.Cmp(mem) <= 0 {
		return resource.Quantity{}, resource.Quantity{}, false
	}
	return size, mem, true
}


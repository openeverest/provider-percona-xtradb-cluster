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
	"strconv"
	"testing"

	pxcv1 "github.com/percona/percona-xtradb-cluster-operator/pkg/apis/pxc/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"sigs.k8s.io/controller-runtime/pkg/client"

	apicommon "github.com/openeverest/openeverest/v2/api/common/v1alpha1"
	corev1alpha1 "github.com/openeverest/openeverest/v2/api/core/v1alpha1"
	"github.com/openeverest/openeverest/v2/provider-runtime/controller"
	"github.com/openeverest/openeverest/v2/provider-runtime/controller/validationtest"

	"github.com/openeverest/provider-percona-xtradb-cluster/internal/common"
)

const (
	providerSpecPath = "../../charts/provider-percona-xtradb-cluster/generated/provider-spec.yaml"
	clusterFixture   = "testdata/validate/cluster.yaml"
)

// component applies mutate to the named component of the Instance.
func component(name string, mutate func(*corev1alpha1.ComponentSpec)) func(*corev1alpha1.Instance) {
	return func(in *corev1alpha1.Instance) {
		c := in.Spec.Components[name]
		mutate(&c)
		in.Spec.Components[name] = c
	}
}

// proxyType sets the proxy component's type.
func proxyType(t string) func(*corev1alpha1.Instance) {
	return component(common.ComponentProxy, func(c *corev1alpha1.ComponentSpec) { c.Type = t })
}

// proxySQL makes the proxy ProxySQL with the given CPU and memory limits; an
// empty one is left out.
func proxySQL(cpu, memory string) func(*corev1alpha1.Instance) {
	return component(common.ComponentProxy, func(c *corev1alpha1.ComponentSpec) {
		c.Type = common.ProxyTypeProxySQL
		c.Resources = &corev1.ResourceRequirements{Limits: corev1.ResourceList{}}
		if cpu != "" {
			c.Resources.Limits[corev1.ResourceCPU] = resource.MustParse(cpu)
		}
		if memory != "" {
			c.Resources.Limits[corev1.ResourceMemory] = resource.MustParse(memory)
		}
	})
}

// proxySQLRequests makes the proxy ProxySQL with only a memory request.
func proxySQLRequests(memory string) func(*corev1alpha1.Instance) {
	return component(common.ComponentProxy, func(c *corev1alpha1.ComponentSpec) {
		c.Type = common.ProxyTypeProxySQL
		c.Resources = &corev1.ResourceRequirements{Requests: corev1.ResourceList{
			corev1.ResourceMemory: resource.MustParse(memory),
		}}
	})
}

// componentResources sets a component's CPU and memory requests and limits;
// an empty one is left out.
func componentResources(name, cpuRequest, cpuLimit, memRequest, memLimit string) func(*corev1alpha1.Instance) {
	return component(name, func(c *corev1alpha1.ComponentSpec) {
		c.Resources = &corev1.ResourceRequirements{}
		for list, values := range map[*corev1.ResourceList][2]string{
			&c.Resources.Requests: {cpuRequest, memRequest},
			&c.Resources.Limits:   {cpuLimit, memLimit},
		} {
			for i, name := range []corev1.ResourceName{corev1.ResourceCPU, corev1.ResourceMemory} {
				if values[i] == "" {
					continue
				}
				if *list == nil {
					*list = corev1.ResourceList{}
				}
				(*list)[name] = resource.MustParse(values[i])
			}
		}
	})
}

// proxyStorage sets the proxy component's storage.
func proxyStorage(size string) func(*corev1alpha1.Instance) {
	return component(common.ComponentProxy, func(c *corev1alpha1.ComponentSpec) {
		c.Storage = &corev1alpha1.Storage{Size: resource.MustParse(size)}
	})
}

// engineConfigAndMemory sets the engine component's raw configuration and
// memory limit.
func engineConfigAndMemory(configuration, memory string) func(*corev1alpha1.Instance) {
	return component(common.ComponentEngine, func(c *corev1alpha1.ComponentSpec) {
		c.Parameters = &runtime.RawExtension{Raw: []byte(`{"configuration":` + strconv.Quote(configuration) + `}`)}
		c.Resources = &corev1.ResourceRequirements{
			Limits: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse(memory)},
		}
	})
}

// pitr enables backups on storages, with PITR on each one given parameters.
func pitr(parameters ...string) func(*corev1alpha1.Instance) {
	return func(in *corev1alpha1.Instance) {
		in.Spec.Backup = &corev1alpha1.InstanceBackupSpec{Enabled: true}
		for i, raw := range parameters {
			s := corev1alpha1.InstanceBackupStorage{}
			s.StorageRef.Name = "s3-" + string(rune('a'+i))
			s.PITR = &corev1alpha1.InstanceBackupStoragePITR{Enabled: true}
			if raw != "" {
				s.PITR.Parameters = &runtime.RawExtension{Raw: []byte(raw)}
			}
			in.Spec.Backup.Storages = append(in.Spec.Backup.Storages, s)
		}
	}
}

// schedules gives the Instance one backup storage with the given schedules,
// all enabled.
func schedules(list ...corev1alpha1.InstanceBackupSchedule) func(*corev1alpha1.Instance) {
	return func(in *corev1alpha1.Instance) {
		for i := range list {
			list[i].Enabled = true
		}
		in.Spec.Backup = &corev1alpha1.InstanceBackupSpec{
			Enabled: true,
			Storages: []corev1alpha1.InstanceBackupStorage{{
				StorageRef: apicommon.ObjectRef{Name: "s3-a"},
				Schedules:  list,
			}},
		}
	}
}

// TestValidate runs the checks the runtime runs before every Sync: the
// schemas, supportedFields and catalog the provider publishes, then Validate.
func TestValidate(t *testing.T) {
	t.Parallel()
	v := validationtest.New(t, NewPXCProviderInterface(), providerSpecPath)

	tests := []struct {
		name   string
		mutate func(*corev1alpha1.Instance)
		want   []string
	}{
		{name: "valid cluster"},
		{name: "ProxySQL with 1G of memory", mutate: proxySQL("", "1G")},
		{name: "ProxySQL with more than enough resources", mutate: proxySQL("2", "4Gi")},
		{name: "ProxySQL with no CPU floor", mutate: proxySQL("100m", "1Gi")},
		{name: "ProxySQL without resources runs unbounded", mutate: proxyType(common.ProxyTypeProxySQL)},
		{name: "ProxySQL with empty resources runs unbounded", mutate: proxySQL("", "")},
		{
			name:   "ProxySQL below the memory minimum",
			mutate: proxySQL("600m", "900Mi"),
			want:   []string{"spec.components[proxy].resources.limits[memory]"},
		},
		{
			name:   "ProxySQL with a memory request only, enough",
			mutate: proxySQLRequests("1G"),
		},
		{
			name:   "ProxySQL with a memory request only, too small",
			mutate: proxySQLRequests("512Mi"),
			want:   []string{"spec.components[proxy].resources.requests[memory]"},
		},
		{
			name: "HAProxy has no resources minimum",
			mutate: component(common.ComponentProxy, func(c *corev1alpha1.ComponentSpec) {
				c.Resources = &corev1.ResourceRequirements{}
			}),
		},
		{
			name:   "proxy request above its limit",
			mutate: componentResources(common.ComponentProxy, "300m", "200m", "", ""),
			want:   []string{"spec.components[proxy].resources.requests[cpu]"},
		},
		{
			name:   "engine with a memory limit",
			mutate: componentResources(common.ComponentEngine, "", "", "", "4Gi"),
		},
		{
			name: "engine with empty resources runs unbounded",
			mutate: component(common.ComponentEngine, func(c *corev1alpha1.ComponentSpec) {
				c.Resources = &corev1.ResourceRequirements{}
			}),
		},
		{
			name:   "engine with requests only",
			mutate: componentResources(common.ComponentEngine, "1", "", "2Gi", ""),
			want:   []string{"spec.components[engine].resources.limits[memory]"},
		},
		{
			name:   "engine with a CPU limit only",
			mutate: componentResources(common.ComponentEngine, "", "2", "", ""),
			want:   []string{"spec.components[engine].resources.limits[memory]"},
		},
		{
			name:   "engine memory request above its limit",
			mutate: componentResources(common.ComponentEngine, "", "", "8Gi", "4Gi"),
			want:   []string{"spec.components[engine].resources.requests[memory]"},
		},
		{
			name:   "proxy type outside the topology's choice",
			mutate: proxyType("router"),
			want:   []string{"spec.components[proxy].type"},
		},
		{
			name:   "engine type as the proxy",
			mutate: proxyType("pxc"),
			want:   []string{"spec.components[proxy].type"},
		},
		{name: "proxy type unset defaults to haproxy", mutate: proxyType("")},
		{
			name: "proxy with nothing set",
			mutate: func(in *corev1alpha1.Instance) {
				in.Spec.Components[common.ComponentProxy] = corev1alpha1.ComponentSpec{}
			},
		},
		{
			name: "engine with nothing set needs a storage size",
			mutate: func(in *corev1alpha1.Instance) {
				in.Spec.Components[common.ComponentEngine] = corev1alpha1.ComponentSpec{}
			},
			want: []string{"spec.components[engine].storage.size"},
		},
		{
			name: "engine with only a storage size",
			mutate: func(in *corev1alpha1.Instance) {
				in.Spec.Components[common.ComponentEngine] = corev1alpha1.ComponentSpec{
					Storage: &corev1alpha1.Storage{Size: resource.MustParse("25Gi")},
				}
			},
		},
		{
			name: "engine storage with only a class needs a size",
			mutate: component(common.ComponentEngine, func(c *corev1alpha1.ComponentSpec) {
				c.Storage = &corev1alpha1.Storage{StorageClass: new("gp3")}
			}),
			want: []string{"spec.components[engine].storage.size"},
		},
		{
			name:   "missing proxy",
			mutate: func(in *corev1alpha1.Instance) { delete(in.Spec.Components, common.ComponentProxy) },
			want:   []string{"spec.components[proxy]"},
		},
		{
			name: "missing proxy without a topology type",
			mutate: func(in *corev1alpha1.Instance) {
				in.Spec.Topology = nil
				delete(in.Spec.Components, common.ComponentProxy)
			},
			want: []string{"spec.components[proxy]"},
		},
		{
			name:   "zero engine replicas",
			mutate: component(common.ComponentEngine, func(c *corev1alpha1.ComponentSpec) { c.Replicas = new(int32(0)) }),
			want:   []string{"spec.components[engine].replicas"},
		},
		{
			name: "zero engine replicas without a topology type",
			mutate: func(in *corev1alpha1.Instance) {
				in.Spec.Topology = nil
				component(common.ComponentEngine, func(c *corev1alpha1.ComponentSpec) { c.Replicas = new(int32(0)) })(in)
			},
			want: []string{"spec.components[engine].replicas"},
		},
		{
			name:   "zero proxy replicas",
			mutate: component(common.ComponentProxy, func(c *corev1alpha1.ComponentSpec) { c.Replicas = new(int32(0)) }),
			want:   []string{"spec.components[proxy].replicas"},
		},
		{
			// A v1 Instance adopted unchanged: a preset meant for a 2Gi pod
			// kept on a 1Gi memory limit. The cluster itself keeps running
			// (see validateBufferPoolSize), but a later restore's prepare
			// job would be OOMKilled by it.
			name:   "buffer pool bigger than the memory limit",
			mutate: engineConfigAndMemory("[mysqld]\ninnodb_buffer_pool_size = 1398838681\n", "1Gi"),
			want:   []string{"spec.components[engine].parameters.configuration"},
		},
		{
			name:   "buffer pool fits the memory limit",
			mutate: engineConfigAndMemory("[mysqld]\ninnodb_buffer_pool_size = 1398838681\n", "2Gi"),
		},
		{
			name:   "buffer pool suffixed with a unit fits",
			mutate: engineConfigAndMemory("[mysqld]\ninnodb_buffer_pool_size = 128M\n", "256Mi"),
		},
		{
			name:   "buffer pool suffixed with a unit does not fit",
			mutate: engineConfigAndMemory("[mysqld]\ninnodb_buffer_pool_size = 2G\n", "1Gi"),
			want:   []string{"spec.components[engine].parameters.configuration"},
		},
		{
			// No memory limit (or request) to compare against: nothing to
			// reject.
			name: "buffer pool with no memory limit set",
			mutate: component(common.ComponentEngine, func(c *corev1alpha1.ComponentSpec) {
				c.Parameters = &runtime.RawExtension{Raw: []byte(`{"configuration":"[mysqld]\ninnodb_buffer_pool_size = 1398838681\n"}`)}
				c.Resources = nil
			}),
		},
		{
			name:   "storage on an HAProxy proxy is allowed but ignored by Sync",
			mutate: proxyStorage("5Gi"),
		},
		{
			name: "storage on a ProxySQL proxy is allowed",
			mutate: func(in *corev1alpha1.Instance) {
				proxySQL("", "1Gi")(in)
				proxyStorage("5Gi")(in)
			},
		},
		{
			name: "Delete storage reclaim policy",
			mutate: component(common.ComponentEngine, func(c *corev1alpha1.ComponentSpec) {
				c.Parameters = &runtime.RawExtension{Raw: []byte(`{"storageReclaimPolicy":"Delete"}`)}
			}),
		},
		{
			name: "unknown storage reclaim policy",
			mutate: component(common.ComponentEngine, func(c *corev1alpha1.ComponentSpec) {
				c.Parameters = &runtime.RawExtension{Raw: []byte(`{"storageReclaimPolicy":"Recycle"}`)}
			}),
			want: []string{"spec.components[engine].parameters.storageReclaimPolicy"},
		},
		{name: "PITR on one storage", mutate: pitr(`{"timeBetweenUploads":60}`)},
		{
			name:   "PITR on two storages",
			mutate: pitr("", ""),
			want:   []string{"spec.backup.storages"},
		},
		{
			name:   "PITR uploads more often than once a second",
			mutate: pitr(`{"timeBetweenUploads":0}`),
			want:   []string{"spec.backup.storages[0].pitr.parameters"},
		},
		{
			name:   "schedule name is an arbitrary user-facing identifier",
			mutate: schedules(corev1alpha1.InstanceBackupSchedule{Name: "nightly-full", Cron: "0 1 * * *"}),
		},
		{
			name: "two schedules on the same storage are allowed",
			mutate: schedules(
				corev1alpha1.InstanceBackupSchedule{Name: "weekly", Cron: "0 1 * * 0"},
				corev1alpha1.InstanceBackupSchedule{Name: "monthly", Cron: "0 1 1 * *"},
			),
		},
		{
			name: "duplicate schedule name",
			mutate: schedules(
				corev1alpha1.InstanceBackupSchedule{Name: "nightly", Cron: "0 1 * * *"},
				corev1alpha1.InstanceBackupSchedule{Name: "nightly", Cron: "0 2 * * *"},
			),
			want: []string{"spec.backup.storages[0].schedules[1].name"},
		},
		// Whether a schedule's Parameters conform to the resolved
		// BackupClass's parametersSchema is checked by
		// validateBackupScheduleParameters, which needs a live BackupClass
		// read and so runs from ValidateReferences — see
		// TestValidateBackupScheduleParameters in backup_params_test.go, not
		// this admission-only (Context-less) harness.
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			in := validationtest.Load(t, clusterFixture)
			if tt.mutate != nil {
				tt.mutate(in)
			}

			res := v.Run(in, nil)

			var got []string
			for _, err := range res.Errors {
				got = append(got, err.Field)
			}
			assert.Equal(t, tt.want, got, "errors: %v", res.Errors)
		})
	}
}

// TestValidateReferences covers the checks ValidateReferences runs itself
// (it mostly delegates to validateCertificateSecretsAndChange in tls.go and
// validateBackupScheduleParameters in backup_params.go, each covered by its
// own tests): that it reaches both, and surfaces their errors together.
func TestValidateReferences(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		parameters string
		objs       []client.Object
		wantErr    string
	}{
		{
			name:       "defaults ok",
			parameters: "",
		},
		{
			name:       "missing certificate secret",
			parameters: `{"tls":{"certificateSecretName":"missing"}}`,
			wantErr:    `Not found`,
		},
		{
			name:       "custom certificate ok",
			parameters: `{"tls":{"certificateSecretName":"my-tls"}}`,
			objs:       []client.Object{certSecret("my-tls")},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			c := tlsContext(t, tt.parameters, tt.objs...)
			errs, err := (&PXCProvider{}).ValidateReferences(c)
			require.NoError(t, err)
			if tt.wantErr == "" {
				assert.Empty(t, errs)
				return
			}
			require.Len(t, errs, 1)
			assert.Contains(t, errs[0].Error(), tt.wantErr)
		})
	}
}

func TestValidateReferencesRejectsCertificateSourceChange(t *testing.T) {
	t.Parallel()

	existing := &pxcv1.PerconaXtraDBCluster{
		ObjectMeta: metav1.ObjectMeta{Name: tlsTestInstance, Namespace: tlsTestNamespace},
		Spec:       pxcv1.PerconaXtraDBClusterSpec{SSLSecretName: "old-tls"},
	}
	c := tlsContext(t, `{"tls":{"certificateSecretName":"new-tls"}}`, existing, certSecret("new-tls"))

	errs, err := (&PXCProvider{}).ValidateReferences(c)
	require.NoError(t, err)
	require.Len(t, errs, 1)
	assert.Contains(t, errs[0].Error(), "certificates and issuer can't change")
}

func TestValidateReferencesAllowsModeChange(t *testing.T) {
	t.Parallel()

	existing := &pxcv1.PerconaXtraDBCluster{
		ObjectMeta: metav1.ObjectMeta{Name: tlsTestInstance, Namespace: tlsTestNamespace},
	}
	c := tlsContext(t, `{"tls":{"mode":"requireTLS"}}`, existing)

	errs, err := (&PXCProvider{}).ValidateReferences(c)
	require.NoError(t, err)
	assert.Empty(t, errs)
}

// TestValidateStorageSizeRequired covers the engine storage size, which every
// Instance must set. Validate rejects a stored Instance without one too: the
// runtime still applies a generation it synced before, reporting the error as
// a SpecOutdated notice (openeverest/openeverest#4099), and admission ignores
// an error the stored Instance already had.
func TestValidateStorageSizeRequired(t *testing.T) {
	t.Parallel()
	p := NewPXCProviderInterface()
	sizePath := "spec.components[engine].storage.size"

	load := func(size bool, resourceVersion string) *corev1alpha1.Instance {
		in := validationtest.Load(t, clusterFixture)
		if !size {
			in.Spec.Components[common.ComponentEngine] = corev1alpha1.ComponentSpec{}
		}
		in.ResourceVersion = resourceVersion
		return in
	}

	tests := []struct {
		name    string
		in, old *corev1alpha1.Instance
		wantErr bool
	}{
		{name: "create without a size", in: load(false, ""), wantErr: true},
		{name: "reconcile a stored Instance without a size", in: load(false, "42"), wantErr: true},
		{name: "update an Instance that already lacked a size", in: load(false, "42"), old: load(false, "42"), wantErr: true},
		{name: "update that removes the size", in: load(false, "42"), old: load(true, "42"), wantErr: true},
		{name: "update that adds the size", in: load(true, "42"), old: load(false, "42")},
		{name: "create with a size", in: load(true, "")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			res := p.Validate(controller.ValidationInput{Instance: tt.in, Old: tt.old})
			assert.Empty(t, res.Warnings)
			if !tt.wantErr {
				assert.Empty(t, res.Errors)
				return
			}
			require.Len(t, res.Errors, 1)
			assert.Equal(t, sizePath, res.Errors[0].Field)
			assert.Equal(t, field.ErrorTypeRequired, res.Errors[0].Type)
		})
	}
}

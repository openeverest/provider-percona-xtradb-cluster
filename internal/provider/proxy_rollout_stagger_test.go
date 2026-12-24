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
	"testing"

	"github.com/openeverest/provider-percona-xtradb-cluster/internal/common"
	pxcv1 "github.com/percona/percona-xtradb-cluster-operator/pkg/apis/pxc/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// pxcStatefulSet returns the PXC nodes' StatefulSet, rolled out or not.
func pxcStatefulSet(generation int64, rolledOut bool) *appsv1.StatefulSet {
	set := &appsv1.StatefulSet{
		ObjectMeta: metav1.ObjectMeta{
			Name:       proxyResourcesTestInstance + "-pxc",
			Namespace:  proxyResourcesTestNamespace,
			Generation: generation,
		},
		Status: appsv1.StatefulSetStatus{
			ObservedGeneration: generation,
			Replicas:           3,
			UpdatedReplicas:    3,
			ReadyReplicas:      3,
		},
	}
	if !rolledOut {
		set.Status.UpdatedReplicas = 1
		set.Status.ReadyReplicas = 1
	}
	return set
}

func existingPXCWithProxySQLImage(image string) *pxcv1.PerconaXtraDBCluster {
	return &pxcv1.PerconaXtraDBCluster{
		ObjectMeta: metav1.ObjectMeta{Name: proxyResourcesTestInstance, Namespace: proxyResourcesTestNamespace},
		Spec: pxcv1.PerconaXtraDBClusterSpec{
			ProxySQL: &pxcv1.ProxySQLSpec{
				PodSpec: pxcv1.PodSpec{Enabled: true, Image: image},
			},
		},
	}
}

// TestHoldProxyPodTemplateForEngineRollout guards against the operator
// replacing the proxy pod and the PXC pods' own replaced pod in the same
// window: see https://github.com/openeverest/provider-percona-xtradb-cluster/issues/103.
func TestHoldProxyPodTemplateForEngineRollout(t *testing.T) {
	t.Parallel()

	t.Run("a cluster being created for the first time is not held back", func(t *testing.T) {
		t.Parallel()
		c := proxyResourcesContext(t)
		pxc := &pxcv1.PerconaXtraDBCluster{
			ObjectMeta: metav1.ObjectMeta{Name: proxyResourcesTestInstance, Namespace: proxyResourcesTestNamespace},
			Spec: pxcv1.PerconaXtraDBClusterSpec{
				ProxySQL: &pxcv1.ProxySQLSpec{PodSpec: pxcv1.PodSpec{Enabled: true, Image: "proxysql:new"}},
			},
		}
		err := holdProxyPodTemplateForEngineRollout(c, pxc, common.ProxyTypeProxySQL)
		require.NoError(t, err)
		assert.Equal(t, "proxysql:new", pxc.Spec.ProxySQL.Image)
	})

	t.Run("a new image is held back while the PXC StatefulSet is still rolling out", func(t *testing.T) {
		t.Parallel()
		existing := existingPXCWithProxySQLImage("proxysql:old")
		c := proxyResourcesContext(t, existing, pxcStatefulSet(2, false))

		pxc := &pxcv1.PerconaXtraDBCluster{
			ObjectMeta: metav1.ObjectMeta{Name: proxyResourcesTestInstance, Namespace: proxyResourcesTestNamespace},
			Spec: pxcv1.PerconaXtraDBClusterSpec{
				ProxySQL: &pxcv1.ProxySQLSpec{PodSpec: pxcv1.PodSpec{Enabled: true, Image: "proxysql:new"}},
			},
		}
		err := holdProxyPodTemplateForEngineRollout(c, pxc, common.ProxyTypeProxySQL)
		require.NoError(t, err)
		assert.Equal(t, "proxysql:old", pxc.Spec.ProxySQL.Image, "the proxy's new pod template must wait for the PXC nodes to roll out first")
	})

	t.Run("a new image applies once the PXC StatefulSet has rolled out", func(t *testing.T) {
		t.Parallel()
		existing := existingPXCWithProxySQLImage("proxysql:old")
		c := proxyResourcesContext(t, existing, pxcStatefulSet(2, true))

		pxc := &pxcv1.PerconaXtraDBCluster{
			ObjectMeta: metav1.ObjectMeta{Name: proxyResourcesTestInstance, Namespace: proxyResourcesTestNamespace},
			Spec: pxcv1.PerconaXtraDBClusterSpec{
				ProxySQL: &pxcv1.ProxySQLSpec{PodSpec: pxcv1.PodSpec{Enabled: true, Image: "proxysql:new"}},
			},
		}
		err := holdProxyPodTemplateForEngineRollout(c, pxc, common.ProxyTypeProxySQL)
		require.NoError(t, err)
		assert.Equal(t, "proxysql:new", pxc.Spec.ProxySQL.Image)
	})

	t.Run("enabling the proxy for the first time is not held back", func(t *testing.T) {
		t.Parallel()
		existing := &pxcv1.PerconaXtraDBCluster{
			ObjectMeta: metav1.ObjectMeta{Name: proxyResourcesTestInstance, Namespace: proxyResourcesTestNamespace},
		}
		c := proxyResourcesContext(t, existing, pxcStatefulSet(2, false))

		pxc := &pxcv1.PerconaXtraDBCluster{
			ObjectMeta: metav1.ObjectMeta{Name: proxyResourcesTestInstance, Namespace: proxyResourcesTestNamespace},
			Spec: pxcv1.PerconaXtraDBClusterSpec{
				ProxySQL: &pxcv1.ProxySQLSpec{PodSpec: pxcv1.PodSpec{Enabled: true, Image: "proxysql:new"}},
			},
		}
		err := holdProxyPodTemplateForEngineRollout(c, pxc, common.ProxyTypeProxySQL)
		require.NoError(t, err)
		assert.Equal(t, "proxysql:new", pxc.Spec.ProxySQL.Image)
	})
}

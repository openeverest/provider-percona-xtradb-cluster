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
	"maps"

	apicommon "github.com/openeverest/openeverest/v2/api/common/v1alpha1"
	"github.com/openeverest/openeverest/v2/provider-runtime/controller"
	"github.com/openeverest/provider-percona-xtradb-cluster/internal/common"
	pxcv1 "github.com/percona/percona-xtradb-cluster-operator/pkg/apis/pxc/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// applyScheduling places one component's pods. schedulingPolicy is
// defaultable:
//   - unset gets the default, v1's: a preferred anti-affinity that spreads the
//     pods over nodes when it can and still schedules them all on a
//     single-node cluster;
//   - set, it replaces the default as a whole: its affinity if it has one,
//     otherwise none, so {} means no affinity and no spread constraints.
func applyScheduling(spec *pxcv1.PodSpec, policy *apicommon.SchedulingPolicy, podLabels map[string]string) {
	switch {
	case policy == nil:
		spec.Affinity = &pxcv1.PodAffinity{Advanced: defaultAffinity(podLabels)}
	case policy.Affinity != nil:
		spec.Affinity = &pxcv1.PodAffinity{Advanced: policy.Affinity}
	default:
		// The operator gives an object without affinity its required
		// anti-affinity, so "none" is said explicitly.
		spec.Affinity = &pxcv1.PodAffinity{TopologyKey: new(pxcv1.AffinityTopologyKeyOff)}
	}
	spec.TopologySpreadConstraints = controller.TopologySpreadConstraints(policy, podLabels)
}

// defaultAffinity is v1's default pod scheduling policy for MySQL: prefer
// putting the component's pods on different nodes. Unlike v1's, the term
// selects the component's own pods, so it has an effect.
func defaultAffinity(podLabels map[string]string) *corev1.Affinity {
	return &corev1.Affinity{
		PodAntiAffinity: &corev1.PodAntiAffinity{
			PreferredDuringSchedulingIgnoredDuringExecution: []corev1.WeightedPodAffinityTerm{{
				Weight: 1,
				PodAffinityTerm: corev1.PodAffinityTerm{
					LabelSelector: &metav1.LabelSelector{MatchLabels: maps.Clone(podLabels)},
					TopologyKey:   corev1.LabelHostname,
				},
			}},
		},
	}
}

// labelPods labels every component's pods so the runtime reports on them in
// the Instance status. The operator adds them to the pod templates only, never
// to the StatefulSet selectors.
func labelPods(c *controller.Context, pxc *pxcv1.PerconaXtraDBCluster) {
	pxc.Spec.PXC.Labels = c.PodLabels(common.ComponentEngine)
	if pxc.Spec.HAProxy != nil {
		pxc.Spec.HAProxy.Labels = c.PodLabels(common.ComponentProxy)
	}
	if pxc.Spec.ProxySQL != nil {
		pxc.Spec.ProxySQL.Labels = c.PodLabels(common.ComponentProxy)
	}
}

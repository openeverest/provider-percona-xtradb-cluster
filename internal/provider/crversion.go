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

	goversion "github.com/hashicorp/go-version"
	pxcv1 "github.com/percona/percona-xtradb-cluster-operator/pkg/apis/pxc/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/openeverest/openeverest/v2/provider-runtime/controller"
)

// convergedCRVersion decides the CRVersion to apply. New clusters leave it
// unset: the operator persists its own version into the CR on the first
// reconcile, so no restart is implied and the value never floats. An
// existing cluster lagging behind the running operator needs a rolling
// restart to converge, so the bump is gated on maintenance approval and the
// CR keeps its current version until the owner authorizes. A CR at or ahead
// of the running operator (e.g. after a provider chart rollback) is left
// alone: converging is only ever an upgrade.
func convergedCRVersion(c *controller.Context) (string, error) {
	current := &pxcv1.PerconaXtraDBCluster{}
	if err := c.Get(current, c.Name()); err != nil {
		if apierrors.IsNotFound(err) {
			return "", nil
		}
		return "", fmt.Errorf("fetching current PXC CR: %w", err)
	}
	if current.Spec.CRVersion == "" {
		// Mid-creation: the operator has not pinned it yet.
		return "", nil
	}

	operatorVer, err := operatorVersion(c)
	if err != nil {
		// The version only gates this one field: hold the safe current value
		// and keep the rest of spec management going rather than failing Sync.
		log.FromContext(c.Context()).Error(err, "Operator version discovery failed; holding current CRVersion", "crVersion", current.Spec.CRVersion)
		return current.Spec.CRVersion, nil
	}
	if !versionLessThan(current.Spec.CRVersion, operatorVer) {
		return current.Spec.CRVersion, nil
	}

	token := "upgrade-to-" + operatorVer
	spec, err := c.ProviderSpec()
	if err != nil {
		// The token must stay stable while the action is pending; a transient
		// Provider read failure must not flap it to the fallback.
		return "", fmt.Errorf("fetching provider spec for the approval token: %w", err)
	}
	if spec.Release != nil && spec.Release.Version != "" {
		token = "upgrade-to-" + spec.Release.Version
	}
	severity := crVersionSeverity(current)
	approved := c.RequestMaintenance(token,
		fmt.Sprintf("Apply the new engine compatibility version (%s)", restartEffect(severity)),
		severity)
	if approved {
		return operatorVer, nil
	}
	return current.Spec.CRVersion, nil
}

// versionLessThan reports a < b semantically, falling back to inequality-means-
// not-less when either side does not parse (a definition bug must hold, not
// churn).
func versionLessThan(a, b string) bool {
	va, errA := goversion.NewVersion(a)
	vb, errB := goversion.NewVersion(b)
	if errA != nil || errB != nil {
		return false
	}
	return va.LessThan(vb)
}

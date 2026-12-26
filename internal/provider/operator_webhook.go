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
	"context"
	"fmt"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/manager"
)

// The PXC operator registers this cluster-scoped ValidatingWebhookConfiguration
// at start-up, pointing at this Service in its own namespace, whenever its RBAC
// allows it. Its only owner reference names the operator's Deployment, which
// garbage collection ignores on a cluster-scoped object, so nothing removes it
// with the operator, and its failurePolicy (Fail) then blocks every
// PerconaXtraDBCluster write in the cluster.
//
// The chart no longer grants the operator access to webhook configurations, so
// the operator skips the registration. One registered by an earlier release
// of this chart is still there, though: the provider removes it at start-up.
const (
	operatorWebhookName    = "percona-xtradbcluster-webhook"
	operatorWebhookService = "percona-xtradb-cluster-operator"
)

// Remove the operator's webhook configuration left by an earlier release:
// +kubebuilder:rbac:groups=admissionregistration.k8s.io,resources=validatingwebhookconfigurations,resourceNames=percona-xtradbcluster-webhook,verbs=get;delete

// removeStaleOperatorWebhook deletes the operator's ValidatingWebhookConfiguration
// when it sends requests to the operator Service in namespace, the namespace of
// this provider and its operator. One that points elsewhere belongs to another
// PXC operator and is left alone. It reports whether it deleted the object.
func removeStaleOperatorWebhook(ctx context.Context, reader client.Reader, writer client.Writer, namespace string) (bool, error) {
	hook := &admissionregistrationv1.ValidatingWebhookConfiguration{}
	if err := reader.Get(ctx, client.ObjectKey{Name: operatorWebhookName}, hook); err != nil {
		if apierrors.IsNotFound(err) {
			return false, nil
		}
		return false, fmt.Errorf("getting ValidatingWebhookConfiguration %s: %w", operatorWebhookName, err)
	}
	if !pointsAtOperatorService(hook, namespace) {
		return false, nil
	}
	// Preconditions keep a configuration that another operator re-created
	// in the meantime.
	err := writer.Delete(ctx, hook, client.Preconditions{UID: &hook.UID, ResourceVersion: &hook.ResourceVersion})
	if err != nil {
		if apierrors.IsNotFound(err) || apierrors.IsConflict(err) {
			return false, nil
		}
		return false, fmt.Errorf("deleting ValidatingWebhookConfiguration %s: %w", operatorWebhookName, err)
	}
	return true, nil
}

func pointsAtOperatorService(hook *admissionregistrationv1.ValidatingWebhookConfiguration, namespace string) bool {
	for _, w := range hook.Webhooks {
		svc := w.ClientConfig.Service
		if svc != nil && svc.Namespace == namespace && svc.Name == operatorWebhookService {
			return true
		}
	}
	return false
}

// OperatorWebhookCleanup returns a Runnable that removes, once, the operator's
// webhook configuration an earlier release left behind. A failure is logged and
// does not stop the provider: the webhook still works while the operator runs.
func OperatorWebhookCleanup(mgr manager.Manager) manager.Runnable {
	return manager.RunnableFunc(func(ctx context.Context) error {
		l := log.FromContext(ctx).WithName("operator-webhook-cleanup")
		namespace, err := currentNamespace()
		if err != nil {
			l.Error(err, "Not removing the operator's webhook configuration")
			return nil
		}
		// The API reader: a cached read would need list and watch on every
		// webhook configuration in the cluster.
		deleted, err := removeStaleOperatorWebhook(ctx, mgr.GetAPIReader(), mgr.GetClient(), namespace)
		if err != nil {
			l.Error(err, "Failed to remove the operator's webhook configuration")
			return nil
		}
		if deleted {
			l.Info("Removed the operator's webhook configuration left by an earlier release",
				"name", operatorWebhookName, "namespace", namespace)
		}
		return nil
	})
}

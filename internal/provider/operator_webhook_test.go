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
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

// operatorWebhook is the configuration the PXC operator registers, sending
// requests to its Service in serviceNamespace.
func operatorWebhook(name, serviceNamespace string) *admissionregistrationv1.ValidatingWebhookConfiguration {
	path := "/validate-percona-xtradbcluster"
	return &admissionregistrationv1.ValidatingWebhookConfiguration{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Webhooks: []admissionregistrationv1.ValidatingWebhook{{
			Name: "validationwebhook.pxc.percona.com",
			ClientConfig: admissionregistrationv1.WebhookClientConfig{
				Service: &admissionregistrationv1.ServiceReference{
					Namespace: serviceNamespace,
					Name:      operatorWebhookService,
					Path:      &path,
				},
			},
		}},
	}
}

func TestRemoveStaleOperatorWebhook(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		existing    []client.Object
		wantDeleted bool
		wantRemains []string
	}{
		{
			name:        "none registered",
			wantDeleted: false,
		},
		{
			name:        "registered by this release's operator",
			existing:    []client.Object{operatorWebhook(operatorWebhookName, "everest-system")},
			wantDeleted: true,
		},
		{
			name:        "registered by an operator in another namespace",
			existing:    []client.Object{operatorWebhook(operatorWebhookName, "everest")},
			wantDeleted: false,
			wantRemains: []string{operatorWebhookName},
		},
		{
			name:        "another configuration pointing at this namespace",
			existing:    []client.Object{operatorWebhook("something-else", "everest-system")},
			wantDeleted: false,
			wantRemains: []string{"something-else"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			scheme := runtime.NewScheme()
			require.NoError(t, admissionregistrationv1.AddToScheme(scheme))
			c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(tt.existing...).Build()

			deleted, err := removeStaleOperatorWebhook(context.Background(), c, c, "everest-system")
			require.NoError(t, err)
			assert.Equal(t, tt.wantDeleted, deleted)

			list := &admissionregistrationv1.ValidatingWebhookConfigurationList{}
			require.NoError(t, c.List(context.Background(), list))
			var remains []string
			for _, h := range list.Items {
				remains = append(remains, h.Name)
			}
			assert.ElementsMatch(t, tt.wantRemains, remains)
		})
	}
}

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

	oecorev1 "github.com/openeverest/openeverest/api/v2/core/v1"
	"github.com/openeverest/openeverest/provider-runtime/v2/controller"
	pxcv1 "github.com/percona/percona-xtradb-cluster-operator/pkg/apis/pxc/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

const credentialsTestInstance = "my-pxc"

func credentialsContext(t *testing.T, objs ...client.Object) *controller.Context {
	t.Helper()
	scheme := runtime.NewScheme()
	require.NoError(t, oecorev1.AddToScheme(scheme))
	require.NoError(t, pxcv1.SchemeBuilder.AddToScheme(scheme))
	require.NoError(t, corev1.AddToScheme(scheme))
	in := &oecorev1.Instance{ObjectMeta: metav1.ObjectMeta{Name: credentialsTestInstance, Namespace: "db"}}
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(append(objs, in)...).Build()
	return controller.NewContext(context.Background(), cl, in, "percona-xtradb-cluster")
}

func credentialsTestSecret(name, password string) *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "db"},
		Type:       corev1.SecretTypeOpaque,
		Data:       map[string][]byte{"root": []byte(password), "operator": []byte("op")},
	}
}

func credentialsTestCluster(users string) *pxcv1.PerconaXtraDBCluster {
	return &pxcv1.PerconaXtraDBCluster{
		ObjectMeta: metav1.ObjectMeta{Name: credentialsTestInstance, Namespace: "db"},
		Spec:       pxcv1.PerconaXtraDBClusterSpec{SecretsName: users},
	}
}

func TestCredentialsSecretNames(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "my-pxc-credentials", credentialsSecret("my-pxc"))
	assert.Equal(t, "everest-secrets-my-pxc", legacyUsersSecretName("my-pxc"))
	assert.Equal(t, "custom", readsUsersSecret(credentialsTestCluster("custom")))
	assert.Equal(t, "my-pxc-secrets", readsUsersSecret(credentialsTestCluster("")),
		"a cluster that names no Secret reads the operator's default")
}

func TestMoveUsersSecret(t *testing.T) {
	t.Parallel()
	target := credentialsSecret(credentialsTestInstance)
	legacy := legacyUsersSecretName(credentialsTestInstance)

	for name, tc := range map[string]struct {
		objs []client.Object
		// password is what target holds after the move, "" when it doesn't
		// exist.
		password string
		wantErr  string
	}{
		"a new Instance: the operator generates the Secret": {},
		"an adopted cluster reading v1's Secret: copied": {
			objs:     []client.Object{credentialsTestCluster(legacy), credentialsTestSecret(legacy, "v1")},
			password: "v1",
		},
		"an adopted cluster reading the owner's Secret: copied": {
			objs:     []client.Object{credentialsTestCluster("mine"), credentialsTestSecret("mine", "own")},
			password: "own",
		},
		"the copy exists with the same credentials, as the migration tool makes it": {
			objs: []client.Object{
				credentialsTestCluster(legacy), credentialsTestSecret(legacy, "v1"), credentialsTestSecret(target, "v1"),
			},
			password: "v1",
		},
		"the copy holds other credentials: Sync fails rather than change the passwords": {
			objs: []client.Object{
				credentialsTestCluster(legacy), credentialsTestSecret(legacy, "v1"), credentialsTestSecret(target, "other"),
			},
			password: "other",
			wantErr:  `users Secret "my-pxc-credentials" holds other credentials than "everest-secrets-my-pxc"`,
		},
		"the cluster already reads v2's name": {
			objs:     []client.Object{credentialsTestCluster(target), credentialsTestSecret(target, "v2"), credentialsTestSecret(legacy, "old")},
			password: "v2",
		},
		"the cluster reads a Secret that is gone: nothing to copy": {
			objs: []client.Object{credentialsTestCluster(legacy)},
		},
		"no cluster, retained volumes: the retained legacy Secret is reused": {
			objs:     []client.Object{credentialsTestSecret(legacy, "retained")},
			password: "retained",
		},
		"no cluster, and v2's Secret exists: it wins": {
			objs:     []client.Object{credentialsTestSecret(legacy, "retained"), credentialsTestSecret(target, "v2")},
			password: "v2",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := credentialsContext(t, tc.objs...)
			err := moveUsersSecret(c, target)
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
			} else {
				require.NoError(t, err)
			}
			got := &corev1.Secret{}
			err = c.Get(got, target)
			if tc.password == "" {
				assert.True(t, apierrors.IsNotFound(err), "%s is not created: %v", target, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.password, string(got.Data["root"]))
			assert.Equal(t, corev1.SecretTypeOpaque, got.Type)
			assert.Empty(t, got.OwnerReferences, "the credentials outlive an Instance whose volumes are kept")
			if tc.wantErr == "" {
				require.NoError(t, moveUsersSecret(c, target), "a second Sync changes nothing")
			}
		})
	}
}

func TestMoveUsersSecretIgnoresThePMMToken(t *testing.T) {
	t.Parallel()
	legacy := legacyUsersSecretName(credentialsTestInstance)
	target := credentialsSecret(credentialsTestInstance)
	withToken := credentialsTestSecret(legacy, "v1")
	withToken.Data[pmmServerTokenKey] = []byte("token")
	c := credentialsContext(t, credentialsTestCluster(legacy), withToken, credentialsTestSecret(target, "v1"))
	require.NoError(t, moveUsersSecret(c, target), "Sync sets the token on the Secret it reads")
}

func TestUsersSecretOf(t *testing.T) {
	t.Parallel()
	const source = credentialsTestInstance
	for name, tc := range map[string]struct {
		objs []client.Object
		want string
	}{
		"the source's cluster names its Secret": {
			objs: []client.Object{credentialsTestCluster("everest-secrets-my-pxc")},
			want: "everest-secrets-my-pxc",
		},
		"the source's cluster names none": {
			objs: []client.Object{credentialsTestCluster("")},
			want: "my-pxc-secrets",
		},
		"the source's cluster is gone": {
			want: "my-pxc-credentials",
		},
		"the source's cluster is gone, and left a Secret of a release before the rename": {
			objs: []client.Object{credentialsTestSecret("everest-secrets-my-pxc", "old")},
			want: "everest-secrets-my-pxc",
		},
		"the source's cluster is gone, and left both": {
			objs: []client.Object{
				credentialsTestSecret("everest-secrets-my-pxc", "old"), credentialsTestSecret("my-pxc-credentials", "new"),
			},
			want: "my-pxc-credentials",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := usersSecretOf(credentialsContext(t, tc.objs...), source)
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

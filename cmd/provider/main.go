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

// package main implements the provider for Percona Operator for MySQL based on Percona XtraDB Cluster
package main

import (
	"flag"
	"os"

	ctrl "sigs.k8s.io/controller-runtime"

	"github.com/openeverest/openeverest/provider-runtime/v2/reconciler"

	"github.com/openeverest/provider-percona-xtradb-cluster/internal/provider"
)

// main is the entry point for the provider.
func main() {
	var admission bool
	flag.BoolVar(&admission, "admission", true, "Serve the Instance admission webhook, with the serving certificate the chart mounts.")
	flag.Parse()

	l := ctrl.Log.WithName("setup")
	ctx := ctrl.SetupSignalHandler()

	pxc := provider.NewPXCProviderInterface()

	opts := []reconciler.ReconcilerOption{
		// Serve the health and readiness probes.
		reconciler.WithServer(reconciler.ServerConfig{Port: 8082}),
	}
	if admission {
		opts = append(opts, reconciler.WithAdmission())
	}

	r, err := reconciler.New(ctx, pxc, opts...)

	if err != nil {
		l.Error(err, "unable to create reconciler")
		os.Exit(1)
	}

	// Inject the manager's client so backup imports can read the
	// BackupStorage credentials, and Validate the PerconaXtraDBCluster an
	// Instance adopts.
	// TODO: change the way manager is configured so injection is not necessary.
	pxc.SetClient(r.GetManager().GetClient())

	// Remove the webhook configuration an earlier release let the operator
	// register, which outlives an uninstall.
	if err := r.GetManager().Add(provider.OperatorWebhookCleanup(r.GetManager())); err != nil {
		l.Error(err, "unable to add the operator webhook cleanup")
		os.Exit(1)
	}

	if err := r.Start(ctx); err != nil {
		l.Error(err, "unable to start reconciler")
		os.Exit(1)
	}
}

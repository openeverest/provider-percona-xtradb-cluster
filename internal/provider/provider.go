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
	"encoding/json"
	"fmt"
	"net"
	"net/url"

	backupv1 "github.com/openeverest/openeverest/api/v2/backup/v1"
	oecorev1 "github.com/openeverest/openeverest/api/v2/core/v1"
	monitoringv1 "github.com/openeverest/openeverest/api/v2/monitoring/v1"
	"github.com/openeverest/openeverest/provider-runtime/v2/controller"
	"github.com/openeverest/provider-percona-xtradb-cluster/definition"
	"github.com/openeverest/provider-percona-xtradb-cluster/definition/backupclasses"
	"github.com/openeverest/provider-percona-xtradb-cluster/definition/components"
	"github.com/openeverest/provider-percona-xtradb-cluster/internal/common"
	pxcv1 "github.com/percona/percona-xtradb-cluster-operator/pkg/apis/pxc/v1"
	"github.com/percona/percona-xtradb-cluster-operator/pkg/naming"
	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"
)

// defaultPXCLivenessProbe and the other defaultXxxProbe functions return the
// operator's own intended probe timings (see its PerconaXtraDBCluster
// setProbesDefaults): applied here, rather than left for the operator to
// fill in, because the operator only defaults a probe field that is exactly
// zero. A cluster adopted from Everest v1 (or any PerconaXtraDBCluster this
// provider did not create) can carry a non-zero, stale probe setting from
// whatever last applied it — e.g. a v1 LivenessProbes.timeoutSeconds of 450s,
// which was observed to let a liveness probe keep polling a still-starting
// mysqld for minutes instead of failing it quickly, prolonging an outage
// well past the normal rollout time. Setting the fields here every Sync
// makes this provider's field manager own them, so a server-side apply
// overwrites any such leftover rather than leaving it in place forever.
func defaultPXCLivenessProbe() corev1.Probe {
	return corev1.Probe{
		InitialDelaySeconds: pxcv1.DefaultInitialDelaySeconds,
		TimeoutSeconds:      5,
		FailureThreshold:    3,
		SuccessThreshold:    1,
	}
}

func defaultPXCReadinessProbe() corev1.Probe {
	return corev1.Probe{
		InitialDelaySeconds: 15,
		TimeoutSeconds:      15,
		PeriodSeconds:       30,
		FailureThreshold:    5,
		SuccessThreshold:    1,
	}
}

func defaultHAProxyLivenessProbe() corev1.Probe {
	return corev1.Probe{
		InitialDelaySeconds: 60,
		TimeoutSeconds:      5,
		PeriodSeconds:       30,
		FailureThreshold:    4,
		SuccessThreshold:    1,
	}
}

func defaultHAProxyReadinessProbe() corev1.Probe {
	return corev1.Probe{
		InitialDelaySeconds: 15,
		TimeoutSeconds:      1,
		PeriodSeconds:       5,
		FailureThreshold:    3,
		SuccessThreshold:    1,
	}
}

// defaultPasswordGenerationOptions are the operator's defaults without "$" and
// "?", which mysqld_exporter can't have in the monitor user's password:
//   - "$": PMM writes the password to the exporter's config file, where the
//     exporter expands "$name" as an environment variable
//     (https://github.com/prometheus/mysqld_exporter/issues/1004).
//   - "?": the exporter takes it for the start of its connection parameters
//     (https://github.com/prometheus/mysqld_exporter/pull/1143).
//
// Existing passwords do not change.
func defaultPasswordGenerationOptions() *pxcv1.PasswordGenerationOptions {
	return &pxcv1.PasswordGenerationOptions{
		Symbols:   "!#%&()*+,-.<=>@[]^_{}~",
		MinLength: 16,
		MaxLength: 20,
	}
}

// defaultSpec returns the default PerconaXtraDBClusterSpec for new instances.
func defaultSpec() pxcv1.PerconaXtraDBClusterSpec {
	return pxcv1.PerconaXtraDBClusterSpec{
		UpdateStrategy: pxcv1.SmartUpdateStatefulSetStrategyType,
		UpgradeOptions: pxcv1.UpgradeOptions{
			Apply:    "disabled",
			Schedule: "0 4 * * *",
		},
		VolumeExpansionEnabled:    true,
		PasswordGenerationOptions: defaultPasswordGenerationOptions(),
		PXC: &pxcv1.PXCSpec{
			PodSpec: &pxcv1.PodSpec{
				VolumeSpec: &pxcv1.VolumeSpec{
					PersistentVolumeClaim: &corev1.PersistentVolumeClaimSpec{
						Resources: corev1.VolumeResourceRequirements{
							Requests: corev1.ResourceList{},
						},
					},
				},
				Size:            defaultEngineReplicas,
				LivenessProbes:  defaultPXCLivenessProbe(),
				ReadinessProbes: defaultPXCReadinessProbe(),
			},
		},
		HAProxy: &pxcv1.HAProxySpec{
			PodSpec: pxcv1.PodSpec{
				Enabled:         true,
				Size:            defaultProxyReplicas,
				LivenessProbes:  defaultHAProxyLivenessProbe(),
				ReadinessProbes: defaultHAProxyReadinessProbe(),
			},
		},
	}
}

// applyEngineSizing sets the resources and storage of the PXC nodes from the
// engine component, on top of what defaultSpec put in pod. Unset resources
// mean no requests or limits. The size is left unset when the engine sets
// none, which only a legacy Instance does; see
// legacyEngineStorage.
func applyEngineSizing(pod *pxcv1.PodSpec, engine oecorev1.ComponentSpec) {
	pod.Resources = engineResources(engine)
	if engine.Storage == nil {
		return
	}
	if pod.VolumeSpec == nil {
		pod.VolumeSpec = &pxcv1.VolumeSpec{}
	}
	if pod.VolumeSpec.PersistentVolumeClaim == nil {
		pod.VolumeSpec.PersistentVolumeClaim = &corev1.PersistentVolumeClaimSpec{}
	}
	pvc := pod.VolumeSpec.PersistentVolumeClaim
	if pvc.Resources.Requests == nil {
		pvc.Resources.Requests = corev1.ResourceList{}
	}
	if !engine.Storage.Size.IsZero() {
		pvc.Resources.Requests[corev1.ResourceStorage] = engine.Storage.Size
	}
	if engine.Storage.StorageClass != nil && *engine.Storage.StorageClass != "" {
		pvc.StorageClassName = engine.Storage.StorageClass
	}
}

// engineReplicas returns the number of PXC nodes the Instance asks for, the
// provider's default when it does not say.
func engineReplicas(c *controller.Context) int32 {
	return replicasOrDefault(c.Instance().Spec.Components[common.ComponentEngine], defaultEngineReplicas)
}

// proxyReplicas returns the number of proxy pods the Instance asks for, the
// provider's default when it does not say.
func proxyReplicas(c *controller.Context) int32 {
	return replicasOrDefault(c.Instance().Spec.Components[common.ComponentProxy], defaultProxyReplicas)
}

func replicasOrDefault(component oecorev1.ComponentSpec, def int32) int32 {
	if component.Replicas != nil {
		return *component.Replicas
	}
	return def
}

func imageForComponentTypeVersion(spec *oecorev1.ProviderSpec, componentType, version string) string {
	ct, ok := spec.ComponentTypes[componentType]
	if !ok {
		return ""
	}
	for _, v := range ct.Versions {
		if v.Version == version {
			return v.Image
		}
	}
	return ""
}

func defaultImageForComponentType(spec *oecorev1.ProviderSpec, componentType string) string {
	if image := controller.GetDefaultImage(spec, componentType); image != "" {
		return image
	}
	ct, ok := spec.ComponentTypes[componentType]
	if !ok {
		return ""
	}
	for _, v := range ct.Versions {
		if v.Image != "" {
			return v.Image
		}
	}
	return ""
}

func backupImageForEngineVersion(spec *oecorev1.ProviderSpec, engineVersion string) string {
	if spec == nil || engineVersion == "" {
		return ""
	}

	for _, bundle := range spec.Versions {
		if bundle.Components[common.ComponentEngine] != engineVersion {
			continue
		}
		backupVersion := bundle.Components[common.ComponentBackup]
		if backupVersion == "" {
			continue
		}
		if image := controller.GetImageForVersion(spec, common.ComponentBackup, backupVersion); image != "" {
			return image
		}
	}

	return defaultImageForComponentType(spec, common.ComponentBackup)
}

func imageForBundledProxy(c *controller.Context, spec *oecorev1.ProviderSpec, proxyType string) (string, error) {
	selectedBundle := controller.EffectiveVersionBundleName(spec, c.Instance())
	if selectedBundle != "" {
		bundle, err := controller.ResolveVersionBundle(spec, selectedBundle)
		if err != nil {
			return "", err
		}
		if componentVersion, ok := bundle.Components[common.ComponentProxy]; ok {
			if image := imageForComponentTypeVersion(spec, proxyType, componentVersion); image != "" {
				return image, nil
			}
		}
	}

	return defaultImageForComponentType(spec, proxyType), nil
}

// SyncPXC creates or updates the PerconaXtraDBCluster resource based on the Instance spec.
func SyncPXC(c *controller.Context) error {
	l := log.FromContext(c.Context())
	l.Info("Syncing PXC cluster", "cluster", c.Name())

	defer l.Info("PXC cluster synced", "cluster", c.Name())

	// Before the restore check: a policy change must not wait for a restore.
	current, err := syncPVCFinalizers(c)
	if err != nil {
		return err
	}
	if current != nil && !current.DeletionTimestamp.IsZero() {
		// An earlier Instance of this name is still being torn down.
		return controller.WaitFor("previous PerconaXtraDBCluster is being deleted")
	}

	activeRestore, err := hasActiveRestoreForInstance(c, c.Namespace(), c.Name())
	if err != nil {
		return fmt.Errorf("check active restores for %q: %w", c.Name(), err)
	}
	if activeRestore {
		l.Info("Skipping PXC spec sync while restore is active", "cluster", c.Name())
		return nil
	}

	meta := c.ObjectMeta(c.Name())
	meta.Finalizers = clusterFinalizers(deletesVolumes(c.Instance()))
	pxc := &pxcv1.PerconaXtraDBCluster{
		ObjectMeta: meta,
		Spec:       defaultSpec(),
	}

	// Converge CRVersion onto the bundled operator only with the owner's
	// approval: the bump rolls the database one node at a time.
	crVersion, err := convergedCRVersion(c)
	if err != nil {
		return err
	}
	pxc.Spec.CRVersion = crVersion

	// Get the engine component spec
	engine, ok := c.Instance().Spec.Components[common.ComponentEngine]
	if !ok {
		return fmt.Errorf("instance spec has invalid %q component; this should be caught by Validate", common.ComponentEngine)
	}
	nodes := engineReplicas(c)
	pxc.Spec.PXC.Size = nodes
	applyEngineSizing(pxc.Spec.PXC.PodSpec, engine)
	applyScheduling(pxc.Spec.PXC.PodSpec, engine.SchedulingPolicy, naming.LabelsPXC(pxc))

	proxy, ok := c.Instance().Spec.Components[common.ComponentProxy]
	if !ok {
		return fmt.Errorf("instance spec has invalid %q component; this should be caught by Validate", common.ComponentProxy)
	}

	proxyType := proxyTypeOf(proxy)
	proxies := proxyReplicas(c)
	resources := proxyResources(proxy)

	if proxyType == common.ProxyTypeProxySQL {
		pxc.Spec.HAProxy = nil
		volumeSpec, err := proxySQLVolumeSpec(c, proxy, engine.Storage)
		if err != nil {
			return fmt.Errorf("configure ProxySQL storage: %w", err)
		}
		pxc.Spec.ProxySQL = &pxcv1.ProxySQLSpec{
			PodSpec: pxcv1.PodSpec{
				Enabled:    true,
				Size:       proxies,
				Resources:  resources,
				VolumeSpec: volumeSpec,
			},
		}
		applyScheduling(&pxc.Spec.ProxySQL.PodSpec, proxy.SchedulingPolicy, naming.LabelsProxySQL(pxc))
	} else {
		if pxc.Spec.HAProxy == nil {
			pxc.Spec.HAProxy = &pxcv1.HAProxySpec{}
		}
		pxc.Spec.HAProxy.Enabled = true
		pxc.Spec.HAProxy.Size = proxies
		pxc.Spec.HAProxy.Resources = resources
		pxc.Spec.ProxySQL = nil
		applyScheduling(&pxc.Spec.HAProxy.PodSpec, proxy.SchedulingPolicy, naming.LabelsHAProxy(pxc))
	}
	labelPods(c, pxc)

	applyServiceExpose(pxc, engine, proxy)

	var proxyReplicasPtr *int32
	if pxc.Spec.ProxySQLEnabled() {
		proxyReplicasPtr = &pxc.Spec.ProxySQL.Size
	}
	if pxc.Spec.HAProxyEnabled() {
		proxyReplicasPtr = &pxc.Spec.HAProxy.Size
	}
	pxc.Spec.Unsafe = unsafeFlags(&nodes, proxyReplicasPtr)

	spec, err := c.ProviderSpec()
	if err != nil {
		return err
	}

	engineConfig, cfgErr := engineConfigurationFromComponent(engine)
	if cfgErr != nil {
		return cfgErr
	}
	if engineConfig != "" {
		pxc.Spec.PXC.Configuration = engineConfig
	} else {
		pxc.Spec.PXC.Configuration = defaultConfigurationForEngine(nodes, &pxc.Spec.PXC.Resources)
	}
	// A single-node cluster's backup Job runs garbd to join the cluster and
	// take the SST, and if garbd crashes on exit instead of leaving cleanly
	// (a known upstream Galera arbitrator issue), the sole PXC node blocks
	// writes until it times the dead peer out of its view. Shorten the
	// timeout regardless of where the configuration came from: an explicit
	// engine configuration still carries this risk, and an Instance adopted
	// from a v1 cluster always sets one, inherited from v1's preset rather
	// than chosen by the user.
	if nodes == 1 {
		pxc.Spec.PXC.Configuration = withSingleNodeSuspectTimeout(pxc.Spec.PXC.Configuration)
	}

	tls, err := tlsParameters(c.Instance())
	if err != nil {
		return err
	}
	configureTLS(c, pxc, tls)
	if err := gateTLSToggle(c, pxc); err != nil {
		return fmt.Errorf("configure TLS: %w", err)
	}
	if err := gateTLSNames(c, pxc, tls); err != nil {
		return fmt.Errorf("configure TLS: %w", err)
	}
	// gateTLSToggle may have held the enable/disable change back: require
	// require_secure_transport only once TLS is actually enabled, or MySQL
	// would reject every connection.
	if tls.Mode == definition.TLSModeRequire && pxc.Spec.TLS.Enabled != nil && *pxc.Spec.TLS.Enabled {
		cfg, err := applyRequireSecureTransport(pxc.Spec.PXC.Configuration)
		if err != nil {
			return fmt.Errorf("configure TLS: %w", err)
		}
		pxc.Spec.PXC.Configuration = cfg
	}

	// Set the image: use the user-specified image if provided, otherwise resolve
	// from the version bundle (engine.Version is populated by the provider-runtime)
	// or fall back to the provider's default image.
	if engine.Image != "" {
		// User explicitly specified an image override.
		pxc.Spec.PXC.Image = engine.Image
	} else {
		if engine.Version != "" {
			pxc.Spec.PXC.Image = controller.GetImageForVersion(spec, common.ComponentEngine, engine.Version)
		}
		if pxc.Spec.PXC.Image == "" {
			pxc.Spec.PXC.Image = controller.GetDefaultImageForComponent(spec, common.ComponentEngine)
		}
	}
	pxc.Spec.PXC.ImagePullPolicy = corev1.PullIfNotPresent

	proxyImage := proxy.Image
	if proxyImage == "" && proxy.Version != "" {
		proxyImage = imageForComponentTypeVersion(spec, proxyType, proxy.Version)
	}
	if proxyImage == "" {
		proxyImage, err = imageForBundledProxy(c, spec, proxyType)
		if err != nil {
			return err
		}
	}
	switch proxyType {
	case common.ProxyTypeHAProxy:
		pxc.Spec.HAProxy.Image = proxyImage
	case common.ProxyTypeProxySQL:
		pxc.Spec.ProxySQL.Image = proxyImage
	default:
		return fmt.Errorf("unsupported proxy type %q", proxyType)
	}

	proxyConfig, cfgErr := proxyConfigurationFromComponent(proxy)
	if cfgErr != nil {
		return cfgErr
	}
	switch proxyType {
	case common.ProxyTypeHAProxy:
		pxc.Spec.HAProxy.Configuration = proxyConfig
	case common.ProxyTypeProxySQL:
		pxc.Spec.ProxySQL.Configuration = proxyConfig
	}

	if err := holdProxyPodTemplateForEngineRollout(c, pxc, proxyType); err != nil {
		return fmt.Errorf("stagger proxy rollout: %w", err)
	}

	if err := applyBackupSettings(c, pxc); err != nil {
		return err
	}

	usersSecretName := credentialsSecret(c.Name())
	if err := moveUsersSecret(c, usersSecretName); err != nil {
		return err
	}
	pxc.Spec.SecretsName = usersSecretName

	if err := applyMonitoring(c, pxc, spec); err != nil {
		return err
	}
	if err := syncMonitorCredential(c, usersSecretName); err != nil {
		return err
	}

	// When seeding from a DataSource, the target cluster's users secret must
	// contain the same credentials as the source cluster: the restored datadir
	// carries the source cluster's mysql user table, so a freshly generated
	// secret would leave the operator, proxy and monitoring users unable to
	// authenticate. Copy BEFORE applying the PXC CR so the operator never
	// initializes the secret with random passwords.
	if c.Instance().Spec.DataSource != nil {
		if err := ensureDataSourceCredentials(c, usersSecretName); err != nil {
			return err
		}
	}

	live := &pxcv1.PerconaXtraDBCluster{}
	switch err := c.Get(live, c.Name()); {
	case apierrors.IsNotFound(err):
		live = nil
	case err != nil:
		return fmt.Errorf("get current PerconaXtraDBCluster: %w", err)
	}
	if !hasEngineStorageSize(engine) {
		size, err := legacyEngineStorage(c, live)
		if err != nil {
			return err
		}
		pxc.Spec.PXC.VolumeSpec.PersistentVolumeClaim.Resources.Requests[corev1.ResourceStorage] = size
		// The runtime reports Validate's error as the SpecOutdated notice;
		// the log names the size to write.
		log.FromContext(c.Context()).Info(legacyStorageSizeMessage(size.String()),
			"reason", reasonStorageSizeRequired, "size", size.String())
	}
	backOffRejectedResize(live, pxc)

	if err := c.Apply(pxc); err != nil {
		return err
	}

	// Initial seeding from .spec.dataSource: gated on the engine being Ready.
	// The PXC restore job mounts the datadir PVC of the first engine pod and
	// reads the cluster's users secret, and a failed validation is terminal for
	// the PerconaXtraDBClusterRestore, so issuing it before the StatefulSet
	// exists fails the restore permanently. While the gate is not satisfied the
	// helper is not invoked, and the runtime reports that the Instance is still
	// being seeded.
	if c.Instance().Spec.DataSource != nil {
		current := &pxcv1.PerconaXtraDBCluster{}
		if err := c.Get(current, c.Name()); err != nil {
			// Cluster has not been created yet (first Sync). The next
			// reconcile after the PXC CR appears will re-enter this branch.
			return nil
		}
		if current.Status.Status != pxcv1.AppStateReady {
			c.SetDataSourceStatus(controller.DataSourceStatus{
				Done:    false,
				State:   controller.DataSourceStateWaiting,
				Reason:  oecorev1.ReasonDataSourceWaitingForCluster,
				Message: "waiting for PerconaXtraDBCluster to be Ready",
			})
			return nil
		}
		if _, err := c.ReconcileDataSource(); err != nil {
			return fmt.Errorf("reconcile data source: %w", err)
		}
	}

	return nil
}

// holdProxyPodTemplateForEngineRollout keeps the proxy's pod template
// (image, resources and probes) at whatever the running PerconaXtraDBCluster
// already has while the PXC nodes' own pod template is still rolling out.
// Without this, a change that touches both components — most notably the
// first Sync after an Instance adopts an existing cluster, which brings
// every pod template field this provider owns under its control at once —
// has the operator replace the proxy pod and the PXC pod in the same
// window. The new (or still running) proxy pod's pxc-monit sidecar, which
// only re-registers the PXC nodes it can reach, then loses them mid
// replacement and restarts, taking the whole proxy pod out of the Service
// endpoints on top of the two components' own, unavoidable outages.
// See https://github.com/openeverest/provider-percona-xtradb-cluster/issues/103.
//
// Holding the proxy template back until the PXC StatefulSet has fully rolled
// out its current one serializes the two rollouts instead: the proxy's own
// change applies, and the operator rolls its pod, only once PXC is stable
// again. It does nothing for a proxy not yet created (there is no earlier
// pod template to roll from) or once PXC has converged.
func holdProxyPodTemplateForEngineRollout(c *controller.Context, pxc *pxcv1.PerconaXtraDBCluster, proxyType string) error {
	var desired *pxcv1.PodSpec
	switch proxyType {
	case common.ProxyTypeHAProxy:
		desired = &pxc.Spec.HAProxy.PodSpec
	case common.ProxyTypeProxySQL:
		desired = &pxc.Spec.ProxySQL.PodSpec
	default:
		return nil
	}

	current := &pxcv1.PerconaXtraDBCluster{}
	if err := c.Get(current, c.Name()); err != nil {
		if apierrors.IsNotFound(err) {
			// A cluster being created for the first time has no earlier
			// pod template to hold either component back to.
			return nil
		}
		return fmt.Errorf("get current PerconaXtraDBCluster: %w", err)
	}

	var running *pxcv1.PodSpec
	switch proxyType {
	case common.ProxyTypeHAProxy:
		if current.Spec.HAProxy != nil {
			running = &current.Spec.HAProxy.PodSpec
		}
	case common.ProxyTypeProxySQL:
		if current.Spec.ProxySQL != nil {
			running = &current.Spec.ProxySQL.PodSpec
		}
	}
	if running == nil || !running.Enabled {
		// The proxy is being enabled for the first time; there is nothing
		// running yet for its pods to collide with.
		return nil
	}

	rolledOut, err := engineRolledOut(c, pxc)
	if err != nil {
		return err
	}
	if rolledOut {
		return nil
	}

	desired.Image = running.Image
	desired.ImagePullPolicy = running.ImagePullPolicy
	desired.Resources = running.Resources
	desired.LivenessProbes = running.LivenessProbes
	desired.ReadinessProbes = running.ReadinessProbes
	return nil
}

// engineRolledOut reports whether the PXC nodes' StatefulSet has picked up
// its latest pod template and every pod runs it and is ready. A cluster
// whose StatefulSet does not exist yet (its first Sync) counts as rolled
// out: there is nothing for a proxy change to collide with.
func engineRolledOut(c *controller.Context, pxc *pxcv1.PerconaXtraDBCluster) (bool, error) {
	set := &appsv1.StatefulSet{}
	if err := c.Get(set, pxc.Name+"-pxc"); err != nil {
		if apierrors.IsNotFound(err) {
			return true, nil
		}
		return false, fmt.Errorf("get PXC StatefulSet: %w", err)
	}
	st := set.Status
	return st.ObservedGeneration >= set.Generation &&
		st.UpdatedReplicas == st.Replicas &&
		st.ReadyReplicas == st.Replicas, nil
}

// ensureDataSourceCredentials copies the users secret the target Instance
// must start with when seeding from .spec.dataSource: from the source
// Instance's own secret when the source is one (Instance-origin Backup, or
// a PointInTime stream), or from .spec.userSecretRef when it is not (an
// External Backup has no source Instance to copy from, so the user must
// supply the credentials the restored datadir's mysql user table expects).
// This is idempotent: if the target secret already exists it is not
// overwritten, ensuring reconcile loops don't corrupt credentials.
func ensureDataSourceCredentials(c *controller.Context, targetSecretName string) error {
	// If the target secret already exists, we're done. Either a previous
	// reconcile created it, the user pre-provisioned it manually, or an
	// earlier Instance of this name retained it.
	targetSecret := &corev1.Secret{}
	if err := c.Get(targetSecret, targetSecretName); err == nil {
		return checkRetainedCredentials(c, targetSecret)
	}

	sourceSecretName, err := dataSourceSecretName(c)
	if err != nil || sourceSecretName == "" {
		// Without a source Secret, let Sync continue: ReconcileDataSource
		// surfaces an unresolved source as a condition, and the gate on the
		// cluster being Ready holds the restore.
		return err
	}

	sourceSecret := &corev1.Secret{}
	if err := c.Get(sourceSecret, sourceSecretName); err != nil {
		if apierrors.IsNotFound(err) {
			message := fmt.Sprintf("source credentials secret %q not found; the source Instance may have been deleted", sourceSecretName)
			c.SetDataSourceStatus(controller.DataSourceStatus{
				Done:    true,
				State:   controller.DataSourceStateFailed,
				Reason:  oecorev1.ReasonDataSourceFailed,
				Message: message,
			})
			return &controller.DataSourceConfigError{
				Reason:  oecorev1.ReasonDataSourceFailed,
				Message: message,
			}
		}
		return fmt.Errorf("get source credentials secret %q: %w", sourceSecretName, err)
	}

	newSecret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      targetSecretName,
			Namespace: c.Namespace(),
			Labels: map[string]string{
				"app.kubernetes.io/managed-by": "everest",
				"app.kubernetes.io/instance":   c.Name(),
			},
		},
		Data: sourceSecret.Data,
	}
	if err := c.Client().Create(c.Context(), newSecret); err != nil {
		if apierrors.IsAlreadyExists(err) {
			// Race: another reconcile beat us to it.
			return nil
		}
		return fmt.Errorf("create target credentials secret %q: %w", targetSecretName, err)
	}
	return nil
}

// dataSourceSecretName names the Secret holding the data source's credentials,
// "" when there is none or it cannot be resolved yet.
func dataSourceSecretName(c *controller.Context) (string, error) {
	if c.Instance().Spec.DataSource == nil {
		return "", nil
	}
	sourceInstanceName, err := dataSourceInstanceName(c)
	if err != nil {
		return "", err
	}
	switch {
	case sourceInstanceName != "":
		// The users Secret the source Instance's cluster reads.
		return usersSecretOf(c, sourceInstanceName)
	case c.Instance().Spec.UserSecretRef != nil:
		// An External Backup (or any source with no live Instance) has no
		// secret of its own to copy; the user names one directly instead.
		return c.Instance().Spec.UserSecretRef.Name, nil
	default:
		return "", nil
	}
}

// dataSourceInstanceName resolves the Instance whose data is being seeded from.
// A "Backup" source names it indirectly, through the referenced Backup CR's
// .spec.origin.instanceRef — present only for an Instance-origin Backup, not
// an External one, which has none; a "PointInTime" source names it directly
// (required by a CEL rule on Instance, since a new Instance has no stream of
// its own to default to). An empty name means the source is not resolvable
// yet, or resolves to no live Instance at all (an External Backup).
func dataSourceInstanceName(c *controller.Context) (string, error) {
	ds := c.Instance().Spec.DataSource
	switch ds.Type {
	case backupv1.DataSourceTypeBackup:
		if ds.Backup == nil || ds.Backup.BackupRef.Name == "" {
			return "", nil
		}
		srcBackup := &backupv1.Backup{}
		if err := c.Get(srcBackup, ds.Backup.BackupRef.Name); err != nil {
			if apierrors.IsNotFound(err) {
				return "", nil
			}
			return "", fmt.Errorf("get source Backup %q for credential copy: %w", ds.Backup.BackupRef.Name, err)
		}
		if srcBackup.Spec.Origin.InstanceRef == nil {
			// External-origin Backup: no source Instance to copy credentials from.
			return "", nil
		}
		return srcBackup.Spec.Origin.InstanceRef.Name, nil
	case backupv1.DataSourceTypePointInTime:
		if ds.PointInTime == nil || ds.PointInTime.Source.InstanceRef == nil {
			return "", nil
		}
		return ds.PointInTime.Source.InstanceRef.Name, nil
	default:
		return "", nil
	}
}

// unsafeFlags returns pxcv1.UnsafeFlags considering the given replicas configuration.
func unsafeFlags(replicas, proxyReplicas *int32) pxcv1.UnsafeFlags {
	const productionSafeReplsetSize = 3
	const productionSafeProxySize = 2

	flags := pxcv1.UnsafeFlags{}
	if replicas != nil && *replicas < productionSafeReplsetSize {
		flags.PXCSize = true
	}
	if proxyReplicas != nil && *proxyReplicas < productionSafeProxySize {
		flags.ProxySize = true
	}

	return flags
}

// CleanupPXC handles deletion of the PXC cluster.
func CleanupPXC(c *controller.Context) error {
	l := log.FromContext(c.Context())
	l.Info("Cleaning up PXC cluster", "cluster", c.Name())

	// The operator decides the volumes' fate from the finalizers, and Sync
	// no longer runs once deletion has started.
	if _, err := syncPVCFinalizers(c); err != nil {
		return err
	}
	pxc := &pxcv1.PerconaXtraDBCluster{
		ObjectMeta: c.ObjectMeta(c.Name()),
	}
	if err := c.Delete(pxc); err != nil {
		return err
	}

	l.Info("PXC cluster cleaned up", "cluster", c.Name())

	return nil
}

// PXCProvider implements the ProviderInterface.
type PXCProvider struct {
	controller.BaseProvider
	// client is injected separately from BaseProvider (see SetClient)
	// because BackupImporter.ImportBackups and Validate are called by the
	// runtime outside any Context: ImportBackups has no other way to read
	// a BackupStorage's credentials, nor Validate the PerconaXtraDBCluster
	// an Instance adopts (see validateEngineConfiguration).
	client client.Client
}

// SetClient injects the Kubernetes client into the provider.
// Must be called after reconciler.New() and before r.Start().
// TODO: this is not great, change the way manager is configured
// so injection is not necessary.
func (p *PXCProvider) SetClient(c client.Client) {
	p.client = c
}

// NewPXCProviderInterface creates a new PXC provider.
// The provider name must match the Provider CR name so the runtime
// can automatically fetch schemas and version metadata from it.
func NewPXCProviderInterface() *PXCProvider {
	p := &PXCProvider{}

	p.BaseProvider = controller.BaseProvider{
		ProviderName: "percona-xtradb-cluster",
		SchemeFuncs: []func(*runtime.Scheme) error{
			pxcv1.SchemeBuilder.AddToScheme,
			// Sync lists MonitoringBindings and the conformance harness's scheme has only these.
			monitoringv1.SchemeBuilder.AddToScheme,
			backupv1.SchemeBuilder.AddToScheme,
			// StatefulSets are read to tell whether the cluster has rolled out.
			appsv1.AddToScheme,
			// The operator's webhook configuration is removed at start-up.
			admissionregistrationv1.AddToScheme,
		},
		WatchConfigs: []controller.WatchConfig{
			// Watch owned PXC resources - only trigger on spec changes
			controller.WatchOwned(&pxcv1.PerconaXtraDBCluster{}),
			// Watch operator backups so the PITR window published by
			// BackupStorageStatuses refreshes as the operator stamps
			// latestRestorableTime and the PITRReady condition on them.
			// Operator backups are not owned by the Instance, so map them to
			// the parent via spec.pxcCluster.
			controller.WatchExternal(&pxcv1.PerconaXtraDBClusterBackup{},
				handler.EnqueueRequestsFromMapFunc(enqueueOperatorBackupInstance()),
			),
			// Watch Restores so the Instance stops reporting a restore as soon
			// as one reaches a terminal state. The engine usually reports ready
			// before the Restore CR does, so without this the Instance would
			// keep reporting it until an unrelated event arrived.
			controller.WatchExternal(&backupv1.Restore{},
				handler.EnqueueRequestsFromMapFunc(enqueueRestoreInstance()),
			),
			// Watch the cluster's StatefulSets: the Instance has converged
			// only once they have rolled out, which the operator's own status
			// can report too early. They are owned by the
			// PerconaXtraDBCluster, so map them by their controller.
			controller.WatchExternal(&appsv1.StatefulSet{},
				handler.EnqueueRequestsFromMapFunc(enqueueStatefulSetInstance()),
			),
		},
	}
	p.SetShippedBackupClasses(backupclasses.Shipped())

	return p
}

// Sync ensures all resources exist and are configured correctly.
func (p *PXCProvider) Sync(c *controller.Context) error {
	return SyncPXC(c)
}

// Status reports what the provider observes about the cluster.
func (p *PXCProvider) Status(c *controller.Context) (controller.Status, error) {
	return StatusPXC(c)
}

// Cleanup handles deletion of the cluster and any necessary cleanup.
func (p *PXCProvider) Cleanup(c *controller.Context) error {
	return CleanupPXC(c)
}

// buildConnectionDetails reads the PXC Users secret and combines it with host info
// to produce a set of well-known connection details.
func buildConnectionDetails(c *controller.Context, pxc *pxcv1.PerconaXtraDBCluster) (controller.ConnectionDetails, error) {
	// The Secret the cluster reads, which Sync names; credentialsSecret
	// until the cluster has its spec.
	secretName := pxc.Spec.SecretsName
	if secretName == "" {
		secretName = credentialsSecret(c.Name())
	}
	secret := &corev1.Secret{}
	if err := c.Get(secret, secretName); err != nil {
		return controller.ConnectionDetails{}, fmt.Errorf("failed to get credentials secret %s: %w", secretName, err)
	}

	// Adjust key names if your users secret uses different keys.
	username := "root"
	passBytes, ok := secret.Data["root"]
	if !ok {
		return controller.ConnectionDetails{}, fmt.Errorf("credentials secret %s missing %q key", secretName, "root")
	}
	password := string(passBytes)
	host := pxc.Status.Host
	if host == "" {
		// Fallback service name pattern if status host is not populated yet.
		host = fmt.Sprintf("%s-pxc.%s.svc", c.Name(), c.Namespace())
	}
	port := "3306"

	ca, tlsRequired, err := tlsConnection(c)
	if err != nil {
		return controller.ConnectionDetails{}, err
	}

	u := &url.URL{
		Scheme: "mysql",
		Host:   net.JoinHostPort(host, port),
		Path:   "/",
		User:   url.UserPassword(username, password),
	}
	q := u.Query()
	q.Set("tls", fmt.Sprintf("%t", tlsRequired))
	u.RawQuery = q.Encode()

	details := controller.ConnectionDetails{
		Type:     "mysql",
		Provider: "percona-xtradb-cluster",
		Host:     host,
		Port:     port,
		Username: username,
		Password: password,
		URI:      u.String(),
	}
	if len(ca) > 0 {
		// Clients verify the cluster's certificate against this CA; the
		// operator's own CA is not publicly trusted.
		details.AdditionalProperties = map[string]string{caKey: string(ca)}
	}

	return details, nil
}

// Compile-time interface checks
var _ controller.ProviderInterface = (*PXCProvider)(nil)
var _ controller.WatchProvider = (*PXCProvider)(nil)

func engineConfigurationFromComponent(component oecorev1.ComponentSpec) (string, error) {
	if component.Parameters == nil || len(component.Parameters.Raw) == 0 {
		return "", nil
	}
	cfg := &components.PXCParameters{}
	if err := json.Unmarshal(component.Parameters.Raw, cfg); err != nil {
		return "", fmt.Errorf("decode engine component parameters: %w", err)
	}
	return cfg.Configuration, nil
}

// proxyConfigurationFromComponent extracts the raw proxy configuration text
// from a component's parameters, if any. Unlike the engine component's
// configuration, this is passed through verbatim rather than parsed, since
// the operator applies it as raw config file content (haproxy.cfg or
// proxysql.cnf, depending on the selected proxy type).
func proxyConfigurationFromComponent(proxy oecorev1.ComponentSpec) (string, error) {
	if proxy.Parameters == nil || len(proxy.Parameters.Raw) == 0 {
		return "", nil
	}
	cfg := &components.ProxyParameters{}
	if err := json.Unmarshal(proxy.Parameters.Raw, cfg); err != nil {
		return "", fmt.Errorf("decode %q component parameters: %w", common.ComponentProxy, err)
	}
	return cfg.Configuration, nil
}

func applyServiceExpose(pxc *pxcv1.PerconaXtraDBCluster, engine, proxy oecorev1.ComponentSpec) {
	if expose := buildServiceExpose(engine.Service); expose != nil {
		pxc.Spec.PXC.Expose = *expose
	}

	expose := buildServiceExpose(proxy.Service)
	if expose == nil {
		return
	}
	switch {
	case pxc.Spec.HAProxyEnabled():
		pxc.Spec.HAProxy.ExposePrimary = *expose
	case pxc.Spec.ProxySQLEnabled():
		pxc.Spec.ProxySQL.Expose = *expose
	}
}

func buildServiceExpose(svc *oecorev1.Service) *pxcv1.ServiceExpose {
	if svc == nil {
		return nil
	}

	expose := &pxcv1.ServiceExpose{
		Type: svc.Type,
	}
	if len(svc.Annotations) > 0 {
		expose.Annotations = svc.Annotations
	}
	if svc.Type == corev1.ServiceTypeLoadBalancer {
		ranges := svc.LoadBalancerSourceRanges.NormalizedSourceRanges()
		if len(ranges) > 0 {
			expose.LoadBalancerSourceRanges = []string(ranges)
		}
	}
	return expose
}

# Percona XtraDB Cluster Provider

[![CI](https://github.com/openeverest/provider-percona-xtradb-cluster/actions/workflows/ci.yaml/badge.svg?branch=main)](https://github.com/openeverest/provider-percona-xtradb-cluster/actions/workflows/ci.yaml)
[![Go Reference](https://pkg.go.dev/badge/github.com/openeverest/provider-percona-xtradb-cluster.svg)](https://pkg.go.dev/github.com/openeverest/provider-percona-xtradb-cluster)
[![License](https://img.shields.io/badge/license-Apache%202.0-blue)](LICENSE)

Run **MySQL, clustered with Percona XtraDB Cluster**, on Kubernetes through
[OpenEverest](https://github.com/openeverest/openeverest), backed by the
[Percona Operator for MySQL](https://github.com/percona/percona-xtradb-cluster-operator).

## What this is

OpenEverest providers translate a single, technology-agnostic `Instance` custom resource into
the native custom resources of an upstream Kubernetes operator — for databases, but equally
for caches, message queues, object storage, or model-serving runtimes. This repository is the
provider for **Percona XtraDB Cluster**: it owns the technology-specific knowledge —
topologies, versions, parameters, backup wiring — so that users, the API server, and the UI
stay technology-agnostic.

> [!IMPORTANT]
> **This provider is not standalone.** It requires an OpenEverest installation (core CRDs and
> controller) in the cluster. Installing this chart on its own does nothing.
> See [Install OpenEverest](https://openeverest.io/documentation/current/quick-install.html).

```mermaid
flowchart LR
    U([User / API / UI]) -->|creates| I["Instance<br/>core.openeverest.io"]
    I --> P["provider-percona-xtradb-cluster<br/>(this repository)"]
    P -->|reconciles into| O["PerconaXtraDBCluster<br/>pxc.percona.com/v1"]
    O --> W["Percona Operator for MySQL"]
    W --> R[("Workloads, Services,<br/>Secrets, PVCs")]
    P -->|status, endpoints,<br/>credentials| I
```

The provider watches `Instance` resources whose `spec.providerRef.name` is
`percona-xtradb-cluster`, and reports workload health back onto `Instance.status`. It never
manages pods directly — all lifecycle work is delegated to the operator.

## Compatibility

| provider-percona-xtradb-cluster | OpenEverest | Percona Operator for MySQL | Kubernetes |
|---|---|---|---|
| `1.0.x` | `2.0.0` | `1.20.x` | `1.35`+ |
| `0.7.x` | `2.0.0-rc.1` | `1.20.x` | `1.35`+ |
| `0.6.x` | `2.0.0-alpha.2` | `1.20.x` | `1.35`+ |
| `0.5.x` | `2.0.0-alpha.1` | `1.20.x` | `1.32` – `1.34` |
| `0.4.x` | `2.0.0-dev.4` | `1.20.x` | `1.30` – `1.34` |
| `0.3.x` | `2.0.0-dev.4` | `1.20.x` | `1.30` – `1.34` |
| `0.2.x` | `2.0.0-dev.3` | `1.20.x` | `1.30` – `1.34` |
| `0.1.x` | `2.0.0-dev.2` | `1.20.x` | `1.30` – `1.34` |

## Capabilities

What you can do to a running instance through the `Instance` API. Upgrading the
provider itself is covered under [Installation](#installation).

| Capability | Status | Notes |
|---|---|---|
| Provisioning | ✅ | |
| Horizontal scaling | ✅ | `spec.components.<name>.replicas` |
| Vertical scaling (CPU / memory) | ✅ | `spec.components.<name>.resources` |
| Version upgrades | ✅ | of the deployed MySQL version — change `spec.version`; see [Versions](#versions) |
| Custom configuration | ✅ | `my.cnf` via the engine component's `configuration` parameter |
| Exposure | ✅ | `spec.components.<name>.service.type`: `ClusterIP` (default), `LoadBalancer` or `NodePort`, for `engine` and `proxy` independently. `proxy.service` controls how clients reach HAProxy/ProxySQL and is how most clients should connect; `engine.service` exposes the PXC members' own Service directly, bypassing the proxy, for clients that need a direct connection to a specific node. `service.annotations` and, for `LoadBalancer`, `service.loadBalancerSourceRanges` are also supported on both, and are exposed in the UI as well, under **Proxy** and **Advanced configuration** respectively |
| Monitoring | ✅ | `spec.monitoring.destinations[]`: PMM rendered by the provider; HAProxy and `mysqld_exporter` endpoints, and the `monitor` user for agents that log in, for other monitoring classes, see [Monitoring](#monitoring) |
| TLS | ✅ | on by default; generated, cert-manager or your own certificates — see [TLS](#tls) |

Stateful workloads additionally report:

| Capability | Status | Notes |
|---|---|---|
| Persistent storage | ✅ | `spec.components.engine.storage` |
| Storage expansion | ✅ | when the StorageClass allows volume expansion |
| Backups (on demand) | ✅ | operator-native (`executionMode: ProviderManaged`) via Percona XtraBackup |
| Backups (scheduled) | ✅ | per-storage schedules on `spec.backup.storages[].schedules[]` |
| Point-in-time recovery | ✅ | one storage may enable PITR. An in-place restore closes the recovery window, so take a new backup after restoring; until it completes, `status.backup.storages[].pitr` is `Unavailable` with the reason `BackupRequired`. Keep the `Restore` until then: the provider reads from it that the older backups no longer qualify |
| Restore | ✅ | in place, and into a new Instance via `spec.dataSource` |

## Installation

The provider chart is published as an OCI artifact to GitHub Container Registry:

```bash
helm install provider-percona-xtradb-cluster \
  oci://ghcr.io/openeverest/charts/provider-percona-xtradb-cluster \
  --version 1.0.0 \
  --namespace everest-system
```

- The Percona Operator for MySQL is bundled as a chart dependency and is installed
  automatically.
- The chart records the OpenEverest it is built for, and the install fails, before anything
  is applied, when the OpenEverest in the cluster does not serve it. The error names the
  OpenEverest the chart needs; to install anyway on the OpenEverest the cluster runs, set
  `compatibility.acknowledge.coreVersion` to its version, as the error says. It also holds
  on the later OpenEverest releases that keep the same contract, such as patch releases.
- The chart sets no annotation for any tool itself: `openeverest.annotations` adds
  annotations to the `Provider` and `BackupClass`. Under Argo CD, with
  `argocd.argoproj.io/sync-wave: "-1"` for example, they sync before the provider and the
  bundled operator, so an OpenEverest that refuses them stops the sync before anything starts.
- The chart registers an admission webhook, so an invalid `Instance` is rejected when it is
  written, with every error and its field path. Its serving certificate is generated by the
  chart and kept across upgrades; set `admission.certManager.enabled=true` to have
  cert-manager issue it, or supply one through `admission.certs`. If the provider is down,
  writes are admitted and the `Instance` reports the errors in its `Ready` condition. A
  missing object the `Instance` names, such as its user Secret, is never a reason to reject
  it: `kubectl` prints a warning, and the `Instance` reports it once created.

To install from a checkout instead, `make helm-install` builds the chart dependencies
and installs it against your current kube context.

Upgrade and uninstall:

```bash
helm upgrade provider-percona-xtradb-cluster \
  oci://ghcr.io/openeverest/charts/provider-percona-xtradb-cluster --version 1.0.0
helm uninstall provider-percona-xtradb-cluster --namespace everest-system
```

Uninstalling the chart does **not** delete running `Instance` resources or their data.
Deleting an `Instance` does delete its data, unless it asks to keep it — see [Data retention](#data-retention).

## Usage

Verify that the provider registered itself:

```bash
kubectl get providers.core.openeverest.io percona-xtradb-cluster
```

Create an instance:

```yaml
apiVersion: core.openeverest.io/v1
kind: Instance
metadata:
  name: my-instance
spec:
  providerRef:
    name: percona-xtradb-cluster
  components:
    engine:
      storage:
        size: 25Gi
    proxy: {}
```

Component names are defined by this provider — see [definition/provider.yaml](definition/provider.yaml).
Both components are required, and so is `engine.storage.size`; everything else in them is
optional. `spec.version` and `spec.topology` are optional too. More examples live in
[examples/](examples/).

### Defaults and presets

The provider never picks capacity for you: CPU, memory and the engine's storage size come from
the `Instance`. Left unset, `resources` means no requests or limits. It defaults only the
shape of the cluster:

| Field | Default |
|---|---|
| `engine.replicas` | 3 |
| `proxy.type` | `haproxy` (or `proxysql`) |
| `proxy.replicas` | 3 |
| `proxy.storage.size` | 2Gi, ProxySQL's volume; HAProxy has none |
| `engine.schedulingPolicy`, `proxy.schedulingPolicy` | prefer putting the component's pods on different nodes (`kubernetes.io/hostname`); a single-node cluster still runs them all |

The chart ships a default `ClusterInstancePreset`, `pxc-cluster` (`default: true` in the chart
values), with v1's "small" size: 3 nodes with limits of 1 CPU and 3Gi memory and 25Gi of
storage, behind 3 HAProxy pods with limits of 200m CPU and 200Mi memory. The chart names it in
the Provider's `spec.topologies.cluster.defaultPreset`, and the UI pre-fills the same values.
Change or add presets under `presets` in the chart values.

Rules for setting them:

- `resources: {}` is the same as leaving `resources` unset. `schedulingPolicy: {}` means no affinity or spread constraints, where unset gets the placement above.
- Set `engine.resources` must include `limits.memory`, so the PXC nodes never run without a memory limit by accident. No request may exceed its limit.
- Without a memory limit the PXC nodes get a minimal `my.cnf` (a 128M buffer pool); with one, it is sized from the limit.
- A `proxysql` proxy whose memory is bounded needs at least 1G: its memory limit, or its memory request when it sets no limit. HAProxy's sizing, such as the preset's 200Mi, is too small for it. Without either, ProxySQL may use what it needs.
- `storage.type` can only be `Persistent`, the default: the provider declares no `Ephemeral` storage, so OpenEverest refuses it. A `Persistent` storage needs a `size`, so `storage: {}` is refused.
- `engine.storage.size` can't be below the size the volumes are provisioned with.
- An `Instance` created before `engine.storage.size` was required may still lack it. Its volumes keep the size they have and are never resized, and it stays `Ready` with a `SpecOutdated` notice that asks for the size. `status.components[engine].storage.size` shows the size to write. OpenEverest still admits a change that leaves its `storage` as it is, but applies it only once the `Instance` sets the size.

Watch it come up and read the connection details:

```bash
kubectl get instance my-instance -w
kubectl get instance my-instance -o jsonpath='{.status.connection}'
```

Credentials are in the secret named by `.status.connection.credentialsSecretRef`.

### Status

The provider reports what it observes, and OpenEverest derives the `Instance` conditions from
it the same way for every provider.

| Condition | What this provider reports |
|---|---|
| `Available` | `True` while the PXC nodes, and the HAProxy or ProxySQL pods in front of them, each have a pod the operator counts as ready in the `PerconaXtraDBCluster` status. Otherwise `False`, with reason `NoNodeReady` or `NoProxyReady`. The operator counts only the nodes that run the latest pod template, so early in a rolling update, before the first node has restarted, it is `Unknown` (`ReadyNodesNotCounted`) rather than `False`. It is `False` while a restore runs or the cluster is paused. |
| `Ready` | `True` once the cluster runs what the `Instance` asks for: the operator reports it ready for the latest generation of the `PerconaXtraDBCluster`, and every StatefulSet runs its latest pod template. Until then the message says what is being waited for. |
| `Restoring` | `True` while a `Restore` of the `Instance` runs, or a `PerconaXtraDBClusterRestore` created on the operator directly, and while a new `Instance` is seeded from `spec.dataSource`. |
| `Upgrading` | `True` while a new engine image rolls out. |
| `StorageResizing` | `True` while the operator grows the volumes of the PXC nodes. |

The connection details Secret is written the first time the database is available, and kept
current while a change rolls out.

Each component reports `desiredReplicas`, the pods it will have once the cluster runs the `Instance`'s current spec, defaults included: `engine` counts the PXC nodes (3 unless set), `proxy` the HAProxy or ProxySQL pods (3 unless set), and `backup`, which has no pods of its own, is not reported.

A problem makes the `Instance` not `Ready`, with a reason that says what is wrong:

| Reason | Cause |
|---|---|
| `PausedOutsideOpenEverest` | `spec.pause` is set on the `PerconaXtraDBCluster`, and neither a restore nor turning TLS on or off, for which the operator pauses the cluster itself, explains it. Nothing but unsetting it there starts the database again. |
| `PausedAfterFailedRestore` | Same as above, except a `PerconaXtraDBClusterRestore` for this cluster is in its terminal `RestoreFailed` state: its prepare job (e.g. OOMKilled) paused the cluster and the operator never unpauses it on failure. Unsetting `spec.pause` there starts the database again. |
| `AuthenticationFailed` | MySQL rejects the operator's credentials, for example because the users Secret does not match the data. |
| `ConfigurationRejected` | The operator refuses the cluster's configuration. |
| `TLSCertificatesNotReady` | The operator cannot get the cluster's certificates. |
| `ResizeFailed`, `QuotaExceeded` | The volumes of the PXC nodes could not be grown. |
| `StorageResizeRejected` | The operator rejected the requested volume size, for example because the StorageClass can't expand volumes, and the provider keeps the current size instead of asking again. The message names the size to set to clear it. |
| `CrashLoopBackOff`, `ImagePullBackOff`, `Unschedulable` | A pod the operator waits for during a rolling update cannot start. |
| `EngineError` | Any other error the operator reports; the message quotes it. |

Some operator errors are not problems, because the operator retries them on its next pass: a pod that takes longer than the operator's wait limit to restart, a write that conflicted with another one, an exec into a binlog collector pod that is being replaced, and a smart update that cannot reach the HAProxy or ProxySQL pods while they are being replaced. While one lasts, the `Instance` waits and says so. One that lasts 10 minutes is reported as a problem after all, from the operator's error condition: the operator keeps the first error until a pass succeeds, so by then its passes may be failing for another reason.

What the provider cannot know:

- **Availability is as old as the operator's last pass over the cluster.** The ready counts
  are recorded then, and kept when a pass fails.
- **Operator errors are recognised by fragments of their message.** The operator has no error
  codes, so a reworded message falls back to `EngineError`. The operator records only the
  first error after a successful pass, so a later, different one shows the earlier message
  until a pass succeeds.
- **An operator error is never a terminal problem**, because the operator does not say which
  generation it is about. `StorageResizeRejected` is the exception: the provider records the
  size it asked for, and the operator reverting it can only mean a rejection.
- **`Upgrading` is best effort.** It is inferred from the image the nodes run, which the
  operator records only once they all run the latest pod template.

## Topologies

<!-- BEGIN GENERATED: topologies -->
| Topology | Default | Description |
|---|---|---|
| `cluster` | ✅ | Galera cluster: 3 `engine` members by default, fronted by 3 `proxy` replicas |
<!-- END GENERATED: topologies -->

The `proxy` component defaults to HAProxy; ProxySQL images are also catalogued.

## Versions

<!-- BEGIN GENERATED: versions -->
| Version bundle | Default | pxc | backup (XtraBackup) |
|---|---|---|---|
| `8.4.8` | ✅ | `8.4.8-8.1` | `8.4.0-5.1` |
| `8.4.7` | | `8.4.7-7.1` | `8.4.0-5.1` |
| `8.4.5` | | `8.4.5-5.1` | `8.4.0-5.1` |
| `8.0.45` | | `8.0.45-36.1` | `8.0.35-35.1` |
| `8.0.44` | | `8.0.44-35.1` | `8.0.35-35.1` |
| `8.0.42` | | `8.0.42-33.1` | `8.0.35-35.1` |
| `8.0.41` | | `8.0.41-32.1` | `8.0.35-35.1` |
| `8.0.39` | | `8.0.39-30.1` | `8.0.35-35.1` |
| `5.7.44` | | `5.7.44-31.65` | `2.4.29` |
| `5.7.42` | | `5.7.42-31.65` | `2.4.29` |
| `5.7.39` | | `5.7.39-31.61` | `2.4.29` |
| `5.7.36` | | `5.7.36-31.55` | `2.4.29` |
| `5.7.34` | | `5.7.34-31.51` | `2.4.29` |
<!-- END GENERATED: versions -->

Source of truth: [definition/versions.yaml](definition/versions.yaml).

MySQL only supports upgrading one major version at a time (5.7 → 8.0 → 8.4), and the operator
must already support the target version — upgrade the provider chart first.

## Configuration

- **Chart values:** [charts/provider-percona-xtradb-cluster/values.yaml](charts/provider-percona-xtradb-cluster/values.yaml)
- **Instance parameters:** per-component and per-topology `parameters` schemas, defined under
  [definition/](definition/) and published on the `Provider` resource
  (`kubectl get provider percona-xtradb-cluster -o yaml`). The provider rejects an Instance
  that does not match them, and the UI checks the form against them as you type.

The technology-specific knobs worth knowing about:

| Parameter | Applies to | Purpose |
|---|---|---|
| `configuration` | `engine` | Raw `my.cnf` configuration passed to the operator. Rejected if it sets `innodb_buffer_pool_size` bigger than the engine's own memory limit (or request, absent a limit): the cluster itself can run like that, since InnoDB only grows into the buffer pool lazily, but a restore's prepare job allocates it upfront and gets OOMKilled by it. The one exception is a cluster that already runs like that, such as one adopted from OpenEverest v1, whose preset pairs a 1.3Gi buffer pool with every memory limit below 8Gi: when the `PerconaXtraDBCluster` of the Instance's name already has a buffer pool at least as big under a memory limit no bigger, the Instance is admitted with a warning (also recorded as a `ValidationWarning` Event on it), and every restore into the cluster fails before it starts, leaving the cluster running, until the buffer pool is lowered or the memory limit raised. A bigger buffer pool or a smaller memory limit than the cluster runs is still rejected. |
| `storageReclaimPolicy` | `engine` | `Delete` (default) or `Retain` — see [Data retention](#data-retention). |
| `tls` | instance-wide (`spec.parameters.tls`) | TLS mode and certificate source — see [TLS](#tls) |

### Data retention

The engine component's `storageReclaimPolicy` parameter controls what happens to all of the
Instance's volumes (PXC and ProxySQL) when the Instance is deleted. It can be changed at
any time.

| Value | Behaviour |
|---|---|
| `Delete` (default) | The PVCs are deleted with the Instance, along with the Secrets `<name>-credentials` and `internal-<name>` that hold the database passwords. |
| `Retain` | The PVCs and those Secrets are kept. |

```yaml
spec:
  components:
    engine:
      type: pxc
      parameters:
        storageReclaimPolicy: Retain
```

With `Retain`, a new Instance with the same name in the same namespace starts on the retained volumes.
Keep the two Secrets with them: without the passwords the data cannot be started. Give it
at least the same storage size and a MySQL version that can open the data. Such an Instance
cannot be seeded with `spec.dataSource` from data with other passwords. To start empty,
delete the retained PVCs and both Secrets first. TLS Secrets are kept under either value.

### Monitoring

An Instance sends monitoring data to the `MonitoringDestination`s listed in
`spec.monitoring.destinations[]`; each destination belongs to the class of an installed
monitoring extension.

- **PMM** (`pmm` class): the provider renders the operator's `spec.pmm` from the
  destination (server `parameters.url`, PMM 3 service account token under `token` in the
  credentials Secret of its `ServiceAccountToken` authentication mode) and the agent image
  of the class. The entry's `parameters.resources` override the PMM client requests sized
  from the engine memory. The destination's and the entry's parameters are decoded with the
  pmm contract module (`github.com/openeverest/monitoring-pmm/api`): a parameter it does not
  know, or a url with a path, fails rendering (Configured `RenderFailed`) instead of being
  ignored. Metrics in PMM carry `namespace` and
  `core_openeverest_io_instance` labels, plus `core_openeverest_io_component=proxy` on
  ProxySQL; HAProxy metrics are not labelled: the operator does not let the provider set
  their `pmm-admin` flags. The operator runs the PMM client with
  `PMM_AGENT_SERVER_INSECURE_TLS=1`, so it never verifies the PMM server certificate,
  whatever the destination's `spec.tls` says; the binding reports this as Configured with
  reason `AgentTLSNotVerified`.
- **Classes that scrape metrics** (Prometheus, VictoriaMetrics, …): while one is bound the
  provider runs a `mysqld_exporter` sidecar on the MySQL pods (adding or removing it restarts
  them one at a time); it connects as the operator's `monitor` user. Once the cluster is
  Ready the exporter and HAProxy's own `/metrics` endpoint are published in
  `status.monitoring.sources`.
- **Classes whose agents log in** (Releem, …): while one is bound, the provider copies the
  operator's `monitor` user (the one PMM uses: `SELECT`, `PROCESS`, `REPLICATION CLIENT`,
  `SUPER` and `RELOAD` on `*.*`) into `<instance>-monitoring-monitor`, a
  `kubernetes.io/basic-auth` Secret owned by the Instance, and publishes it under the
  `monitor` credential profile with one connection endpoint for the PXC nodes (container
  `pxc`, port `mysql`, TLS required when `tls.mode` is `requireTLS`). The users Secret also
  holds root, so it is never published itself. Every Sync copies the current password, and
  the copy is deleted once no listed destination needs it. Nothing restarts.

Some `monitor` passwords break the metrics exporter: MySQL metrics are missing and `mysql_up` is
0, while the Instance is Ready. With PMM it is a `$`
([mysqld_exporter#1004](https://github.com/prometheus/mysqld_exporter/issues/1004)); with
classes that scrape metrics it is a `?`
([mysqld_exporter#1143](https://github.com/prometheus/mysqld_exporter/pull/1143)). Generated
passwords contain neither, but those of clusters created with v0.7.0 or earlier may. To fix
one, change the `monitor` key in the `<instance>-credentials` Secret, then restart the MySQL
pods one at a time: the exporter reads the password only at start.

### TLS

TLS is on by default. Configure it with the instance-wide `tls` parameter:

```yaml
spec:
  parameters:
    tls:
      mode: requireTLS                 # preferTLS (default) | requireTLS | disabled
      # Pick one certificate source, or neither to have certificates issued:
      certificateSecretName: my-tls    # tls.crt, tls.key and ca.crt
      internalCertificateSecretName: my-tls-internal  # optional; members only
      issuer:                          # cert-manager
        name: corp-ca
        kind: ClusterIssuer            # Issuer (default) | ClusterIssuer
        group: cert-manager.io         # default; the group of an external issuer
      additionalNames:                 # DNS names clients use, besides the in-cluster ones
        - mydb.company.com
```

- **`preferTLS`** encrypts traffic between members and lets clients choose; **`requireTLS`**
  does the same and additionally sets `require_secure_transport=ON` in the engine's
  `my.cnf`, rejecting clients that don't use TLS. The operator can switch between
  `preferTLS` and `requireTLS` and toggle TLS on or off on a running cluster — it briefly
  pauses it to do so, so turning TLS on or off holds for the
  `pxc-tls-toggle` maintenance approval (a brief downtime). `disabled` turns TLS off.
- **Certificates** are, in order of precedence:
  1. your secrets: `certificateSecretName` (and optionally `internalCertificateSecretName`).
     Their subject alternative names must cover the cluster's service names
     (`<instance>-pxc`, `<instance>-haproxy` or `<instance>-proxysql`, and their wildcard
     forms). A cert-manager `Certificate` writing such a secret works, and renewals roll out
     automatically; the operator never replaces secrets it did not create itself;
  2. a cert-manager `issuer` — requires cert-manager installed in the cluster. Set `group`
     (and the matching `kind`) for an external issuer such as AWS Private CA
     (`awspca.cert-manager.io`) or Google CAS (`cas-issuer.jetstack.io`);
  3. otherwise the operator issues them: through cert-manager with a CA of its own when
     cert-manager is installed (renewed automatically), or else from a CA it generates once.

  The certificate source can't be changed after creation: a new CA would split members
  still trusting the old one.
- **`additionalNames`** adds DNS names (no IP addresses) to the issued or generated
  certificates, for clients that reach the cluster under another name, such as an exposed
  proxy behind `mydb.company.com`. It can't be combined with `certificateSecretName`, whose
  certificate carries its own names. Changing it on a running cluster reissues the
  certificates from the same issuer and restarts the pods, so it holds for a
  `tls-names-<hash>` maintenance approval (a rolling restart; see
  `status.pendingMaintenance`). That needs certificates issued by cert-manager: on a cluster
  whose certificates come from the CA the operator generated without it, the names can only
  be set at creation.
- **Clients** authenticate with their password and need only the CA to verify the cluster:
  the connection secret (`<instance>-conn`) carries it as `ca.crt`, and its `uri` sets `tls`
  to match the mode.

#### Bring your own CA

To have clients connect to `mydb.company.com` with full verification against your company CA,
give cert-manager the CA and let it sign the cluster's certificates:

```yaml
apiVersion: v1
kind: Secret
metadata:
  name: company-ca
  namespace: cert-manager          # the cluster resource namespace of cert-manager
type: kubernetes.io/tls
data:
  tls.crt: <base64 CA certificate>
  tls.key: <base64 CA key>
---
apiVersion: cert-manager.io/v1
kind: ClusterIssuer
metadata:
  name: company-ca
spec:
  ca:
    secretName: company-ca
---
apiVersion: core.openeverest.io/v1
kind: Instance
metadata:
  name: mydb
spec:
  # ...
  parameters:
    tls:
      mode: requireTLS
      issuer:
        name: company-ca
        kind: ClusterIssuer
      additionalNames:
        - mydb.company.com
```

Point `mydb.company.com` at the address clients reach the proxy on (for example its exposed
load balancer). Clients then verify the server against `ca.crt` from `mydb-conn`, for
instance `mysql --ssl-mode=VERIFY_IDENTITY --ssl-ca=ca.crt -h mydb.company.com …`.

## Development

Requires Go (see [go.mod](go.mod)), Docker, Helm, kubectl, and a Kubernetes cluster you can
reach. [dev/README.md](dev/README.md) covers the environment end to end: the recommended
local k3d setup, running against a cluster you already have, and every `dev/.env` setting.

```bash
make dev-up             # local cluster + Tilt dev environment (see dev/README.md)
make generate           # RBAC, provider spec, Helm chart sync
make run                # run the provider locally against the cluster
make test-unit
make test-integration   # chainsaw suites under test/integration/
make dev-down
```

`make help` lists every target. `make verify` fails when generated files are stale — run
`make generate` and commit the result — or when the chart is not stamped with the OpenEverest
the provider is built against, which `make generate` writes from the core `go.mod` requires.

The provider contract (`Validate` / `Sync` / `Status` / `Cleanup`), RBAC markers, watches,
code generation, and the backup/restore interfaces are documented once for all providers in
[PROVIDER_DEVELOPMENT.md](https://github.com/openeverest/provider-sdk/blob/main/PROVIDER_DEVELOPMENT.md).

### Layout

| Path | Purpose |
|---|---|
| `cmd/provider/` | Entry point |
| `internal/provider/` | `ProviderInterface` implementation, backup interfaces, RBAC markers |
| `internal/common/` | Component name constants |
| `definition/` | Provider identity, component types, versions, topologies, backup classes |
| `charts/provider-percona-xtradb-cluster/` | Helm chart (`generated/`, the `Chart.yaml` stamp and `templates/_openeverest_contract.tpl` / `openeverest-compat-check.yaml` are produced by `make generate`) |
| `config/rbac/role.yaml` | Generated `ClusterRole` — do not edit |
| `examples/` | Example `Instance` resources |
| `dev/` | Tilt dev environment, `.env` configuration, k3d cluster config |
| `.github/workflows/` | CI: lint, build, unit and integration tests, release |

### Testing

- **Unit tests** — `make test-unit`.
- **Integration tests** — `make test-integration` runs the chainsaw suites; individual suites
  are also exposed as make targets (`make test-integration-core`,
  `make test-integration-core-tls`, `make test-integration-backup`, …). The operator is
  scaled to 0 and status is simulated.
- **E2E cluster tests** — `test/e2e-cluster/` runs against a real PXC operator (`core/retention`,
  `core/tls`, `core/tls-issuer`, `datasource/backup`). Only `core/retention` runs in CI
  (`make test-e2e-cluster-core-retention`); for the rest use
  `make deploy-provider-e2e` then `make test-e2e-cluster` (or `make test-e2e-cluster-core-tls`
  / `make test-e2e-cluster-core-tls-issuer` for just a TLS suite; the latter installs
  cert-manager when absent) locally.
- **CI** — [.github/workflows/ci.yaml](.github/workflows/ci.yaml) runs lint, build, unit
  tests, generated-file verification, Helm lint, each integration suite and the data
  retention E2E test on every pull request.

### Releasing

The release version is committed before it is tagged; CI checks it but never writes it.

1. `make bump VERSION=X.Y.Z` sets `version` and `appVersion` in the chart's `Chart.yaml` and
   runs `make generate`, which stamps the release into the generated `Provider` and the
   `BackupClass`es the chart ships and the image embeds. Make sure the
   [compatibility table](#compatibility) has a row for the `X.Y.x` series.
2. Commit the result through a pull request and merge it.
3. Tag that commit `vX.Y.Z` and push the tag. A pre-release such as `vX.Y.Z-rc.1` needs its
   own `make bump VERSION=X.Y.Z-rc.1` commit.

The image build fails before building anything, and the chart release before packaging, when
the tagged commit is not stamped with the tag's version or is built against an unreleased
OpenEverest (`go tool provider-sdk verify --release --version X.Y.Z`).

## Troubleshooting

```bash
kubectl logs -n everest-system deploy/provider-percona-xtradb-cluster -f
```

| Symptom | Where to look |
|---|---|
| `Instance` stuck in `Creating` | `kubectl describe instance <name>` conditions, then the provider logs |
| No `Provider` resource in the cluster | Is the chart installed? Check the provider deployment logs |
| `Instance` ignored entirely | `spec.providerRef.name` must be `percona-xtradb-cluster` |
| `PerconaXtraDBCluster` created but no pods | Inspect the `PerconaXtraDBCluster` status — the failure is upstream in the operator |
| Backups never complete | Check the `Backup` resource status and the XtraBackup pod logs |

Galera requires an odd number of members; single-node clusters are development-only.

## Contributing

Issues and pull requests are welcome. See
[PROVIDER_DEVELOPMENT.md](https://github.com/openeverest/provider-sdk/blob/main/PROVIDER_DEVELOPMENT.md)
and the [OpenEverest Code of Conduct](https://github.com/openeverest/openeverest/blob/main/CODE_OF_CONDUCT.md).

## Security

Report vulnerabilities per the
[OpenEverest security policy](https://github.com/openeverest/openeverest/blob/main/SECURITY.md).
Please do not open public issues for security reports.

## License

Apache License 2.0 — see [LICENSE](LICENSE) for details.

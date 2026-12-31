# Provider development with Tilt

This directory contains a [Tilt](https://tilt.dev/) setup for developing
`provider-percona-xtradb-cluster`. It installs the OpenEverest v2 core that
`go.mod` requires and then builds and deploys this provider, with live-reload on
every code change.

You do **not** need a local checkout of the OpenEverest core; see
[Which core is installed](#which-core-is-installed).

## Prerequisites

- [Docker](https://docs.docker.com/get-docker/)
- [kubectl](https://kubernetes.io/docs/tasks/tools/)
- [Helm](https://helm.sh/docs/intro/install/)
- [k3d](https://k3d.io/)
- [Tilt](https://docs.tilt.dev/install.html)

## Quick start

```bash
# 1. (Optional) configure the environment
cp dev/.env.example dev/.env

# 2. Create the local cluster and start Tilt
make dev-up
```

Tilt opens its dashboard at <http://localhost:10350>. Once everything is green:

- The Everest UI/API is available at <http://localhost:8080>
  (default credentials: `admin` / `admin`).
- Apply an example Instance to exercise the provider:

  ```bash
  kubectl apply -f examples/instance-example.yaml
  kubectl get instances -w
  ```

Edit any provider Go code and Tilt rebuilds the binary and live-updates the
running pod without recreating it.

To tear things down:

```bash
make dev-down      # stop Tilt (keeps the cluster)
make dev-destroy   # stop Tilt and delete the cluster
```

## Using a cluster you already have

`make dev-up` creates a local k3d cluster, which is what we recommend for day-to-day
work. Development itself only needs *a* cluster, though - kind, GKE, or a shared dev
cluster work just as well, and are often faster for multi-node testing. Skip
`make dev-up`, point Tilt at the context, and push images to a registry the cluster
can pull from:

```bash
cp dev/.env.example dev/.env   # set K8S_CONTEXT and DOCKER_REGISTRY_URL
tilt up -f dev/Tiltfile
```

## Configuration

All settings live in `dev/.env` (see `dev/.env.example`). Common options:

| Variable | Default | Description |
|----------|---------|-------------|
| `INSTALL_OPENEVEREST` | `true` | Install the OpenEverest core that `go.mod` requires. |
| `OPENEVEREST_VERSION` | _(unset)_ | Install this released core chart version instead. |
| `OPENEVEREST_BUILD_UI` | `false` | Build the Everest UI too when the core is built from source (needs [pnpm](https://pnpm.io/installation)). |
| `PROVIDER_NAMESPACE` | `default` | Namespace for the provider + DB operator. |
| `ENABLE_SEAWEEDFS` | `false` | Deploy SeaweedFS + a `BackupStorage` CR for backups. |
| `K8S_CONTEXT` | _(unset)_ | Restrict Tilt to a specific Kubernetes context. |
| `DOCKER_REGISTRY_URL` | _(unset)_ | Push images here instead of the cluster's local registry. |

## Which core is installed

Tilt installs the core this provider builds against, which CI tests against
too: the one `go.mod` requires (`github.com/openeverest/openeverest/api/v2`).

- **A release**, such as `v2.0.0-rc.1`: the core chart of that version, from
  the OpenEverest Helm repository.
- **A commit of core `main`** (a pseudo-version, as in the days before a core
  release): no release serves this provider, so Tilt builds that commit.
  `make openeverest-checkout` checks it out into `_openeverest`; Tilt builds
  its API server and controller into one image, applies its CRDs, and installs
  the core chart that commit pins in its own `go.mod`. This needs Go, and the
  first build takes a few minutes. The Everest UI is served empty unless
  `OPENEVEREST_BUILD_UI=true`.

Moving `go.mod` to another core moves Tilt with it. `OPENEVEREST_VERSION`
installs a released core chart instead, whatever `go.mod` requires.

## Developing the core and the provider together

When you need to test against a locally built core (not a release), run two
Tilt instances against the same cluster:

1. In the **openeverest** core repo, start the core dev environment
   (`make dev-up`). It manages `everest-system` and the core CRDs.
2. In this repo, start the provider Tilt instance on a different port with the
   core installation disabled:

   ```bash
   INSTALL_OPENEVEREST=false tilt up -f dev/Tiltfile --port 10351
   ```

The two instances manage disjoint Kubernetes objects, so they run side by side
without conflicting. With `INSTALL_OPENEVEREST=false`, the OpenEverest core
CRDs are expected to already exist in the cluster (installed by the core Tilt
instance).

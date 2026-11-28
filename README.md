# dsx-launchlayer-mini

A small reimplementation of LaunchLayer, the provisioning API of NVIDIA DSX OS. It is a multi-tenant Go service that hands out bare-metal machines and VMs to humans over REST and to AI agents over MCP. It coordinates NICo and KubeVirt as durable, asynchronous operations that roll back on failure.

> Personal learning project, not affiliated with NVIDIA. LaunchLayer's own code is not public; this is modelled on NVIDIA's public NVKE, NICo and DSX Exchange documentation.

## Why this exists

In an AI datacenter, the systems that provision servers, networks and VMs belong to different teams, run at different speeds and fail in different ways. LaunchLayer sits in front of them and presents one API that people and agents can both use. This project rebuilds that pattern at laptop scale, using the real software wherever it exists and simulating only the hardware.

## Provisioning for tenants

An organization asks for an **instance**, which is one of two kinds of machine.

**`bare_metal`** is a whole physical server, and the tenant owns its operating system. Because the network is shared with every other tenant, something outside the tenant's control has to confine the server to its own network. On real hardware that is the server's BlueField DPU, a network card with its own processors and OS that the tenant cannot access, programmed by NICo. Here, NICo allocates the machine from its simulated inventory.

**`vm`** is a virtual machine on a host the operator keeps, and the hypervisor is the isolation boundary. Here it is a KubeVirt `VirtualMachine`, in a namespace per organization with a NetworkPolicy that blocks traffic from other organizations.

LaunchLayer hands out machines, not containers. Tenants run their own containers on the machines they get, usually through Kubernetes clusters that NVKE builds on top.

To keep the scope small, there is one implicit site, and each organization gets one VPC, created on first use.

## How a request runs

```
POST /v1/instances {"name": "demo", "type": "bare_metal", "instance_type": "bm-gpu-8x", "os_profile": "ubuntu-24.04"}
```

1. The OAuth2 bearer token is validated against Keycloak, and its client ID maps to an organization. The body is validated and the organization's quota checked.
2. The instance and an operation record are written to Postgres in one transaction, and the response is `202 Accepted` with the operation ID.
3. A background worker claims the operation and runs its steps. For `bare_metal`: ensure the organization's VPC in NICo, create the NICo instance, wait for Ready. For `vm`: ensure the organization's namespace and NetworkPolicy, create the `VirtualMachine` with `user_data` as cloud-init, wait for Ready.
4. If a step fails permanently, the completed steps are undone in reverse and the instance is marked Failed with the reason. Otherwise it is marked Ready.

Progress is available at `GET /v1/operations/{id}`. Delete and reboot run as operations too.

## API

| Method | Path | Purpose |
|---|---|---|
| POST | `/v1/instances` | Create; returns 202 and an operation |
| GET | `/v1/instances`, `/v1/instances/{id}` | List, get |
| DELETE | `/v1/instances/{id}` | Delete, as an operation |
| POST | `/v1/instances/{id}:reboot` | Reboot, as an operation |
| GET | `/v1/instances/{id}/console` | Console log |
| GET | `/v1/operations/{id}` | Operation status |

Instance types: `bm-gpu-8x` for bare metal; `vm-small` and `vm-medium` for VMs.

## Components

| Component | Role |
|---|---|
| `launchlayer-mini` | The service: REST API, OAuth2 middleware, validation, operations engine |
| `launchlayer-mcp` | MCP server exposing the same API to AI agents, with guardrails |
| `operator` | A controller modelled on CAPLL: a `LaunchLayerInstance` resource whose controller calls the REST API, the way NVKE consumes LaunchLayer |
| Keycloak | This service's OAuth2 issuer, separate from NICo's own |
| Postgres | Organizations, instances, operations, audit log; also the job queue |
| NICo | NVIDIA Infra Controller, run unmodified in its local development mode |
| kind cluster | Runs KubeVirt and the per-organization VM namespaces |

## What stands in for the hardware

| Hardware | Stand-in |
|---|---|
| Servers, BMCs and DPUs | NICo's machine-a-tron simulator, which serves mock Redfish BMCs and hosts so machines reach Ready with no servers |
| KVM | QEMU software emulation in KubeVirt (`useEmulation: true`), since kind on Apple silicon has no KVM |
| Kubernetes nodes | kind, where nodes are Docker containers |

## How it maps to NVIDIA

| Layer | Owner in DSX OS | In this project |
|---|---|---|
| Servers, BMCs, DPUs, machine health | NICo | NICo, in its simulated-hardware mode |
| Machines and VMs handed to tenants, their networks and identity | LaunchLayer | `launchlayer-mini` |
| Kubernetes clusters built on those machines | NVKE, through the CAPLL controller | the `operator`, as a client |
| Workloads inside those clusters: GPU scheduling, node health | KAI Scheduler, NVSentinel, Run:ai | out of scope: these act on clusters that exist only after LaunchLayer has handed out the machines |

NVIDIA's public NVKE documentation describes LaunchLayer as an OAuth2-secured API over sites, organizations, VPCs, instance types, and host OS and VM profiles, with bare-metal and virtualized machine types. What runs beneath it is not documented.

| Here | At NVIDIA |
|---|---|
| `launchlayer-mini` | LaunchLayer |
| organization, instance | organization, machine |
| `type: bare_metal` or `vm` | bare-metal machine, or a `VIRTUALIZED` VPC with a VM profile |
| `instance_type`, `os_profile` | instance type, host OS or VM profile |
| Keycloak client per organization | LaunchLayer's OAuth2 clients |
| NICo | NICo, the same software |
| `operator` | CAPLL and `LaunchLayerMachine`, which NVKE uses to get machines |
| `launchlayer-mcp` | An MCP server reached through the DSX Agent Gateway, whose own deployment docs configure a target named `launchlayer-mcp` |

The power and cooling agents in NVIDIA's demos come from partners such as Phaidra, through DSX Exchange, and they do not provision machines. The MCP server here serves the other kind of agent: one that operates infrastructure through the same API a person uses.

## Design notes

- Every step and every undo is safe to run twice. Delivery is at-least-once: a crash right after a step succeeds, but before progress is saved, replays that step.
- Idempotency is enforced by a unique index on (organization, idempotency key) in Postgres, so it holds across restarts and replicas.
- Workers claim operations with `SELECT ... FOR UPDATE SKIP LOCKED` and a lease. When a worker dies, its lease expires and another worker resumes from the saved step. NICo itself uses Temporal for workflows; a Postgres queue keeps this project small.
- Timeouts and 5xx responses are retried with exponential backoff and jitter. 4xx responses are permanent and trigger the undo path.
- If an undo keeps failing, the instance is marked `needs_attention` rather than dropped.
- A request for another organization's instance returns 404, not 403.
- Agents use the same API, auth and quotas as humans. On top of that, the agent client has a lower quota and a rate limit, creates require a prior plan, deletes and reboots require a confirmation token, nothing operates in bulk, and every call is written to an audit log with its request ID. In production the Agent Gateway handles authentication, tenant identity and coarse rate limits; validation, permissions, confirmation and audit stay in the server.
- NICo and KubeVirt sit behind Go interfaces, so unit tests run against fakes and `httptest` servers that return errors or hang.

## Repo layout

```
cmd/launchlayer-mini/       main.go, Dockerfile
cmd/launchlayer-mcp/        main.go
internal/api/               handlers, OAuth2 middleware, validation, errors, health
internal/ops/               engine, steps, backoff
internal/store/             schema.sql, Store interface, Postgres
internal/clients/nico/      NICo REST client
internal/clients/kubevirt/  VirtualMachine create, delete, restart, console
internal/agent/             MCP tools, confirmation tokens
internal/obs/               logging, metrics
operator/                   Kubebuilder project: LaunchLayerInstance resource and controller
deploy/                     kind config, Kubernetes manifests
docs/scenarios.md           agent test scenarios and results
```

## Running it

```sh
brew install go kind kubectl helm kubebuilder hey devspace virtctl
```

| Tool | What it is | Used for |
|---|---|---|
| go | the Go compiler and toolchain | building and running every binary |
| kind | runs a Kubernetes cluster inside Docker containers | the local cluster |
| kubectl | the Kubernetes command-line client | inspecting and applying things in the cluster |
| helm | package manager for Kubernetes; installs "charts" of manifests | installing KubeVirt-adjacent tooling and NICo's dependencies |
| kubebuilder | scaffolds a Go project for a custom resource and controller | generating the `operator/` folder |
| hey | HTTP load generator | the load test, reports p50/p99 latency |
| devspace | a developer tool that builds images and deploys a project into a cluster from a config file in the repo | NICo's dev stack is defined as a DevSpace project; `devspace deploy` brings it up |
| virtctl | KubeVirt's command-line client, the VM equivalent of kubectl | starting, stopping and opening a console on VMs |

Docker Desktop supplies the Docker engine that kind and the Postgres container run on.

Create `deploy/kind.yaml` by hand (nothing generates it):

```yaml
kind: Cluster
apiVersion: kind.x-k8s.io/v1alpha4
nodes:
  - role: control-plane
```

```sh
kind create cluster --name launch --config deploy/kind.yaml
docker run -d --name pg -p 5432:5432 -e POSTGRES_PASSWORD=dev postgres:16
DATABASE_URL=postgres://postgres:dev@localhost:5432/postgres PORT=8080 go run ./cmd/launchlayer-mini
```
Docker Desktop needs about 6 GB of memory allocated (Settings, Resources).

NICo and KubeVirt can be run seperately to accomodate RAM constraints: build the bare-metal path with NICo running, and the VM path with KubeVirt running.

## Build steps

### 1. Set up

Local cluster and a database:

- Write `deploy/kind.yaml` (contents under Running it), create the kind cluster, start Postgres.
- Create the folders in Repo layout and initialise the module. The argument is the module path, the prefix every internal import uses; by convention it is the repo's eventual URL so `go get` can find it, but nothing contacts GitHub.

  ```sh
  go mod init github.com/archangelinux/dsx-launchlayer-mini
  ```

**Check:** `kubectl get nodes` shows one Ready node, and `docker ps` shows Postgres.

### 2. Instances API

Build the API itself, with no login and no real provisioning yet. Requests are saved to Postgres and stay `Pending`.

- `POST /v1/instances` validates the body and saves the instance.
- `GET` returns one instance or a list; `DELETE` removes it.
- Reject a bad `type` or `instance_type` with `400` and an error naming the allowed values.
- Require an `Idempotency-Key` header and enforce it with a unique index, so a retried request returns the original instance instead of creating a second one.

**Check:** the same idempotency key sent twice creates one row, even after restarting the server.

### 3. Authentication

Add logins, so every request belongs to an organization. Keycloak is an open-source server that issues access tokens; your API only verifies them.

- Start Keycloak: `docker run -d --name keycloak -p 8180:8080 -e KC_BOOTSTRAP_ADMIN_USERNAME=admin -e KC_BOOTSTRAP_ADMIN_PASSWORD=admin quay.io/keycloak/keycloak:latest start-dev`
- In its admin console (`localhost:8180`), create a realm and one client per organization with "client credentials" turned on.
- Write middleware that verifies the bearer token with Keycloak's public keys and maps the token's client ID to an organization.
- Scope every query to that organization, and add a per-organization quota.

**Check:** one organization gets `404` for another's instance, and a create over quota returns `403`.

### 4. NICo

Run NVIDIA's NICo locally with simulated hardware. Follow the devspace README in the NICo repo; machine-a-tron provides the simulated servers.

**Check:** NICo's API lists machines in the Ready state.

### 5. NICo client

Write the Go code that calls NICo.

- Give the HTTP client a timeout, and pass the request's context through.
- Treat timeouts and `5xx` responses as retryable and `4xx` as permanent.
- Test it against fake servers built with `httptest` before pointing it at real NICo.

**Check:** tests cover success, a retried `500`, a permanent `400`, a timeout, and a delete of an instance that's already gone.

### 6. Operations engine and bare metal

Make provisioning actually happen, in the background.

- Workers claim operations from Postgres with `SELECT ... FOR UPDATE SKIP LOCKED`, so two workers never take the same one.
- Bare-metal steps: create the organization's VPC in NICo, create the NICo instance, wait until it's Ready.
- Retry failed steps with backoff. If a step fails for good, undo the earlier steps in reverse and mark the instance Failed.
- Add reboot and console through NICo.

**Check:** kill the server mid-operation and restart it, and the operation carries on; a forced NICo failure leaves no orphaned instance.

### 7. KubeVirt and VMs

Add the second instance type.

- Install KubeVirt with software emulation turned on.
- VM steps: create the organization's namespace, create a `VirtualMachine` from the OS profile, pass `user_data` to cloud-init, wait until it's Ready.
- Add a NetworkPolicy per organization namespace that blocks traffic from other organizations.

**Check:** a VM instance boots to a login prompt in `virtctl console`, and a connection from another organization's namespace fails.

### 8. MCP server

Let AI agents use the API safely.

- Expose list, get, plan, create, delete and reboot as tools.
- Creates need a plan first; deletes and reboots need a confirmation token.
- Give the agent its own Keycloak client, a lower quota and a rate limit, and log every call to an audit table.

**Check:** the five scenarios in `docs/scenarios.md` pass, judged by what's in the database rather than by what the agent says.

### 9. CAPLL-style controller

Consume your own API from Kubernetes, the way NVKE consumes LaunchLayer.

- Use Kubebuilder to create a `LaunchLayerInstance` resource.
- Its controller gets a token, calls `POST /v1/instances`, and copies the status back.
- A finalizer calls `DELETE` before the resource is removed.

**Check:** applying a resource creates a machine, and deleting the resource releases it.

### 10. Deploy and observe

Run everything inside the cluster and make problems visible.

- Add a Dockerfile, Kubernetes manifests, `/healthz` and `/readyz`.
- Log JSON with request IDs, and expose Prometheus metrics.
- Break five things on purpose (Service selector, target port, CoreDNS, a readiness probe, NICo's reachability), then find each one from logs and metrics alone.
- Load test with `hey`.

**Check:** every break was diagnosed without looking at what you changed, and you have a p50/p99 latency to quote.

## References

NVIDIA: [NVKE LaunchLayer provider docs](https://docs.nvidia.com/nvke/documentation/install-nvke/configure-an-infrastructure-provider-launch-layer), [NICo docs](https://docs.nvidia.com/infra-controller/documentation/introduction), [NICo repo](https://github.com/dsx-ai-factory/infra-controller), [NICo dev stack](https://github.com/dsx-ai-factory/infra-controller/blob/main/dev/deployment/devspace/README.md), [machine-a-tron](https://docs.nvidia.com/infra-controller/documentation/reference/development/machine-a-tron-deployment), [NVKE](https://github.com/dsx-ai-factory/nvke), [DSX Agent Gateway](https://docs.nvidia.com/dsx-exchange/agent-gateway), [dsx-exchange](https://github.com/dsx-ai-factory/dsx-exchange), [DSX OS blog](https://developer.nvidia.com/blog/nvidia-dsx-os-delivers-open-modular-software-for-operating-ai-factories-at-scale/)

Components: [KubeVirt](https://kubevirt.io/user-guide/), [Keycloak](https://www.keycloak.org/getting-started/getting-started-docker), [MCP Go SDK](https://github.com/modelcontextprotocol/go-sdk), [Kubebuilder book](https://book.kubebuilder.io/)

Background reading: [Tour of Go](https://go.dev/tour), [Go by Example](https://gobyexample.com), [Go 1.22 routing](https://go.dev/blog/routing-enhancements), [pgx](https://github.com/jackc/pgx), [Debugging Kubernetes Services](https://kubernetes.io/docs/tasks/debug/debug-application/debug-service/), [Postgres SKIP LOCKED](https://www.pgcasts.com/episodes/the-skip-locked-feature-in-postgres-9-5), [backoff and jitter](https://aws.amazon.com/blogs/architecture/exponential-backoff-and-jitter/), [the saga pattern](https://microservices.io/patterns/data/saga.html), [Go HTTP timeouts](https://blog.cloudflare.com/the-complete-guide-to-golang-net-http-timeouts/)
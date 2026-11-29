# dsx-launchlayer-mini

A mini implementation of LaunchLayer, the provisioning control plane in NVIDIA DSX OS. It is a multi-tenant Go service that provisions bare-metal machines and VMs for humans over REST and for AI agents over MCP, driving NICo and KubeVirt through durable background operations that roll back when a step fails.

> Personal learning project, not affiliated with NVIDIA. LaunchLayer's code is not public, so this project is modelled on NVIDIA's public NVKE, NICo and DSX Exchange documentation as of November 2026.

## Why this exists

In an AI datacenter, servers, networks and VMs are provisioned by separate systems that belong to different teams, run at different speeds and fail in different ways. LaunchLayer presents a single API to people and agents and calls those systems on their behalf. This project rebuilds that pattern on a laptop, using the real software wherever it exists and simulating only the hardware.

## What it provisions

An organization asks for an **instance**, which is one of two kinds of machine.

**`bare_metal`** is a whole physical server whose operating system the tenant owns. The network is shared with every other tenant, however, so the server has to be confined to its own network by a component the tenant cannot control. On real hardware that is the BlueField DPU, the server's network card, which has its own processors and operating system and is programmed by NICo. In this project, NICo allocates the machine from its simulated inventory.

**`vm`** is a virtual machine on a host the operator keeps, isolated by the hypervisor. In this project it is a KubeVirt `VirtualMachine` in a namespace per organization, with a NetworkPolicy that blocks traffic from other organizations.

LaunchLayer provides machines rather than containers; tenants run containers themselves, usually in Kubernetes clusters that NVKE builds on those machines.

Two simplifications limit the scope: there is a single site, and each organization has one VPC, created on first use.

## How a request runs

```
POST /v1/instances {"name": "demo", "type": "bare_metal", "instance_type": "bm-gpu-8x", "os_profile": "ubuntu-24.04"}
```

1. The OAuth2 bearer token is verified against Keycloak and its client ID identifies the organization, after which the body is validated and the organization's quota is checked.
2. The instance and an operation record are written to Postgres in one transaction, and the response is `202 Accepted` with the operation ID.
3. A background worker claims the operation and runs its steps. For `bare_metal`: create the organization's VPC in NICo if missing, create the NICo instance, wait for Ready. For `vm`: create the organization's namespace and NetworkPolicy if missing, create the `VirtualMachine` with `user_data` as cloud-init, wait for Ready.
4. If a step fails permanently, the completed steps are undone in reverse order and the instance is marked Failed with the reason; otherwise it is marked Ready.

Progress is available at `GET /v1/operations/{id}`. Delete and reboot run as operations too.

## API

| Method | Path | Purpose |
|---|---|---|
| POST | `/v1/instances` | Create; returns 202 and an operation |
| GET | `/v1/instances`, `/v1/instances/{id}` | List, get |
| DELETE | `/v1/instances/{id}` | Delete, as an operation |
| POST | `/v1/instances/{id}:reboot` | Reboot, as an operation |
| GET | `/v1/instances/{id}/console` | Serial console URL for the instance |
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

## Hardware simulation

| Hardware | Simulated by |
|---|---|
| Servers, BMCs and DPUs | NICo's machine-a-tron simulator, which serves mock Redfish BMCs and hosts so that machines reach Ready without real servers |
| KVM | QEMU software emulation in KubeVirt (`useEmulation: true`), because kind on Apple silicon has no KVM |
| Kubernetes nodes | kind, where nodes are Docker containers |

## How it maps to NVIDIA

| Layer | Owner in DSX OS | In this project |
|---|---|---|
| Servers, BMCs, DPUs, machine health | NICo | NICo, in its simulated-hardware mode |
| Machines and VMs rented to tenants, their networks and identity (the layer NICo's docs call BMaaS / VMaaS) | LaunchLayer | `launchlayer-mini` |
| Kubernetes clusters built on those machines | NVKE, through the CAPLL controller | the `operator`, as a client |
| Workloads inside those clusters: GPU scheduling, node health | KAI Scheduler, NVSentinel, Run:ai | out of scope, since these act on clusters that exist only after LaunchLayer has provided the machines |

NVIDIA's NVKE documentation describes LaunchLayer as an OAuth2-secured API over sites, organizations, VPCs, instance types, host OS profiles and VM profiles, offering both bare-metal and virtualized machines. What runs beneath it is not documented.

| Here | At NVIDIA |
|---|---|
| `launchlayer-mini` | LaunchLayer |
| organization, instance | organization, machine |
| `type: bare_metal` or `vm` | bare-metal machine, or a `VIRTUALIZED` VPC with a VM profile |
| `instance_type`, `os_profile` | instance type, host OS or VM profile |
| Keycloak client per organization | LaunchLayer's OAuth2 clients |
| NICo | NICo, the same software |
| `operator` | CAPLL and `LaunchLayerMachine`, which NVKE uses to get machines |
| `launchlayer-mcp` | An MCP server behind the DSX Agent Gateway, whose deployment docs configure a target named `launchlayer-mcp` |

The power and cooling agents in NVIDIA's demos are built by partners such as Phaidra, integrate through DSX Exchange, and do not provision machines. The MCP server here serves a different kind of agent, one that operates infrastructure through the same API a person uses.

## Design notes

- Every step and every undo is safe to run twice, because delivery is at-least-once: a crash after a step succeeds but before progress is saved means the step runs again on restart.
- Idempotency is enforced by a unique index on (organization, idempotency key) in Postgres, which holds across restarts and replicas.
- Workers claim operations with `SELECT ... FOR UPDATE SKIP LOCKED` and hold a lease, and when a worker dies its lease expires and another worker resumes from the saved step. NICo uses Temporal for this; a Postgres queue keeps this project small.
- Timeouts and 5xx responses are retried with exponential backoff and jitter, while 4xx responses are treated as permanent and trigger the undo path.
- If an undo keeps failing, the instance is marked `Flagged` rather than silently dropped.
- A request for another organization's instance returns 404, not 403.
- Agents use the same API, auth and quotas as humans, with additional restrictions: the agent client has a lower quota and a rate limit, a create needs a prior plan, a delete or reboot needs a confirmation token, no tool operates in bulk, and every call is written to an audit log with its request ID. In production the Agent Gateway handles authentication, tenant identity and coarse rate limits, while validation, permissions, confirmation and audit stay in the server.
- NICo and KubeVirt are accessed through Go interfaces, so unit tests can substitute fakes and `httptest` servers that return errors or hang.

## Repo layout

```
cmd/launchlayer-mini/       main.go, Dockerfile
cmd/launchlayer-mcp/        main.go
internal/api/               handlers, OAuth2 middleware, validation, errors, health
internal/ops/               engine, steps, backoff
internal/store/             schema.sql, Postgres connection, one file per table
internal/clients/nico/      NICo REST client
internal/clients/kubevirt/  VirtualMachine create, delete, restart, console
internal/agent/             MCP tools, confirmation tokens
internal/obs/               logging, metrics
operator/                   Kubebuilder project: LaunchLayerInstance resource and controller
deploy/                     kind config, Kubernetes manifests
docs/scenarios.md           agent test scenarios and results
```

## Running it

### Tools

```sh
brew install go kind kubectl helm kubebuilder hey devspace virtctl jq coreutils
```

| Tool | What it is | Used for |
|---|---|---|
| go | the Go compiler and toolchain | building and running every binary |
| kind | runs a Kubernetes cluster inside Docker containers | the `launch` and `nico` clusters |
| kubectl | the Kubernetes command-line client | inspecting and applying things in a cluster |
| helm | package manager for Kubernetes; a chart is a bundle of manifests | NICo's dependencies, KubeVirt |
| kubebuilder | scaffolds a Go project for a custom resource and controller | generating the `operator/` folder |
| hey | HTTP load generator | the load test; reports p50 and p99 latency |
| devspace | builds a project's images and deploys them into a cluster from a config file in the repo | NICo's dev stack |
| virtctl | KubeVirt's command-line client | starting, stopping and opening a console on VMs |
| jq | command-line JSON processor | NICo's scripts and the token commands |
| coreutils | GNU utilities; provides `gtimeout` | NICo's deploy verification on macOS |

Docker Desktop provides the Docker engine that everything runs on and needs about 6 GB of memory (Settings, Resources). NICo and KubeVirt each need several gigabytes, so an 8 GB machine runs one at a time: NICo while building the bare-metal path, KubeVirt while building the VM path.

### Local services

Create `deploy/kind.yaml` by hand, since nothing generates it.

```yaml
kind: Cluster
apiVersion: kind.x-k8s.io/v1alpha4
nodes:
  - role: control-plane
```

```sh
kind create cluster --name launch --config deploy/kind.yaml
docker run -d --name pg -p 5432:5432 -e POSTGRES_PASSWORD=dev postgres:16
docker run -d --name keycloak -p 8180:8080 -e KC_BOOTSTRAP_ADMIN_USERNAME=admin -e KC_BOOTSTRAP_ADMIN_PASSWORD=admin quay.io/keycloak/keycloak:latest start-dev
```

Postgres holds the service's state. Keycloak is the service's OAuth2 issuer: organizations are clients in its `launchlayer` realm, and the admin console at `localhost:8180` (admin / admin) is where the realm and clients are created.

### Configuration

Configuration lives in `.env`, which is gitignored; `.env.example` lists every variable, and the Makefile loads `.env` for every target.

```sh
cp .env.example .env            # then fill in the Keycloak client secrets
make run                        # go run ./cmd/launchlayer-mini
make test                       # unit tests with the race detector
make integration                # end-to-end tests against Postgres and Keycloak
make token                      # prints an access token for orange-org
```

### NICo

NICo's dev stack is a DevSpace project in the [infra-controller](https://github.com/dsx-ai-factory/infra-controller) repo. It builds every image inside Docker, including NICo's Rust services, and deploys them with their dependencies (cert-manager, Postgres, Vault, Temporal and a Keycloak of its own) into a kind cluster. Machine-a-Tron supplies mock BMCs and hosts, so machines reach Ready with no servers. The repo's [devspace README](https://github.com/dsx-ai-factory/infra-controller/blob/main/dev/deployment/devspace/README.md) is the authority for these commands.

The build needs about 2 GiB of Docker memory per CPU core, so unneeded services stop first and the build's parallelism is capped. The build also derives a version from git tags, which an ordinary clone includes; `git describe --tags` printing a version confirms it.

```sh
kind delete cluster --name launch     # recreated when step 7 needs it
docker stop keycloak                  # restarted afterwards with docker start keycloak

cd ~/CODE && git clone https://github.com/dsx-ai-factory/infra-controller && cd infra-controller
git describe --tags
kind create cluster --name nico
dev/deployment/devspace/bootstrap-prereqs.sh
LOCAL_DEV_CARGO_JOBS=2 devspace deploy -n nico-system --profile full
```

The first deploy compiles everything and takes a long time; it finishes by waiting until the mock machines are Ready, so a clean exit is itself a pass. If Docker is killed during the build, rerun with `LOCAL_DEV_CARGO_JOBS=1`; built images are cached. Later deploys use `devspace deploy --skip-build -n nico-system --profile full`, and `devspace purge -n nico-system` resets the whole stack.

The API is reached through two port-forwards, each in its own terminal, with the dev stack's default credentials: realm `nico-dev`, client `nico-api`, user `admin@example.com`, organization `test-org`.

```sh
kubectl -n nico-rest port-forward service/nico-rest-api 18388:8388
kubectl -n nico-rest port-forward service/keycloak 18082:8082
```

```sh
TOKEN=$(curl -fsS -X POST http://localhost:18082/realms/nico-dev/protocol/openid-connect/token \
  -d client_id=nico-api -d client_secret=nico-local-secret -d grant_type=password \
  -d username=admin@example.com -d password=adminpassword | jq -r .access_token)
curl -fsS http://localhost:18388/v2/org/test-org/nico/machine -H "Authorization: Bearer ${TOKEN}" | jq
```

## Build steps

### 1. Set up

- Write `deploy/kind.yaml` (contents under Running it), create the kind cluster, start Postgres.
- Create the folders in Repo layout and initialise the module. The argument is the module path, which prefixes every internal import and by convention matches the repo URL so that `go get` can locate the code once published. The command itself never contacts GitHub.

  ```sh
  go mod init github.com/archangelinux/dsx-launchlayer-mini
  ```

**Check:** `kubectl get nodes` shows one Ready node, and `docker ps` shows Postgres.

### 2. Instances API

Build the API with no login and no real provisioning, so requests are saved to Postgres and stay `Pending`.

- `POST /v1/instances` validates the body and saves the instance.
- `GET` returns one instance or a list; `DELETE` removes it.
- Reject a bad `type` or `instance_type` with `400` and an error naming the allowed values.
- Require an `Idempotency-Key` header and enforce it with a unique index, so a retried request returns the original instance instead of creating a second one.

Dependencies: `github.com/jackc/pgx/v5` (Postgres driver).

**Check:** the same idempotency key sent twice creates one row, even after restarting the server (`TestIdempotentCreate` in `make integration`).

### 3. Authentication

Add authentication so that every request belongs to an organization. Keycloak is an open-source server that issues access tokens; the API only verifies them.

- Start Keycloak (under Running it). In its admin console at `localhost:8180`, create a realm named `launchlayer` and one client per organization (`orange-org`, `lemon-labs`) with client authentication and service accounts enabled, and copy each client secret into `.env`.
- Write middleware that verifies the bearer token with Keycloak's public keys and maps the token's client ID to an organization.
- Scope every query to that organization, and add a per-organization quota for each provision type.

Dependencies: `github.com/coreos/go-oidc/v3` (validates Keycloak JWTs via its discovery endpoint).

**Check:** a request for another organization's instance returns `404`, and a create over quota returns `403` (`TestAuthentication`, `TestOrgIsolation`, `TestQuota` in `make integration`).

### 4. NICo

Bring up NICo's dev stack as described under Running it, then confirm the simulated machines are available through its REST API. The machine list is also the first look at NICo's API shape, which the client in step 5 mirrors.

**Check:** `GET /v2/org/test-org/nico/machine` lists mock machines in the Ready state.

### 5. NICo client

Write the Go client for the subset of NICo's REST API the service uses. The API lives under `/v2/org/{org}/nico/`, takes a bearer token, and returns errors as `{"source","message","data","retryable"}`; the [OpenAPI spec](https://github.com/dsx-ai-factory/infra-controller/blob/main/rest-api/openapi/spec.yaml) and the [REST reference](https://docs.nvidia.com/infra-controller/rest-api-reference/) are the sources.

- Give the HTTP client a timeout, pass the request's context through, and forward `X-Request-ID`.
- Treat timeouts, `5xx`, `429` and errors whose body says `retryable: true` as retryable, and other `4xx` as permanent.
- NICo has no idempotency key, so the client makes creation idempotent: VPCs are named after the organization and instances after the instance id, and each create first looks up by name.
- Methods: list machines, ensure VPC, create instance, get instance, delete instance (404 is success), reboot (`PATCH` with `triggerReboot: true`).
- `os_profile` and `instance_type` map to NICo's `operatingSystemId` and `instanceTypeId`, which are ids the dev stack assigns; the mapping is configured in step 6 once they are known.
- Test it against `httptest` servers before pointing it at NICo.

Dependencies: none; the standard `net/http` client and `net/http/httptest`.

**Check:** tests cover success, a retried `500`, a permanent `400`, a timeout, a delete of an instance that is already gone, and a create that finds an existing instance by name.

### 6. Operations engine and bare metal

Make provisioning happen, in the background.

- Workers claim operations from Postgres with `SELECT ... FOR UPDATE SKIP LOCKED`, so two workers never take the same one.
- Bare-metal steps: create the organization's VPC in NICo, create the NICo instance, wait until it is Ready.
- Retry failed steps with backoff. If a step fails for good, undo the earlier steps in reverse and mark the instance Failed.
- Add reboot and console through NICo.

**Check:** after the server is killed mid-operation and restarted, the operation resumes from its saved step, and a forced NICo failure leaves no orphaned instance.

### 7. KubeVirt and VMs

Add the second instance type.

- Install KubeVirt with software emulation turned on.
- VM steps: create the organization's namespace, create a `VirtualMachine` from the OS profile, pass `user_data` to cloud-init, wait until it is Ready.
- Add a NetworkPolicy per organization namespace that blocks traffic from other organizations.

Dependencies: `kubevirt.io/client-go` (typed client for VirtualMachine objects; brings `k8s.io/client-go` with it).

**Check:** a VM instance boots to a login prompt in `virtctl console`, and a connection from another organization's namespace fails.

### 8. MCP server

Expose the API to AI agents, with guardrails.

- Expose list, get, plan, create, delete and reboot as tools.
- Creates need a plan first; deletes and reboots need a confirmation token.
- Give the agent its own Keycloak client, a lower quota and a rate limit, and log every call to an audit table.

Dependencies: `github.com/modelcontextprotocol/go-sdk` (MCP server), `golang.org/x/time/rate` (token-bucket rate limit).

**Check:** the five scenarios in `docs/scenarios.md` pass, judged by the database rather than by what the agent says.

### 9. CAPLL-style controller

Consume the API from Kubernetes, the way NVKE consumes LaunchLayer.

- Use Kubebuilder to create a `LaunchLayerInstance` resource.
- Its controller obtains a token, calls `POST /v1/instances`, and writes the result into the resource's status.
- A finalizer calls `DELETE` before the resource is removed.

Dependencies: added by Kubebuilder inside `operator/`, which is its own Go module (`sigs.k8s.io/controller-runtime` and the Kubernetes API packages).

**Check:** applying a resource creates a machine, and deleting the resource releases it.

### 10. Deploy and observe

Run everything inside the cluster and make failures visible.

- Add a Dockerfile, Kubernetes manifests, `/healthz` and `/readyz`.
- Log JSON with request IDs, and expose Prometheus metrics.
- Break five things on purpose (a Service selector, a target port, CoreDNS, a readiness probe, and the route to NICo) and find each one from logs and metrics alone.
- Load test with `hey`.

Dependencies: `github.com/prometheus/client_golang` (metrics on `/metrics`). Logging uses the standard `log/slog`.

**Check:** every break was diagnosed from logs and metrics alone, and a p50/p99 latency is recorded.

## References

NVIDIA: [NVKE LaunchLayer provider docs](https://docs.nvidia.com/nvke/documentation/install-nvke/configure-an-infrastructure-provider-launch-layer), [NICo docs](https://docs.nvidia.com/infra-controller/documentation/introduction), [NICo repo](https://github.com/dsx-ai-factory/infra-controller), [NICo dev stack](https://github.com/dsx-ai-factory/infra-controller/blob/main/dev/deployment/devspace/README.md), [machine-a-tron](https://docs.nvidia.com/infra-controller/documentation/reference/development/machine-a-tron-deployment), [NVKE](https://github.com/dsx-ai-factory/nvke), [DSX Agent Gateway](https://docs.nvidia.com/dsx-exchange/agent-gateway), [dsx-exchange](https://github.com/dsx-ai-factory/dsx-exchange), [DSX OS blog](https://developer.nvidia.com/blog/nvidia-dsx-os-delivers-open-modular-software-for-operating-ai-factories-at-scale/)

Components: [KubeVirt](https://kubevirt.io/user-guide/), [Keycloak](https://www.keycloak.org/getting-started/getting-started-docker), [MCP Go SDK](https://github.com/modelcontextprotocol/go-sdk), [Kubebuilder book](https://book.kubebuilder.io/)

Background reading: [Tour of Go](https://go.dev/tour), [Go by Example](https://gobyexample.com), [Go 1.22 routing](https://go.dev/blog/routing-enhancements), [pgx](https://github.com/jackc/pgx), [Debugging Kubernetes Services](https://kubernetes.io/docs/tasks/debug/debug-application/debug-service/), [Postgres SKIP LOCKED](https://www.pgcasts.com/episodes/the-skip-locked-feature-in-postgres-9-5), [backoff and jitter](https://aws.amazon.com/blogs/architecture/exponential-backoff-and-jitter/), [the saga pattern](https://microservices.io/patterns/data/saga.html), [Go HTTP timeouts](https://blog.cloudflare.com/the-complete-guide-to-golang-net-http-timeouts/)
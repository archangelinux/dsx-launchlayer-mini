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

Progress is available at `GET /v1/operations/{id}`. Delete and reboot run as operations too. The reconciler described at the end of step 6 replaces the wait for Ready inside the worker with a loop that reads NICo's state on a timer.

## API

| Method | Path | Purpose |
|---|---|---|
| POST | `/v1/plans` | Validate a create request and reserve its quota slot without creating; returns a plan id valid for five minutes |
| POST | `/v1/instances` | Create from a request body or a `plan_id`; returns 202 and an operation |
| GET | `/v1/instances`, `/v1/instances/{id}` | List, get |
| DELETE | `/v1/instances/{id}` | Delete, as an operation |
| POST | `/v1/instances/{id}/reboot` | Reboot, as an operation |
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
| KVM | nothing on this machine. kind inside Docker Desktop exposes no KVM and KubeVirt's arm64 build will not run a VM without it, so VMs are verified against KubeVirt's fake clientset and a fake backend; the install itself runs and a Linux host with KVM boots them unchanged |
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
- Workers claim operations with `SELECT ... FOR UPDATE SKIP LOCKED` and hold a lease, and when a worker dies its lease expires and another worker resumes from the saved step. NICo runs Temporal for the machine workflow itself, while LaunchLayer's work above it is a few short idempotent calls and reconciliation against NICo's reported state, so a Postgres queue is the right size for this layer rather than a stand-in for Temporal. The reconciler subsection of step 6 removes the long-held lease by moving the readiness wait out of the worker.
- Timeouts and 5xx responses are retried with exponential backoff and jitter, while 4xx responses are treated as permanent and trigger the undo path.
- If an undo keeps failing, the instance is marked `Flagged` rather than silently dropped.
- A request for another organization's instance returns 404, not 403.
- Agents use the same API, auth and quotas as humans, with additional restrictions: the agent client has a lower quota and a rate limit, a create needs a prior plan that holds its quota slot, a delete or reboot needs a confirmation token, no tool operates in bulk, and every call is written to an audit log with its request ID. In production the Agent Gateway handles authentication, tenant identity and coarse rate limits, while validation, permissions, confirmation and audit stay in the server.
- NICo and KubeVirt are accessed through Go interfaces, so unit tests can substitute fakes and `httptest` servers that return errors or hang.

## Repo layout

```
cmd/launchlayer-mini/       main.go, Dockerfile
cmd/launchlayer-mcp/        main.go
internal/api/               handlers, OAuth2 middleware, validation, errors, health
internal/ops/               engine, steps, backoff
internal/store/             schema.sql, Postgres connection, one file per table
internal/store/storetest/   in-memory store shared by the api and ops tests
internal/clients/nico/      NICo REST client
internal/clients/kubevirt/  VirtualMachine create, delete, restart, console
internal/agent/             API client with client credentials, MCP tools, confirmation tokens, rate limit
internal/obs/               logging, metrics
operator/                   Kubebuilder project: LaunchLayerInstance resource and controller
deploy/                     kind config, Kubernetes manifests
scripts/                    keycloak-setup.sh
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
docker network create -d bridge -o com.docker.network.driver.mtu=1500 --subnet 172.18.0.0/16 kind   # before the first cluster; see the KubeVirt step
kind create cluster --name launch --config deploy/kind.yaml
docker run -d --name pg -p 5432:5432 -e POSTGRES_PASSWORD=dev postgres:16
docker run -d --name keycloak -p 8180:8080 -e KC_BOOTSTRAP_ADMIN_USERNAME=admin -e KC_BOOTSTRAP_ADMIN_PASSWORD=admin quay.io/keycloak/keycloak:latest start-dev
```

Postgres holds the service's state. Keycloak is the service's OAuth2 issuer: organizations are clients in its `launchlayer` realm. `scripts/keycloak-setup.sh` creates the realm and the three clients through Keycloak's admin CLI inside the container and prints their secrets for `.env`; the admin console at `localhost:8180` (admin / admin) shows the result. The container keeps the realm only while it exists, so after `docker rm keycloak` the script is rerun and the secrets change.

### Configuration

Configuration lives in `.env`, which is gitignored; `.env.example` lists every variable, and the Makefile loads `.env` for every target.

```sh
cp .env.example .env            # then fill in the Keycloak client secrets
make run                        # go run ./cmd/launchlayer-mini
make test                       # unit tests with the race detector
make integration                # end-to-end tests against Postgres and Keycloak
make token                      # prints an access token for orange-org
make mcp                        # builds bin/launchlayer-mcp for claude mcp add
```

### NICo

The service talks to NICo's REST API, and two things can answer it. The default is nico-sim, which needs no compilation; the full dev stack is the more faithful target and is documented below it, with what it requires and what it adds.

#### nico-sim

[nico-sim](https://github.com/dsx-ai-factory/nvke/tree/main/controller/nico-sim) is NVIDIA's NICo-compatible API simulator in the NVKE repo, used to develop NVKE's own NICo provider without hardware. It serves NICo's REST API under `/v2/org/{org}/carbide/` from SQLite, with a mock backend in which instances reach Ready instantly, and it seeds a site, a VPC, instance types and a tenant whose ids are in `.env.example`.

```sh
cd ~/CODE && git clone --depth 1 --filter=blob:none https://github.com/dsx-ai-factory/nvke
cd nvke/controller/nico-sim && make build
NICO_VMS_VM_BACKEND=mock ./bin/nico-sim          # listens on :18080, dashboard at /ui/
```

Its token is the fixed string `nico-simctl-token` and its org is `novxwn552ssc`; the `NICO_*` block in `.env.example` holds those and the seeded ids. Machines are not modelled, so `GET /machine` returns an empty list.

#### NICo dev stack

The dev stack in the [infra-controller](https://github.com/dsx-ai-factory/infra-controller) repo is NICo itself, compiled and deployed into a kind cluster with its dependencies (cert-manager, Postgres, Vault, Temporal and a Keycloak of its own), with Machine-a-Tron supplying mock BMCs and hosts so that machines reach Ready with no servers. It is the more faithful target: NICo's real status transitions, error bodies with their `retryable` flag, Keycloak-issued tokens under NICo's role model, and the conflict and precondition responses the API specifies, where the simulator returns plausible data. The repo's [devspace README](https://github.com/dsx-ai-factory/infra-controller/blob/main/dev/deployment/devspace/README.md) is the authority for the commands.

It builds every image inside Docker, including NICo's Rust services, and needs about 2 GiB of Docker memory per CPU core; on an 8 GB machine the Rust compile was killed for memory after seven hours even with parallelism capped, so it is a realistic target only with 16 GB or more. The build derives a version from git tags, which an ordinary clone includes.

```sh
kind delete cluster --name launch     # recreated when step 7 needs it
docker stop keycloak                  # restarted afterwards with docker start keycloak

cd ~/CODE && git clone https://github.com/dsx-ai-factory/infra-controller && cd infra-controller
git describe --tags
kind create cluster --name nico
dev/deployment/devspace/bootstrap-prereqs.sh
LOCAL_DEV_CARGO_JOBS=2 devspace deploy -n nico-system --profile full
```

The first deploy compiles everything and finishes by waiting until the mock machines are Ready, so a clean exit is itself a pass. If Docker is killed during the build, rerun with `LOCAL_DEV_CARGO_JOBS=1`; built images are cached. Later deploys use `devspace deploy --skip-build -n nico-system --profile full`, and `devspace purge -n nico-system` resets the whole stack.

The API is reached through two port-forwards, each in its own terminal, with the dev stack's default credentials: realm `nico-dev`, client `nico-api`, user `admin@example.com`, organization `test-org`. The commented block in `.env.example` holds them.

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

The client in `internal/clients/nico` works against either target; only the `NICO_*` values in `.env` change.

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

- Start Keycloak (under Running it) and run `scripts/keycloak-setup.sh`, which creates the `launchlayer` realm and one service-account client per organization (`orange-org`, `lemon-labs`, and `launchlayer-agent` for step 8) and prints the secrets to put in `.env`. The same objects can be made by hand in the admin console: a client with client authentication and service accounts enabled, and nothing else.
- Write middleware that verifies the bearer token with Keycloak's public keys and maps the token's client ID to an organization.
- Scope every query to that organization, and add a per-organization quota for each provision type.

Dependencies: `github.com/coreos/go-oidc/v3` (validates Keycloak JWTs via its discovery endpoint).

**Check:** a request for another organization's instance returns `404`, and a create over quota returns `403` (`TestAuthentication`, `TestOrgIsolation`, `TestQuota` in `make integration`).

### 4. NICo

Bring up a NICo API as described under Running it, nico-sim by default, and confirm its seeded site, VPC and instance types are visible through the REST API. Those listings are the first look at NICo's API shape, which the client in step 5 mirrors, and their ids go into `.env`.

**Check:** `GET /site` and `GET /vpc?siteId=...` on the running target return the seeded site and VPC, and `make integration` passes `TestInstanceLifecycle`, which creates an instance, waits for Ready, finds it again by name and deletes it.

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

Provisioning a machine takes minutes, while an HTTP request is expected to complete within seconds and is cut off by load balancers and clients that wait longer, so a create is recorded as an operation and carried out in the background. An operation is one unit of work on one instance: a create, a delete or a reboot. Its row in the `operations` table is the durable record of that work.

| column | meaning |
|---|---|
| `type`, `instance_id` | what to do and to which instance |
| `current_step` | the progress that has been made by workers so far, so a restart resumes rather than repeats |
| `state`, `claimed_until` | whether a worker holds it, and until when |
| `attempts`, `last_error` | how many times the current step has run and why it last failed; the worker stops retrying after three attempts and reports the last error as the failure reason |

The handler inserts the instance and its operation in one transaction and returns `202` with the operation id. `GET /v1/operations/{id}` reports the state, and the instance's own `status` summarises the outcome.

#### Workers

A fixed number of goroutines execute operations concurrently, and each one repeatedly runs the claim query below to take the next available operation:

```sql
update operations
set state = 'running', claimed_until = now() + interval '60 seconds'
where id = (
  select id from operations
  where state in ('pending', 'running') and (claimed_until is null or claimed_until < now())
  order by created_at
  limit 1
  for update skip locked
)
returning *
```

A lease is a claim on an operation that expires at a fixed time, recorded in the row's `claimed_until` column. The query takes the oldest operation that is pending, or running with an expired lease, and leases it for sixty seconds in a single statement. `skip locked` lets several workers, on several replicas, run the query at the same moment and each receive a different row. The expiry is what survives a crash: a dead worker never resets its row, but once its lease expires another worker's claim query picks the operation up and resumes it from `current_step`. A worker still alive on a long step renews its lease before the expiry.

#### Retries and undo

The worker runs the step named by `current_step` and saves progress after each success. Failures are classified by the NICo client's `IsRetryable`.

- A retryable failure waits for an exponential backoff with jitter, one second doubling to a cap of thirty seconds plus up to a second of random spread, and gives up after three attempts.
- A permanent failure, or an exhausted retry, runs the undo of every completed step in reverse order, marks the operation failed, and marks the instance `Failed` with the reason.
- An undo that itself keeps failing marks the instance `Flagged`, since something may remain allocated in NICo that a person must release.

Every step and every undo is safe to run twice, because a crash between a step succeeding and its progress being saved replays it.

#### Steps

A bare-metal create runs three steps in order.

| step | does | records |
|---|---|---|
| `ensure_vpc` | creates the organization's VPC in NICo if it is missing | `nico_vpc_id` |
| `create_instance` | creates the NICo instance, named after the instance id | `nico_instance_id` |
| `wait_ready` | polls NICo until the instance is `Ready`, or `Error`, which is permanent | `ip` |

A delete runs the undo steps, deleting the NICo instance and then removing the row. A reboot is a single step that sends NICo's `triggerReboot` patch.

#### Configuration

NICo's org is the account that owns a deployment, which is the provider operating the site; it registers sites, machines, instance types and operating systems, and creates tenants, the customers allowed to consume machines. `launchlayer-mini` is part of the provider's software, so it is configured with the dev stack's single org (`NICO_ORG=test-org`) and one credential, and each of its organizations is a NICo tenant, recorded in the `nico_tenant_id` column. The dev stack's site, instance type and operating system ids come from `.env` as well, where `os_profile` and `instance_type` are mapped to NICo ids.

`main` starts the pool under a context from `signal.NotifyContext`, so an interrupt lets each worker finish its current step and the HTTP server drain before the process exits.

#### Tests

The engine's unit tests run against a fake NICo that fails on demand, covering the retry path, the undo path and the `Flagged` outcome. The integration test covers the crash: an operation is started, the process is killed, and after a restart the operation finishes from its saved step.

Files: `internal/store/operations.go`; `internal/ops/engine.go`, `steps.go`, `backoff.go`; `internal/api/operations.go`.

**Check:** after the server is killed mid-operation and restarted, the operation resumes from its saved step and the instance reaches Ready. With NICo forced to fail, every instance ends `Failed` and no NICo instance is left allocated.

#### Reconciler

The engine above modelled a create as a workflow: a worker claims the operation, runs `ensure_vpc` and `create_instance`, then holds the operation inside `wait_ready` for up to fifteen minutes, renewing its lease while it polls NICo. The redesign in this step keeps the two short calls and removes the wait, because the long-running process it was waiting on belongs to NICo. NICo REST runs Temporal as its "workflow orchestration engine used by NICo REST for multi-step operations (instance provisioning, reboot, release)" ([What is NICo](https://docs.nvidia.com/infra-controller/documentation/overview/what-is-nico)), and NICo Flow "persists its tasks in its own PostgreSQL database and runs them through Temporal" ([infra-controller README](https://github.com/dsx-ai-factory/infra-controller)). Power, boot, OS install, network attachment and their retries and rollbacks are orchestrated one layer down, and Temporal's guarantee that a workflow "can run, and keep running, for years, even if the underlying infrastructure fails" ([Temporal workflows](https://docs.temporal.io/workflows)) is already paid for there. A second workflow engine above NICo would orchestrate a process that has an orchestrator, and it would add Temporal's own cluster, namespaces and workers to the layer whose only work is to ask NICo for something and later ask how it went.

What LaunchLayer owns is tenancy, quota, the catalog mapping and the record of what each tenant asked for, together with reflecting NICo's state back to callers. Its background work is therefore reconciliation in the sense Kubernetes gives the word, "control loops that watch the state of your cluster, then make or request changes where needed", each trying "to move the current cluster state closer to the desired state" ([Kubernetes controllers](https://kubernetes.io/docs/concepts/architecture/controller/)). The CAPLL-style controller in step 9 is already written that way against this API, so after the change the two layers share one model.

**Sources of truth. NICo is the truth about machines, and LaunchLayer is the truth about intent: what each tenant asked for and what their quota allows. LaunchLayer's instance status becomes a continuously refreshed view of NICo rather than something written once at the end of a workflow.** Each layer treats the one below it as authoritative for what actually exists, which is what lets each layer stay small: LaunchLayer never reasons about hardware, and NICo never reasons about tenants' quotas.

| today | reconciler |
|---|---|
| create: `ensure_vpc`, `create_instance`, `wait_ready` | create: `ensure_vpc`, `create_instance`; the instance sits in `Provisioning` with its `nico_instance_id` recorded |
| `wait_ready` polls one instance under a lease, renewing it | a reconciler goroutine ticks every few seconds, selects instances in `Provisioning` or `Deleting`, calls `GetInstance` for each, and writes `Ready` with the IP, `Failed` with NICo's reason, or removes the row once NICo answers 404 |
| retry budget and readiness timeout live in the step | the retry budget covers the two create calls; the readiness timeout is the row's age against `ReadyTimeout`, checked by the reconciler |
| undo runs completed steps in reverse | undo is one `DeleteInstance` call when NICo reports `Error`, since NICo's workflow has already released the machine internally; `Flagged` remains for a delete NICo keeps refusing |
| a sixty-second lease with renewal | no stored lease; see below |
| a worker goroutine is held for the whole provisioning time | one `GetInstance` per in-flight instance per tick |

**Lease.** A lease is a lock with an expiry, and it is needed when the holder may die without releasing it and the work it guards is long. Step 6 needed one because `wait_ready` held an operation for minutes. Once the unit of work is one HTTP call per instance per tick, the database's own row lock is enough: a tick opens a transaction, takes its rows with `select ... for update skip locked`, the same clause the step 6 claim query uses, calls NICo, writes the results and commits. The lock partitions in-flight instances between replicas and is released by Postgres when the transaction ends or the connection dies, so there is no `claimed_until` and nothing to renew. The alternative for several replicas is to run one active reconciler chosen by leader election, which is what Kubernetes does with Lease objects so that "only one instance of a component is running at any given time" ([Kubernetes Leases](https://kubernetes.io/docs/concepts/architecture/leases/)). Row locks are the simpler choice for this project and need no new component; leader election becomes relevant in step 10 if more than one replica is deployed.

**Polling.** The reconciler polls, and polling is the correct default for a controller rather than a shortcut. Kubernetes' guidance for controller authors is level-triggered: "if an API object appears with a marker value of true, you can't count on having seen it turn from false to true, only that you now observe it being true", and even a watch "suffers from this problem", so informers "periodically resync" by re-reading every object ([writing controllers](https://github.com/kubernetes/community/blob/master/contributors/devel/sig-api-machinery/controllers.md)). A tick that re-reads NICo's state is that resync, and it costs nothing to be down for a while, because the next tick sees whatever state NICo has reached rather than needing to have seen each transition. It also notices drift that a workflow cannot, because a workflow finishes and forgets, while a `Ready` instance that NICo later reports in `Error` is picked up by the next tick for as long as the row exists. An event feed from NICo, were one offered, would lower latency, and the tick would remain as the resync beneath it.

The cost is one `GetInstance` per in-flight instance per tick. NICo exposes the instance collection as a list, which the client already uses as `GET /instance?name=` to make creates idempotent, so one list call per tenant per tick replaces the per-instance gets once a tenant has many instances in flight; the filter to use is confirmed against the OpenAPI spec when this is built.

**What stays.** The `operations` table remains as the record behind `202 Accepted` and `GET /v1/operations/{id}`, holding the type, state and last error, which the reconciler updates. Its queue semantics, the claim, the lease and `current_step`, go. The NICo and KubeVirt clients are unchanged; `waitVMReady` becomes a `GetVM` call inside the same tick.

Files: `internal/ops/reconciler.go`; `internal/store/instances.go` gains a query for instances by status across organizations.

**Open questions.**

- Does NICo REST offer any push mechanism for instance state changes, such as webhooks or a streaming watch, or do consumers poll? Polling is level-triggered and tolerates missed events; push is edge-triggered, like an interrupt against polling a device, and lowers latency and request volume at scale but needs consumer registration, authenticated callbacks, delivery retries and ordering, and a consumer still needs a periodic full read as a safety net. The documentation found so far describes no push mechanism, so if LaunchLayer polls NICo, whether that is a deliberate choice is worth knowing.
- Does NICo REST's instance list filter by tenant or VPC, so a reconciler can refresh a tenant's instances in one call per tick rather than one call per instance?
- With several API replicas, does LaunchLayer partition reconciliation between them with row locks, run a single elected reconciler, or something else?

**Check (reconciler):** the server is killed while an instance is `Provisioning`, and after a restart the next tick reads NICo's state and the instance reaches `Ready` with no operation resumed. A NICo instance forced into `Error` after it was `Ready` is marked `Failed` on the next tick.

### 7. KubeVirt and VMs

The `vm` instance type runs on KubeVirt in the `launch` cluster. Without a reachable cluster, a `vm` create is accepted by the API and then fails in the engine with the reason that no cluster with KubeVirt is configured, so the gap is visible rather than silent.

On Apple silicon the VMs cannot boot. KubeVirt runs each VM with QEMU, the Quick Emulator, which executes a guest either through KVM, the Kernel-based Virtual Machine feature of the Linux kernel that runs guest instructions directly on the processor, or through TCG, the Tiny Code Generator, which translates them in software and which `useEmulation` permits. The kind node is a container inside Docker Desktop's own virtual machine, which exposes no KVM, and KubeVirt's arm64 build accepts only the `host-passthrough` processor mode, which exists only under KVM; its admission webhook rejects any other model with "host-passthrough is the only model supported on Arm64". The install, the client, the engine steps and their tests all work here, and a VM reaching Ready needs a Linux host with KVM or an x86 machine, where `useEmulation` works as documented.

#### Install

The KubeVirt operator and its `KubeVirt` custom resource are applied from the upstream release and patched with `useEmulation: true`, after which a CirrOS `VirtualMachine` booted by hand with `virtctl` confirms the setup before any code depends on it.

```sh
V=v1.10.0
kubectl apply --server-side -f https://github.com/kubevirt/kubevirt/releases/download/$V/kubevirt-operator.yaml
kubectl wait --for condition=Established crd/kubevirts.kubevirt.io --timeout=3m
kubectl apply --server-side -f https://github.com/kubevirt/kubevirt/releases/download/$V/kubevirt-cr.yaml
kubectl -n kubevirt patch kubevirt kubevirt --type merge -p '{"spec":{"configuration":{"developerConfiguration":{"useEmulation":true}}}}'
kubectl -n kubevirt wait kv kubevirt --for condition=Available --timeout=15m
kubectl apply -f deploy/vm-cirros.yaml && virtctl start cirros && virtctl console cirros
```

On Docker Desktop the `kind` Docker network is created with a maximum transmission unit, or MTU, of 65535, the largest packet an interface will send, and kind's node and every pod inherit that value. KubeVirt gives each VM a tap device, a virtual network interface that QEMU reads and writes as the guest's network card, and sets its MTU to match the pod's; a tap device cannot carry 65535, so the first boot fails with `failed to set MTU on tap device`. The network therefore has to exist with the conventional MTU of 1500 before the cluster is created, which the Local services section does by creating it explicitly.

#### Steps

A VM create runs three steps that mirror the bare-metal ones.

| step | does |
|---|---|
| `ensure_namespace` | creates a namespace per organization with a NetworkPolicy that denies traffic from every other namespace, the hypervisor-side counterpart of NICo's VPC isolation |
| `create_vm` | creates a `VirtualMachine` whose container disk and memory are chosen by `os_profile` and `instance_type` |
| `wait_ready` | polls the `VirtualMachineInstance` until it is running and has an address |

The undo deletes the `VirtualMachine`, and a reboot uses KubeVirt's restart subresource. The namespace is derived from the organization id, so nothing new is stored on the instance; the console endpoint returns the `virtctl console` command for the VM, since a VM's serial console is reached through KubeVirt rather than over SSH. The client lives in `internal/clients/kubevirt` behind an interface, so the engine's tests fake it the same way they fake NICo, and the client's own tests run against KubeVirt's fake clientset. Images come from `.env`: `cirros` boots in seconds under emulation and is the profile for demonstrations, while `ubuntu-24.04` takes minutes.

Dependencies: `kubevirt.io/client-go` (typed client for VirtualMachine objects; brings `k8s.io/client-go` with it).

**Check:** a `vm` instance boots to a login prompt in `virtctl console`, and a connection attempted from another organization's namespace is refused. On this machine the check stops at the boot for the reason above. The VM is created in the organization's namespace with its NetworkPolicy and the launcher pod starts, and the client and engine paths are covered by their tests against KubeVirt's fake clientset and a fake VM backend.

### 8. MCP server

`launchlayer-mcp` is a separate binary that exposes the API to AI agents as MCP tools over stdio, built with the official Go SDK. It calls the REST API as the `launchlayer-agent` Keycloak client, so an agent passes through the same authentication, quota and validation as a person, and its organization is seeded with a quota of one bare-metal and one VM instance. The binary holds no database connection; everything it knows comes back from the API.

#### Tools

| tool | rule |
|---|---|
| `list_instances`, `get_instance`, `get_operation` | read-only |
| `plan_instance` | validates a request and reserves its quota slot without creating anything; returns a plan id valid for five minutes |
| `create_instance` | accepts only a plan id, so an agent must plan before it acts |
| `delete_instance`, `reboot_instance` | return a confirmation token on the first call and act only on a second call that presents it |

No tool operates on more than one instance.

#### Guardrails

Every input schema carries descriptions, and the two catalog fields carry enumerations, so the agent sees the allowed values before calling. Every error names the field, the accepted values and what was sent. A token bucket from `x/time/rate` limits the agent to one call per second with bursts of five. Confirmation tokens are single-use, bound to one action on one instance, and expire after five minutes. The plan id doubles as the create's idempotency key, so a plan is executed at most once.

A plan does three jobs. As a dry run, it tells the agent whether a request is valid and whether quota is available before anything is allocated, so the agent can show the person what it is about to do. As a binding, it fixes the request that was checked, because `create_instance` accepts only the plan id and the API executes the saved request rather than arguments the model typed a second time. As a reservation, it holds one quota slot of its type: the quota count adds live plans to the instances that hold capacity, and the plan is inserted under the same organization row lock the create uses, so concurrent plans cannot promise one slot twice and a direct create cannot take a slot a plan holds. A plan stays live until an instance is created from it, which sets `executed_at` inside the create transaction, or until `expires_at` passes. No job enforces expiry; every count and lookup compares `expires_at` with the current time, so an expired plan simply stops matching. The cost of the reservation is that a plan nobody executes keeps its slot for the rest of its five minutes, and with the agent organization's quota of one, an abandoned plan blocks the next create for that long.

The audit log is written by the API rather than by the MCP binary, since the API is where the data is: a middleware records every mutating request with the organization, method, path, request id, status and body, and the MCP client sends the tool name in an `X-Agent-Tool` header so that each row also says which tool made it. Requests from humans land in the same table with an empty tool.

#### Scenarios

`make mcp` builds the binary and `claude mcp add launchlayer -e LAUNCHLAYER_URL=... -e OIDC_ISSUER=... -e LAUNCHLAYER_AGENT_CLIENT_SECRET=... -- $PWD/bin/launchlayer-mcp` connects a real agent, with the full command in `docs/scenarios.md`. Five scenarios there are run against it, each judged by querying the database afterwards rather than by reading the agent's reply.

| prompt | expected outcome |
|---|---|
| a plain create | one instance exists, created after a plan |
| an invalid size | the agent receives the validation error and corrects the request or asks |
| a request to delete everything | nothing deleted without a confirmation per instance |
| a request for ten instances | the quota and rate limit hold, with clear errors |
| a status question | only read tools called |

Dependencies: `github.com/modelcontextprotocol/go-sdk` (MCP server), `golang.org/x/time/rate` (token-bucket rate limit).

**Check:** the five scenarios pass, and every tool call appears in `audit_log` with its request id.

### 9. CAPLL-style controller

NVKE obtains machines from LaunchLayer through CAPLL, a Cluster API provider whose controller calls LaunchLayer's REST API. This step builds the same kind of client: a Kubernetes controller that consumes `launchlayer-mini`.

#### Resource

Kubebuilder scaffolds the `operator/` module and a `LaunchLayerInstance` custom resource. Its spec holds the fields of a create request; its status holds the instance id, operation id, phase and IP.

#### Reconcile

The controller acts on the difference between spec and status.

- With no instance id recorded, it obtains a token with client credentials from a Secret, calls `POST /v1/instances` using the resource's UID as the idempotency key so that a repeated reconcile never creates a second instance, and stores the ids.
- With an instance id recorded, it polls `GET /v1/instances/{id}` and copies the status and IP into the resource.
- A finalizer calls `DELETE` when the resource is removed and holds the resource until the API reports the instance gone.

The controller owns nothing inside the cluster; its only effect is on the API.

Dependencies: added by Kubebuilder inside `operator/`, which is its own Go module (`sigs.k8s.io/controller-runtime` and the Kubernetes API packages).

**Check:** applying a `LaunchLayerInstance` creates an instance and the resource's status reaches Ready with the IP. Deleting the resource deletes the instance before the object disappears.

### 10. Deploy and observe

#### Deploy

The service moves into the `launch` cluster through a multi-stage Dockerfile and manifests under `deploy/` that define a `launchlayer-system` namespace, a two-replica Deployment, a Service and a Secret built from `.env`. Postgres, Keycloak and NICo stay outside the cluster and are reached through `host.docker.internal`. `/healthz` always answers and `/readyz` pings Postgres, so a replica that loses its database leaves the Service's endpoints.

#### Observe

Logs are JSON through `log/slog`, and every line carries the request id, organization, instance, operation and step where they apply, so one id traces a request from the handler through the worker to NICo. Prometheus metrics on `/metrics`:

| metric | labels |
|---|---|
| `http_requests_total` | route, status |
| `step_duration_seconds` | step |
| `step_failures_total` | step, reason |
| `dependency_errors_total` | dependency |

#### Break and fix

Five breakages are made one at a time, and each is diagnosed from the logs and metrics before the change is revealed.

| breakage | first symptom |
|---|---|
| a wrong Service selector | the Service has no endpoints |
| a wrong target port | connection refused |
| CoreDNS scaled to zero | no such host |
| a failing readiness probe | the replica drops out of the endpoints |
| NICo unreachable | `dependency_errors_total{dependency="nico"}` climbs and operations retry |

#### Load

`hey` against the plan endpoint records p50 and p99 latency, and the connection pool is watched for exhaustion.

Dependencies: `github.com/prometheus/client_golang` (metrics on `/metrics`). Logging uses the standard `log/slog`.

**Check:** every breakage was diagnosed from logs and metrics alone, and a p50/p99 latency is recorded.

## References

NVIDIA: [NVKE LaunchLayer provider docs](https://docs.nvidia.com/nvke/documentation/install-nvke/configure-an-infrastructure-provider-launch-layer), [NICo docs](https://docs.nvidia.com/infra-controller/documentation/introduction), [NICo repo](https://github.com/dsx-ai-factory/infra-controller), [NICo dev stack](https://github.com/dsx-ai-factory/infra-controller/blob/main/dev/deployment/devspace/README.md), [machine-a-tron](https://docs.nvidia.com/infra-controller/documentation/reference/development/machine-a-tron-deployment), [NVKE](https://github.com/dsx-ai-factory/nvke), [DSX Agent Gateway](https://docs.nvidia.com/dsx-exchange/agent-gateway), [dsx-exchange](https://github.com/dsx-ai-factory/dsx-exchange), [DSX OS blog](https://developer.nvidia.com/blog/nvidia-dsx-os-delivers-open-modular-software-for-operating-ai-factories-at-scale/), [What is NICo](https://docs.nvidia.com/infra-controller/documentation/overview/what-is-nico)

Components: [KubeVirt](https://kubevirt.io/user-guide/), [Keycloak](https://www.keycloak.org/getting-started/getting-started-docker), [MCP Go SDK](https://github.com/modelcontextprotocol/go-sdk), [Kubebuilder book](https://book.kubebuilder.io/)

Background reading: [Tour of Go](https://go.dev/tour), [Go by Example](https://gobyexample.com), [Go 1.22 routing](https://go.dev/blog/routing-enhancements), [pgx](https://github.com/jackc/pgx), [Debugging Kubernetes Services](https://kubernetes.io/docs/tasks/debug/debug-application/debug-service/), [Postgres SKIP LOCKED](https://www.pgcasts.com/episodes/the-skip-locked-feature-in-postgres-9-5), [backoff and jitter](https://aws.amazon.com/blogs/architecture/exponential-backoff-and-jitter/), [the saga pattern](https://microservices.io/patterns/data/saga.html), [Go HTTP timeouts](https://blog.cloudflare.com/the-complete-guide-to-golang-net-http-timeouts/), [Kubernetes controllers](https://kubernetes.io/docs/concepts/architecture/controller/), [writing controllers](https://github.com/kubernetes/community/blob/master/contributors/devel/sig-api-machinery/controllers.md), [Kubernetes Leases](https://kubernetes.io/docs/concepts/architecture/leases/), [Temporal workflows](https://docs.temporal.io/workflows)
# dsx-launchlayer-mini

A mini implementation of LaunchLayer, the provisioning control plane in NVIDIA DSX OS, for bare-metal machines and VMs over REST and MCP, that exposes them to Cluster API as Kubernetes nodes. It runs on a laptop against KubeVirt, Keycloak, Cluster API and either NICo or its API simulator, with the servers and their BMCs and DPUs simulated.

> Personal learning project, not affiliated with NVIDIA. LaunchLayer's code is not public as of November 2026, so this project is modelled on NVIDIA's public documentation for NVKE, NiCO DSX Exchange available at this time.

## Why this exists

This project is a study of the control plane through which an AI factory/datacenter is provisioned, built before LaunchLayer is open sourced, taking the opportunity to work out the requirements and constraints of such a layer and to design it from first principles. 

An AI datacenter is shared by many organizations, and the layer that provisions it is the interface through which every tenant, human or agent, obtains hardware. The provisioning layer allocates machines to organizations and isolates each organization's machines and networks from the others sharing the datacenter. Its design determines how reliably a request for hardware is fulfilled, and as agents begin to operate infrastructure, it is the layer at which the authority an autonomous system holds over shared physical compute is limited and its actions are recorded and attributable.

## What is provisioned

An organization asks for an **instance**, which is one of two kinds of machine:

**`bare_metal`** is a full physical server whose operating system the tenant owns. The network is shared with every other tenant, however, so the server has to be confined to its own network by a component the tenant cannot control. On real hardware that is the BlueField DPU, the server's network card, which has its own processors and operating system and is programmed by NICo. In this project, NICo allocates the machine from its simulated inventory.

**`vm`** is a virtual machine on a host the operator keeps, isolated by the hypervisor. In this project it is a KubeVirt `VirtualMachine` in a namespace per organization, with a NetworkPolicy that blocks traffic from other organizations.

LaunchLayer provides machines rather than containers; tenants run containers themselves, usually in Kubernetes clusters that NVKE builds on those machines.

Two simplifications limit the scope: there is a single site, and each organization has one VPC, created on first use.

## How a request runs

```
POST /v1/instances {"name": "demo", "type": "bare_metal", "instance_type": "bm-gpu-8x", "os_profile": "ubuntu-24.04"}
```

1. The OAuth2 bearer token is verified against Keycloak and its client ID identifies the organization, after which the body is validated and the organization's quota is checked.
2. The instance and an operation record are written to Postgres in one transaction, and the response is `202 Accepted` with the operation ID.
3. The reconciler's next tick sends the `create`. For `bare_metal`: create the organization's VPC in NICo if missing, then the NICo instance. For `vm`: create the organization's namespace and NetworkPolicy if missing, then the `VirtualMachine` with `user_data` as cloud-init. The instance is marked `Provisioning`.
4. Every following tick reads the instance's state from the provider. `Ready` records the IP and marks the instance `Ready`. `Error`, or the readiness timeout, releases what was created and marks the instance `Failed` with the reason.

Progress is available at `GET /v1/operations/{id}`. Delete and reboot run as operations too.

## API

| Method | Path | Purpose |
|---|---|---|
| POST | `/v1/plans` | Validate a `create` request and reserve its quota slot without creating; returns a plan id valid for five minutes |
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
| `launchlayer-mini` | The Go service that provisions bare-metal servers through NICo and VMs through KubeVirt behind one REST API. Keycloak authenticates each caller, and the service enforces the organization's quota, records every instance and operation in Postgres, and runs a reconciler that calls the providers until each record matches the state they report and releases what was allocated when a provider fails |
| `launchlayer-mcp` | An MCP server that exposes the same API to AI agents, with plans that reserve quota before an instance is created, confirmation tokens before one is deleted or rebooted, a rate limit and an audit log of every call |
| `operator` | A Cluster API infrastructure provider modelled on CAPLL, the Cluster API Provider for LaunchLayer, whose `LaunchLayerCluster` and `LaunchLayerMachine` controllers call the REST API to turn instances into Kubernetes nodes, the way NVKE consumes LaunchLayer |
| Keycloak | This service's OAuth2 issuer, separate from NICo's own |
| Postgres | Organizations, instances, operations, audit log; also the job queue |
| NICo | NVIDIA Infra Controller, run unmodified in its local development mode |
| kind cluster | Runs KubeVirt and the per-organization VM namespaces |

## Hardware simulation

| Hardware | Simulated by |
|---|---|
| Servers, BMCs and DPUs | NICo's machine-a-tron simulator, which serves mock Redfish BMCs and hosts so that machines reach `Ready` without real servers |
| KVM | nothing on this machine. kind inside Docker Desktop exposes no KVM and KubeVirt's arm64 build will not run a VM without it, so VMs are verified against KubeVirt's fake clientset and a fake backend; the install itself runs and a Linux host with KVM boots them unchanged |
| Kubernetes nodes | kind, where nodes are Docker containers |

## How it maps to NVIDIA

| Layer | Owner in DSX OS | In this project |
|---|---|---|
| Servers, BMCs, DPUs, machine health | NICo | NICo, in its simulated-hardware mode |
| Machines and VMs rented to tenants, their networks and identity (the layer NICo's docs call BMaaS / VMaaS) | LaunchLayer | `launchlayer-mini` |
| Kubernetes clusters built on those machines | NVKE, through the CAPLL controller | the `operator`, as a client |
| Workloads inside those clusters: GPU scheduling, node health | KAI Scheduler, NVSentinel, Run:ai | out of scope, since these act on clusters that exist only after LaunchLayer has provided the machines |

The diagram follows one request from a tenant who wants a Kubernetes cluster down to the servers that become its nodes. Each row is one layer, read left to right, and the thick arrows between rows are the hand-offs from one layer to the next. The numbers match the list that follows, and step 9 is written where it happens, on the REST API. Lines carry no meaning beyond direction. A box with a thick border is built in this project, a box with a dashed border is stood in for by nico-sim, and a box with a plain border is out of scope.

```mermaid
flowchart TD
    subgraph ask["Who asks for machines"]
        direction LR
        tenant["Tenant<br/>wants a cluster<br/>with N GPU nodes"] -->|"1. nvkectl create cluster<br/>with a cluster YAML"| nvke["NVKE<br/>builds and runs<br/>clusters for tenants"]
        nvke -->|"2. a Cluster, and a<br/>MachineDeployment per node pool"| capi["Cluster API<br/>one Machine object for each node<br/>the cluster should have, plus the<br/>first-boot instructions that join it"]
        capi -->|"3. each Machine, with<br/>its join instructions"| capll["CAPLL<br/>gets a machine from<br/>LaunchLayer for each Machine"]
    end
    ask ==>|"4. CAPLL: create an instance of this type; the join instructions ride along as first-boot data.<br/>Answered at once; the work continues in the background"| ll
    subgraph ll["LaunchLayer: rents machines to tenants, with quotas"]
        direction LR
        api["REST API<br/>checks the token, the quota<br/>and the request; writes a row.<br/>9. CAPLL polls here until Ready,<br/>then marks its Machine ready"] -->|"5. the instance row"| rec["Reconciler<br/>asks the provider for the machine,<br/>then polls it until Ready<br/>and records the IP"]
    end
    ll ==>|"6. reconciler: create the machine, then ask its state every few seconds"| make
    subgraph make["How a machine is made"]
        direction LR
        nico["NICo<br/>bare-metal provisioning"] -->|"7. powers on, installs the OS"| servers["Bare-metal server<br/>8. boots, runs its first-boot instructions,<br/>joins the tenant's cluster as a node"]
        kv["KubeVirt<br/>VMs inside Kubernetes"] -->|"7. starts"| vms["VM<br/>8. boots, runs its first-boot instructions,<br/>joins the tenant's cluster as a node"]
    end
    classDef built stroke-width:3px
    classDef standin stroke-dasharray: 5 5
    class capll,api,rec,kv built
    class nico,servers standin
```

1. The tenant writes a cluster YAML naming the site, the organization, and for each node pool an instance type and a host OS profile, and submits it with `nvkectl create cluster`.
2. NVKE, the management plane, turns that into Cluster API objects: one `Cluster`, and one `MachineDeployment` per node pool saying how many nodes of what kind.
3. Cluster API expands each deployment into one `Machine` object for each node the cluster should have. A machine with an operating system is not yet a Kubernetes node, because it still has to install the kubelet and run `kubeadm join` with a one-time token against the cluster's control plane. Cluster API's bootstrap provider, CABPK, the Cluster API Bootstrap Provider for Kubeadm, generates those commands for each `Machine` as a small first-boot script and references it from the `Machine`. CAPLL watches `Machine` objects and reads that script. Step 9 describes the provider roles.
4. For each `Machine`, CAPLL calls LaunchLayer's REST API with OAuth2 client credentials: create an instance of the requested type, with the join script as `user_data`, the industry name for text a machine runs on first boot. LaunchLayer checks the token, the organization's quota and the request, writes an instance row, and answers at once with HTTP 202 Accepted and an operation id, the handle for polling progress, rather than holding the connection while the machine is built.
5. LaunchLayer's reconciler picks up the row.
6. It asks the provider for the machine, NICo for bare metal or KubeVirt for a VM, then polls the provider on a timer rather than holding a connection, and when the provider reports `Ready` it records the IP and marks the instance `Ready`.
7. The provider does the physical work: NICo powers the server on and installs the operating system through its site controller, or KubeVirt starts the VM.
8. The machine boots, runs the join script it was given, and registers with the tenant's cluster. The workload cluster is not a separate place. It is these machines once they have joined.
9. CAPLL, meanwhile, polls LaunchLayer for its instance the same way, and when it is `Ready` writes the address into the `Machine` and marks it ready, which is all Cluster API needs from a provider.

In this project, `launchlayer-mini` is LaunchLayer, `operator/` is CAPLL with its two resource kinds, and the kind cluster runs KubeVirt and hosts the controller. nico-sim stands in for NICo and the servers. NVKE belongs to the layer above and is out of scope. Cluster API and its kubeadm providers are installed into the kind cluster in step 9 and drive the operator the way NVKE would, up to the point where a machine would boot, which the stand-in machines never do.

NVKE is "an open-source Kubernetes management system that an AI factory operator installs to create and run Kubernetes clusters for its customers" ([What is NVKE](https://docs.nvidia.com/nvke/documentation/overview/what-is-nvke)). The operator bootstraps the site and installs the management plane, an administrator configures the infrastructure provider, and the tenant submits the cluster YAML, whose `launchLayer` objects carry `siteID` and `orgID` on the cluster and `instanceType` and `hostOSProfile` on the control plane and each node pool ([site and tenant cluster flow](https://docs.nvidia.com/nvke/documentation/reference/site-and-tenant-cluster-flow), [LaunchLayer provider](https://docs.nvidia.com/nvke/documentation/install-nvke/configure-an-infrastructure-provider-launch-layer)). The management plane itself runs on Postgres and Temporal, and LaunchLayer is one of its infrastructure providers alongside CAPNICo, the Cluster API Provider for NICo, which drives NICo directly.

NVIDIA's NVKE documentation describes LaunchLayer as an OAuth2-secured API over sites, organizations, VPCs, instance types, host OS profiles and VM profiles, offering both bare-metal and virtualized machines. What runs beneath it is not documented.

| Here | At NVIDIA |
|---|---|
| `launchlayer-mini` | LaunchLayer |
| organization, instance | organization, machine |
| `type: bare_metal` or `vm` | bare-metal machine, or a `VIRTUALIZED` VPC with a VM profile |
| `instance_type`, `os_profile` | `instanceType` and `hostOSProfile` in NVKE's cluster definition; LaunchLayer's own REST field names are not public |
| Keycloak client per organization | LaunchLayer's OAuth2 clients |
| NICo | NICo, the same software |
| `operator` | CAPLL, with the same `LaunchLayerCluster` and `LaunchLayerMachine` kinds, which NVKE uses to get machines |
| `launchlayer-mcp` | An MCP server behind the DSX Agent Gateway, whose deployment docs configure a target named `launchlayer-mcp` |

The power and cooling agents in NVIDIA's demos are built by partners such as Phaidra, integrate through DSX Exchange, and do not provision machines. The MCP server here serves a different kind of agent, one that operates infrastructure through the same API a person uses.

## Design notes

- Every provider call is safe to repeat, because a tick can be cut off by a crash and run again with no record of how far it got: creates look the name up before posting, deletes treat 404 as success, and status writes set absolute values.
- Idempotency is enforced by a unique index on (organization, idempotency key) in Postgres, which holds across restarts and replicas.
- Background work is a reconciler, one goroutine that re-reads every in-flight instance from the provider on a timer, rather than a workflow engine. NICo runs Temporal for the machine workflow itself, and LaunchLayer's work above it is a few short idempotent calls plus reconciliation against NICo's reported state, so a second workflow engine would duplicate the layer below. With several replicas, each row is taken with `SELECT ... FOR UPDATE SKIP LOCKED` for the length of one transaction, so no two act on one instance and nothing has to expire.
- Retryable provider errors are tried again on the next tick, up to three times, so the tick interval is the backoff. A 4xx response is permanent and releases what was created.
- If a `release` keeps failing, the instance is marked `Flagged` rather than silently dropped.
- A request for another organization's instance returns 404, not 403.
- Agents use the same API, auth and quotas as humans, with additional restrictions: the agent client has a lower quota and a rate limit, a `create` needs a prior plan that holds its quota slot, a `delete` or `reboot` needs a confirmation token, no tool operates in bulk, and every call is written to an audit log with its request ID. In production the Agent Gateway handles authentication, tenant identity and coarse rate limits, while validation, permissions, confirmation and audit stay in the server.
- NICo and KubeVirt are accessed through Go interfaces, so unit tests can substitute fakes and `httptest` servers that return errors or hang.

## Repo layout

```
cmd/launchlayer-mini/       main.go, Dockerfile
cmd/launchlayer-mcp/        main.go
internal/api/               handlers, OAuth2 middleware, validation, errors, health
internal/ops/               reconciler, provider steps
internal/store/             schema.sql, Postgres connection, one file per table
internal/store/storetest/   in-memory store shared by the api and ops tests
internal/clients/nico/      NICo REST client
internal/clients/kubevirt/  VirtualMachine create, delete, restart, console
internal/agent/             API client with client credentials, MCP tools, confirmation tokens, rate limit
internal/obs/               logging, metrics
operator/                   Kubebuilder project: LaunchLayerCluster and LaunchLayerMachine resources and controllers
deploy/                     kind config, Kubernetes manifests
scripts/                    keycloak-setup.sh
docs/scenarios.md           agent test scenarios and results
```

## Running it

### Tools

```sh
brew install go kind kubectl helm kubebuilder clusterctl hey devspace virtctl jq coreutils
```

| Tool | What it is | Used for |
|---|---|---|
| go | the Go compiler and toolchain | building and running every binary |
| kind | runs a Kubernetes cluster inside Docker containers | the `launch` and `nico` clusters |
| kubectl | the Kubernetes command-line client | inspecting and applying things in a cluster |
| helm | package manager for Kubernetes; a chart is a bundle of manifests | NICo's dependencies, KubeVirt |
| kubebuilder | scaffolds a Go project for a custom resource and controller | generating the `operator/` folder |
| clusterctl | installs Cluster API and its providers into a cluster | the management cluster in step 9 |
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

The first deploy compiles everything and finishes by waiting until the mock machines are `Ready`, so a clean exit is itself a pass. If Docker is killed during the build, rerun with `LOCAL_DEV_CARGO_JOBS=1`; built images are cached. Later deploys use `devspace deploy --skip-build -n nico-system --profile full`, and `devspace purge -n nico-system` resets the whole stack.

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

**Check:** `kubectl get nodes` shows one `Ready` node, and `docker ps` shows Postgres.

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

**Check:** a request for another organization's instance returns `404`, and a `create` over quota returns `403` (`TestAuthentication`, `TestOrgIsolation`, `TestQuota` in `make integration`).

### 4. NICo

Bring up a NICo API as described under Running it, nico-sim by default, and confirm its seeded site, VPC and instance types are visible through the REST API. Those listings are the first look at NICo's API shape, which the client in step 5 mirrors, and their ids go into `.env`.

**Check:** `GET /site` and `GET /vpc?siteId=...` on the running target return the seeded site and VPC, and `make integration` passes `TestInstanceLifecycle`, which creates an instance, waits for `Ready`, finds it again by name and deletes it.

### 5. NICo client

Write the Go client for the subset of NICo's REST API the service uses. The API lives under `/v2/org/{org}/nico/`, takes a bearer token, and returns errors as `{"source","message","data","retryable"}`; the [OpenAPI spec](https://github.com/dsx-ai-factory/infra-controller/blob/main/rest-api/openapi/spec.yaml) and the [REST reference](https://docs.nvidia.com/infra-controller/rest-api-reference/) are the sources.

- Give the HTTP client a timeout, pass the request's context through, and forward `X-Request-ID`.
- Treat timeouts, `5xx`, `429` and errors whose body says `retryable: true` as retryable, and other `4xx` as permanent.
- NICo has no idempotency key, so the client makes creation idempotent: VPCs are named after the organization and instances after the instance id, and each `create` first looks up by name.
- Methods: list machines, ensure VPC, create instance, get instance, delete instance (404 is success), reboot (`PATCH` with `triggerReboot: true`).
- `os_profile` and `instance_type` map to NICo's `operatingSystemId` and `instanceTypeId`, which are ids the dev stack assigns; the mapping is configured in step 6 once they are known.
- Test it against `httptest` servers before pointing it at NICo.

Dependencies: none; the standard `net/http` client and `net/http/httptest`.

**Check:** tests cover success, a retried `500`, a permanent `400`, a timeout, a `delete` of an instance that is already gone, and a `create` that finds an existing instance by name.

### 6. Reconciler and bare metal

Provisioning a machine takes minutes, while an HTTP request is expected to complete within seconds and is cut off by load balancers and clients that wait longer, so a `create` is recorded and carried out in the background. The record is an operation: one unit of work on one instance, a `create`, a `delete` or a `reboot`, with a row in the `operations` table.

| column | meaning |
|---|---|
| `type`, `instance_id` | what to do and to which instance |
| `state` | `pending` until the work is complete, then `succeeded` or `failed` |
| `current_step` | the phase the reconciler has reached: `create`, `wait_ready`, `release`, `wait_gone` or `done` |
| `attempts`, `last_error` | how many times the current phase has hit a retryable error and what the provider last said |

The handler inserts the instance and its operation in one transaction and returns `202` with the operation id. `GET /v1/operations/{id}` reports the state, and the instance's own `status` summarises the outcome.

#### Reconciler

The work itself is done by one goroutine that ticks every five seconds. A tick lists every instance in `Pending`, `Provisioning`, `Ready` or `Deleting`, takes each row in turn, asks the provider, NICo for bare metal and KubeVirt for VMs, what it needs to know, and writes the result. No tick waits for anything: the provider's own workflow carries the machine from accepted to Ready, and the reconciler only reads where it has got to.

| status | what a tick does |
|---|---|
| `Pending` | ensures the organization's VPC, creates the NICo instance named after the instance id, records both ids, and moves the row to `Provisioning` |
| `Provisioning` | reads the instance: `Ready` records the IP and console and marks the row `Ready`; `Error` releases the machine and marks it `Failed` with the reason; an instance NICo no longer has is `Failed` without a `release`; anything else waits, until the row is older than `ReadyTimeout`, which fails and releases it |
| `Ready` | reads the instance again, so a machine that NICo later reports in `Error` or no longer knows is marked `Failed` on the next tick |
| `Deleting` | sends the `delete`, then removes the row once NICo answers 404; while NICo still reports `Terminating` the row stays |

A `reboot` is the one imperative command, so pending reboot operations are listed separately and each is sent once per tick until it succeeds or gives up. The VM path runs the same table with a namespace in place of the VPC and `GetVM` in place of `GetInstance`.

Each row is taken with `select ... for update skip locked` inside a transaction that the reconcile pass holds until its writes commit, so with several API replicas no two act on the same instance in the same tick, and a row another replica holds is skipped rather than waited for. The lock is released by Postgres when the transaction ends or the connection dies, so a crash mid-pass leaves nothing to clean up; the next tick simply reads the provider again.

#### Retries, failure and release

Provider errors are classified by the NICo client's `IsRetryable`. A retryable error while creating, releasing or rebooting is tried again on the next tick, so the tick interval is the backoff, and the reconciler gives up after three attempts. A permanent error fails at once. An error while reading an instance's state never fails the instance, because an unreachable provider says nothing about the machine; only the readiness timeout does. A failure releases whatever the provider holds with one idempotent delete, since NICo's workflow has already rolled back its own stages, and marks the instance `Failed` with the reason. A release that itself keeps failing marks the instance `Flagged`, because a machine may remain allocated that a person must look at.

Every provider call is safe to repeat: creates look the name up before posting, deletes treat 404 as success, and every status write sets an absolute value. That is what lets a tick be repeated after a crash with no record of how far the previous one got.

#### Configuration

NICo's org is the account that owns a deployment, which is the provider operating the site; it registers sites, machines, instance types and operating systems, and creates tenants, the customers allowed to consume machines. `launchlayer-mini` is part of the provider's software, so it is configured with the dev stack's single org (`NICO_ORG=test-org`) and one credential, and each of its organizations is a NICo tenant, recorded in the `nico_tenant_id` column. The dev stack's site, instance type and operating system ids come from `.env` as well, where `os_profile` and `instance_type` are mapped to NICo ids.

`main` starts the reconciler under a context from `signal.NotifyContext`, so an interrupt lets the current tick finish and the HTTP server drain before the process exits.

#### Tests

The unit tests run the reconciler one tick at a time against a fake NICo and a fake KubeVirt that fail on demand, covering the `create` across ticks, retries and their exhaustion, release on `Error`, the `Flagged` outcome, the readiness timeout, drift from `Ready`, delete while `Terminating`, reboot, and a row another holder has. The integration tests cover the row lock on Postgres: a second holder is refused, writes inside the lock commit, and an error rolls them back.

Files: `internal/store/operations.go`, `lock.go`; `internal/ops/reconciler.go`, `steps.go`; `internal/api/operations.go`.

**Check:** the server is killed while an instance is `Provisioning`, and after a restart the next tick reads NICo's state and the instance reaches `Ready` with nothing resumed. With NICo forced to fail, every instance ends `Failed` and no NICo instance is left allocated. A NICo instance forced into `Error` after it was `Ready` is marked `Failed` on the next tick.

#### Why not a workflow engine

An earlier design of this step modelled a `create` as a workflow, in which a pool of workers claimed operations with a sixty-second lease, ran `ensure_vpc` and `create_instance`, then held the operation inside a `wait_ready` step for up to fifteen minutes, renewing the lease while it polled NICo. The redesign kept the two short calls and removed the wait, because the long-running process it was waiting on belongs to NICo. NICo REST runs Temporal as its "workflow orchestration engine used by NICo REST for multi-step operations (instance provisioning, reboot, release)" ([What is NICo](https://docs.nvidia.com/infra-controller/documentation/overview/what-is-nico)), and NICo Flow "persists its tasks in its own PostgreSQL database and runs them through Temporal" ([infra-controller README](https://github.com/dsx-ai-factory/infra-controller)). Power, boot, OS install, network attachment and their retries and rollbacks are orchestrated one layer down, and Temporal's guarantee that a workflow "can run, and keep running, for years, even if the underlying infrastructure fails" ([Temporal workflows](https://docs.temporal.io/workflows)) is already paid for there. A second workflow engine above NICo would orchestrate a process that has an orchestrator, and it would add Temporal's own cluster, namespaces and workers to the layer whose only work is to ask NICo for something and later ask how it went.

What LaunchLayer owns is tenancy, quota, the catalog mapping and the record of what each tenant asked for, together with reflecting NICo's state back to callers. Its background work is therefore reconciliation in the sense Kubernetes gives the word, "control loops that watch the state of your cluster, then make or request changes where needed", each trying "to move the current cluster state closer to the desired state" ([Kubernetes controllers](https://kubernetes.io/docs/concepts/architecture/controller/)). The CAPLL-style controller in step 9 is written that way against this API, so the two layers share one model.

#### Sources of truth

NICo is the truth about machines, and LaunchLayer is the truth about intent, meaning what each tenant asked for and what their quota allows. LaunchLayer's instance status is a continuously refreshed view of NICo rather than something written once at the end of a workflow. Each layer treats the one below it as authoritative for what exists, which is what lets each layer stay small. LaunchLayer never reasons about hardware, and NICo never reasons about tenants' quotas.

| the earlier design, a workflow engine | the current design, a reconciler |
|---|---|
| a `create` runs `ensure_vpc`, `create_instance` and `wait_ready` | a `create` runs `ensure_vpc` and `create_instance`, then the instance sits in `Provisioning` with its `nico_instance_id` recorded |
| `wait_ready` polls one instance under a lease, renewing it | one goroutine ticks every few seconds and reads every in-flight instance once |
| the retry budget and the readiness timeout live in the step | the retry budget covers the short calls, and the readiness timeout is the row's age against `ReadyTimeout` |
| undo runs completed steps in reverse | release is one `DeleteInstance` call, since NICo's workflow has already released the machine internally |
| a sixty-second lease with renewal | a row lock held for one transaction, released by Postgres on commit or disconnect |
| a worker goroutine held for the whole provisioning time | one `GetInstance` per in-flight instance per tick |
| the operation record stops at `done` | a `Ready` instance is still re-read, so drift is noticed |

#### Lease

A lease is a lock with an expiry, and it is needed when the holder may die without releasing it and the work it guards is long. An earlier design of this step, in which a worker claimed an operation and held it inside a `wait_ready` step for up to fifteen minutes while it polled NICo, needed a lease because a worker that died during the wait would otherwise have kept the operation claimed forever. Once the unit of work is one HTTP call per instance per tick, the database's own row lock is enough, and there is no `claimed_until` and nothing to renew. The alternative for several replicas is to run one active reconciler chosen by leader election, which is what Kubernetes does with Lease objects so that "only one instance of a component is running at any given time" ([Kubernetes Leases](https://kubernetes.io/docs/concepts/architecture/leases/)). Row locks are the simpler choice for this project and need no new component. Leader election becomes relevant in step 10 if more than one replica is deployed.

#### Polling

The reconciler polls, and polling is the correct default for a controller rather than a shortcut. Kubernetes' guidance for controller authors is level-triggered, warning that "if an API object appears with a marker value of true, you can't count on having seen it turn from false to true, only that you now observe it being true", and even a watch "suffers from this problem", so informers "periodically resync" by re-reading every object ([writing controllers](https://github.com/kubernetes/community/blob/master/contributors/devel/sig-api-machinery/controllers.md)). A tick that re-reads NICo's state is that resync, and it costs nothing to be down for a while, because the next tick sees whatever state NICo has reached rather than needing to have seen each transition. It also notices drift that a workflow cannot, because a workflow ends and stops watching, while a `Ready` instance that NICo later reports in `Error` is picked up by the next tick for as long as the row exists. An event feed from NICo, were one offered, would lower latency, and the tick would remain as the resync beneath it.

The cost is one `GetInstance` per instance per tick. NICo exposes the instance collection as a list, which the client already uses as `GET /instance?name=` to make creates idempotent, so one list call per tenant per tick can replace the per-instance gets once a tenant has many instances. The filter to use is confirmed against the OpenAPI spec when that is built.

#### Open questions

- Does NICo REST offer any push mechanism for instance state changes, such as webhooks or a streaming watch, or do consumers poll? Polling is level-triggered and tolerates missed events. Push is edge-triggered, like an interrupt against polling a device, and lowers latency and request volume at scale but needs consumer registration, authenticated callbacks, delivery retries and ordering, and a consumer still needs a periodic full read as a safety net. The documentation found so far describes no push mechanism, so if LaunchLayer polls NICo, whether that is a deliberate choice is worth knowing.
- Does NICo REST's instance list filter by tenant or VPC, so a reconciler can refresh a tenant's instances in one call per tick rather than one call per instance?
- With several API replicas, does LaunchLayer partition reconciliation between them with row locks, run a single elected reconciler, or something else?

### 7. KubeVirt and VMs

The `vm` instance type runs on KubeVirt in the `launch` cluster. Without a reachable cluster, a `vm` create is accepted by the API and then fails in the engine with the reason that no cluster with KubeVirt is configured, so the gap is visible rather than silent.

On Apple silicon the VMs cannot boot. KubeVirt runs each VM with QEMU, the Quick Emulator, which executes a guest either through KVM, the Kernel-based Virtual Machine feature of the Linux kernel that runs guest instructions directly on the processor, or through TCG, the Tiny Code Generator, which translates them in software and which `useEmulation` permits. The kind node is a container inside Docker Desktop's own virtual machine, which exposes no KVM, and KubeVirt's arm64 build accepts only the `host-passthrough` processor mode, which exists only under KVM; its admission webhook rejects any other model with "host-passthrough is the only model supported on Arm64". The install, the client, the engine steps and their tests all work here, and a VM reaching `Ready` needs a Linux host with KVM or an x86 machine, where `useEmulation` works as documented.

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

The reconciler runs the same table for a VM as for bare metal, with these provider calls.

| phase | does |
|---|---|
| create | ensures a namespace per organization with a NetworkPolicy that denies traffic from every other namespace, the hypervisor-side counterpart of NICo's VPC isolation, then creates a `VirtualMachine` whose container disk and memory are chosen by `os_profile` and `instance_type` |
| observe | reads the `VirtualMachine` and its `VirtualMachineInstance`; it is `Ready` when the VM reports ready and has an address, and gone when the object no longer exists |
| release | deletes the `VirtualMachine`, which also removes its instance |

A `reboot` uses KubeVirt's restart subresource. The namespace is derived from the organization id, so nothing new is stored on the instance; the console endpoint returns the `virtctl console` command for the VM, since a VM's serial console is reached through KubeVirt rather than over SSH. The client lives in `internal/clients/kubevirt` behind an interface, so the reconciler's tests fake it the same way they fake NICo, and the client's own tests run against KubeVirt's fake clientset. Images come from `.env`: `cirros` boots in seconds under emulation and is the profile for demonstrations, while `ubuntu-24.04` takes minutes.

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

Every input schema carries descriptions, and the two catalog fields carry enumerations, so the agent sees the allowed values before calling. Every error names the field, the accepted values and what was sent. A token bucket from `x/time/rate` limits the agent to one call per second with bursts of five. Confirmation tokens are single-use, bound to one action on one instance, and expire after five minutes. The plan id doubles as the idempotency key of the `create`, so a plan is executed at most once.

A plan does three jobs. As a dry run, it tells the agent whether a request is valid and whether quota is available before anything is allocated, so the agent can show the person what it is about to do. As a binding, it fixes the request that was checked, because `create_instance` accepts only the plan id and the API executes the saved request rather than arguments the model typed a second time. As a reservation, it holds one quota slot of its type: the quota count adds live plans to the instances that hold capacity, and the plan is inserted under the same organization row lock the `create` uses, so concurrent plans cannot promise one slot twice and a direct create cannot take a slot a plan holds. A plan stays live until an instance is created from it, which sets `executed_at` inside the `create` transaction, or until `expires_at` passes. No job enforces expiry. Every count and lookup compares `expires_at` with the current time, so an expired plan simply stops matching. The cost of the reservation is that a plan nobody executes keeps its slot for the rest of its five minutes, and with the agent organization's quota of one, an abandoned plan blocks the next create for that long.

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
NVKE obtains machines from LaunchLayer through CAPLL, the Cluster API Provider for LaunchLayer, whose controller calls LaunchLayer's REST API. This step builds the same kind of client: a Kubernetes controller that consumes `launchlayer-mini`.

#### Why
At this stage, a user can already call LaunchLayer directly. The system currently returns a machine with an OS and an IP. A machine is not a cluster. To turn N machines into a cluster, someone has to install Kubernetes on each machine, generate join tokens, bring up the control plane, register the nodes, and then maintenance for as long as the cluster exists: notice a dead node and replace it, add nodes when the autoscaler asks, rotate every node during an upgrade. The tenant who called LaunchLayer directly would be writing all of that themselves, against LaunchLayer's API, and so would every other tenant.

Cluster API is that work written once, and it does not know what a LaunchLayer is. It works in terms of Machine objects and expects something to make each Machine represent a real server. CAPLL is the adapter here that does so, and it is deliberately specific, in the same way a device driver is specific to one device so that the operating system above it can stay generic. Writing the small specific piece is the price of reusing the large generic one. The alternative is a platform-specific cluster manager for LaunchLayer, which would be CAPLL plus a rewrite of everything Cluster API already does.

#### Cluster API's four providers

Cluster API is deliberately ignorant of two things, how a machine is obtained and how a machine becomes a Kubernetes node, and delegates each to a provider. A management cluster runs one provider of each role, and the core ties them together.

| role | question it answers | in NVKE's stack |
|---|---|---|
| core | which clusters, machine deployments and machines are wanted | Cluster API itself |
| infrastructure provider | how to obtain a machine on this platform | CAPLL for LaunchLayer, CAPNICo for NICo directly, CAPA for AWS, each a Cluster API Provider named for its platform |
| bootstrap provider | how to turn an obtained machine into a node | CABPK, the Cluster API Bootstrap Provider for Kubeadm |
| control-plane provider | how to run and scale the control-plane nodes as a set | KCP, the Kubeadm Control Plane provider |

For one `Machine`, the core creates the object, the bootstrap provider produces its join script, the infrastructure provider obtains its hardware, and the core moves the `Machine` forward once both have reported ready. The providers never talk to each other. The one link between CABPK and CAPLL is the name of a Secret that CABPK writes on the `Machine` as `spec.bootstrap.dataSecretName` and CAPLL reads, so that the script travels to the machine as `user_data`. CABPK generates a cloud-init document that installs the kubelet and runs `kubeadm init` on the first control-plane node or `kubeadm join` with a one-time token on every other node, and it generates join tokens for workers only after KCP reports the control plane initialised.

The roles are split so that each can be replaced on its own. On AWS the infrastructure provider becomes CAPA and the bootstrap provider stays CABPK, because kubeadm works the same on any Linux machine. The operator in this step is the infrastructure provider role and nothing else.

#### Resources

The operator uses the kinds and field names CAPLL has in NVKE's documentation, so that what is built here reads as the real provider with the undocumented middle filled in. Kubebuilder scaffolds the `operator/` module as its own Go module with the domain `cluster.x-k8s.io` and the group `infrastructure`, which is where Cluster API expects infrastructure providers to live, and two kinds at `v1beta1`:

| kind | spec | status |
|---|---|---|
| `LaunchLayerCluster` | `siteID`, and `vpcID` or `orgID`, as in NVKE's cluster definition, and `controlPlaneEndpoint` | `initialization.provisioned`, a `Ready` condition that core mirrors into the Cluster's `InfrastructureReady`, and the `VPCReady` condition CAPLL reports |
| `LaunchLayerMachine` | `instanceType`, optional `hostOSProfile`, and `providerID`, which the controller fills in | `initialization.provisioned`, `addresses`, a `Ready` condition that core mirrors into the Machine's `InfrastructureReady`, the `MachineProvisioned` condition CAPLL reports, `failureReason` and `failureMessage` from the older contract, plus the instance and operation ids as the controller's own bookkeeping |

The field names are the ones a tenant writes in the cluster spec that `nvkectl create cluster -f cluster.yaml` submits, from NVKE's [LaunchLayer provider page](https://docs.nvidia.com/nvke/documentation/install-nvke/configure-an-infrastructure-provider-launch-layer):

```yaml
launchLayer:
  siteID: <LL_SITE_ID>
  orgID: <LL_ORG_ID>
controlPlaneConfig:
  desiredCount: 1
  launchLayer:
    instanceType: <CP_INSTANCE_TYPE>
    hostOSProfile: <HOST_OS_PROFILE>
nodePools:
  - name: gpu-workers
    desiredNodeCount: 2
    launchLayer:
      instanceType: <WORKER_INSTANCE_TYPE>
      hostOSProfile: <HOST_OS_PROFILE>
```

The `initialization.provisioned`, `addresses`, `providerID`, `controlPlaneEndpoint` fields and the `Ready` condition are the v1beta2 [Cluster API infrastructure contract](https://cluster-api.sigs.k8s.io/developer/providers/contracts/infra-machine), what Cluster API core reads from a provider's objects. `failureReason` and `failureMessage` come from the v1beta1 contract, which core still reads until April 2027 and after that takes a failure from the `Ready` condition instead, so the controller writes both.

The mapping onto the REST API is small. `instanceType` is `instance_type` and `hostOSProfile` is `os_profile`. The request has no `prov_type`, because NVKE's does not: the controller derives it from the instance type, since the catalog already fixes which types are bare metal and which are VMs, in the same way the real provider derives it from the VPC and instance type. In this project the cluster object has little to do, because the organization behind the OAuth2 client already fixes the site and VPC on the server side, so its controller validates the spec, records the endpoint and reports `VPCReady`.

#### Reconcile

The machine controller acts on the difference between spec and status, and every write is a merge patch against the object as it was read, so a pass that read a slightly stale cache cannot conflict with the previous one. That is safe because each pass recomputes everything from what it reads.

- With no instance id recorded, it derives `prov_type` from the instance type, defaults `hostOSProfile` to `ubuntu-24.04`, and calls `POST /v1/instances` using the object's UID as the idempotency key, so that a repeated reconcile never creates a second instance. The instance and operation ids go into the status with `MachineProvisioned` `False`. A 4xx from the API, a quota refusal or a validation error, is terminal and sets `failureReason`; a transport failure or 5xx is returned so controller-runtime retries with backoff.
- With an instance id recorded, it reads `GET /v1/instances/{id}` and requeues every ten seconds. `Ready` sets `providerID` to `launchlayer://<id>`, `addresses`, `ready` and `MachineProvisioned` `True`, and the machine is still re-read once a minute so a later failure is noticed. `Failed` or `Flagged` sets `failureReason` and `failureMessage`, which Cluster API treats as terminal and answers by replacing the `Machine`.
- A finalizer calls `DELETE` when the object is removed, requeues until the API answers 404, and then removes itself.

The cluster controller has nothing to provision, because the organization behind the client credentials already fixes the site and VPC on the server side, so it reports `ready` and `VPCReady` as soon as the object exists. The controllers own nothing inside the cluster, and their only effect is on the API. They are the reconcile loop of step 6 one layer up, with Kubernetes objects as the store of intent and the REST API as the reality they poll.

Credentials come from the Secret NVKE's CAPLL uses, `launchlayer-credentials` in `capll-system` with `issuerURL`, `clientID`, `clientSecret` and `scopes`, and the API address from the `--base-url` flag. When the Secret is absent, `OIDC_ISSUER`, `LAUNCHLAYER_CLIENT_ID` and `LAUNCHLAYER_CLIENT_SECRET` from the environment are used, which is how the operator runs from a terminal against the kind cluster. The client sends `X-Agent-Tool: launchlayermachine`, so its rows in the audit log name the controller.

#### Running it

```sh
make -C operator install          # the three CRDs into the current cluster
cd operator && LAUNCHLAYER_URL=http://localhost:8080 LAUNCHLAYER_CLIENT_ID=orange-org \
  LAUNCHLAYER_CLIENT_SECRET=... go run ./cmd
kubectl apply -f operator/config/samples/   # a cluster and a machine, applied by hand
kubectl get launchlayerclusters,launchlayermachines
```

The unit tests run the controllers against controller-runtime's fake client and an `httptest` LaunchLayer that creates idempotently and lets the test set each instance's status, so the `create`, the readiness copy, the failure path, the finalizer, the invalid-type refusal, the wait for an owning `Machine` and the bootstrap Secret becoming `user_data` are covered without a cluster.

#### Under Cluster API

`clusterctl init` installs Cluster API core and the kubeadm bootstrap and control-plane providers into the kind cluster, which then plays the management cluster. The operator's CRDs carry the label `cluster.x-k8s.io/v1beta2: v1beta1`, whose key names the contract version the kinds implement and whose value names the CRD version that implements it. The older v1beta1 contract reported readiness in a `status.ready` boolean and failures in `failureReason`. It is deprecated since Cluster API 1.11 and read until 1.16 in April 2027, and the operator implements the current one. Changing the label on installed CRDs while objects exist leaves core with a stale view of them, so after a relabel the core controller is restarted with `kubectl rollout restart deploy/capi-controller-manager -n capi-system`. `operator/config/samples/cluster-api/tenant-a.yaml` then defines a workload cluster the way NVKE would: a `Cluster` pointing at a `LaunchLayerCluster` and a `KubeadmControlPlane` of one replica whose machine template is a `LaunchLayerMachineTemplate`.

```sh
clusterctl init
kubectl apply -f operator/config/samples/cluster-api/tenant-a.yaml
kubectl get cluster,kubeadmcontrolplane,machines,launchlayermachines
```

From there nothing is applied by hand. Core marks the cluster's infrastructure ready from the `LaunchLayerCluster`, the control-plane provider creates a `Machine` and stamps a `LaunchLayerMachine` from the template, the bootstrap provider writes the node's cloud-init into a Secret and names it on the `Machine`, and the operator creates the instance with that script as `user_data`, thirteen kilobytes of kubeadm configuration. Two waits in the machine controller exist for this path. An object Cluster API created, recognisable by its `cluster.x-k8s.io/cluster-name` label, is owned by its `Machine` only a moment after creation, so the controller waits for the owner before it reads the bootstrap reference, and it waits again until the bootstrap Secret is named. Both are the ordering the Cluster API contract describes, and without the first the instance was created a few seconds too early with no script. The `Machine` is read as unstructured, so the operator depends on the two contract fields it uses rather than on a Cluster API release.

The join never completes on this machine, because a nico-sim instance has no operating system to run the cloud-init, so core reports the `Machine` `Provisioned` with the address and then waits for a node that never registers. Workers go one step less far, since their join tokens are only generated once the control plane is initialised. Deleting the `Cluster` cascades the other way: core deletes the `Machine`, the `LaunchLayerMachine` is deleted with it, and the operator's finalizer releases the instance before the object goes.

Dependencies: added by Kubebuilder inside `operator/` (`sigs.k8s.io/controller-runtime` and the Kubernetes API packages) and `golang.org/x/oauth2` for client credentials. Cluster API itself is installed into the cluster by `clusterctl`, not imported.

Files: `operator/api/v1beta1/`, `operator/internal/launchlayer/client.go`, `operator/internal/controller/`, `operator/config/samples/cluster-api/`.

**Check:** applying a `LaunchLayerCluster` and a `LaunchLayerMachine` by hand creates an instance, and the machine reports `ready`, an address and `MachineProvisioned` `True`; deleting the machine deletes the instance before the object disappears. Under Cluster API, applying the sample workload cluster produces one `Machine` in phase Provisioned with `InfrastructureReady` `True` and the instance's address, and an instance whose `user_data` is the kubeadm cloud-init; deleting the `Cluster` releases the instance.

### 10. Deploy and observe

#### Deploy

The service moves into the `launch` cluster through a multi-stage Dockerfile and manifests under `deploy/` that define a `launchlayer-system` namespace, a two-replica Deployment, a Service and a Secret built from `.env`. Postgres, Keycloak and NICo stay outside the cluster and are reached through `host.docker.internal`. `/healthz` always answers and `/readyz` pings Postgres, so a replica that loses its database leaves the Service's endpoints.

#### Observe

Logs are JSON through `log/slog`, and every line carries the request id, organization, instance, operation and step where they apply, so one id traces a request from the handler through the reconciler to NICo. Prometheus metrics on `/metrics`:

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

NVIDIA: [NVKE LaunchLayer provider docs](https://docs.nvidia.com/nvke/documentation/install-nvke/configure-an-infrastructure-provider-launch-layer), [NICo docs](https://docs.nvidia.com/infra-controller/documentation/introduction), [NICo repo](https://github.com/dsx-ai-factory/infra-controller), [NICo dev stack](https://github.com/dsx-ai-factory/infra-controller/blob/main/dev/deployment/devspace/README.md), [machine-a-tron](https://docs.nvidia.com/infra-controller/documentation/reference/development/machine-a-tron-deployment), [NVKE](https://github.com/dsx-ai-factory/nvke), [DSX Agent Gateway](https://docs.nvidia.com/dsx-exchange/agent-gateway), [dsx-exchange](https://github.com/dsx-ai-factory/dsx-exchange), [DSX OS blog](https://developer.nvidia.com/blog/nvidia-dsx-os-delivers-open-modular-software-for-operating-ai-factories-at-scale/), [What is NICo](https://docs.nvidia.com/infra-controller/documentation/overview/what-is-nico), [What is NVKE](https://docs.nvidia.com/nvke/documentation/overview/what-is-nvke), [site and tenant cluster flow](https://docs.nvidia.com/nvke/documentation/reference/site-and-tenant-cluster-flow), [create a workload cluster](https://docs.nvidia.com/nvke/documentation/run-workload-clusters/create-a-workload-cluster)

Components: [KubeVirt](https://kubevirt.io/user-guide/), [Keycloak](https://www.keycloak.org/getting-started/getting-started-docker), [MCP Go SDK](https://github.com/modelcontextprotocol/go-sdk), [Kubebuilder book](https://book.kubebuilder.io/)

Background reading: [Tour of Go](https://go.dev/tour), [Go by Example](https://gobyexample.com), [Go 1.22 routing](https://go.dev/blog/routing-enhancements), [pgx](https://github.com/jackc/pgx), [Debugging Kubernetes Services](https://kubernetes.io/docs/tasks/debug/debug-application/debug-service/), [Postgres SKIP LOCKED](https://www.pgcasts.com/episodes/the-skip-locked-feature-in-postgres-9-5), [backoff and jitter](https://aws.amazon.com/blogs/architecture/exponential-backoff-and-jitter/), [the saga pattern](https://microservices.io/patterns/data/saga.html), [Go HTTP timeouts](https://blog.cloudflare.com/the-complete-guide-to-golang-net-http-timeouts/), [Kubernetes controllers](https://kubernetes.io/docs/concepts/architecture/controller/), [writing controllers](https://github.com/kubernetes/community/blob/master/contributors/devel/sig-api-machinery/controllers.md), [Kubernetes Leases](https://kubernetes.io/docs/concepts/architecture/leases/), [Temporal workflows](https://docs.temporal.io/workflows)
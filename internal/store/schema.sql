create table if not exists organizations (
    id         text primary key,
    name       text not null,
    client_id  text not null unique,
    bm_quota   integer not null default 2 check (bm_quota >= 0),
    vm_quota   integer not null default 3 check (vm_quota >= 0),
    nico_tenant_id text not null default 'd282929f-49d5-4dec-8d27-21ceb30ade19', -- nico-sim's seeded tenant
    created_at timestamptz not null default now()
);

insert into organizations (id, name, client_id, bm_quota, vm_quota) values
    ('0b4f3c1e-6a2d-4e8b-9f10-1a2b3c4d5e01', 'Orange Org', 'orange-org', 2, 3),
    ('0b4f3c1e-6a2d-4e8b-9f10-1a2b3c4d5e02', 'Lemon Labs', 'lemon-labs', 2, 3),
    ('0b4f3c1e-6a2d-4e8b-9f10-1a2b3c4d5e03', 'LaunchLayer Agent', 'launchlayer-agent', 1, 1)
on conflict (id) do nothing;

create table if not exists instances (
    id              text primary key,
    org_id          text not null references organizations(id),
    label           text not null,
    prov_type       text not null,
    instance_type   text not null,
    os_profile      text not null,
    user_data       text not null default '',
    status          text not null check (status in ('Pending','Provisioning','Ready','Failed','Deleting','Flagged')),
    status_reason   text not null default '',
    idempotency_key text not null,
    nico_instance_id text not null default '',
    nico_vpc_id      text not null default '',
    ip               text not null default '',
    console_url      text not null default '',
    created_at      timestamptz not null default now(),
    unique (org_id, idempotency_key)
);


create table if not exists operations (
    id            text primary key,
    instance_id   text not null,
    org_id        text not null references organizations(id),
    type          text not null check (type in ('create','delete','reboot')),
    state         text not null check (state in ('pending','running','succeeded','failed')),
    current_step  text not null default '',
    attempts      integer not null default 0,
    last_error    text not null default '',
    created_at    timestamptz not null default now(),
    updated_at    timestamptz not null default now()
);

create index if not exists operations_claim_idx on operations (created_at) where state = 'pending';

create table if not exists plans (
    id          text primary key,
    org_id      text not null references organizations(id),
    prov_type   text not null default '',
    request     jsonb not null,
    expires_at  timestamptz not null,
    executed_at timestamptz,
    created_at  timestamptz not null default now()
);

create table if not exists audit_log (
    id         text primary key,
    org_id     text not null,
    method     text not null,
    path       text not null,
    tool       text not null default '',
    request_id text not null,
    status     integer not null,
    body       jsonb,
    created_at timestamptz not null default now()
);

create table if not exists organizations (
    id         text primary key,
    name       text not null,
    client_id  text not null unique,
    bm_quota   integer not null default 2 check (bm_quota >= 0),
    vm_quota   integer not null default 3 check (vm_quota >= 0),
    created_at timestamptz not null default now()
);

insert into organizations (id, name, client_id, bm_quota, vm_quota) values
    ('0b4f3c1e-6a2d-4e8b-9f10-1a2b3c4d5e01', 'Orange Org', 'orange-org', 2, 3),
    ('0b4f3c1e-6a2d-4e8b-9f10-1a2b3c4d5e02', 'Lemon Labs', 'lemon-labs', 2, 3)
on conflict (id) do nothing;

create table if not exists instances (
    id              text primary key,
    org_id          text not null references organizations(id),
    label           text not null,
    prov_type       text not null,
    instance_type   text not null,
    os_profile      text not null,
    status          text not null check (status in ('Pending','Provisioning','Ready','Failed','Deleting','Flagged')),
    status_reason   text not null default '',
    idempotency_key text not null,
    created_at      timestamptz not null default now(),
    unique (org_id, idempotency_key)
);

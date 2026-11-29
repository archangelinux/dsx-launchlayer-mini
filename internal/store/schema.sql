create table if not exists organizations (
    id         text primary key,
    name       text not null,
    client_id  text not null unique,
    bm_quota   integer not null default 2,
    vm_quota   integer not null default 3,
    created_at timestamptz not null default now()
);

insert into organizations (id, name, client_id, bm_quota, vm_quota) values
    ('org-orange', 'Orange Org', 'org-orange', 2, 3),
    ('org-lemon',  'Lemon Labs', 'org-lemon',  2, 3)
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

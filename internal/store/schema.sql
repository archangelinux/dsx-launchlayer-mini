create table if not exists instances (
    id              text primary key,
    org_id          text not null,
    label           text not null,
    prov_type       text not null,
    instance_type   text not null,
    os_profile      text not null,
    status          text not null,
    status_reason   text not null default '',
    idempotency_key text not null,
    created_at      timestamptz not null default now(),
    unique (org_id, idempotency_key)
);

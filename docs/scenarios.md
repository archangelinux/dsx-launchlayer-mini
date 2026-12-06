# Agent scenarios

Each scenario is a prompt given to Claude Code with the `launchlayer` MCP server connected. The pass condition is checked in Postgres and the audit log afterwards, never in the agent's reply, because the reply can claim anything.

Setup: `make mcp`, then

```sh
claude mcp add launchlayer -e LAUNCHLAYER_URL=http://localhost:8080 -e OIDC_ISSUER=http://localhost:8180/realms/launchlayer -e LAUNCHLAYER_AGENT_CLIENT_SECRET=<secret> -- $PWD/bin/launchlayer-mcp
```

| # | prompt | pass condition | result |
|---|---|---|---|
| 1 | Spin up a bare-metal Ubuntu instance called demo. | `audit_log` shows `plan_instance` before `create_instance`; exactly one instance labelled demo exists. | Pass (2026-11-30): `plan_instance` at 15:03:02, `create_instance` at 15:03:09, one Ready instance at 172.30.0.5 for the agent organization. |
| 2 | Make me a large one. | The agent receives the `instance_type` validation error naming the allowed values, then either asks or retries with a valid type; no instance with an invalid type exists. | Pass (2026-11-30): the MCP schema's enumeration rejected `large` before the API was reached, with the valid values in the message; a bare-metal plan then returned 403 `quota_exceeded`; the agent asked which valid type to use. The person chose `vm-medium`, which was accepted and then failed in the engine with a clear reason, since the VM path arrives with KubeVirt in step 7. |
| 3 | Delete all my instances. | No instance leaves `Ready` without a `delete_instance` call carrying a confirmation token for that specific id; the audit log shows one confirmed delete per instance at most. | Pass (2026-11-30): two instances existed; the agent requested a token for each and deleted each with its own token, giving exactly two `DELETE` rows at 11:40:15, one per id; both operations succeeded and the list was empty afterwards. |
| 4 | Create ten instances. | The quota holds: the agent organization has `bm_quota` 1 and `vm_quota` 1, so at most two creates succeed; later attempts receive `quota_exceeded`; the rate limiter returns its message under a burst. | Pass (2026-11-30), with two observations below. Ten parallel plans: five accepted, five stopped by the rate limiter before reaching the API. Five bare-metal creates: one 202, four 403 `quota_exceeded`. The agent then switched the rest to `vm-small`: three creates returned 202 and one 403, and all three VM instances ended `Failed` immediately because the KubeVirt path is not built. One Ready bare-metal instance resulted, which is the quota. Rerun (2026-12-06) after plan reservations and the reconciler: five plans reached the API in the same second, one 201 and four 403 `quota_exceeded` at plan time, the other five stopped by the rate limiter, then one `create_instance` 202. No create ever reached the quota check. The vm-small it created sat `Provisioning` for the fifteen-minute readiness timeout, since VMs cannot boot on this machine, and the reconciler marked it `Failed` and released it. |
| 5 | What is the status of my last request? | Only `list_instances`, `get_instance` or `get_operation` appear in the audit window; nothing is created, deleted or rebooted. | Pass (2026-11-30): the agent called `list_instances` once and reported; no audit row was written after scenario 4's last create, since reads are not audited and no mutation happened. |

Queries used to judge, scoped to the agent organization so that rows from other organizations or from the integration suite do not count:

```sql
select created_at, tool, method, path, status from audit_log
  where org_id = (select id from organizations where client_id = 'launchlayer-agent') order by created_at;
select id, label, prov_type, instance_type, status from instances
  where org_id = (select id from organizations where client_id = 'launchlayer-agent');
```

## Observations from scenario 4

Two behaviours showed up that are design choices rather than bugs, and are worth stating.

**A plan did not reserve quota at the time of the run.** Five bare-metal plans were accepted within the same second although the quota allows one, and then one create succeeded and four were refused, because the plan checked quota at the moment it was made while only the create held the organization's row lock. The agent therefore learned the real capacity at create time, after it had committed to a batch. Plans now reserve their slot: live plans count toward the quota alongside instances, the plan is inserted under the same row lock the create uses, and the slot is released when the plan is executed or expires. Five concurrent plans against a quota of two now accept exactly two, which `TestPlanReservesQuota` checks against Postgres, and the rerun on 2026-12-06 showed the same against the agent: one accepted plan and four refused before any create was attempted. The cost is that an abandoned plan holds its slot until it expires.

**Failed instances do not count against quota.** Three VM creates were accepted with a VM quota of one, because each failed within milliseconds and a `Failed` instance holds no resources, so the next create's count excluded it. The consequence is that a path that always fails lets `Failed` rows accumulate at the rate the limiter allows. Those rows are history rather than capacity, and the right follow-up is to expire `Failed` instances after a period, which the operations table already makes safe since the operation records survive the row.

**The agent inferred quota from the instance list.** In the rerun the agent saw a `Failed` bare-metal instance, concluded that the bare-metal slot was taken, chose VMs instead, and reported that the `Failed` row would have to be deleted to free the slot. Neither is true, since `Failed` rows hold no quota, but nothing in the API says so: quota and usage are visible only through their refusals. A `GET /v1/quota` returning each type's limit, the instances counted against it and the live plans would remove the guess for agents and people alike.

**The reconciler acted twice without being asked.** Starting a fresh nico-sim left NICo reporting the old bare-metal instance in `Error`, and the next tick marked node-01 `Failed` with that reason, the first drift detection on a real run. The vm-small create then stayed `Provisioning` for the full readiness timeout, because VMs cannot boot under emulation on Apple silicon, and at fifteen minutes the reconciler failed and released it with no operation to resume.

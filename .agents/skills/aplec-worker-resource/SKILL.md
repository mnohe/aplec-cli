---
name: aplec-worker-resource
description: Use the Aplec helper computer (aplec-worker0, formerly aplec-lab1) for shared build, implementation or verification work, or a drained exclusive load-test or qualification lease.
---

# Use the Aplec worker resource

`aplec-worker0` is an Aplec-dedicated helper computer. Use it for shared work when
it has capacity, or under a drained exclusive lease for load testing and
qualification. This policy follows the owner's 2026-12-06 clarification.

The host was renamed from `aplec-lab1` to `aplec-worker0` in
thread `01a24b32-11b4-77e3-98de-ab8252d64222`. Follow the confirmed registry and
connection mapping; this skill does not rename hosts. Compatibility names and
the SSH pin deliberately retain `aplec-lab1`; both names identify the same host
and admission/lease pool. Never count them
as separate capacity or create independent controllers for the same computer.
A future fleet/cloud scheduler remains a separate project.

## Shared use

- Check fresh readiness and CPU/memory headroom against the proposed workload.
  Do not admit additional work while the host is under CPU or memory pressure.
  A slot being free, an empty run inventory, or ample disk space alone does not
  establish available compute capacity.
- Respect the common admission controller and any pending exclusive request.
  Register each admitted job under its real task, role and attempt. Retain its
  ownership through the work and required result export/cleanup.
- Compatible build, implementation and verification helpers may overlap while
  capacity remains healthy. A configured slot ceiling is a backstop, not the
  resource policy or a promise that that many jobs fit.
- If capacity cannot be established or admission is closed, wait/requeue with
  the resource reason. Work already running keeps its ownership. Do not stop
  another job or release its lease to make room.

## Exclusive use

1. Request an exclusive lease through the same admission controller used by
   shared jobs. The pending request must stop admission of new shared jobs
   before waiting for the current jobs to finish.
2. Drain existing work naturally, including its export and cleanup. Grant the
   exclusive lease only after drain is established. A reservation, missing local
   PID or idle-looking host is not itself proof that ownership has ended.
3. Keep admission closed and retain the exclusive lease throughout the exclusive
   operation. Confirm the required quiet conditions before measured work; keep
   setup and compilation outside a measured interval where acceptance requires it.
4. On completion, export and retain the required results, complete cleanup, then
   release exclusive ownership and reopen shared admission. Record a timeout
   or failure as such. Retain ownership while processes, export or cleanup remain
   unresolved; release it after verified cleanup even when the outcome failed.
   Do not publish success or free capacity without evidence.

An exclusive request does not preempt existing work. Multiple exclusive requests
serialize through the controller. A helper job admitted before the drain may
finish; new jobs wait or use another already-authorised compatible environment.

## Execution and observations

Honour a task's required environment. A lane explicitly requiring this lab waits
when it cannot be admitted; a result from another host does not satisfy that
requirement. Preferred-environment work may use an authorised alternative before
lab execution begins. Propagate a real lab failure; do not silently retry it
elsewhere to obtain a pass.

Keep readiness, shared capacity, quietness and lease ownership as separate facts.
A positive capacity observation can coexist with running shared jobs; it must
not be interpreted as proof that an occupied host is idle. Preserve unknown or
quarantined ownership until local and remote process/result disposition is known.

Use the existing pinned connection and normal execution review. This skill does
not add permission to spend, transfer unrelated data, weaken review or change a
task's acceptance. Carry existing owner authorisation into the actual worker and
reviewer request; do not ask for it again merely because an adapter failed.

For the currently deployed host and transitional Itur router, read
[current-host.md](references/current-host.md) when preparing an execution binding
or checking live status. Use the actual controller; do not describe an untested
binding as active enforcement.

# Current host binding

The commissioned host is `aplec-worker0`, `192.168.14.20`, formerly
`aplec-lab1`. Its worker ID is `aplec-worker0`. The existing SSH pin remains
under `HostKeyAlias=aplec-lab1` in `known_hosts_aplec_lab1`; select the provisioned
`pve_s1_ed25519` operator identity explicitly. Preserve that pin: aliases name
one physical machine and must not create another pool.

## Active execution interface

Infrastructure commissions `/usr/local/bin/aplec-worker` as
`aplec-worker0.service`. The protected local endpoint is
`/run/aplec-worker0/control.sock`; the supervisor runs as root and jobs run under
the configured non-root container account. Use the existing `ansible` SSH
connection and authorised `sudo -n` frontend access. Configuration is private
at `/etc/aplec-worker0/config.json` and durable data is under
`/srv/lab/aplec-worker0/`.

- Inspect current status with `sudo -n /usr/local/bin/aplec-worker status
  --endpoint /run/aplec-worker0/control.sock --metrics --format json` over the
  pinned connection. Use `describe` for actual configured capabilities.
- Submit through `job submit`, retaining project/task/role/attempt attribution
  and exact request IDs. Queue mutations use the observed queue revision.
  The worker owns shared admission, pending-exclusive drain, execution, export
  and cleanup. Frontend disconnect does not cancel a job.
- A slot is only a ceiling. Require valid fresh CPU/memory observations and the
  capability/environment relevant to the job. The initial Docker backend has
  a provisioned pinned Debian image; host-installed Android/KVM tooling does not
  imply that this container backend supports device execution.
- The service owns the existing physical host lock throughout its lifetime.
  Do not launch another supervisor or use a different state directory to obtain
  additional capacity. For infrastructure maintenance, explicitly pause the
  new queue, drain ownership naturally, and preserve durable state and retained
  results through verified export and service recovery.

## Retained historical tooling and data

The owner froze Itur awaiting its move and clarified on 2026-12-08 that work
should focus on the new Aplec processes while preserving data. Its source and
datastore were not changed during commissioning. The old workstation Itur
resource router is not the new worker's admission authority; do not route new
Aplec jobs through that historical pool.

`aplec-lab` retains status, receipt inspection and export for earlier records.
Its execution and destructive maintenance operations refuse admission when
`LAB_EXECUTION_AUTHORITY=aplec-worker`. Its `activeRuns` inventory describes the
historical tool, not current worker jobs or available capacity. Earlier runs,
exports, receipts, bundles and sources remain in place. Do not delete, migrate
or reinterpret them merely because execution ownership changed.

The independent host watchdog reports authenticated heartbeats to the existing
observability platform. Grafana monitors heartbeat, observer freshness and supervisor service activity;
read a current worker observation before acting, rather than treating an old
healthy sample or an absent email as proof. Commissioning and qualification
records are in the Aplec workspace's `notes/worker/runtime_qualification.adoc`
and infrastructure's worker runbooks. Use live state to establish readiness;
records of a past pass do not establish current admission.

The Development dashboard `aplec-worker-performance` measures local input
preparation, execution (including the writable copy), retained deliverable export
and cleanup. It does not measure a client's upload/download or imply an automatic
repository cache. Prepared inputs are currently bounded to 256 MiB and 10,000
entries; whole frozen Itur exceeds those bounds. Do not schedule whole-repository
work assuming an automatic checkout/transfer backend or host Android tooling
inside the provisioned Debian container.

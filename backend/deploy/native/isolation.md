# Native session isolation

Use a dedicated host and operator-managed pools. Treat shared mode as experimental
until the checks below pass on the actual kernel, architecture and toolchain.
No VM, container runtime or root filesystem image is involved.

| Host | Direct execution | Shared execution |
| --- | --- | --- |
| Linux amd64 or arm64 | Explicit trusted-host opt-out only | Default, requires helper, kernel isolation and reserved identities |
| macOS | Trusted LaunchAgent, optional filesystem profile | [Experimental darwin-v1](macos.md), offline workloads only. Check the [Native isolation on Darwin](../../../.github/workflows/native-isolation-darwin.yml) GitHub Actions job for the intended revision and repeat the privileged cross-UID E2E test on the target Mac. Use only after both pass. |
| Other systems | Outside this deployment guide | Rejected |

The host administrator, kernel, manager, helper and read-only toolchain are
trusted. Repositories, setup steps and every session process may be hostile.
All processes in a session, including herdr terminals, share one security
identity. Only launch independently authorized agents as separate allocations.
Do not enable same-session multi-tenant tools. Persistent sessions, storage
attachments and Docker are unsupported. Kernel vulnerabilities, timing channels,
host-wide pressure and malicious administrators remain risks.

## Prepare a Linux host

The remaining instructions apply to Linux only.

Use a modern merged-/usr host with unified cgroup v2, clone3 into a cgroup,
cgroup.kill, private PID, network, IPC, UTS, mount and cgroup namespaces,
proc subset=pid, devpts newinstance, memfd, seccomp and close_range. The
helper uses the kernel directly, including on systemd 255. Run the manager
under a dedicated non-root account such as agentapi. No trusted-mode sessions
or other workloads may use this account. Never install the helper setuid.

Reserve an unused range of numeric UID/GID pairs outside local, directory,
subordinate and dynamic account ranges. No host login accounts are created.
The helper checks local account files and running processes at startup and
holds abstract Unix sockets for the range in the host network namespace.
All helpers must run in that namespace. Keep the range reserved until the
service and every workload have been drained.

Build from backend/ with the repository Go version.

```sh
CGO_ENABLED=0 go build -o native-helper ./cmd/native-helper
go build -o ccplant ./cmd/ccplant
```

Install both executables as root-owned 0755 files under /opt/ccplant.
Use a separate copy for the manager which can update its own executable.
The helper checks every component of configured paths for root ownership,
symlinks and group/other write access. Provide a dedicated root-owned public
tools directory, even when empty. Include only approved CLI tools, dependencies
and caches. Audit /usr/bin, /usr/lib, /usr/lib64 on amd64, the CA bundle
and the tools tree for secrets, sockets and writable files. These host trees
are shared read-only. Put additional compilers and headers under tools.
A session sees tools as /usr/local and ccplant as /ccplant.

Example root system service for systemd 255 with the default system.slice.
Replace 12345 with the manager UID and set a reserved range. Choose unique
service paths for each helper. The unit must own its delegated subtree.
The launcher moves itself to a sibling leaf before enabling controllers.

```ini
[Unit]
Description=CCPlant native launcher
After=local-fs.target

[Service]
Type=simple
Delegate=cpu memory io pids
RuntimeDirectory=ccplant-native
RuntimeDirectoryMode=0755
KillMode=control-group
Restart=on-failure
ExecStart=/opt/ccplant/start-helper

[Install]
WantedBy=multi-user.target
```

Install /opt/ccplant/start-helper as a root-owned executable for a unit
named ccplant-native-helper.service.

```sh
#!/bin/sh
set -eu
unit=/sys/fs/cgroup/system.slice/ccplant-native-helper.service
mkdir -p "$unit/launcher"
echo 0 > "$unit/launcher/cgroup.procs"
echo '+cpu +memory +pids +io' > "$unit/cgroup.subtree_control"
mkdir -p "$unit/pool"
exec /opt/ccplant/native-helper \
  --directory /run/ccplant-native --cgroup "$unit/pool" \
  --binary /opt/ccplant/ccplant --tools /opt/ccplant/tools \
  --manager-uid 12345 --first-uid 500000001 --slots 4
```

The helper requires root to create namespaces, mount filesystems, set up
loopback, change identities and control the delegated cgroups. Only use a
dedicated pool directory. At startup it forcibly drains recognized slot
cgroups there. Unknown directories cause refusal. Each slot has 1 CPU of
quota, 2 GiB memory, no swap, 256 tasks, I/O weight 50 and a private 1536 MiB
tmpfs with a 100000 inode ceiling. I/O weight is relative and depends on the
device scheduler. Size the pool to leave capacity for the manager and OS.

## Configure admission

Start the helper first. Use a fresh manager state directory. Linux defaults to
`/run/ccplant-native/helper.sock` for both `native install` and
`native-session-manager`. Specify `--isolation-helper` for a different socket.
Installation checks that the socket exists before enrollment. Startup requires
an idle helper and fails if the helper is unavailable. With `--config`, include both
the helper path and matching OS label in the daemon JSON. The flag cannot
supply a missing helper or override a different path.

```json
{
  "labels": {"native_isolation": "linux-v1"},
  "isolation_helper": "/run/ccplant-native/helper.sock",
  "isolation_https_hosts": []
}
```

Before upgrading an unisolated Linux manager, drain sessions, stop the old
daemon and prepare the helper. Enroll a fresh instance with a new registration
token. Legacy JSON without a matching policy fails startup by default.
For dedicated trusted Linux test hosts only, direct daemon invocation accepts
`--allow-unisolated`. This cannot override an isolated configuration or state
directory. Direct mode can leave detached processes running after deletion.

Set the administrator pool label `native_isolation=linux-v1` and restrict
suppliers to these dedicated managers. Installation sets the matching
registration label. Labels express operator policy and provide no remote
attestation. Protect enrollment, credentials and pool configuration. Upgrade
the parent and all suppliers before allowing untrusted sessions. The runner
rejects unsupported allocation requirements and mismatched identities.
A missing helper, exhausted slot, failed kernel operation or a state directory
previously marked isolated cannot trigger trusted execution.

Use authenticated HTTPS to the parent. External traffic defaults to denied.
See [HTTPS egress](egress.md) for individual Git and model hosts.
Session settings and environment are visible to their own workload. Supply
only session-authorized material. Never put shared keys in those settings.

## Lifecycle and recovery

The manager persists runner reservations before preparation and rechecks
deletion under its mutex before committing launch. The helper accepts only
the configured peer UID, runner ID and ephemeral token over a Unix socket.
It creates the child directly in its cgroup and fresh namespaces. The child
mounts private scratch, drops groups, capabilities and privileges, enables
seccomp and execs ccplant as PID 1. The local provisioner holds a read-only
launch fence through agent exec. Two inherited socketpairs carry HTTP/2
control and runtime traffic. The manager checks the route, lease, runner
and generation, and injects the parent runtime credential only upstream.
No host filesystem socket is resolved through a workload-controlled path.
Manager state, deletion markers and helper diagnostics stay outside the
session. Isolated workload stdout and stderr are discarded.

Deletion closes admission, revokes communication and waits for cgroup.kill
and populated=0 before reclaiming the slot. On manager disconnect the
helper drains the lease. On helper death the namespace init receives SIGKILL.
Restart never reattaches old sessions. The manager requires an idle helper
before fencing stale state. If a drain fails, leave the slot quarantined.
Inspect the helper journal and the slot's cgroup.events and cgroup.procs.
Drain other sessions before restarting the helper with the original range
and paths. Resolve unkillable tasks or reboot the dedicated host before
reusing identities. Keep the isolated marker and deleted runner records.
Use a separate fresh installation for trusted mode.

## Disposable verification

Compile the standalone fixture from backend/. Place it under a root-owned
executable directory with trusted ancestors. On a disposable Linux test host
reserve three unused IDs starting at one less than NATIVE_TEST_UID. Use a
unique unit name on each run. The fixture refuses a unit containing any
other process. It uses its own synthetic binary, ephemeral /run directory,
private cgroup subtree and fake callbacks. It requires no credentials or
existing manager, accounts, services or live sessions.

```sh
CGO_ENABLED=0 go test -c -o native.test ./pkg/nativeisolation
sudo install -m 0755 native.test /opt/ccplant/native.test
sudo systemd-run --unit="ccplant-native-test-$(date +%s)" \
  --wait --collect --pipe -p Delegate=yes -p RuntimeMaxSec=100s \
  --setenv=NATIVE_TEST_UID=500000001 \
  /opt/ccplant/native.test -test.v -test.run='^TestNativeIsolationHost$'
```

The fixture tests simultaneous A/B leases, private files and loopback,
restricted process access, control and runtime traffic, setsid descendants,
pool exhaustion, UID reuse and abrupt manager exit. The separate
[repository E2E](../../../e2e/README.md) exercises the production manager
and provisioner. Run verification/native_session/verify.sh at repository root
for lifecycle model checking and race tests.

No comparative performance numbers are available yet. Before adopting,
repeat the same CLI workload under trusted direct execution, isolation and
a pre-pulled container on the same machine. Record cold and warm p50/p95
allocation-to-first-command and deletion times, incremental physical memory
at increasing concurrency, CPU seconds, disk use and build duration. Report
container infrastructure separately. Require lower warm p95 and lower
incremental memory per session before claiming a performance advantage.

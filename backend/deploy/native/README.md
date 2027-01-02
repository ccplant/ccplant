# Native External Session Manager

Linux installations require the [Linux isolation helper](isolation.md). Prepare the helper, reserved identities and pool before installation. macOS defaults to direct execution on a dedicated trusted host. See the [macOS operator guide](macos.md) for experimental shared execution.

Before enabling shared execution on macOS, check the [Native isolation on Darwin](../../../.github/workflows/native-isolation-darwin.yml) GitHub Actions job for the exact revision you intend to run. Repeat the privileged cross-UID E2E test on the intended test Mac. Enable shared execution only after both checks pass.

## Install the manager

Use the management command to register the machine with the parent proxy, install the daemon, start it, and verify both local health and the parent heartbeat:

```bash
sudo agentapi-proxy native install \
  --upstream https://cc-api.example.com \
  --name native-builder-01 \
  --registration-token '<one-time-token>' \
  --label pool=native \
  --label machine=native-builder-01
```

On macOS omit `sudo`; the command installs a per-user LaunchAgent. `os`, `arch`, and `hostname` labels are detected automatically. The registration token expires after 15 minutes and can be used once.

Each install consumes a newly issued registration token. After installation,
use these lifecycle commands instead of running install again:

```bash
agentapi-proxy native status
agentapi-proxy native doctor
agentapi-proxy native restart
agentapi-proxy native rotate-token
agentapi-proxy native uninstall
```

Linux stores non-secret configuration in `/etc/agentapi-native/config.json`, the connection token in `/etc/agentapi-native/credentials.json`, state in `/var/lib/agentapi-native`, and the managed executable in `/usr/local/libexec/agentapi-proxy/`. macOS uses `~/Library/Application Support/agentapi-native/` and `~/Library/LaunchAgents/com.agentapi.native.plist`.

The daemon needs a parent proxy URL, its enrolled connection token, and a
private state directory. Labels such as
`os`, `arch`, and `pool` are submitted during enrollment. A session tag such
as `allocator.os=linux` is matched against those labels.

On Linux, copy `agentapi-native.service` to `/etc/systemd/system/`, create the `agentapi` user and `/etc/agentapi-native/environment` with mode `0600`, then enable the unit. On macOS, replace all `REPLACE_*` values in `com.agentapi.native.plist`, store it as `~/Library/LaunchAgents/com.agentapi.native.plist`, and load it with `launchctl bootstrap gui/$(id -u) ...`.

On isolated Linux hosts, deletion drains the session cgroup before releasing the UID. In direct mode, each session is placed below `<state-dir>/sessions/<session-id>/`, with independent `home`, `workdir`, ports, logs, and persisted runtime state. Deleting the public session terminates the provisioner process group and removes that directory.

## Restart recovery

Isolated sessions are terminated on manager disconnect. See [isolation recovery](isolation.md) before restarting.

Keep the same private state directory across daemon restarts and run one
manager per directory. On Linux and macOS, the daemon saves each idle runner's
ID, pool and bearer token under `<state-dir>/idle-runners/` (files mode
`0600`). Treat this directory as credentials. The first restart after upgrading
from a version without these files creates new registrations.

After a successful manager heartbeat, the daemon reuses saved registrations
up to the current idle target for each enabled, non-draining pool. Changing
the upstream URL, manager ID, connection token, isolation policy or filesystem
sandbox setting selects a separate set of registrations. A rejected token
(HTTP 401) is discarded. The next reconciliation replaces the runner if needed.

The daemon removes the idle record before launching a workload. Direct-process
sessions recover separately when their process identity and runtime health
checks pass. A restart during provisioning or before allocation acknowledgement
can still interrupt the allocation. Helper-isolated sessions end when the
manager disconnects. Restarting the host also ends local processes.

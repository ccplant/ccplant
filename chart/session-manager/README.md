# session-manager

Deploys only the Kubernetes External Session Manager execution plane. It does
not deploy the parent API, workers, or Redis. Multiple replicas coordinate the
single upstream runner/control loop with a Kubernetes Lease. Idle runners
atomically claim work from the parent; the manager is never pre-selected.

The parent API remains the source of truth for allocations, routes, quotas and
provision status. The manager's chart values are the source of truth for its
Kubernetes workload configuration, including the agent image, sidecars and
resources. The parent neither stores nor overrides the manager's agent image or
other workload settings.

Required values are `parent.url`, the parent connection/HMAC
Secret references, `internalApi.tokenSecretRef.name`, and
`session.provisioner.tokenSecretRef.name`.

The connection Secret must contain `manager-id`, `connection-token`, and
`hmac-secret`. The manager ID is read directly from that Secret. Logical pool
suppliers are assigned by the parent API and returned by heartbeat; this chart
does not configure a pool.

The manager and session Pods are sized independently in this chart. Use top-level
`resources.requests` / `resources.limits` for the manager container and
`session.resources.requests` / `session.resources.limits` for session Pods.
When the executor sidecar is enabled, configure it with
`session.executor.resources`.

Docker-enabled sessions use the legacy `session.dind.mode=privileged` DinD
sidecar by default. Set `session.dind.mode=pod-userns` to run a rootful Docker
daemon without `privileged` in a Kubernetes Pod user namespace. Pod-userns mode
requires Pod user namespace support on every node that can host a session; it
does not require Kata or a custom RuntimeClass. The previous
`session.dind.rootless` boolean remains an upgrade-only compatibility alias,
but it does not mean that the Docker daemon itself runs in Docker rootless mode.

Set `session.dind.mode=dink` for a Kubernetes-backed Docker socket. The chart
installs a namespace-scoped admission rule via cluster-scoped
ValidatingAdmissionPolicy and binding (Kubernetes 1.30+). Installation
requires permission to manage both resources. The manager creates a dedicated
ServiceAccount, Role, RoleBinding and root ConfigMap owned by the session
Service. Each record type has `session.dind.slots` names (default 20).
Keep this setting fixed while sessions exist. Each enumeration performs one
GET per slot. Use a namespace with an unprivileged default account and allow
Kubernetes API access from the runner. The daemon alone receives the projected
token. The agent and executor share the Unix socket. Child workloads run
without a token. Use public images and named volumes. Private credentials,
bind mounts, workload identities and builds are unsupported. External child
egress is disabled by default. The default Docker image setting selects
the pinned dink v0.1.0 build in this mode.

The DinD sidecar image defaults to `docker:dind`. Set `session.dind.image` to
a version tag or digest (for example `docker:28.5.2-dind` or
`docker:dind@sha256:...`) to pin the image used by session Pods.

```yaml
resources:
  requests: {cpu: "100m", memory: "256Mi"}
  limits: {cpu: "500m", memory: "512Mi"}
session:
  resources:
    requests: {cpu: "500m", memory: "512Mi"}
    limits: {cpu: "2", memory: "4Gi"}
```

By default, the authenticated heartbeat also advertises the parent proxy's
semantic version. When it is newer, the elected manager updates its own
Deployment image and the CLI source for newly created session Pods. The
`session.image` asset reference stays fixed across application upgrades. Set
`autoUpgrade=false` to pin the manager to the installed chart version. Existing
session Pods are never restarted or mutated.

Auto-upgrade does not apply Helm chart structure or configuration migrations.
An old chart that auto-upgrades its application image therefore keeps using the
legacy shared Lease; the updated binary retains that default when the dedicated
Lease environment variable is absent. A later `ccplant session-manager install`
detects the missing variable and performs the one-time safe Lease migration
described below. Managers already installed with the new chart keep their
release-specific Lease across auto-upgrades.

Configure shared object storage once under `s3`. Enable reusable Workspace
snapshots independently with `workspace.enabled`; this does not enable idle
suspension or ordinary per-session checkpoint persistence. The optional
`workspace.s3` block selects a complete dedicated S3 service, otherwise the
shared `s3` service is used.

Enable checkpoint persistence separately with `sessionPersistence.enabled`.
Set `backend` to `s3`, or set it to `volume` to keep each session checkpoint on
its workdir PVC. The optional `sessionPersistence.s3` block selects a complete
dedicated S3 service when it is configured.
Volume persistence automatically enables `session.pvc`; no shared manager PVC
is created. `suspendAfter` controls how long an idle session waits before it is
checkpointed and suspended.

On EKS, annotate `serviceAccount.annotations` with
`eks.amazonaws.com/role-arn` and leave both credential Secret references empty.
The manager uses the AWS SDK default credential chain, including IRSA. Static
credentials remain available for S3-compatible services outside AWS.

### Workload identity for Manager and Session Pods
See the [Workload Identity setup guide](../../docs/guide/session-manager-workload-identity.md) for AWS, Google Cloud, and combined deployments.

Top-level `awsWebIdentity` and `googleWorkloadIdentity` configure the
Session Manager container. The corresponding settings under `session` configure
only the `agentapi` container in Session Pods. AWS and Google Cloud can be used
together. Session WIF requires `session.serviceAccount.create: true` and a
different Kubernetes ServiceAccount from the manager.

```yaml
serviceAccount:
  create: true
  name: session-manager
awsWebIdentity:
  roleArn: arn:aws:iam::123456789012:role/ccplant-session-manager
googleWorkloadIdentity:
  credentialConfigMap: manager-google-adc
  audience: https://iam.googleapis.com/projects/123456789012/locations/global/workloadIdentityPools/kubernetes/providers/cluster
session:
  serviceAccount:
    create: true
    name: session-runner
    automount: false
  awsWebIdentity:
    roleArn: arn:aws:iam::123456789012:role/ccplant-session-runner
  googleWorkloadIdentity:
    credentialConfigMap: runner-google-adc
    audience: https://iam.googleapis.com/projects/123456789012/locations/global/workloadIdentityPools/kubernetes/providers/cluster
```

For AWS, register the cluster issuer as an IAM OIDC provider and scope each
role's trust policy to its own ServiceAccount subject and the configured
audience (default `sts.amazonaws.com`). Use this mode without the EKS role
annotation or static AWS credentials. For the manager's S3 clients, leave the
S3 credential Secret references empty.

For Google Cloud, prepare each external-account configuration using
[gcloud create-cred-config](https://docs.cloud.google.com/iam/docs/workload-identity-federation-with-kubernetes#deploy_the_kubernetes_workload)
with these options:

```sh
gcloud iam workload-identity-pools create-cred-config "$PROVIDER_RESOURCE_NAME" \
  --credential-source-file=/var/run/secrets/ccplant/google-workload-identity/token \
  --credential-source-type=text \
  --output-file=credential-configuration.json
```

Create the referenced ConfigMaps in the release namespace with the
`credential-configuration.json` key. The chart sets
`GOOGLE_APPLICATION_CREDENTIALS` to the mounted configuration. Grant each
Kubernetes ServiceAccount subject its own IAM permissions. For impersonation,
generate each configuration with the corresponding Google service account
using `--service-account` and grant impersonation to its matching Kubernetes
subject. For direct resource access, IAM distinguishes the subjects even when
they use the same workload identity pool and provider. The Google setting
provides ADC to workloads that use Google client libraries.

Each mounted token uses its configured audience and rotates automatically.
Session WIF does not require automatic mounting of the Kubernetes API token.
All Session Pods in a release share the Session ServiceAccount and its cloud
permissions. Enable these settings only for a pool whose sessions should all
receive those permissions.

The default manager image is the pure-Go `ccplant` image. Session Pods use `ccplant-agent`
with an independent content-based tag and `IfNotPresent`. An initContainer
copies ccplant into an `emptyDir` mounted read-only at `/opt/ccplant/bin`.
The CLI source always uses the session-manager image repository and the version
embedded when that image was built; it is not independently configurable. The
legacy `session.cliImage` value is accepted during upgrades but ignored.
See [Agent image lifecycle](../../docs/guide/agent-image.md).

Session Pod isolation is configurable per manager release under
`session.isolation`. `disableServiceLinks` suppresses Service-derived environment
variables, while `disableServiceAccountToken` prevents the projected Kubernetes
credentials from being mounted. On Cilium clusters, `blockKubernetesAPI` also
creates a `CiliumNetworkPolicy` that preserves normal session Pod egress while
denying access to the `kube-apiserver` entity. Setting `egressMode` to
`public-only` instead permits kube-dns on TCP/UDP port 53, Cilium's `world`
entity, and this release's session-manager port required by the authenticated
pool-stock claim lifecycle. It default-denies every other cluster-internal
destination, including the kube-apiserver. Service account token mounting is
disabled by default; the other isolation controls remain disabled.

Session Pod placement is configured independently from the manager Pod under
`session.nodeSelector`, `session.affinity`, and `session.tolerations`. The
top-level settings configure placement for the Session Manager's own Pods.
Remove `session.podTemplate` from existing values before upgrading. Use the
dedicated settings for scheduling, resources, sidecars, and volumes.
Move annotations from `session.podTemplate.metadata.annotations` to
`session.podAnnotations` to apply them to newly created runner Pods.

```yaml
session:
  podAnnotations:
    example.com/runner-purpose: "development"
```

Use `session.podResources` to set `spec.resources` on newly created runner Pods:

```yaml
session:
  podResources:
    requests:
      cpu: 500m
      memory: 1Gi
    limits:
      cpu: "2"
      memory: 4Gi
```

This requires Kubernetes with `PodLevelResources` enabled (enabled by default
in v1.34). Size the Pod requests and limits to accommodate the configured
containers, including the executor sidecar. Container-level settings, including
`session.resources` for the agentapi container, still apply.

Add sidecars to every runner Pod created by the Session Manager with top-level
`extraContainers`, and declare their volumes with `extraVolumes`. Both values
accept native Kubernetes Container and Volume objects and apply to runner Pods.
For example, this mounts an existing ConfigMap in each runner sidecar:

```yaml
extraContainers:
  - name: config-watcher
    image: busybox:1.37
    command: ["sh", "-c", "while true; do sleep 3600; done"]
    volumeMounts:
      - name: watcher-config
        mountPath: /etc/watcher
        readOnly: true
extraVolumes:
  - name: watcher-config
    configMap:
      name: watcher-config
```

Resource names and the leader-election Lease are derived from the Helm release
name by default. This allows multiple session-manager releases to run in one
namespace without sharing Kubernetes objects or electing a leader across managers.
Use a distinct release name for each manager. `fullnameOverride` remains available
when a fixed resource name is required and must also be unique within the namespace.
Session and stock inventory discovery is scoped by the manager ID loaded from
the connection Secret, so a
manager cannot adopt, count, reconcile, or purge another manager's workloads in
the shared namespace.

Upgrades are backward compatible with both supported installation paths. The
`ccplant session-manager install` command has always supplied
`fullnameOverride=<release>`, so those resources are already release-qualified
and retain their names. A direct Helm installation that used the old chart's
fixed `session-manager` name is migrated to release-qualified resources on
upgrade; Helm creates the new resources and removes the old release objects.
Older chart versions and binaries remain operable before they are upgraded: the
application retains the legacy allocator Lease default when the new environment
variable is absent, and manager-less local configurations retain namespace-wide
session discovery.

For installer-managed upgrades, the installer detects whether the existing
Deployment still lacks the dedicated Lease setting. That one upgrade uses the
Deployment `Recreate` strategy so no old Pod using the shared Lease overlaps a
new Pod using the release-specific Lease. Helm `--atomic` rollback is enabled for
the migration; later upgrades detect the new setting and return to the normal
rolling strategy.

### Session Pod ServiceAccount

To create a dedicated ServiceAccount for Session Pods in the release namespace
and mount its Kubernetes credentials, set the following values:

```yaml
session:
  serviceAccount:
    create: true
    name: my-release-session
    automount: true
    annotations: {}
```

Omit `name` to use the release-qualified chart name with a `-session` suffix.
With creation enabled,
the manager uses this account even when it receives a parent runtime profile.
The chart grants the account no RBAC permissions. If sessions only need the
account's identity or annotations, leave `automount: false`.

### Session container resources

The chart leaves CPU and memory requests and limits unset for the main
`agentapi` container and the `docker-dind` sidecar by default. Set
`session.resources` for the main container and `session.dind.resources` for DinD
in new session Pods.

```yaml
session:
  resources:
    requests: {cpu: 100m, memory: 256Mi}
    limits: {cpu: "2", memory: 4Gi}
  dind:
    resources:
      requests: {cpu: 250m, memory: 512Mi}
      limits: {cpu: "2", memory: 2Gi}
```

Kubernetes may default a missing request from its corresponding limit or apply
namespace LimitRange defaults.

### Bash audit logging

Bash audit logging is enabled by default for sessions using the executor.
Configure each Session Manager release through its Helm values:

```yaml
session:
  executor:
    enabled: true
    auditEnabled: false
```

With `auditEnabled: true`, the executor requires confirmation that the audit
event was saved before starting Bash. With `auditEnabled: false`, the executor
still runs Bash in its sidecar and skips the audit submission. The setting
applies to session Pods created with the new Session Manager configuration.
Existing running session Pods keep their original setting until replaced.

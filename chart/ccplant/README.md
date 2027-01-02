# ccplant Helm Chart

backendとfrontendを単一のHelm Releaseとしてデプロイします。

デフォルトは、backend/frontend各1 replica、直接Kubernetes session有効、
永続PVC・各種background worker・Redis無効の最小構成です。

frontendの認証Cookie用Secretを先に作成してください。

## GitHub 認証の切り替え

GitHub 認証が有効な場合、既定ではブラウザに ccplant API Token を発行し、GitHub API には Connection を使います。

```yaml
backend:
  config:
    auth:
      github:
        allowLegacyTokens: false
```

一時的に旧方式へ戻す場合は `true` にします。GitHub Token で API に直接認証できるようになるため、エージェントからの直接認証を防ぐ場合は `false` を維持してください。旧方式から戻す際はブラウザで再ログインが必要です。

## GitHub token broker をクラスター内で呼び出す

```yaml
backend:
  api:
    githubBroker:
      inCluster: true
```

backend の Service 名・namespace・ポートから broker のベース URL を自動生成します。
セッションから同じクラスター内の API Service に到達できる場合に有効にしてください。
既定は `false` です。変更は API の更新後、新しく起動する broker 利用セッションに反映されます。

## 推奨: installer CLI

導入は、抽象化された設定ファイルの生成、編集、適用の順で行います。設定の `spec` は
公開 hostname、TLS、永続化など配置先に依存しない意図を表し、Kubernetes や Compose
固有の項目は `target` 以下に分離されています。

本番では再現性のため chart version を固定してください。

```bash
agentapi-proxy control-plane init --target kubernetes --output control-plane.yaml
$EDITOR control-plane.yaml
agentapi-proxy control-plane apply --file control-plane.yaml
```

既存の Helm release から設定ファイルを生成する場合は `generate` を使います。Helm の
実効 values とクラスタ内の Cookie 暗号化 Secret を読み取るため、出力ファイルは
秘密情報を含み、パーミッション `0600` で新規作成されます。既存ファイルは上書きしません。

```bash
agentapi-proxy control-plane generate \
  --namespace ccplant \
  --release ccplant \
  --output control-plane.yaml
```

別の chart registry を利用する場合は、再適用時に使う参照を `--chart` で指定できます。
`export` は `generate` のエイリアスです。

`spec.version`はccplantリリース全体のversionです。Kubernetesではumbrella chartと
backend/frontend image、Composeでは両component imageへ同じversionを適用します。
`control-plane init --version 0.1.0`でも指定できます。`latest`は開発用途向けで、
本番では固定versionを指定してください。

Compose へ配置する場合も同じ `spec` を使います。

```bash
agentapi-proxy control-plane init --target compose --output control-plane.yaml
$EDITOR control-plane.yaml
agentapi-proxy control-plane apply --file control-plane.yaml
```

`control-plane apply --dry-run` は target adapter による生成と検証だけを行います。
Kubernetes adapter は抽象設定から Helm values を生成し、Helm/Kubernetes/chart の互換性と
`helm template` を検証してから install/upgrade します。Compose adapter は Compose
manifest を生成し、`docker compose config` を通してから適用します。

## SOPSによる任意の暗号化

設定はデフォルトでは平文です。SOPSとageを利用する場合は、生成時に公開鍵だけを
指定します。

```bash
agentapi-proxy control-plane init \
  --target kubernetes \
  --encryption sops \
  --age-recipient age1... \
  --output control-plane.yaml
```

既存の平文設定は後から暗号化できます。入力ファイルは変更せず、デフォルトでは
`control-plane.sops.yaml`へ出力します。既存の出力ファイルは上書きしません。

```bash
agentapi-proxy control-plane encrypt \
  --file control-plane.yaml \
  --age-recipient age1...

agentapi-proxy control-plane apply \
  --file control-plane.sops.yaml
```

秘密鍵はCLI引数や設定へ入れず、age identityファイルで渡します。

```bash
agentapi-proxy control-plane edit \
  --file control-plane.yaml \
  --sops-age-key-file ~/.config/sops/age/keys.txt

agentapi-proxy control-plane apply \
  --file control-plane.yaml \
  --sops-age-key-file ~/.config/sops/age/keys.txt
```

`--sops-age-key-file`を省略すると、`SOPS_AGE_KEY_FILE`、その後SOPS標準の鍵探索が
使われます。復号内容はメモリ上で解析し、平文の一時設定ファイルは作りません。

## Helm を直接使う場合

```bash
kubectl create namespace ccplant
kubectl create secret generic agentapi-ui-encryption \
  --namespace ccplant \
  --from-literal=cookie-encryption-secret="$(openssl rand -hex 32)"
```

```bash
helm install ccplant oci://ghcr.io/ccplant/charts/ccplant \
  --version 0.1.0 \
  --namespace ccplant \
  --create-namespace
```

`backend.*`と`frontend.*`以下には各コンポーネントChartのvaluesを指定できます。
デフォルトの `values.yaml` がこの最小構成を定義しています。

注意事項:

- sessionの作業領域はデフォルトで`emptyDir`です。永続化する場合は
  `backend.kubernetesSession.pvc.enabled=true`とStorageClassを設定してください。
- proxyを複数replicaにする場合は、`backend.redis.enabled=true`または
  `backend.externalRedis.addr`を設定する必要があります。
- SCIA、schedule、SlackBot cleanup、stock inventoryは必要な場合だけ有効化してください。

## Frontend Service routing

The frontend Service sends requests to the nginx sidecar in the frontend Pod.
nginx forwards `/api/v1/internal/*` and `/api/proxy/internal/*` directly to the Go
backend at `frontend.config.proxyUrl` (or the release's backend Service), with
the original authentication headers. Other paths go to Next.js in the same Pod.
The same Service handles requests from a Kubernetes Ingress, an external
Gateway, or a client connecting to the Service directly. nginx listens on the
existing Service target port, and Next.js listens on `frontend.internalApiProxy.nextPort`
inside the Pod.

When `backend.internalIngress.enabled=true`, the combined chart sends the two
prefixed paths in the CIDR-restricted Ingress to the same frontend Service.
The API host's unprefixed `/internal` path goes to the backend Service. The
CIDR allowlist applies to requests that enter through the dedicated Ingress.

Set `frontend.internalApiProxy.allowedCIDRs` to enforce an allowlist in the
frontend Pod for both prefixed internal API paths, including traffic reaching
the Service directly. Leave the list empty to use Go's header authentication
alone. Direct requests are checked against the source IP seen by nginx. For
Ingress or other proxies, set `frontend.internalApiProxy.trustedProxyCIDRs`
to the addresses of proxies that sanitize or append to `X-Forwarded-For`.
Keep those proxy ranges separate from the allowed client ranges. If a Service
or load balancer translates the source address without forwarding the original
client IP, nginx can only check the address it sees.

To restrict all routes through the frontend Service, set
`frontend.ipAccess.allowedCIDRs`. For traffic through trusted ingress proxies,
set `frontend.ipAccess.trustedProxyCIDRs`. While the frontend-wide list is
enabled, both checks use the client address determined by this trusted proxy
configuration. An internal API request must pass both CIDR checks when both
lists are enabled, then pass Go authentication.

To expose only webhook deliveries through the frontend Service, configure:

```yaml
frontend:
  ipAccess:
    enabled: true
    allowedCIDRs: []
    webhook:
      enabled: true
      allowedCIDRs: [] # Public. List sender CIDRs here to restrict access.
```

The webhook policy replaces the frontend-wide IP check for
`POST /hooks/github/<id>` and `POST /hooks/custom/<id>`, including their
`/api/v1` and `/api/proxy` aliases. Nginx forwards those
requests to the backend, which still verifies webhook signatures. Webhook
management routes use the frontend-wide policy. A nonempty list under
`ipAccess.allowedCIDRs` also enables the frontend-wide check.

Both policies use `frontend.ipAccess.trustedProxyCIDRs` for trusted proxies
that supply `X-Forwarded-For`. This policy applies to the frontend Service.
Configure any direct backend Ingress separately if it also exposes webhook
receivers. The webhook route requires `frontend.internalApiProxy.enabled=true`.

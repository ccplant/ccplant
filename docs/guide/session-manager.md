# Session Managerをセットアップする

ccplant APIとは別のKubernetesクラスタ、またはLinux/macOSホストにSession Managerを登録・デプロイできます。APIとエージェントの実行基盤を分離したい場合や、実行先を追加したい場合に利用します。

コマンドは次の処理をまとめて行います。

1. 親ccplant APIにSession Managerを登録する
2. 接続用の資格情報をKubernetes Secretまたはホストの資格情報ファイルへ保存する
3. Helm Chartまたはネイティブの常駐サービスをインストールする
4. デプロイ後の資格情報を親APIに対して検証する

AWSやGoogle Cloudへの認証をPodに付与する場合は、[Workload Identityのセットアップ](session-manager-workload-identity.md)を参照してください。

## 必要なもの

- `ccplant` CLI
- 親ccplant APIのURL
- 親ccplantの設定画面で発行したSession Manager登録トークン

Kubernetesへインストールする場合は、対象クラスタへ接続済みの`kubectl`とHelm 3も必要です。ネイティブインストールはLinuxまたはmacOSに対応しています。

`ccplant` CLIは[GitHub Releases](https://github.com/ccplant/ccplant/releases)から利用環境に合うアーカイブをダウンロードし、展開したバイナリを`PATH`の通った場所へ配置してください。

```bash
ccplant --version
```

GitHub Releasesから配布されるCLIは、既定で24時間ごとに安定版の更新を確認します。
更新は署名とSHA-256を検証してからatomicに適用され、実行中のコマンドは現在の
バージョンで完了し、次回起動から新しいバージョンを使用します。

```bash
# ビルド情報と自動更新の状態を確認する
ccplant version --json
ccplant update status

# 直ちに更新を確認・適用する
ccplant update check
ccplant update apply

# 自動更新を永続的に停止・再開する
ccplant update disable
ccplant update enable
```

CIや閉域環境で一時的に更新確認を止める場合は`CCPLANT_AUTO_UPDATE=0`を指定してください。
コンテナ、Kubernetesセッション内のCLI、Native app同梱CLIは、それぞれの配布機構が
更新を管理するため自己更新しません。

::: warning Kubernetesの実行先を確認する
インストール先は現在のkubeconfigコンテキストです。実行前に`kubectl config current-context`で対象クラスタを確認してください。
:::

## インストールする

### 登録トークンを発行する

親ccplantへログインし、設定画面の「セッションマネージャー」から「登録トークンを発行」を選択します。登録トークンは15分間有効で、1回だけ利用できます。発行後は再表示できないため、その場で安全な場所へコピーしてください。

### Session Managerをデプロイする

発行した登録トークンを使い、Session Managerを登録してデプロイします。`--upstream`には親ccplant APIの公開URLを指定します。

::: code-group

```bash [Kubernetes]
umask 077
read -rsp "Registration token: " REGISTRATION_TOKEN
printf '%s' "$REGISTRATION_TOKEN" > ./registration-token
unset REGISTRATION_TOKEN

ccplant session-manager install \
  --upstream https://ccplant.example.com \
  --registration-token-file ./registration-token \
  --namespace ccplant-session \
  --release session-manager \
  --version X.Y.Z
```

```bash [Native]
read -rsp "Registration token: " REGISTRATION_TOKEN

# Linuxではroot権限でsystemd serviceをインストールします。
sudo "$(command -v ccplant)" native install \
  --upstream https://ccplant.example.com \
  --registration-token "$REGISTRATION_TOKEN" \
  --name native-builder-01 \
  --label pool=native

unset REGISTRATION_TOKEN
```

:::

Linux の `ccplant native install` は、インスタンスごとに systemd の自動更新タイマーも登録します。署名付き GitHub Release の CLI と `/usr/bin/python3` が必要です。手動管理する場合はインストール時に `--auto-update=false` を指定します。macOS と Kubernetes のインストールには影響しません。

約15分ごとに安定版を確認し、セッションの稼働中は次回に延期します。更新用サービスが署名とチェックサムを検証し、Manager を再起動します。更新後のローカル状態確認に失敗した場合は旧版に戻します。標準インストールの実行ファイルは既定で `/usr/local/libexec/ccplant-native/agentapi-native/ccplant`、名前付きでは `agentapi-native-<instance>/ccplant` です。隔離用 helper の `--binary` にも同じパスを指定してください。別の場所に設置した実行ファイルや helper 自体は更新されません。

既定インスタンスの確認例です。名前付きの場合は `agentapi-native` に `-<instance>` を付けてください。

```bash
systemctl list-timers ccplant-update-agentapi-native.timer
journalctl -u ccplant-update-agentapi-native.service -n 20
```

Session Podの配置設定など、Chart固有の追加設定はHelm valuesファイルを
`-f`（または`--values`）で渡せます。複数回指定した場合は後のファイルが優先され、
接続資格情報などCLIが管理する値は最後に安全に上書きされます。

```yaml
# session-values.yaml
session:
  nodeSelector:
    workload: agent-session
  tolerations:
    - key: dedicated
      operator: Equal
      value: agent-session
      effect: NoSchedule
  affinity:
    nodeAffinity:
      requiredDuringSchedulingIgnoredDuringExecution:
        nodeSelectorTerms:
          - matchExpressions:
              - key: workload
                operator: In
                values: [agent-session]
```

```bash
ccplant session-manager install \
  --upstream https://ccplant.example.com \
  --registration-token-file ./registration-token \
  --version X.Y.Z \
  -f ./session-values.yaml
```

`X.Y.Z`は使用するccplantリリースのChartバージョンへ置き換えてください。Kubernetes版はNamespaceを必要に応じて作成し、OCI Chart `oci://ghcr.io/ccplant/charts/session-manager`をインストールして、リソースがReadyになるまで最大10分待ちます。
Session Manager が供給する論理 pool は親 ccplant 側で紐づけます。installer や Chart values では pool を指定しません。

### SecretだけをCLIで管理する

Deployment、Service、RBACなどをGitOpsで管理する場合は、`--secrets-only`を指定します。
このモードは親APIへのSession Manager登録と、接続用・内部API用・provisioner用の
3つのKubernetes Secretの作成または再利用だけを行います。Namespace、ServiceAccount、
Helm releaseなど、Secret以外のリソースは作成・更新しません。対象NamespaceはGitOps側で
事前に作成してください。

```bash
ccplant session-manager install \
  --upstream https://ccplant.example.com \
  --registration-token-file ./registration-token \
  --namespace ccplant-session \
  --release session-manager \
  --secrets-only
```

作成されるSecret名は既定で`<release>-parent`、`<release>-internal`、
`<release>-provisioner`です。GitOps側のChart valuesからこれらを参照してください。
名前を固定する場合は`--connection-secret`、`--internal-secret`、
`--provisioner-secret`で上書きできます。SessionManager manifestでは
`spec.secretsOnly: true`を指定します。

`--persistence`を指定すると、各Session Podのworkdirに専用PVCを作成します。suspend/resume時に会話履歴も保存・復元するには、`--persistence-backend volume`を指定します。`volume`バックエンドはSession PVCも自動的に有効化し、Claude Code、Codex、Piのセッション履歴とherdr-coreの状態を同じPVC上の専用ディレクトリに保持します。`--storage-class`を省略した場合はクラスタのデフォルトStorageClassを使用し、`--persistence-size`のデフォルトは`10Gi`です。これはSession Manager Pod自身の共有PVCではありません。

セッションを再利用可能なWorkspaceとして保存するには、元セッションのPVCとは別に、Workspace snapshotを保持するS3またはS3互換ストレージが必要です。資格情報はコマンドラインへ直接指定せず、Session Managerと同じnamespaceにあるKubernetes Secretを参照します。ワークロードアイデンティティなどでS3認証を提供する場合、Secret参照は省略できます。

Workspaceだけを有効化する最小構成は次のとおりです。`--persistence`や
`--persistence-backend`は不要で、自動suspend/resumeは有効になりません。

```bash
ccplant session-manager install \
  --upstream https://ccplant.example.com \
  --registration-token-file ./registration-token \
  --namespace ccplant-session \
  --version X.Y.Z \
  --workspace \
  --s3-bucket ccplant-workspaces \
  --s3-region ap-northeast-1
```

```bash
kubectl -n ccplant-session create secret generic workspace-s3 \
  --from-literal=access-key-id="$AWS_ACCESS_KEY_ID" \
  --from-literal=secret-access-key="$AWS_SECRET_ACCESS_KEY"
```

```bash
ccplant session-manager install \
  --upstream https://ccplant.example.com \
  --registration-token-file ./registration-token \
  --namespace ccplant-session \
  --version X.Y.Z \
  --persistence \
  --persistence-backend volume \
  --storage-class standard \
  --persistence-size 20Gi \
  --workspace \
  --s3-bucket ccplant-workspaces \
  --s3-region us-east-1 \
  --s3-prefix agentapi-sessions/ \
  --s3-access-key-id-secret workspace-s3 \
  --s3-secret-access-key-secret workspace-s3
```

`--workspace`は再利用可能なWorkspaceだけを有効化し、通常セッションの
suspend/resumeは有効化しません。Workspace専用S3が必要な場合は
`--workspace-s3-*`を指定し、省略時は共有の`--s3-*`を利用します。

EKSではSession ManagerのServiceAccountにIRSA roleをannotationし、2つの
credential Secret flagを省略します。`--s3-*`はManager全体の既定値、
`--persistence-s3-*`と`--workspace-s3-*`は各機能だけの完全なoverrideです。

ネイティブ版は、現在の`ccplant`実行ファイルを管理対象の場所へコピーし、Linuxではsystemd service、macOSではユーザーのLaunchAgentとして起動します。macOSでは`sudo`を外して同じコマンドを実行してください。`os`、`arch`、`hostname`ラベルは自動で追加されます。

ネイティブ版は親APIへoutbound接続するため、親APIからホストへのinbound接続やSession Manager用の公開URLは不要です。

`--name` は親ccplantのSession Manager一覧や実行先選択に表示する名前です。登録時に
親側へ保存され、ローカル設定にも保持されるため、サービス再起動、バイナリ更新、
接続トークンのローテーション後も維持されます。`--instance` は同じホスト内での
ローカル識別子、Manager IDは親が発行する不変IDであり、それぞれ別の値です。

正常に完了すると、次の形式でインストール先とマネージャーIDが表示されます。

```text
Session manager session-manager installed in namespace ccplant-session (manager <manager-id>)
```

ネイティブ版では次の形式で表示されます。

```text
Native ESM installed
Instance: default
Manager ID: <manager-id>
Service: <service-name>
Labels: <labels>
```

登録トークンは初回登録にだけ使用し、永続的な接続トークンへ交換されます。Kubernetes版のインストールが成功したら、登録トークンのファイルを安全に削除してください。

::: warning ネイティブセッションの隔離
ネイティブセッションは専用コンテナで隔離されません。1ユーザーまたは相互に信頼できるチーム専用のホストを使用してください。macOSでは`native install`へ`--filesystem-sandbox`を追加すると、セッションのファイルアクセスを制限できます。
:::

### APIキーで登録トークンを自動発行する

自動化が必要な場合は、親APIのAPIキーを使ってCLIに登録トークンを発行させることもできます。通常の対話的なセットアップでは、設定画面から登録トークンを発行する方法を推奨します。

```bash
ccplant session-manager install \
  --upstream https://ccplant.example.com \
  --api-key-file ./parent-api-key \
  --namespace ccplant-session \
  --version X.Y.Z
```

APIキーファイルにはAPIキーだけを保存し、Gitへコミットしないでください。`AGENTAPI_KEY`環境変数から渡すこともできます。APIキーは登録にだけ使われ、Kubernetes SecretやHelm valuesには保存されません。

`--registration-token`で登録トークンを直接渡すこともできますが、シェル履歴への記録を避けるため`--registration-token-file`を推奨します。

## チームのSession Managerとして登録する

設定画面で対象チームのスコープへ切り替えてから登録トークンを発行します。Kubernetes版ではトークンに紐づく所有スコープが使われます。ネイティブ版では、以後のライフサイクル操作にも使うためチームIDを設定へ保存します。

::: code-group

```bash [Kubernetes]
ccplant session-manager install \
  --upstream https://ccplant.example.com \
  --registration-token-file ./registration-token \
  --namespace ccplant-session \
  --release team-builders \
  --version X.Y.Z
```

```bash [Native]
read -rsp "Registration token: " REGISTRATION_TOKEN
sudo "$(command -v ccplant)" native install \
  --upstream https://ccplant.example.com \
  --registration-token "$REGISTRATION_TOKEN" \
  --scope team \
  --team-id <team-id> \
  --name team-builders \
  --label pool=builders
unset REGISTRATION_TOKEN
```

:::

登録トークンを発行するユーザーには、対象チームへSession Managerを登録できる権限が必要です。Kubernetes版でAPIキーからトークンを自動発行する場合は、`--scope team --team-id <team-id>`を指定します。

## インストールを確認する

::: code-group

```bash [Kubernetes]
kubectl --namespace ccplant-session get deployment,pods
kubectl --namespace ccplant-session logs \
  deployment/session-manager \
  --all-containers \
  --tail=100
```

接続資格情報は、デフォルトでは`<release>-parent` Secretに保存されます。値を表示せず、必要なキーが存在することだけを確認できます。

```bash
kubectl --namespace ccplant-session get secret session-manager-parent
```

```bash [Native]
# Linuxではsudoを付けます。macOSでは不要です。
sudo ccplant native status
sudo ccplant native doctor
sudo ccplant native logs --daemon --tail 100
```

:::

ネイティブ版の`doctor`は、サービス、設定ファイルの権限、ローカルヘルスチェック、親APIへのheartbeatを検査します。

親ccplantの画面でSession Managerが接続済みになっていることを確認し、そのManagerまたはPoolを使うセッションを作成してください。Kubernetes版では実行先クラスタにSession Podが、ネイティブ版では対象ホストにセッションプロセスが作成されます。

### OpenAPI から生成したクライアントを移行する

親 API では旧 `GET /internal/external-session-manager/runtime-profile` を提供していません。更新後の OpenAPI からクライアントを再生成すると、`getExternalSessionManagerRuntimeProfile` は生成されなくなります。

Manager 側では、登録済みの有効な Manager の ID を指定して親 API の `GET /internal/session-managers/{id}/runtime-profile` を直接呼び出してください。この内部 API は OpenAPI の生成対象外です。旧設定の共有シークレットや `X-Session-Manager-Token` は使えません。登録時の接続トークンを `Authorization: Bearer <接続トークン>` で送信します。成功時は従来の仕様と同じく `revision` と `profile` を含む JSON が返ります。

## 更新・再実行する

同じNamespaceとReleaseでコマンドを再実行すると、既存のマネージャーIDと接続トークンを維持したままHelm Releaseを更新します。

インストール済みのvaluesは、同じNamespaceとRelease名を指定してYAMLとして取得できます。
デフォルトでは明示的に設定されたvaluesだけを出力するため、そのまま`-f`へ再利用できます。
Chartのデフォルト値を含むcomputed valuesが必要な場合は`--all`を付けます。

```bash
ccplant session-manager values \
  --namespace ccplant-session \
  --release session-manager > session-values.yaml

ccplant session-manager values \
  --namespace ccplant-session \
  --release session-manager \
  --all > session-values-all.yaml
```

```bash
ccplant session-manager install \
  --upstream https://ccplant.example.com \
  --namespace ccplant-session \
  --release session-manager \
  --version NEW_VERSION
```

同じ入力はKubernetes風のmanifestにまとめ、`--file`（`-f`）で読み込めます。
明示したコマンドラインフラグはmanifestの値より優先されます。`valueOverrides`には
任意のHelm valuesを直接記述できますが、親API接続や資格情報などインストーラーが
管理する値は安全のため上書きできません。

`-f`で指定するファイルは常にSessionManager manifestとして読み込みます。Helm
valuesを別ファイルとして判別することはなく、すべて`valueOverrides`の下に記述します。

```yaml
version: v1
kind: SessionManager
metadata:
  name: session-manager       # --release（type: kubernetesでは必須）
  namespace: ccplant-session # --namespace（type: kubernetesでは必須）
spec:
  type: kubernetes
  upstream: https://ccplant.example.com
  registrationTokenFile: ./registration-token
  apiKeyEnv: AGENTAPI_KEY
  apiKeyFile: ""
  scope: user
  teamId: ""
  chart: oci://ghcr.io/ccplant/charts/session-manager
  chartVersion: v1.2.3
  displayName: build-manager
  instanceId: ccplant-session/session-manager
  connectionSecret: session-manager-parent
  internalSecret: session-manager-internal
  provisionerSecret: session-manager-provisioner
  sessionServiceAccount: builder
  persistence: true
  persistenceBackend: volume
  s3Bucket: workspaces
  s3Region: us-east-1
  s3AccessKeyIdSecret: workspace-s3
  s3SecretAccessKeySecret: workspace-s3
  persistenceS3Bucket: workspaces
  persistenceS3Region: garage
  persistenceS3Prefix: agentapi-sessions/
  persistenceS3Endpoint: https://s3.example.com
  persistenceS3AccessKeyIdSecret: workspace-s3
  persistenceS3AccessKeyIdSecretKey: access-key-id
  persistenceS3SecretAccessKeySecret: workspace-s3
  persistenceS3SecretAccessKeySecretKey: secret-access-key
  storageClass: fast
  persistenceSize: 20Gi
  createNamespace: true
  wait: true
  timeout: 10m
valueOverrides:
  replicaCount: 2
  nodeSelector:
    workload: session-manager
```

```bash
ccplant session-manager install -f session-manager.yaml
```

`registrationToken`をmanifestに直接書くこともできますが、Secretをリポジトリに
残さないため、通常は`registrationTokenFile`を使用してください。

接続先URLまたはPoolを変更した場合、CLIは保存済みの資格情報を使って登録情報を更新します。既存インストールの通常の更新時は、登録トークンを指定しないでください。

資格情報を保持するSecretには`helm.sh/resource-policy: keep`が設定されます。Helm Releaseを削除しても自動では削除されないため、再インストール時に同じ接続情報を再利用できます。

### ネイティブ版を管理する

ネイティブ版のバイナリを更新する場合は、新しい`ccplant` CLIへ入れ替えてから`native update`を実行します。既存のインスタンスIDと接続資格情報を維持してサービスを再起動します。稼働中セッションがある場合は更新を拒否します。

```bash
# Linuxではsudoを付けます。macOSでは不要です。
sudo ccplant native status
sudo ccplant native doctor
sudo ccplant native restart
sudo ccplant native update
sudo ccplant native session-list
sudo ccplant native logs --daemon --follow
```

Linuxでは設定を`/etc/agentapi-native`、状態を`/var/lib/agentapi-native`へ保存します。macOSでは`~/Library/Application Support/agentapi-native`以下へ保存します。複数インスタンスを動かす場合は`--instance`と、重複しない`--listen`を指定してください。

アンインストールは稼働中セッションがあると停止します。セッションの終了を待つ場合は`--drain`、親APIの登録を残す場合は`--keep-registration`を指定します。親APIの登録も削除する通常のアンインストールには、APIキーを`--api-key-file`などで渡す必要があります。

```bash
sudo ccplant native uninstall \
  --drain \
  --api-key-file ./parent-api-key
```

## 主なオプション

### Kubernetes版

| オプション | デフォルト | 説明 |
| --- | --- | --- |
| `--namespace`, `-n` | `ccplant-session` | インストール先Namespace |
| `--release` | `session-manager` | Helm Release名 |
| `--name` | Release名 | 親APIに表示する名前 |
| `--pool` | `default` | このManagerが提供する論理Pool |
| `--instance-id` | `<namespace>/<release>` | 再登録でも変えない一意なインスタンスID |
| `--version` | 未指定 | Session Manager Chartのバージョン |
| `--chart` | 公式OCI Chart | 利用するHelm Chart |
| `--session-service-account` | 未指定 | Session PodにマウントするServiceAccount。存在しなければ権限なしで作成する。未指定時はServiceAccount tokenをマウントしない |
| `--persistence` | `false` | Session Podのworkspaceに専用PVCを作成する |
| `--persistence-backend` | 未指定 | セッション状態の永続化方式。`volume`でsuspend/resume時の会話履歴をSession PVCへ保存する |
| `--s3-bucket` | 未指定 | Session Manager機能で共有するS3 bucket |
| `--s3-region` | 未指定 | 共有S3のAWS region |
| `--s3-prefix` | 未指定 | 共有S3のkey prefix |
| `--s3-endpoint` | 未指定 | 共有S3互換endpoint |
| `--s3-access-key-id-secret` | 未指定 | 共有S3 Access Key IDのSecret。IRSA利用時は省略 |
| `--s3-secret-access-key-secret` | 未指定 | 共有S3 Secret Access KeyのSecret。IRSA利用時は省略 |
| `--workspace` | `false` | 再利用可能なWorkspace snapshot機能を有効化 |
| `--workspace-s3-bucket` | 未指定 | Workspace専用S3 bucket。省略時は共有S3を利用 |
| `--workspace-s3-region` | 未指定 | Workspace専用S3 region |
| `--workspace-s3-prefix` | 未指定 | Workspace専用S3 key prefix |
| `--workspace-s3-endpoint` | 未指定 | Workspace専用S3互換endpoint |
| `--persistence-s3-bucket` | 未指定 | セッションcheckpoint専用S3 bucket |
| `--persistence-s3-region` | 未指定 | checkpoint用S3 region |
| `--persistence-s3-prefix` | 未指定 | checkpoint用S3 key prefix |
| `--persistence-s3-endpoint` | 未指定 | S3互換ストレージのendpoint |
| `--persistence-s3-access-key-id-secret` | 未指定 | S3 Access Key IDを格納したSecret名 |
| `--persistence-s3-access-key-id-secret-key` | `access-key-id` | Secret内のAccess Key IDのkey |
| `--persistence-s3-secret-access-key-secret` | 未指定 | S3 Secret Access Keyを格納したSecret名 |
| `--persistence-s3-secret-access-key-secret-key` | `secret-access-key` | Secret内のSecret Access Keyのkey |
| `--storage-class` | 未指定 | Session PVCのStorageClass。未指定時はクラスタのデフォルトを使用 |
| `--persistence-size` | `10Gi` | Session PVCごとの容量 |
| `--timeout` | `10m` | Helm処理のタイムアウト |
| `--wait` | `true` | リソースがReadyになるまで待つ |
| `--create-namespace` | `true` | Namespaceがなければ作成する |

### ネイティブ版

| オプション | デフォルト | 説明 |
| --- | --- | --- |
| `--name` | ホスト名 | 親APIに表示する名前 |
| `--listen` | `:8080` | ローカルdaemonの待受アドレス |
| `--label` | 自動検出ラベル | Managerラベル。複数回指定可能 |
| `--instance` | `default` | 同じホストで複数稼働させる場合のインスタンス名 |
| `--automatic-assignment-enabled` | `false` | このManagerへの自動割り当てを許可する |
| `--filesystem-sandbox` | `false` | macOSでファイルアクセスを制限する |
| `--inherit-runtime-profile` | `false` | 親APIから受け取るruntime profileを適用する |

すべてのオプションは次のコマンドで確認できます。

```bash
ccplant session-manager install --help
ccplant native install --help
```

## トラブルシューティング

### Kubernetes設定を読み込めない

`load Kubernetes config`で失敗する場合は、`KUBECONFIG`と現在のコンテキストを確認します。

```bash
kubectl config current-context
kubectl auth can-i create deployments --namespace ccplant-session
kubectl auth can-i create secrets --namespace ccplant-session
```

### 登録トークンが必要と表示される

初回インストールでは、設定画面で新しい登録トークンを発行し、`--registration-token-file`で指定してください。トークンは15分で期限切れになり、使用後は再利用できません。

### 既存の資格情報が親APIに拒否される

設定画面で対象Manager用の登録トークンを再発行します。既存の接続Secretがある状態では登録トークンを指定できないため、メンテナンス時間を設け、既存セッションへの影響を確認してからSecretを置き換えてください。通常のアップグレードではSecretを削除せず、登録トークンも指定しません。

### Helmの待機がタイムアウトする

Podの状態とイベントを確認します。

```bash
kubectl --namespace ccplant-session get pods
kubectl --namespace ccplant-session describe deployment session-manager
kubectl --namespace ccplant-session get events --sort-by=.lastTimestamp
```

親APIへHTTPSで到達できること、クラスタからOCI Chartとコンテナイメージを取得できることも確認してください。

## heartbeat が途切れたとき

送信元のログで `heartbeat send failed` を探し、`kind` と `target_id` で対象を特定します。`manager` は Manager heartbeat、`runner_poll` は待機 runner の割り当てポーリング、`runtime_poll` は実行中のセッションのポーリングを表します。`last_success_at`、`gap_ms`、`consecutive_failures` で途切れた時間を確認できます。初回成功と失敗後の復旧は `heartbeat accepted` に出ます。

`heartbeat_id` で親 API の `heartbeat receive failed` と突き合わせます。API 側の `stage` は認証、在庫照合、生存時刻の保存、Manager の生存確認など、処理が止まった箇所を示します。`receiver_acknowledged` が true の場合は受信ハンドラが相関 ID を返しています。HTTP 応答を受信できなかった場合は、送信側の `stage` で DNS、接続、TLS 証明書、タイムアウトを確認できます。

待機 runner が期限切れで退役した場合、親 API の `runner retired after heartbeat expiry` に runner ID、最終確認時刻、経過時間、適用した TTL が出ます。OpenTelemetry が有効な環境では `trace_id` でも検索できます。

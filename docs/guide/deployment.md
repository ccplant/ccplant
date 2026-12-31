# デプロイ

本番環境では、統合Helm ChartによるKubernetesデプロイを基本構成とします。評価用途にはDocker Composeを利用できます。

## Helmでインストールする

リリースで公開されるOCI Chartを利用します。`VERSION` は利用するリリース番号へ置き換えてください。

```bash
helm upgrade --install ccplant \
  oci://ghcr.io/ccplant/charts/ccplant \
  --version VERSION \
  --namespace ccplant \
  --create-namespace \
  --values values.yaml
```

利用可能な設定は [`chart/ccplant/values.yaml`](https://github.com/ccplant/ccplant/blob/main/chart/ccplant/values.yaml) を参照してください。Secret値はGitへ直接コミットせず、Kubernetes Secretまたは利用中のSecret管理基盤から渡してください。

## インストール後の確認

```bash
kubectl --namespace ccplant get pods
kubectl --namespace ccplant get services
```

バックエンドCLIの `doctor` は、Helm Release、Deployment、参照されるSecretを検査し、Secretの値を表示せずに問題を報告します。

```bash
agentapi-proxy doctor --namespace ccplant --release ccplant
```

## 管理設定の履歴と稼働設定を確認する

管理者が管理画面で「履歴に保存」を押すと、監査や比較に使える新しい版が作成されます。「変更履歴」の「最新の保存版」は最後に保存された内容を示します。「この内容を復元」も過去の版を残して新しい版を作成し、マスクされた秘密値は現在の保存値を維持します。

**保存・復元しても稼働設定は変わりません。** `PUT /admin/system-settings` の成功応答も `runtime_applied: false` です。再起動しても保存版は読み込まれません。稼働設定を変更するには該当する Helm の値や参照先の Secret を更新し、上記の手順で再デプロイして対象機能の動作を確認してください。

## 本番化チェックリスト

- 外部公開前に認証を有効化する
- TLSを終端し、公開URLを正しく設定する
- 永続KVストアと必要なバックアップを構成する
- API、ワーカー、セッションへ適切なリソース制限を設定する
- メトリクス、ログ、トレースとアラートを構成する
- エージェントの認証情報をSecretとして管理する

APIとは別のKubernetesクラスタへエージェント実行基盤を追加する場合は、[Session Managerのセットアップ](./session-manager)を参照してください。

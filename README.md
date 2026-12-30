# ccplant

`agentapi-proxy` と `agentapi-ui` を一体で開発・リリースするモノレポです。

## Structure

- `backend/` — Go製のAgentAPI proxyとCLI
- `frontend/` — Next.js製のWeb UI
- `docs/` — MarkdownとVitePressで構築する公開ドキュメントサイト
- `backend/helm/agentapi-proxy/` — `backend` Helm Chart
- `frontend/helm/agentapi-ui/` — `frontend` Helm Chart
- `chart/ccplant/` — backend/frontendをまとめて配布するHelm Chart

## API トークンとセッション内の認証

個人用とチーム用のトークンは `/api-tokens` で発行・一覧表示・失効します。個人用は本人、チーム用は対象チームのサービスアカウントとして動作します。旧 `/users/me/api-key` は廃止しました。旧キーを使っている場合は更新前に必要な権限を持つ名前付きトークンを発行し、利用先を切り替えてください。更新後は旧キーを使用していたセッションを再起動してください。

Kubernetes セッション内で `ccplant client` がローカルの Unix ソケットを使う場合、API トークンの設定は不要です。ブローカーが操作と対象セッションを検査し、上流 API に対して認証します。外部からの HTTP 接続には通常の認証が必要です。

## Development

`OPENAI_BASE_URL` and `ANTHROPIC_BASE_URL` set on the proxy process are used as
system-wide defaults when an OpenAI-compatible or Anthropic-compatible API
connection is saved without an explicit Base URL. They are not propagated to
sessions that use other connection modes.

```bash
make backend-test
make frontend-test
make docs-build
make chart-test
```

ローカル起動にはDocker Composeを利用できます。

```bash
docker compose up --build
```

ドキュメントを編集・プレビューする場合は次を実行します。

```bash
cd docs
bun install
bun run dev
```

`main`ブランチへ反映されたドキュメントはGitHub Actionsにより
[GitHub Pages](https://ccplant.github.io/ccplant/)へデプロイされます。

## Release

`vX.Y.Z` タグから、1つのGitHub Releaseとして以下を発行します。

- GoReleaserでビルドした`agentapi-proxy`バイナリ
- `ghcr.io/ccplant/ccplant-backend:vX.Y.Z`
- `ghcr.io/ccplant/ccplant-frontend:vX.Y.Z`
- `oci://ghcr.io/ccplant/charts/backend:vX.Y.Z`
- `oci://ghcr.io/ccplant/charts/frontend:vX.Y.Z`
- `oci://ghcr.io/ccplant/charts/ccplant:X.Y.Z`

分離Helm Chartは旧リポジトリのvalues、テンプレートおよび`v`付きの
version/appVersionを維持し、`backend`と`frontend`の名前で個別にリリースします。
統合`ccplant` Chartも引き続き同時にリリースします。

新モノレポを正とし、`backend/`と`frontend/`はそれぞれ旧リポジトリへ
同期PRとしてバックポートします。

## リポジトリの参照先

特に言及のない場合、リポジトリはカレントディレクトリのものを参照しています。

## 前提条件

作業を開始する前に、以下の前提条件を必ず確認してください：

### 秘匿情報の取得

ユーザーが実行中のセッションへ一時的な秘匿情報を登録した場合は、次のコマンドで取得してください：

```bash
ccplant client consume-secret
```

引数は不要です。セッション向けに登録された未取得の情報が古い順に1件だけ標準出力へ返ります。同じ情報は、ユーザーが明示的に再取得を許可した場合に限り、もう一度取得できます。取得した値を会話、ログ、またはコマンドライン引数へ表示しないでください。未取得の情報がない場合、コマンドは失敗します。

### default ブランチ

作業をプッシュする際は**必ず**ブランチを切って作業してください。default branch にはプッシュしないでください。

### Git author

コミットを作成する前に、現在利用できる GitHub token で `gh auth status` を実行し、対象ホストの active account を確認してください。Git author はその認証済みアカウントの identity を尊重して設定し、リポジトリや image に残っている別ユーザーの `user.name` / `user.email` をそのまま使用しないでください。

名前とメールアドレスが必要な場合は、同じ認証状態で取得した `gh api user` の `name` / `login` / `email` / `id` を使用してください。公開メールアドレスがない場合は `<id>+<login>@users.noreply.github.com` を使用します。GitHub App の installation access token では `gh api user` が HTTP 403 を返します。ユーザーの author を裏付けるには、ユーザーとして認証したトークンで同じホストの `gh api user` を実行してください。その認証が利用できない場合や認証済みアカウントを特定できない場合は、コミット前にユーザーへ author の名前とメールアドレスを確認してください。

### ツール選定

mise コマンドを利用することができます。言語のインタプリタが存在しない場合や実行したいコマンドが存在しない場合、積極的に mise を活用して作業を実施してください。

## Agent image に同梱されているソフトウェア

このセッションの標準 agent image には、主に以下のソフトウェアが同梱されています。追加インストールの前に、利用可能なコマンドを確認してください。

- Agent CLI: Claude Agent SDK の `claude`、`codex`、`agent` / `cursor-agent`、`pi`、`agy`
- Agent Client Protocol adapter: `claude-agent-acp`、`codex-acp`、`pi-acp`、Pi 用 MCP adapter
- セッション・連携: `ccplant`、`acp-posts`、`github-mcp-server`、`skills`
- 永続ターミナル: herdr-core の `hc`。バックグラウンド実行、detach/attach、画面履歴の取得、別 agent の起動や待機に利用できます。agent 向けの利用方法は `hc --skill`、コマンド一覧は `hc --help` で確認してください。
- 開発・運用 CLI: `git`、`gh`、`docker`、`docker compose`、`mise`、`uv` / `uvx`、`otelcol`
- 基本ツール: `bash`、`curl`、`make`、`jq`、`sudo`、`procps`、`iptables`

`docker` は CLI と Compose plugin のみで、Docker daemon は同梱されていません。`node`、`npm`、`npx` は Node.js 22 の公式ディストリビューションです。必要な言語処理系や追加ツールが見つからない場合は `mise` または `uv` を優先して利用してください。

### ランナーでのバイナリ配置

Go ツールは `go install` の標準インストール先である `$HOME/go/bin` に配置してください。
プロジェクト専用のビルド成果物は、そのプロジェクトが指定する出力先を使ってください。
`/tmp/gobin` への配置や、そのディレクトリの `PATH` への追加は行わないでください。

### test, lint

リモートにプッシュする前に、ローカルでのテストと lint 実行を徹底してください。

### CI の確認

可能な限り、CI の結果を確認してその後のアクションにつなげてください。

### Git 認証エラーの対処

broker 方式のセッションでは、起動時に `gh` の wrapper と Git の credential helper が設定されます。別リポジトリへの操作では、たとえば `gh pr create --repo org/repo` のように対象を指定してください。認証が拒否された場合は、標準エラーに表示されるリポジトリ、HTTP status、broker のメッセージを確認し、対象リポジトリへの許可をセッションの管理者に確認してください。

### ユーザーへの通知

**作業完了後は必ずユーザーに通知を送信してください。**

作業の終了を通知するために `ccplant client send-notification` コマンドが使用できます。
以下は実行例です。

```bash
ccplant client send-notification \
  --title "作業が完了しました" \
  --body "作業内容を確認してください" \
  --notify-session-id "$AGENTAPI_SESSION_ID"
```

**重要**: 全ての作業が完了した時点で、**必ず**上記コマンドを実行してユーザーに通知を送信してください。

### セッション情報の更新

作業中は、セッションに紐づく情報を `ccplant client annotate-session` で更新してください。常に `client` を含むこの完全な形式で実行してください。
更新できる情報は `pr_url`, `issue_url`, `description`, `running_task` です。

特に以下のタイミングでは、該当する情報を更新してください：

- PR を作成・更新したとき: `--pr-url`
- 対応する issue があるとき: `--issue-url`
- セッションの目的や要約が明確になったとき: `--description`
- 現在取り組んでいる作業が変わったとき: `--running-task`

例：

```bash
ccplant client annotate-session \
  --pr-url "https://github.com/owner/repo/pull/123" \
  --issue-url "https://github.com/owner/repo/issues/456" \
  --description "セッションアノテーション機能の実装" \
  --running-task "レビュー指摘の反映"
```

値を空文字で指定すると、その情報をクリアできます。

```bash
ccplant client annotate-session --running-task ""
```

# CLI の接続設定

`ccplant client`、`ccplant session`、`ccplant admin` は、`~/.ccplant/config.yaml` から API endpoint と API token を読み込めます。

```yaml
api_endpoint: https://ccplant.example.com
api_token: your-api-token
```

token をファイルへ直接保存せず、外部コマンドから取得することもできます。たとえば GitHub CLI の認証 token を使う場合は次のように設定します。

```yaml
api_endpoint: https://ccplant.example.com
api_token_helper:
  command: gh
  args:
    - auth
    - token
```

helper の標準出力から前後の空白と改行を除いた値を token として使います。helper は shell を介さず直接実行され、30 秒でタイムアウトします。`api_token` と `api_token_helper` の両方がある場合は `api_token` を使います。

設定値の優先順位は次のとおりです。

1. `--endpoint` / `--api-key`（その flag があるコマンドのみ）
2. `AGENTAPI_PROXY_ENDPOINT` または service 用環境変数 / `AGENTAPI_KEY`
3. `~/.ccplant/config.yaml`

token を直接保存する場合は、設定ディレクトリとファイルを自分だけが読めるようにしてください。

```console
chmod 700 ~/.ccplant
chmod 600 ~/.ccplant/config.yaml
```

## ローカルの Claude 会話からセッションを作る

Claude Code が保存した JSONL を所有権付き Workspace としてアップロードし、その会話を引き継ぐ `claude-acp` セッションを作成できます。

```console
ccplant session create \
  --resume-jsonl ~/.claude/projects/.../<claude-session-id>.jsonl \
  --pool my-pool \
  --message "続きをお願いします"
```

Claude session ID は JSONL の内容から読み取り、含まれていない場合は JSONL のファイル名から自動的に判定します。ID を別途指定する必要はありません。アップロードできる JSONL は 64 MiB までです。CLI は JSONL そのものだけを送り、サーバーが復元用 archive を生成します。ローカルの作業ファイル、Claude の認証情報、環境変数はアップロードしません。

import 後に session 作成だけが失敗した場合、CLI は再利用または削除できる Workspace ID をエラーに表示します。team scope では `--scope team --team-id ORG/TEAM` を指定してください。

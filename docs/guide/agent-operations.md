# エージェント向け操作ガイド

ccplant の操作依頼を受けたエージェントは、対象インスタンス、操作するアカウント、個人またはチームのスコープ、対象 ID を確定してから操作します。状況確認だけの依頼では、一覧・詳細・履歴の取得で止めます。変更依頼では、変更前の状態、実行結果、変更後の状態を同じ対象 ID で確認します。

## 接続先と対象を確定する

1. 対象の URL をセッションの設定や依頼から特定します。Web UI と同じホストを使う一般的な構成では API のベース URL は `https://ccplant.example.com/api/v1` です。専用 API ホストを指定された場合は、その構成のベース URL を使います。
2. 実行環境の接続設定を使う場合は、[CLI の接続設定](./cli-config)の優先順位を確認します。別インスタンスでは、そのインスタンス向けの認証情報を使ってください。トークンやシークレットをコマンド出力、チャット、PR に貼り付けないでください。
3. API を使う場合は `GET /user/info` で利用者と所属チームを確認します。個人は `scope=user`、チームは `scope=team` と `team_id=組織/チームのスラッグ` を使います。リソース名や説明が重複していたら、所属、リポジトリのタグ、ID で絞り込みます。候補が複数残る場合は、更新する対象を確認してください。
4. `ccplant client` のセッション操作は `--session-id` で対象を明示できます。省略すると `AGENTAPI_SESSION_ID` が使われます。一覧の `session_id` が公開 ID です。再接続や再起動後も同じ ID を使います。

初回利用で認証や Pool が未設定なら[クイックスタート](./getting-started)に進みます。ブラウザでログイン済みの利用者として作業する場合は各画面のガイドを使い、API を利用する場合は対象インスタンスで発行されたトークンを使います。管理 API を使えるかは、普段のセッション作成権限とは別に確認します。

以降のシェル例は、対象 API のベース URL を `CCPLANT_API`、対応する API トークンを `AGENTAPI_KEY` に設定した Bash 環境で使います。ベース URL の末尾のスラッシュは省きます。API の本文や終了コードを確認してから次の操作に進んでください。

```bash
: "${CCPLANT_API:?対象インスタンスのAPIベースURLが必要です}"
: "${AGENTAPI_KEY:?対象インスタンスのAPIトークンが必要です}"

ccplant_api() {
  curl --silent --show-error --fail-with-body --max-time 75 \
    --header "Authorization: Bearer $AGENTAPI_KEY" "$@"
}

ccplant_api "$CCPLANT_API/user/info"
```

## セッションを探す・作成する

リポジトリでチームのセッションを探す場合は、次のように URL エンコードした条件で検索します。個人なら `scope=user` に替えて `team_id` を省きます。応答の `sessions` から対象を選びます。

```bash
ccplant_api --get "$CCPLANT_API/search" \
  --data-urlencode 'scope=team' \
  --data-urlencode 'team_id=example/platform' \
  --data-urlencode 'tag.repository=example/project'
```

新規作成には Web UI の「新しいセッション」または `POST /start` を使います。`ccplant session create` はローカルの Claude JSONL の取り込み用です。API では対象スコープのプロファイルを `GET /session-profiles`、利用可能な Pool を `GET /available-session-pools` で調べます。チームの Pool 候補を取得するときは `team_id` を渡します。

以下の個人用 `start.json` は、接続・プロファイル・Pool が既定の設定から解決できる場合の例です。

```json
{
  "scope": "user",
  "tags": {"repository": "example/project", "branch": "main"},
  "params": {"message": "README のセットアップ手順を確認してください。"}
}
```

チームなら `scope` を `team` に変え、トップレベルに `team_id` を加えます。プロファイルを明示する場合はトップレベルに `session_profile_id` を、Pool やエージェント、モデルを上書きする場合は `params` に `pool`、`agent_type`、`model` を加えます。一般的なチャットならリポジトリとブランチのタグを省きます。初期メッセージに認証情報は入れず、認証設定やプロファイルから参照します。

```bash
ccplant_api --json @start.json "$CCPLANT_API/start?dry_run=true"
```

`decision`、`placement.pool`、選択されたプロファイルと版、`warnings`、`effects` を確認します。`decision=reuse` の場合は、既存セッションの再利用が依頼に合うか確かめます。dry-run の `session_id` は候補値です。実行用 ID は通常のリクエストの応答から取ります。

```bash
ccplant_api --json @start.json "$CCPLANT_API/start"
```

受け取った `session_id` を控え、`GET /search` で起動状態を追います。`creating` や `starting` の間は待ち、`running` なら処理中、`active` なら待機中です。初期メッセージは起動処理が送るため、同じ内容を続けて送る前に履歴を確認してください。作成の応答を失ったときは、同じスコープで直近のセッション、タグ、初期メッセージを探します。結果が不明なまま `POST /start` を再送すると重複する可能性があります。

## 指示を送る・完了を待つ

`CCPLANT_SESSION_ID` に確認済みの公開 ID を設定します。送信前にステータスと履歴を見て、別の依頼が進行中か、同じメッセージがすでに送信されていないかを確認します。

```bash
ccplant client status --endpoint "$CCPLANT_API" --session-id "$CCPLANT_SESSION_ID"
ccplant client history --endpoint "$CCPLANT_API" --session-id "$CCPLANT_SESSION_ID"
ccplant client send --endpoint "$CCPLANT_API" --session-id "$CCPLANT_SESSION_ID" \
  -- '確認した手順と実行結果を教えてください。'
```

`ccplant client events` はイベントを継続して読みます。有限の待ち時間が必要な場合は `GET /sessions/{sessionId}/messages/wait?timeout=30` を使います。`updated:false` は待ち時間内に更新がなかったことを示します。次回の呼び出しでは前回更新の `timestamp` を `since` に指定できます。Manager が待機 API に対応しない場合は、間隔をおいて履歴とステータスを確認します。新しい最終応答と、エージェントが待機状態に戻ったことを確認します。エージェント自身の `ccplant client status` では待機状態は `stable`、セッション一覧では `active` と表示されます。

## 別のセッションに最初の依頼の完了を知らせる

作業中のセッション A から、新しいセッション B に調査を任せる例です。A は調査中も別の作業を続けられます。B の最初の依頼が終わると、ccplant が結果の状態と B への参照を短いメッセージにして A のエージェントに届けます。詳しい回答は B の履歴で確認します。後から B に送った別の依頼は通知の対象外です。

A と B は同じ利用者の個人セッションに限ります。A にメッセージを送る権限と B の状態を確認する権限が必要です。`POST /start` で空でない `params.message` と `on_completion.target_session_id` を指定します。返送が不要な場合は `on_completion` を省きます。

B は新しい会話として開始してください。最初の依頼を確実に特定するため、セッションの再利用・復元、ワークスペースやコンテキストテンプレートからの起動、`params.oneshot` との併用はできません。スケジュールなどの自動起動も対象外です。

次の例の `target_session_id` を **受け取る側の A の公開 ID** に置き換えて、`delegate.json` として保存します。

```json
{
  "scope": "user",
  "tags": {"repository": "example/project"},
  "params": {"message": "README にある2つの導入方法を比較してください。"},
  "on_completion": {"target_session_id": "af318d41-512a-40c6-b2dd-4791f340fc62"}
}
```

```bash
ccplant_api --json @delegate.json "$CCPLANT_API/start"
```

配信を確認するときは、作成応答の `session_id`（**依頼を受けた B の公開 ID**）を `CCPLANT_SOURCE_SESSION_ID` に設定します。この ID は配信記録の `source_session_id` と `request_id` にも使われます。

```bash
ccplant_api "$CCPLANT_API/sessions/$CCPLANT_SOURCE_SESSION_ID/completion"
```

| `state` | 配信状況 |
| --- | --- |
| `pending` | B の最初の依頼の結果を待っています。 |
| `ready` | 結果が確定し、配信を待っています。A が処理中・確認待ちなら待機状態に戻るまで、サスペンド中なら再開するまで待ちます。 |
| `sending` | A に送信中です。 |
| `delivered` | A が通知を受け付けました。A のその後の作業は A の履歴で確認します。 |
| `undeliverable` | 配信できません。`reason` があれば内容を確認し、A の存在と送信権限を確認します。 |

B の作業結果は `outcome` で確認します。`completed` は完了、`failed` は失敗、`cancelled` は取消、`interrupted` は中断です。たとえば `outcome=failed` かつ `state=delivered` なら、B の失敗が A に届いています。配信が遅い場合は、同じ B の配信記録を再取得してください。`POST /start` を再送すると別の依頼が作られます。

直接接続のランタイムでは、B の Provisioner が確定した結果のコードを親プロキシに報告し、受領を確認できるまで再送します。会話本文はこの報告に含めません。`reason` が `source_unsupported` または `target_unsupported` の場合は、該当するセッションのランタイムが完了通知に対応していません。

送信側の Provisioner と両方のセッションの ACP ブリッジは、この機能に対応するバージョンを使ってください。A は同じ依頼 ID の再送を受けても、記録済みなら新しいターンを開始しません。完了した配信記録と配信不能の記録は、最終更新から30日を過ぎると順次削除されます。

| `reason` | 確認すること |
| --- | --- |
| `target_busy` / `runtime_unavailable` | A の応答や接続の回復を待って、自動で再送します。 |
| `target_deleted` / `target_terminated` | A が削除または終了しています。別の宛先へは転送しません。 |
| `permission_revoked` | 所有者の変更や、送信に使った名前付き API トークンの失効・権限変更を確認してください。 |
| `start_failed` | B の起動に失敗しました。`POST /start` のエラーを確認してください。 |

## セッションを維持・分岐・終了する

| 依頼 | 実行方法 | 成功の確認 |
| --- | --- | --- |
| 保存して一時停止する | `POST /sessions/{sessionId}/suspend` | 一覧で同じ ID が `suspended` になる |
| 保存状態から再開する | `POST /sessions/{sessionId}/resume`、または Web UI でチャットを開く | 同じ ID が稼働状態になり、保存した会話を読める |
| 最新の設定で再起動する | `ccplant client restart` に対象の `--endpoint` と `--session-id` を付ける | 同じ対象の `ccplant client restart-status` が `ready` になり、同じ会話を開ける |
| 稼働中の作業を複製する | `POST /start` のトップレベルに `src_session_id` を指定 | 別の公開 ID が起動し、元のセッションも一覧にある |
| 保存済みの Workspace から起動する | `POST /start` のトップレベルに `workspace_id` を指定 | 新しい公開 ID で起動し、対象 Workspace のファイルや会話を確認できる |
| 以後使わないセッションを削除する | 成果物と対象を確認し、`DELETE /sessions/{sessionId}` | 同じスコープの一覧から対象 ID が消える |

再起動の API が `202` を返したら、`GET /sessions/{sessionId}/restart` を確認します。通常は進行中の処理を待ちます。`failed` なら応答の `error` を確認します。API で同じ再起動要求を再試行するときは最初と同じ `Idempotency-Key` を使い、異なる変更では新しいキーを使います。`pause` は再起動系列の操作です。通常のサスペンドには表の `suspend` を使います。

実行中の応答の中断、共有リンク、エージェントの設定変更、Herdr の送信先切り替えは[セッションを操作する](./user-sessions)を参照してください。

## 自動化リソースを変更する

`ccplant client schedule`、`webhook`、`slackbot` は `list`、`get`、`create`、`apply`、`delete` を提供します。作成と変更は JSON を標準入力から渡せます。チームリソースの一覧では `--scope team --team-id example/platform` を付けます。`get` と `apply` は名前ではなく ID を使います。

```bash
ccplant client schedule list --endpoint "$CCPLANT_API" \
  --scope team --team-id example/platform
ccplant client schedule get "$CCPLANT_SCHEDULE_ID" --endpoint "$CCPLANT_API"
printf '%s\n' '{"status":"paused"}' |
  ccplant client schedule apply "$CCPLANT_SCHEDULE_ID" --endpoint "$CCPLANT_API"
ccplant client schedule get "$CCPLANT_SCHEDULE_ID" --endpoint "$CCPLANT_API"
```

再開は変更値を `{"status":"active"}` にして適用します。完了済みの一回限りのスケジュールを再実行する場合は[スケジュールの手順](./user-automation)を確認します。作成・編集の JSON は次の参照先で必須項目と既定値を確認してください。

| リソース | 実行前の確認と実行結果 |
| --- | --- |
| スケジュール | `/schedules` で実行タイプ、cron または日時、タイムゾーン、セッション設定を確認します。手動起動は `POST /schedules/{id}/trigger`。応答の `session_id`、再利用有無、実行履歴を確認します。 |
| Webhook | `POST /webhooks/{id}/trigger` に受信イベントの `payload`、GitHub の場合は `event`、`dry_run:true` を渡し、トリガーが一致することを確認します。署名や実配送は送信元の配信履歴と、ccplant 側のセッション一覧で確認します。 |
| SlackBot | `ccplant client slackbot simulate ID --file event.json` でイベントを評価できます。停止中の Bot を有効と仮定して評価する場合は `--assume-active` を付けます。`--execute` を指定したときだけ実セッションを作成または再利用します。Slack で実際に応答するかは対象のチャンネルまたは DM で確認します。 |

調整時は既存設定を取得して対象と差分を確認し、変更したいフィールドだけを適用します。書き込み専用の資格情報は一覧や詳細から復元できません。Webhook の Secret を再発行した場合は送信側も更新します。

## 目的別の操作先

| 目的 | 操作先 |
| --- | --- |
| プロファイルを変更し過去版に戻す | `/session-profiles` で対象を探し、`GET /session-profiles/{id}/versions` で保存版を確認します。`POST /session-profiles/{id}/rollback` に復元したい版を `{"version":2}` のように指定します。ロールバック後の版番号は新しくなります。 |
| 認証済みのセッションからシークレットを参照する | `ccplant client list-secrets` または `get-secret` のヘルプを確認します。プロファイルで認可した項目を対象のセッションで取り出し、必要な処理へ直接渡します。 |
| トークン、ストレージ、通知、外部アカウントを管理する | [設定・プロファイル・保存先](./user-settings)。API には `/api-tokens`、`/storages`、`/notifications/history`、`/users/me/github-identities` などがあります。外部アカウントのログインやデバイスコードの入力を求められたら、その認証を行う本人に操作を引き渡します。 |
| 所有者を変更する、別のチームへコピーする | [リソースを移行する](./user-transfer)。確定前に Dry Run の対象、操作、警告を確認します。 |
| 実行基盤や Pool を管理する | [Session Manager](./session-manager) を参照します。Pool の候補、Manager の稼働状況、認可されたログから問題箇所を絞り込みます。 |
| 現在の作業や PR をセッションに記録する | `ccplant client annotate-session` に `--running-task` や `--pr-url` を渡します。作業終了後は `--running-task ""` で作業中表示を消します。 |

正確な JSON フィールドとレスポンスは、対象バージョンの公開 API 仕様と CLI の `--help` を確認してください。仕様に載っていない画面操作は対応するガイドを参照します。[`backend/spec/openapi.json`](https://github.com/ccplant/ccplant/blob/main/backend/spec/openapi.json)

## 操作が成功しないとき

| 結果 | 次の確認 |
| --- | --- |
| `401` または `403` | 接続先、トークンの期限、利用者、チーム、対象リソースへの権限を確認する。 |
| `404` または一覧が空 | ベース URL とスコープを確認し、表示名や Runner ID ではなく対象リソースの公開 ID で検索する。削除済みなら新たに作る必要があるかを判断する。 |
| `409` または `412` | 現在のリソースや処理中の操作を読み直す。競合が解消してから差分を再計算し、古い内容で上書きしない。 |
| `429` | Pool の上限と使用数を確認する。明示 Pool の変更が依頼の条件に合うか確認してから再実行する。 |
| `501` | 選択した Manager が操作に対応するか確認する。状態監視なら互換性のある履歴取得と状態確認へ切り替える。 |
| 起動が `error`、`timeout`、`unhealthy` | 一覧の `error_message`、Pool、エージェント認証、GitHub 接続を確認する。起動時のエラーと、起動後の会話で報告されたエラーを区別する。 |
| タイムアウトや通信切断 | 読み取りをやり直し、対象の状態、履歴、作成された ID を確認する。作成・送信・トリガーのリクエストは、未実行と確認できるまで繰り返さない。 |

報告には実行した操作、対象インスタンスとスコープ、対象 ID、確認した状態、残っている作業を含めます。起動を受け付けた時点と、エージェントが作業を完了した時点を分けて記録します。

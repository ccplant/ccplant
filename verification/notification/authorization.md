# 通知の認可と形式検証（#1031）

`internal/app/router.go` の登録と `internal/app/server.go` の接続を対象とする。HTTP は認証ミドルウェアがリクエストごとに生成した主体を使う。表の権限の接頭辞は `notification:`。発行は `auth.AuthorizeNotification[Op]`、照合は `NotificationGrant[Op].Matches`。サービスは操作ごとに異なる型を要求する。

|入口|従来の判定|操作・主体と範囲|取得・確定|テスト|
|---|---|---|---|---|
|POST /admin/users/:id/api-tokens|local_user:token_create と発行者の委譲範囲|管理者が明示した保有通知権限だけ|AuthorizeLocalUser、APITokenGrant|TestLocalUserNotificationDelegation、TestNotificationPermissions|
|POST /notification/subscribe|session:read|subscribe、本人の Web Push endpoint|Subscribe、Subscriptions 内で再照合・置換|TestNotificationPermissions|
|GET 同上|session:read|list_subscriptions、本人|GetSubscriptions、鍵除外|TestNotificationPermissions|
|DELETE 同上|session:read|unsubscribe、本人の endpoint|DeleteSubscription、他方式を除外|TestNotificationPermissions|
|GET /notifications/history|session:read|history、本人|GetNotificationHistory、全行の所有者照合後ページ化|TestNotificationStateMachine|
|POST /notifications/history/:id/read|新設|mark_read、本人の配信済み ID|MarkRead、History の更新時に照合|TestNotificationCommit、TestNotificationPermissions|
|POST /notifications/send、client・helpers send-notification、CLI broker|session:read、ローカルファイル|send、本人。管理者ロールと send の両方で他者へ直接または個人 Session 指定で送信可。broker は Session を固定|SendNotification、deliver、attempt|TestNotificationPermissions、TestSendNotificationNeverReplaysAmbiguousFailure|
|POST /notifications/webhook|session:read、全購読を走査|webhook、個人 Session の所有者に限定|ProcessWebhook、deliver、attempt|TestNotificationGrant、TestNotificationRetry|
|PUT /settings/:name の通知項目|settings:write|configure と settings:write、本人|Settings の保存成功後 Configure、配信時は保存済み設定を再取得|TestNotificationPermissions、TestNotificationRetry|
|Session Manager の Codex 期限切れコールバック|個人 Session|System の専用接続、個人所有者に限り codex_auth_required|NotifyCodex、deliver、attempt|TestNotificationRetry|

チーム Session は所属か管理者を確認後、個人への配信を行わない。チーム専用主体、共有・実行トークンには個人用許可証を発行しない。所属・ロールと API トークン失効は認証時のスナップショットで次のリクエストから反映する。失効前に受け付けた処理ではリクエストの取消と Session、設定、購読の変更を別途検査する。旧 Session の空スコープは個人 ID が存在し Team が空のときのみ許す。未登録の旧 NotificationController と CLIUtils、ACP の Herdr bridge は外部入口に接続しない。#1038 の永続配送ジョブは別経路。

v38 未満は当時無効な新名称をすべて破棄し、session:read から旧6操作、復元した settings:write から configure を継承する。旧管理者ロールの例外も既存操作のみ。新規の名前付きトークンは個別の明示権限を必要とする（TestNotificationPermissionVersion）。

## 保存と照合

購読は agentapi_notification_subscriptions、履歴は agentapi_notification_history に保存する。所有者単位で resourceVersion を使い、更新競合を再適用しない。旧購読は全行の所有者も検証する。履歴は直近100件。配送中は発行元、宛先、用途、設定版を固定し、履歴には宛先のハッシュを保存する。Web Push の明示的な 503 のみ同じ処理内で1回再試行する。CLI の再試行は受付前の Session 検索失敗のみ。外部送信の確定点は送信直前の最終照合であり、既にプロバイダーへ渡した要求は撤回できない。

`verify.sh` は配信・失敗・既読の状態遷移を検査する。`verify-grants.sh` は NotificationGrants.tla の Init を許可証発行、Change をリクエスト・主体・操作・宛先・版・有効性の変化、Commit を Matches と attempt の初回・再送照合に対応させる。Authorized は照合不一致のまま確定できないことを表す。7変異で反例を確認する。削除・再作成は版変更に抽象化する（TestNotificationOwnerAndRecreation、TestNotificationCommit）。

NotificationGrants の session は resolveNotificationSession で取得し sameSession で各配信・再試行前に照合する世代を表す。ローカルは開始時刻、永続ルートは開始時刻・割当・世代・Manager・実行先・Pool を固定する。削除要求中やローカルとルートの切替も拒否する。TestNotificationSessionReplacement と TestNotificationGrant で検証する。管理者例外は NotificationSend に限定し、Webhook と購読・履歴には適用しない。

管理者の POST /notifications/send は NotificationRouteGrant で同じリクエスト内の指定 ID だけを NotificationRecipient で再取得する。個人の宛先と世代に必要な項目だけを投影し、実行資格情報と設定は返さない。TestNotificationRoutePointRead、TestNotificationRouteGrant、TestNotificationSessionAdmin に対応する。
モデルの role は他者の個人 Session を指定する送信者のロールを表す。admin 変異で管理者要件の欠落を検出する。

## 手動送信が失敗したとき（#1210）

対象は `POST /notifications/send`。Provisioner の初回応答を別セッションに転送する `on_completion` とは独立している。

- API は title、body と user_id または session_id を JSON で受け取る。両方指定した個人セッションでは所有者との一致が必要。client send-notification は同じ条件で、直近の成功から3分間はローカルで省略する。helpers send-notification は宛先を一つに限定し、再試行しない。
- 直接接続時の CLI は AGENTAPI_KEY、設定の api_token、api_token_helper の順で Bearer を選ぶ。ローカルソケットではこれらを送らない。broker が公開セッション ID に宛先を固定して親 API に認証する。制限ポリシーがあれば notifications の create と、親 API の notification:send の両方が必要。
- 200 は受付成功。アクセス可能なチームセッションと有効な対象購読がない場合は送信ゼロ。複数の配送先のうち一部だけ成功しても履歴保存が成功すれば 200 になる。端末の受信確認には使えない。

|HTTP|確認箇所と対処|
|---|---|
|401|認証情報の不足、無効、失効。直接接続なら接続先と選択された資格の期限を確認する。ソケットなら broker の資格とセッションの対応を確認し、個人鍵を Pod に渡さない。|
|403|broker ポリシー、送信権限、個人主体、宛先の不一致を確認する。query の user_id / team_id は使わない。本人の宛先を指定し、他者宛は明示的に許可された管理者のみが実行する。|
|404|セッションなし、削除中、閲覧範囲外を区別しない。本人が参照できる公開 ID を確認する。|
|503|broker 未準備なら設定反映を確認する。API の Session lookup is temporarily unavailable は受付前の経路・セッション検索障害。client はこの応答のみ合計3回まで試行する。|
|502、通信切断|broker 上流の応答が不明。既に配送した可能性があり、自動再送しない。|
|500|Session manager not available はサーバー配線、destination lookup は購読・設定取得、target revalidation はセッション世代・購読・設定の再照合や取消を確認する。delivery はチャネル設定、鍵、購読の有効性と配信先の稼働状況を確認する。history write は配送済みの可能性があり、保存先の競合・障害を確認する。|

診断には HTTP 状態と固定の失敗段階だけを使う。資格、通知内容、宛先、上流の生応答をログに残さない。履歴がなくても未送信とは断定できない。CLI と broker は 307/308 で POST を再送しない。独立した POST 間に重複排除はない。TestSendNotificationRetryBoundary、TestCLIBrokerNotificationNoReplay、TestNotificationDeliveredOnce、Preview の api.integration.notification-send で検証する。

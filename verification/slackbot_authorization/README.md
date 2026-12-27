# SlackBot の認可境界 (#1015)

`backend/internal/modules/slackbot/handlers.go` の B = /slackbots、`internal/app/router.go` の W = /internal/worker、S = /internal/slack-worker。表中のテスト名は Test を省略した。公開 API の操作名には slackbot: を付ける。

|入口・操作|従来の判定|主体と対象|発行・照合と確定|テスト|
|---|---|---|---|---|
|POST B create|所有・所属|本人、所属 Team|CreateSlackBot → IssueSlackBot[SlackBotCreate] → Create、SlackBotFields|SlackBotScopeAuthorization、SlackBotConcurrentWrites|
|GET B list|所有者フィルタ|本人、所属 Team|SlackBotActor → List → 行別 SlackBotList.Matches|SlackBotScopeAuthorization|
|GET B/:id read|所有・所属|本人、所属 Team|Get → SlackBotRead.Matches → toResponse|SlackBotOperationIsolation|
|PUT B/:id update|所有・所属|本人、所属 Team|SlackBotUpdate → editsAllowed → Update、旧版と候補を照合|SlackBotConcurrentWrites、SlackBotOperationIsolation|
|DELETE B/:id delete|所有・所属|本人、所属 Team|SlackBotDelete → Delete、削除条件に ResourceVersion|SlackBotConcurrentWrites|
|POST /resources/transfer transfer|session:create と canModify|本人・移譲先の所属、Team から個人は管理者|transferSlackBot → BindSlackBotTransfer → TransferOwnership|SlackBotTransferPreservesWriteOnlyTokensAndRejectsStaleOwner|
|B 読み書き identities / connection|所有と Secret 利用|同じ対象、Slack ID と接続情報を独立に制限|SlackBotFields、toResponse、変更時 validateSecretRef と AuthorizeSettingsSecret|SlackBotOperationIsolation、SlackBotScopeAuthorization|
|POST B/:id/simulate simulate / execute|所有・所属|同じ Bot、実起動は両権限、個人 DM は本人の検証済み ID|SimulateSlackBot → simulationRepo.Get → simulationSessionManager、外部 Slack 送信なし|SlackBotControllerSimulate、SlackBotOfflineDelivery|
|GET W,S/slackbots worker|サービス認証|Worker は制限付き一覧、SlackWorker は接続設定も可|FromContext → ListSlackBots → Matches と有効な所有者|SlackWorkerTokenCannotUseGenericWorkerSurface|
|GET W,S/slackbots/:id/credentials resolve|SlackWorker 認証|SlackWorker のみ、稼働中の対象と所有設定|issueCredentialGrant → readWorkerCredentials → 開示直前に再発行して一致確認|WorkerCredentialDisclosure|
|Socket Mode、POST /start dispatch|Bot と Slack ID|SlackWorker のイベント、または認可済みシミュレーション|ProcessEvent → triggerStartRequest → StartSession、authorizeSlackTrigger と ValidateAutomation|SlackTriggerRevision、TriggerStartBindsSignedIdentity|
|S/sessions、attachable-sessions、sessions/:sessionId と attach、messages、stop、events|サービス認証・割当|SlackWorker と現在の Bot、Session 所有・Slack ID|grantWorker → slackBotLookup、checkBotLaunch、authorizeSlackAssignment、ValidateSlackRelay|SlackRelayDurableRouteKeepsExactAssignmentFence、SlackWorkerListRequiresBoundMemberIdentity|
|S の deliveries 各操作、managed-workspace、slack-identities/complete、slack-home/resolve、leases|専用サービス認証|SlackWorker、配送・連携・リース固有の対象|AuthenticateSlack、Bot を参照するときは slackBotForRequest、合成 Home は resolveSlackHomeBotForRequest|SlackWorkerAuthorization、SlackHomeTriggerStartRejectsMismatchedSyntheticBot|
|Session の Slack 投稿|投稿ポリシー|Session 専用の宛先|slackPostingGrant → authorizedBot、保存された接続のみ|SlackPostingBroker|

## 失効と互換性

- 公開操作は認証時点の所属を使う。管理者の Team 判定を維持し、個人は本人に限定する。チームトークンは対象 Team のみ。共有・実行トークンと内部サービスに公開操作を委任しない。所属キャッシュ期限内の脱退は次回更新まで遅れ得る。進行中の操作では主体、リクエスト、取消、対象、所有、版を照合する。チーム所有の実行には作成者の現在の個人権限を使わない。
- 専用テーブル agentapi_slackbots（kvstore/libsql_resources.go）を継続する。旧 scope 空欄は本人、所有者欠落は拒否する。旧版は作成・更新時刻から復元し、書込と移譲で UUID を更新する。保存時はストレージの版も照合する。
- Settings Secret の既存参照はプロンプト変更時に利用権限を再要求しない。値の取得は管理 API から分離する。移譲時に同名の別 Secret が選ばれないよう参照を外して一時停止する。保存済み Bot はイベント本文からリポジトリを選択しない。明示的な assume_active はオフライン評価に限定する。
- v39 未満は当時無効だった新権限名を除き、旧所有判定の操作を復元する。移譲は旧 session:create 相当と旧管理者のみ。新形式の名前付きトークンは明示した操作のみ。SlackBotPermissionVersion で各版を検証する。

## 形式検証

`./verification/slackbot_authorization/verify.sh` で TLC を実行する。Entry は権限復元・認証・所有、Issue は操作別許可証、Race は発行から確定までの変更、Boundary は表の再照合に対応する。generation は保存版、destination は移譲先、digest は署名済み起動内容、reference は参照先の検査を表す。Binding が不正な発行・確定を禁止する。各検査を一つずつ無効にしたモデルで反例を要求する。所属キャッシュや外部 Slack 自体はモデル化しない。

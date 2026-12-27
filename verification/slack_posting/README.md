# Slack 投稿の認可と配送

対象は #1016。登録は backend/internal/app/router.go、Profile の書き込みは session_profile_controller.go と kubernetes_session_profile_repository.go。R は /internal/session-runtime/:sessionId/slack、W は /internal/slack-worker。User は本人、Team は対象チームのメンバー。System 所有の Bot や所有者不明の投稿を暗黙には許可しない。

| 入口・操作 | 主体と範囲 | 従来の条件 | 発行と再検証 | モデルとテスト |
|---|---|---|---|---|
| POST /session-profiles、PUT /session-profiles/:id、rollback | User / Team の Profile 編集者 | Profile 書込、Settings Secret 利用 | ProfileCreate/Write/RollbackGrant に加え、投稿先・接続・用途の追加変更は authorizePostingChange → postingConfigurationGrant → PostingChangeAllowed。変更先 Bot の所有と状態を再取得 | target, request, commit。TestSlackPostingConfigurationGrant、TestProfileSlackPostingCredentials |
| Profile のスコープ間コピー | コピー元と先の権限を持つ利用者 | 設定の複製 | ProfileCopyGrant。別所有者に投稿設定を引き継がずコピー先で再設定。Settings Secret 削除時は従来の detach 許可が必要 | target。Profile copy / detach 回帰テスト |
| POST /start、失敗時と Session 削除時の後処理 | 認可済み起動主体、対応する Session の内部処理 | Profile と Session の使用権限 | sessionAllowed、bind、createBinding で Profile 版と Bot または Settings を固定。deleteGrant は Session と保存版を指定 | actor, commit。TestSlackPostingProfileCredentials |
| R POST api/chat.postMessage、dry_run | 当該 Session の現行 Runtime またはローカル制御資格 | 有効な Session と設定チャンネル | postingAccess → postingPermit.reserve → allowsDelivery。世代・所有者・現行割当・Profile・Bot・チャンネルを予約、送信、結果更新の各境界で照合。dry_run は外部送信なし | post, commit。TestSlackPostingDryRunRecordsAndEnforcesProfile、TestSlackPostingBrokerDryRun |
| R GET/POST api/:method | 同 Runtime。Web API を明示した Secret のみ | 固定 Slack origin と許可された用途 | postingPermit.matches、profileToken。チャンネル限定の許可は Web API へ転用不可 | purpose。TestSlackWebAPIProxy |
| R GET deliveries/:deliveryId | 同 Runtime の同世代 | Session ID | history 用 postingAccess、保存済み binding ID、Bot、チャンネル、Profile の現行版 | history。TestSlackPostingBrokerDryRun |
| W POST sessions/:sessionId/deliveries/{agent,slack} | SlackWorker、割当済み User / Team、個人 DM は本人 | Session タグとメンバー | QueueAgent / QueueSlack。deliveryBinding に Bot、版、所有、Workspace、発話者、返信者、スレッド、用途を保存。Enqueue の重複は同一内容だけ返す | target, purpose。TestSlackWorkerAgentDeliveryIsPersistedBeforeDispatch、TestDeliveryRepositoryEnqueueIsIdempotentAndClaimIsExclusive |
| W POST deliveries/claim、deliveries/:deliveryId/dispatch | SlackWorker のリース | claim のみ | DeliveryGrant。ClaimNext で行ごとに currentDelivery。Worker は資格解決後に ID、送信内容の digest、owner、世代を提示し Dispatch で有効期限と設定を再確認 | claim, dispatch, lease。TestSlackWorkerAgentDeliveryIsPersistedBeforeDispatch、DeliveryWorker テスト |
| W POST deliveries/:deliveryId/{retry,fail,complete} | 同 Worker と現行リース | owner と世代 | RetryDelivery / FailDelivery / CompleteDelivery。transition の CAS ごとに状態、期限、設定と対象を照合 | retry, commit。TestDeliveryRepositoryExpiredLeaseCanBeRetriedAndReclaimed |
| W GET deliveries/:deliveryId、GET deliveries?trace_id | SlackWorker と現行割当 | ID か trace の一致 | ReadDelivery / TraceDelivery。状態と可視行のイベントだけを返し、本文、任意エラー、所有者情報を除く | history。TestSlackWorkerAgentDeliveryIsPersistedBeforeDispatch |

SlackWorker は serviceauth により他サービスと分離される。リース owner は主体の認証には使わない。サービス内部での資格取得は #1015、Slack の本人確認は #1017、汎用 Session 操作は #1003 の境界を維持する。共有、管理者、実行トークン、Webhook で投稿・履歴を直接呼べる経路はない。Profile 管理権限だけで Bot の所有境界を越えられない。チーム所属は現在の認証スナップショット、Runtime の teamMember、Worker の Slack identity 解決結果に従い、既存の所属キャッシュ期限後の解決失敗は拒否する。

v40 未満では旧 Profile の作成、更新、ロールバックのいずれかが可能な場合だけ slack_posting:configure を展開する。v0 の session:create は Profile 権限展開後に判定し、旧形式の未知文字列は除去する。v40 の named token は新権限を明示する。TestSlackPostingPermissionVersion が両スコープを検査する。保持済みの投稿先を変えない通常編集に新権限は不要。Secret の利用と平文取得は別のまま。

agentapi_slack_posting_grants、agentapi_slack_posting_deliveries、agentapi_deliveries、agentapi_delivery_events の既存専用表を使う。根拠のない旧行は再配送しない。失効行は claim 候補から除外し、宛先を差し替えない。検証後に外部で既に受理された投稿は取り消せない。配送は exactly-once を保証しない。

verify.sh は Posting.tla の Authorized と各ガードを欠落させた反例を検証する。live は設定版・有効性・所有・割当の一致を抽象化する。設定の復元でも旧版は再有効化しない。lease は owner、世代、期限の一致を表す。キュー順序、再取得と journal は ../slack_worker_delivery/verify.sh およびリポジトリの競合テストで補う。

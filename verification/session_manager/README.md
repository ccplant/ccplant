# Session Manager の認可境界 (#1029)

登録元は backend/internal/app/router.go。対象を M = /session-managers、I = /internal/session-managers/:id、E = /internal/external-session-manager/control および /internal/external-session-managers/:managerId/control とする。公開 API の permission は session_manager: 以下。主体は AuthMiddleware が確立した AuthenticatedPrincipal に限定し、内部ワーカーと共有・実行トークンからは発行しない。チームトークンは認証したチームのみ。所属の更新は認証層のキャッシュ期限後の再認証から反映し、処理中は当該リクエストのスナップショットを使う。

|入口・操作（モデル）|移行前|主体・対象|発行と取得・確定|Go 検証（Test 接頭辞省略）|
|---|---|---|---|---|
|POST M/registration-tokens (register)|poolWrite|本人・所属チーム・管理者のチームまたは system|managerActor → grantManager.matches → CreateManager|ManagerGrantRequestOperationAndOwner, SessionManagerPermissions|
|POST M/enroll (enroll)|登録ハッシュ|発行された Manager の期限内の一回限りの所持者|EnrollManager → enrollmentGrant.matches → CommitManager|ManagerCommitFencesReplayAndReplacement, SessionManagerPermissions|
|GET /settings/managers (list)|settings:list|本人・所属 GitHub チーム|managerActor (session_manager:available) と settings:list → AuthorizeSettings → 各所有者の候補のみ|GetAvailableManagersReturnsExplicitlySelectableManagers, SessionManagerPermissions|
|GET M, GET M/:id (list,read)|poolRead|本人・所属チーム・管理者のチームまたは system|managerActor → grantManager.matches → redactManager|ManagerGrantRequestOperationAndOwner, SessionManagerPermissions|
|PATCH/DELETE M/:id, POST M/:id/registration-token (update,delete,rotate)|poolWrite|同上。稼働中の削除は不可|grantManager → commitManager → CommitManager|ManagerCommitFencesReplayAndReplacement, SessionManagerPermissions|
|GET M/:id/logs, POST M/:id/restart,upgrade (logs,restart,upgrade)|poolRead / poolWrite + manage|有効な供給先プールの管理者|managerActor → requireManageableManager → proxyManagerLogs / proxyManagerOperation|ManagerAndRunnerLogsUseSeparateEndpoints, ManageBindingCanRestartAndUpgradeManager, UseBindingCannotOperateManager|
|GET /admin/session-managers/:id/logs (adminLogs)|admin|管理者かつ admin_logs、明示 system のみ|grantManager → matches → proxyManagerLogs|AdminManagerAndSessionLogs, ManagerGrantRequestOperationAndOwner|
|GET I/runtime-profile,version、POST I/heartbeat (profile,version,heartbeat)|キャッシュと ID 代替|当該有効 Manager|authenticateManager → プロファイル・版・在庫のみ。heartbeat は入力後と生存記録前にも照合|ManagerAuthenticationRechecksVerifiedCredential, SessionManagerHeartbeatRejectsStaleManagerID|
|GET E/commands, POST E/frames (commands,frames)|接続トークン|登録 Manager または統合レコードのない旧設定の接続先|issue → esmGrant.valid、managementCommand、RequestBelongsToManager、ACK は CommandAt|ESMControlRechecksLongPoll, ESMControlCommandBoundary, RedisStoreWaitingFrameReadDoesNotPoll|
|GET E/commands 内の workload 削除 (workloadDelete)|接続トークン|担当 Manager のみ|assignedWorkload で配信時に経路・割当・世代・Pool・Runner を再照合。本文・クエリなしの対象限定 DELETE のみ。転送ヘッダーと公開 Session ID は除去。拒否時も読取位置を進める|ESMWorkloadDeleteAndStatus|
|PUT I/sessions/:sessionId/managed-files (managedFiles)|Manager 接続|実行中の割当先 Runner|persistenceRoute → CredentialRunnerContext → BindManagedFiles → SaveFiles / SaveFilesIfUnchanged|SaveManagerManagedFilesPersistsInParentStore, ManagerPersistenceRejectsStaleRunner|
|PUT/GET I/sessions/:sessionId/template-snapshots/:snapshotId (upload,download)|Manager 接続|同上、対象テンプレートと復元先の所有範囲|authorizeManagerSnapshot → 型別 grant.matches → 保存 EOF / 読み出し後にも再照合|ManagerTemplateSnapshotBindsWorkspaceToSessionRoute, ManagerPersistenceRejectsStaleRunner|

v31 未満では未知だった新権限名を除き、poolRead (session:read)、poolWrite (session:create)、admin から各行のみを復元する。旧管理者のロールによる許可は認証時に解決する。v31 では明示必須。APITokenSessionManagerPermissionVersion で v0〜31 の個人・チームを走査する。所有元不明を system と推定しない。組み込み Manager は ensureBuiltInManager が設定と既存トークンを照合する。

専用テーブル agentapi_session_managers の登録、更新、削除は Create と版付き Update/Delete を使う。認可後の変更、所有者移動、再作成は保存前の記録照合と版で拒否する。生存時刻だけの先行変更は保持する。ローテーション時は旧接続ハッシュを消去する。送信済みの応答は回収しない。長時間ポーリング後は再認証する。

Runner は公開 Session ID と世代を指定して親 API に直接接続する。Manager の接続資格だけでは永続化できない。Manager ログへの session_id 指定で Pod ログは読めない。Runner 登録・退役・Pod ログは #1034、割当は #1033、供給先と管理バインディングは #1032。旧 SettingsController の外部 Manager CRUD と旧 external allocation は router に登録されない。Webhook、共有、移譲、コールバックからの独自入口はない。

verify.sh は SessionManager.tla の Issue、Race、Commit を TLC で検証する。Entry は発行時の主体・権限、Boundary は取得または確定時の対象・操作・リクエストと競合条件を表す。各検査を欠落させた場合の反例も要求する。実 HTTP は api.auth.session-manager-permissions で検証する。

Runner の POST /internal/session-provisioners/:sessionId/claim-pool-stock は StockMetadata の明示リストに限定し、ClaimPoolStockSession でも絞り込む。Manager の POST /internal/session-runtime/:sessionId/checkpoint は世代別検証値に束縛した専用資格を checkpointRoute で検証し、verifyPersistenceAssignment で割当を再照合する。実行用の Bearer としては使用できない。TestMarkPoolStockClaimedUsesLocalManagerAndProvisionerToken と TestManagerCheckpointDoesNotAuthorizeExecution に対応する。

## ESM の経路確認

|操作|配信先と照合|回帰テスト|
|---|---|---|
|管理、状態、ログ、Runner 在庫・削除、workload identity、デバイス認証|Manager ID と管理操作を照合。Session の実行リクエストは配信しない|TestESMControlCommandBoundary、TestSessionManagerControlProgress|
|担当 workload の削除|配信時に経路・世代・割当・Runner を照合し、実行内容を含まない DELETE に限定|TestESMWorkloadDeleteAndStatus|
|テンプレートの保存・復元・削除|直接接続時は Runner が親 API のストアと送受信し、削除も Workspace の権限で同じストアに適用|TestDeleteDirectTemplateUsesCentralSnapshotStore、TestSessionContextTemplateStateMachine|
|セッションのドメイン取得とポリシー集計 (sandboxDomains)|API の読取許可または収集元の照合後、専用リクエストに公開 Session ID・Runner・世代を束縛。Runner が現世代を確認しローカルに限定した GET を行う|TestGetSessionSandboxDomainsRoutesToExternalRuntime、TestRoutedSandboxDomainCollectorUsesDurableRoutePolicy、TestSandboxDomainsOnlyAuthorizedRuntime、TestDirectRuntimeSandboxDomainRead|
|ACP、ワーカー、状態照会、プロンプト、checkpoint|公開 Session ID の runtime キューを使用。休止・再開・再起動の対応は #1003 と調整|TestCheckpointTunneledRuntimeTargetsDirectRuntimeConnection|

## Manager 応答フレームの互換性 (#1193)

`POST /internal/external-session-managers/:managerId/control/frames` は非推奨とし、今回は廃止しない。#1187 の30日間の観測では送信が見つからず、v0.3.717 の ControlWorker は取得・応答とも単数形を使う。ただし旧版の切替境界、休止中の配備、復旧用イメージの送信先は未確認。GET commands の利用状況や廃止判断から POST の要否は推定できない。

移行時は Manager を現行 Worker に更新するか、応答先だけを `POST /internal/external-session-manager/control/frames` に変更する。接続トークン（Bearer または X-Session-Manager-Token）、本文、再送時のフレーム ID を維持する。どちらも AppendFrames が認証から Manager を特定し、旧経路ではパス ID の一致も要求する。要求の所有者と ACK 対象を確認してから保存し、202 を返す。旧設定の資格は同じ ID の統合レコードがない場合に限る。

削除の再検討には、サポート対象版と休止・復旧用の構成を棚卸しし、各版の実際の POST 先を確認する。移行告知後、対象の更新と休止環境の再接続確認が一巡するまで両経路を維持する。制御要求の取得から応答・ACK、切断後の再送までを確認し、旧 POST のアクセスを再集計して依存が解消した場合に別途承認を得る。削除時は旧 POST が汎用セッション転送などに届かず拒否されるルーター試験を必須とする。

回帰試験は TestControlWorkerPollsAndReturnsResponseFrames（単数形の往復と 503・切断後の同一バッチ再送）、TestESMWorkloadDeleteAndStatus（パス ID 有無と ACK）、api.auth.session-manager-control-frames（両 POST の入力・所有権・認証拒否）で行う。

## 永続化の確定時の照合

managedFiles・upload・download は有効な Runtime 認証が必要。Manager 接続や Runner 登録のトークン単独では拒否する。verifyPersistenceAssignment は通常実行と同じ runtimeAllocationMatches と runtimeRegistrationMatches を使い、保存・開示には割当が claimed または running のときだけ許可する。旧 Route に割当 ID がない場合も、最初に読み取った現行割当 ID を固定する。

Boundary の allocation と registration は persistenceAssignment に保持した割当 ID と登録ダイジェストに対応する。managed-files は本文の検証後、snapshot upload は EOF、download はストリーム開示前に再照合する。TestPersistenceAssignmentPinned は同一世代・同名 Runner のまま整合する別の組に入れ替わる場合も検証する。TestAllocationGrantBoundary は専用 Preview 上で実割当に対する異種トークンの拒否を確認する。

## Manager コマンド取得の互換性 (#1192)

**複数形 GET は非推奨とし、廃止は保留する。** #1187 の30日間の観測では利用を確認できなかったが、空の待機応答は監査に残らない。休止中を含む配備済み Manager の版・接続先と 204 を含む利用状況は未確認。リポジトリの ControlWorker.poll は既に単数形を使う。POST frames は別途利用状況を調べて判断し、今回の非推奨化には含めない。

- 旧版の更新時は GET `/internal/external-session-managers/:managerId/control/commands` を GET `/internal/external-session-manager/control/commands` に変更する。上流の接続先、Manager 接続トークン（Bearer または X-Session-Manager-Token）、after・wait（最大30秒）・count は維持する。200 では next_cursor に進み、204 ではカーソルを維持して再待機する。
- 両経路とも WaitCommands が資格から Manager を決め、旧経路ではパス ID の一致も要求する。待機後にも再認証し、失効・不一致は 401。204 のみ監査対象外で、401 は実際の経路テンプレートで記録する。TestESMControlRechecksLongPoll、TestAuditAPIRequestsSkipsOnlyEmptyInternalPolls、E2E の api.session.internal-poll-audit と api.auth.session-manager-permissions で検証する。

再判定時は管理者が登録一覧と旧設定を配備台帳に突き合わせ、休止・復旧用イメージを含めて版、親 API の接続先、使用パスを確認する。移行告知後、各環境の更新と休止機の復帰確認が一巡するまで互換期間を確保する。全接続先のアクセスログで GET を経路別・ステータス別に再集計し、単数形の 204 も記録できることを確認する。旧版依存、複数形の利用、観測漏れ、不明な配備があれば延期する。解消後に別途廃止の承認を得て、旧 GET が汎用プロキシなどへ転送されず 404 または 410 となるルーター試験を削除と同時に追加する。

# Session Allocation の認可境界 (#1033)

#1000 の System 専用操作。Session 作成・削除や Pool 利用を許可された主体も、内部キューを直接取得・操作できない。Session 所有者や Team 所属の検査は作成・削除の入口、供給先の検査は Pool の経路確定時に行う。割当処理は保存済みの実行根拠を使うため所属キャッシュを新たに参照しない。所有者の欠落から System 権限を生成しない。管理者による Runner 削除時も対象を再照合する。

旧版からユーザー用 API トークンに割当の操作はなく、復元で継承する権限は空集合。新規発行にも追加しない。session:create、session:read、管理者資格、Manager 接続資格はいずれも Runner 資格に昇格しない。旧クライアントは ACK・Fail に allocation_id、generation、lease_id を指定する版に更新する。旧キューの未取得行には初回取得時に ID を付与する。取得済みで識別できない結果は拒否し、期限切れ回収または取消を使う。

## 入口と照合箇所

登録は backend/internal/app/router.go と infrastructure/sessionmanagerapi/handler.go、内部処理は app/server.go と modules/sessionallocation/worker.go を参照。下表の相対パスは同じ行の最初のパスからの相対表記。

|入口と操作|認証済み主体・対象|従来の検査と追加した確定条件|モデル・回帰テスト|
|---|---|---|---|
|POST /start → createPoolSession → Enqueue|作成サービス、許可済み Pool・供給者・Session|経路確認後に新しい割当 ID と設定参照を作成。重複は拒否。ルート保存失敗は WithCancellation で同じ pending 世代だけ戻す|submit、TestDeletePendingAllocationFencesGenerationAndClaimOwnership|
|GET /internal/session-runners/allocations/next|登録済み Runner、自 Pool|authenticateRunner と Manager 稼働確認、WithRunnerClaim。ClaimNextAuthorized で能力・許可 Manager・Workload Identity と登録を再検査し版 CAS|claim、TestKVStoreClaimIsAtomicAndFenced、TestWorkloadIdentityRunnerClaimFences|
|POST /internal/session-runners/allocations/:sessionId/recover|現在の Runner と初回割り当て時に発行した証明|RecoverRunnerAllocation が登録、供給者、割当、世代、所有者、ルート、起動設定の版を再照合。Workload Identity も再認可する。元のプロンプトと起動スクリプトを返さない|recover、TestRecoverRunnerAllocation、TestRunnerRecovery|
|同 GET の応答、Session Secret の取得・消費|現在の Runner または当該 Runtime|runnerSecretGrant はリクエスト・リース・登録と最終行を照合。issueRuntime と runtimeCurrent は Pool の場合にルート投影と現在行を再照合|settings、TestSessionSecretRunnerGrant、TestSessionSecretAllocationRevokedBeforeRouteRefresh|
|POST /internal/session-runners/allocations/:sessionId/ack と fail|リースを持つ Runner|WithRunnerResult と transitionLease で操作・担当・ID・世代・期限と保存版を照合。同一 ACK の再送は Runner 状態の修復だけ。失敗時は実行資格と世代を更新|ack、fail、TestAcknowledgeRetryRepairsRunnerAfterAllocationCommit、TestAllocationGrantsFenceRetryAndRecreation|
|Manager heartbeat、期限切れ取得、未開始回収|調停サービス、観測した担当と世代|WithRecovery と RequeueUnstarted、期限切れは再取得 CAS。新世代に旧リースを持ち越さない|retry、TestKVStoreExpiredLeaseCanBeReclaimed、TestHeartbeatPreservesClaimBeforeAcknowledgement|
|Session 削除、Pool・管理 Runner 削除、ロールバック|削除サービス、観測済み Session|WithCancellation と削除版、登録の照合。設定は当該割当の参照に限定|cancel、TestAllocationGrantsFenceRetryAndRecreation|
|内部 RPC /internal/session-manager/v1/allocations/external/:sessionId、ローカル submitSessionAllocationRequest|内部サービス、指名 Manager またはローカルキュー|内部 Bearer またはワーカー経路。Create のみ、Provision 要求を ID で関連付け|submit、TestExternalAllocationRevokesProvisionOnCancelAndRecreate|
|GET /internal/session-allocations/next、内部 RPC /allocations/next・/allocations/external/next|Provisioner、内部サービス、ローカルワーカー。担当キュー限定|サービス認証後に allocationSettingsGrant で記録名、ラベル、Session、Manager、設定を確認し claim CAS。応答前に再読込|claim、session_allocation_request、TestSessionAllocationRequestStateMachine|
|POST /internal/session-allocations/:sessionId/result、内部 RPC /allocations/[external/]:sessionId/result、ワーカー Complete|上記担当サービス|completionGrant と MatchesClaim、allocating の ID と世代、Manager、保存版、成功行の条件付き削除|report、TestExternalAllocationRevokesProvisionOnCancelAndRecreate|
|内部 RPC DELETE /sessions/:sessionId/pending-allocation と provision-request|内部削除サービス、当該 Session|取消で完了を先に遮断し、関連する Provision 要求のみ版付き削除。独立した要求の削除も保存版を照合|cancel、TestExternalAllocationRevokesProvisionOnCancelAndRecreate|
|GET /internal/session-provisioners/:sessionId/provision-requests、POST 同 /:requestId/status|Session 制御資格、取得 Pod|provisionSecretGrant と CurrentProvisionClaim は応答直前の永続行を検査。advance は毎回変わる要求 ID、Pod、状態を照合。Kubernetes は版 CAS、Native はロック|provision、report、provision_request、provisioner_server|

共有リンク、Webhook、コールバック、移譲に直接の割当入口はない。ジョブからの作成は上記サービス経由。Pool の担当と設定は agentapi_session_allocations と agentapi_session_allocation_settings、旧キューは agentapi_session_allocation_requests と agentapi_provision_requests。TestLibSQLAllocationTablesFenceRecreation は再作成後の旧版削除を検査する。設定の平文は実行に必要な取得応答でのみ配送し、結果応答から除く。すでに配送した値は回収できない。失効は保存時または返却直前の最後の照合で反映する。

## 検証

```mermaid
stateDiagram-v2
    [*] --> pending
    pending --> leased: claim CAS
    leased --> leased: expiry / new generation
    leased --> claimed: ack
    claimed --> running: start
    running --> running: recover on same volume
    leased --> pending: fail / rotate
    claimed --> pending: recovery / rotate
    pending --> [*]: cancel
    leased --> [*]: cancel
    running --> [*]: delete
```

verify.sh は AllocationGrants.tla の許可発行、競合、確定の有限抽象を検証する。値 1 は一致、0 と 2 は失効・置換。Pod は runner、要求 ID は allocation として表す。操作別の検査を一つずつ外し反例を要求する。キュー自体の遷移は隣接する session_runner_allocation、session_allocation_request、provision_request、provisioner_server の verify.sh を使う。

専用 Preview は api.session.allocation-grant-boundary で実 Runner の確定、別 Pool の資格と汎用トークンの拒否、担当維持を確認する。Manager 接続資格を利用できる環境では api.session.missing-runner-recovery が世代違い、失敗、再取得、旧 ACK 拒否も確認する。

## 同じ PVC での Pod 交換

Codex と Claude の volume セッションでは、初回の受領時に実行用トークンから割当 ID、セッション、Manager、Runner、世代に結び付けた証明を作る。PVC の `.agentapi/.session-state-runner/` に証明と識別子だけを保存する。実行用トークンや環境変数は書き込まない。証明はスナップショットと Manager 向けの設定から除外する。親 API は証明と現行の Runner 資格の両方を要求する。以前の版で起動し証明を持たないセッションには、復旧用の権限を後付けしない。

復旧は既存の割り当てに対する読み取りであり、再割り当てや ACK を伴わない。同一 PVC の排他ロックはプロセスが起動中の重複を防ぐ。ストレージがファイルロックを提供することが前提になる。TLC は認可から応答までの照合をモデル化しており、ファイルロックや Kubernetes の動作は Go テストと専用プレビューの api.session.volume-autosave-replacement と api.session.unprompted-replacement で確認する。

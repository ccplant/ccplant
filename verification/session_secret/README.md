# Session secret state machine

This model covers the one-time values implemented by
`SessionSecretController.Create`, `Consume`, `ConsumeNext`, and `Reauthorize`.
Kubernetes Secret existence and annotations encode `authorized`, `consumed`,
`expired`, and `deleted`; a successful resource-version update is the consume
linearization point.

`AtMostOncePerAuthorization` requires disclosures not to exceed human grants,
`NoExpiredDisclosure` rejects expiry paths that return a value, and
`DeleteIsTerminal` prevents reauthorization from resurrecting a deleted Secret.
The verifier proves the normal model and requires counterexamples for removing
the consume CAS, disclosing on expiry, and reauthorizing after deletion. It also
runs the focused controller race tests.

Run `verification/session_secret/verify.sh` from the repository root.

## #1002・#1026 の入口と判定

公開ルートは `internal/app/router.go` で登録する。`RequireSessionSecret` と
`issueHuman` は認証ミドルウェアが設定した `AuthenticatedPrincipal` の同じ操作権限を確認する。
表の公開パスは `/sessions/:sessionId`、実行時パスは `/internal/session-control/:sessionId` からの相対パス。

| 入口・操作 | 主体と対象、移行前の判定 | 発行 → 確定 | Go テスト |
|---|---|---|---|
| 公開 GET /secrets | 本人・所属チーム、session:read と CanAccessResource | one_time_secret:list → listWithGrant | SessionSecretRequestScopeAndGeneration |
| 公開 POST /secrets | 同上、session:create | one_time_secret:create → createWithGrant | SessionSecretCreateAndConsumeOnce |
| 公開 POST /secrets/:secretId/reauthorize | 同上、session:create と消費済み ID | one_time_secret:reauthorize → reauthorizeWithGrant、更新 CAS | SessionSecretCreateAndConsumeOnce |
| 実行時 GET /secrets/:secretId | 実行トークンと ID、期限、未消費 | issueRuntime → consumeWithGrant → oneTimeUse.consume、更新 CAS | SessionSecretDirectRuntimeAuthAndExpiry |
| 実行時 GET /secrets/next | 実行トークン、最古の未消費 ID | issueRuntime → consumeNextWithGrant → oneTimeUse.consume、更新 CAS | SessionSecretReplacementDuringConsume |
| 実行時 GET /settings-secrets | 実行トークン、起動時の参照集合 | issueRuntime → listAuthorizedWithGrant | SessionSettingsSecretRequiresPersistedCapability |
| 実行時 GET /settings-secrets/:secretId | 同上と参照元・ID・キー | issueRuntime → getAuthorizedWithGrant | SessionSettingsSecretSupportsScopeBoundParentAndChildCapabilities |
| ローカル /one-time-secrets/* と /settings-secrets | Unix socket または loopback、親の実行資格情報 | proxySecret → forwardSecret、応答時にも世代照合 | HandleSettingsSecretFencesRuntimeReplacement |
| 起動・再解決 | サーバーが解決した Profile の参照、内部 RPC はプロセス専用 Bearer | authorizeProfileProjection → applyProfileSecretProjections、env/file | BuildSessionSettings_ProjectsSelectedProfileSecrets |
| 内部 GET /sessions/:sessionId/settings、POST /sessions/:sessionId/provision-settings | プロセス専用 Bearer、現在の設定と起動用設定を区別 | issueSettingsGrant → deliver | SessionSecretPrivateSettingsGrant |
| GET /internal/session-runners/allocations/next | 認証済み Runner と Manager、pool、lease | ClaimNext → runnerSecretGrant → deliverRunnerSettings | SessionSecretRunnerGrant、SessionPoolRunnerClaimLifecycle |
| GET /internal/session-provisioners/:sessionId/provision-requests | セッション制御トークン、Pod、要求世代 | ClaimProvisionRequest → provisionSecretGrant → deliverProvisionSettings | SessionSecretProvisionGrant |
| GET /internal/session-allocations/next、内部 /allocations/next と /allocations/external/next | 内部 provisioner またはプロセス専用 Bearer、対象 Manager | claimAllocationSettings → commitAllocationSettings、同一リビジョンの CAS | SessionAllocationCannotBeClaimedTwice、ExternalSessionAllocationIsClaimedOnlyByManager |

Worker、Webhook、再開、再起動はサーバー側の Profile 解決を経由する。共有リンクやトリガーの実行トークンには公開操作権限を発行しない。独立した移譲、管理者専用操作、コールバックはない。管理者のチーム例外は維持し、他人の個人スコープは許可しない。サービスアカウントは自身のチームに限る。空の旧 scope は個人所有者と照合する。
API トークンは保存形式 0～6 だけ旧ルートに対応する権限を復元し、7 以降は明示権限を使う。旧管理者のロールは認証時に解決する。`TestAPITokenSessionSecretPermissionVersion` と Preview の `api.session.secret-permissions` が境界を検証する。

所属解除と API トークン失効は次の認証から反映する。処理中の主体は固定し、セッション所有者・世代・実行資格情報は確定時に再読する。直接接続は route の世代とトークン、ローカルは manager のトークンと開始時刻で識別する。専用の `agentapi_one_time_secrets` に保存した照合情報が欠ける移行前の一時値は再登録が必要。Settings は元の Settings レコードから取得する。Profile 変更は次の起動時の参照解決まで実行中の許可を広げない。

`GrantIsCurrent` は別リクエスト、目的、セッション、世代、所有者、リース、権限、Secret ID、リビジョン、期限に変わった許可証の使用を禁止する。各ゲートを外す変異に反例を要求する。Settings の参照集合は隣の `session_secret_authorization`、停止・削除は `session_secret_routing` で検証する。モデルの確定は原子的だが、実装の route と Secret は別レコードであり、両方を同時にロックしない。最終照合前に世代が変われば値を返さず、CAS 済みの消費は取り消さない。

## One-time Secret (#1026)

公開ルートは v19 から one_time_secret:list、create、reauthorize を個別に要求する。
v0〜6 は session:read → 一覧、session:create → 発行と再認可を v7 の復元処理に通し、
旧管理者を認証時に補う。v7〜18 は保存された session_secret の同名操作だけを継承する。
どちらも当時無効だった新権限名は破棄する。v19 の名前付きトークンには既定権限を与えない。
TestOneTimeSecretPermissionVersions は両スコープの 20 バージョンと旧権限の全組合せを検査する。

発行と再認可は oneTimeWrite.current が ID と期限を確定直前に確認する。
実行主体の許可は個人用 API トークンに発行しない。ID 指定と最古選択は別の型を使い、
selectOneTime が選んだ専用レコードの名前、UID、resourceVersion、期限を固定する。
Consume は更新に勝った応答からのみ値を取り出す。Expire は更新中の期限切れを含み、
失効記録の後で本人が明示的に再認可するまで返却しない。
TestSessionSecretSelectionCannotMove、TestSessionSecretExpiryDuringCommit が両境界を検証する。
Preview の api.session.one-time-secret は新規テストセッションだけで消費し、
越境、期限上限、発行トークン失効、未消費状態での二重再認可を確認する。

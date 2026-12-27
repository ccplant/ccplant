# Codex 認証試行の認可と状態遷移

`verification/auth_attempt/verify.sh` で両プロバイダーの AuthAttempt、CodexGrant、変異検証と Go テストを実行する。HTTP の登録元は internal/app/router.go。Codex の利用者向け権限の接頭辞は `codex_auth:`。

|入口と旧判定|主体・対象|発行、参照と確定|対応する検証|
|---|---|---|---|
|GET /codex/device-auth/config、旧 session:read|本人または所属チーム|AuthorizeCodex(config) → AvailableForSubject|TestAuthAttemptStateMachine|
|POST /codex/device-auth、旧 credentials:write|本人または所属チーム、許可された Manager|AuthorizeCodex(create) → ResolveCodexManager → ActiveByCredential → BindCodexAttempt → Create。既存試行の置換は同じ本人と Manager の取消も検証|TestCodexAttemptBinding、TestAuthAttemptStateMachine|
|GET /codex/device-auth/:attemptId、旧 session:create|本人、現在アクセス可能な保存先|AuthorizeCodex(read) → Get → BindCodexAttempt。期限到達時のみ失敗へ遷移|TestCodexDeviceAuthAttemptStateSharedAcrossReplicas|
|DELETE 同上、旧 session:create|同上|AuthorizeCodex(cancel) → Get → Mutate → Release → CancelBoundCodex|TestAuthAttemptTransitionGuards、TestCodexManagerPinnedAcrossReplicas|
|POST /codex/device-auth/token、旧 session:create|本人の最新試行|AuthorizeCodex(exchange) → LatestByUser → BindCodexAttempt。状態のみ返す|TestAuthAttemptStateMachine|
|内部 POST /api/v1/codex-device-auth と DELETE /api/v1/codex-device-auth/:attemptId|制御トンネルの対象 Manager|CodexDispatchAllowed と経路の再解決。取消・結果後の非同期削除は CodexCleanupAllowed と保存済み Manager を照合|TestCodexManagerPinnedAcrossReplicas|
|POST /internal/codex-device-auth/:attemptId/{challenge,result}|試行専用の worker|CodexWorkerLookup → 行のダイジェスト照合 → BindCodexAttempt → Mutate。result は予約後だけ CredentialAttemptContext で保存し確定・解放|TestAuthAttemptWorkerGuardsAreRechecked、TestAuthAttemptCredentialSaveReservesTransitionAcrossReplicas、TestCodexAuthAttemptMutationRechecksStateAfterConflict|

共有リンク、Webhook、移譲、別の実行用 RPC から直接試行を変更する入口はない。サービスアカウントは自身の所属チームに限る。管理者も他人の試行を取得・取消できない。API トークン失効と所属解除は次の認証から反映する。発行済み worker は試行固有の資格で動作し、期限・取消・予約を再確認する。認証時に管理者と確認できる旧トークンの権限は管理者の従来範囲を引き継ぐ。v20 未満では未知の Codex 権限を捨てて旧権限から復元する。v20 以降は明示付与のみ。TestCodexAuthPermissionVersion が各条件を検査する。

専用テーブルは agentapi_codex_auth_attempts と agentapi_codex_auth_locks。旧行では CredentialName と UserID が一致すれば個人、それ以外はチームとして照合する。旧 Manager 不明時はキャッシュから復元できる宛先かローカルだけを使う。全 Manager には送らない。

AuthAttempt の Read は worker のトークン・期限検査、Commit は mutex または resourceVersion 条件付き更新に対応する。競合時は認可と遷移条件を再検査する。Finish は取消・期限切れ・起動失敗、Save と Publish は排他的な予約後の資格情報保存と確定に対応する。保存結果が不明なら予約を残す。期限は予約判定時点で検査し、予約後は保存と確定を完了する。

CodexGrant は発行済みの操作と確定時の操作および変更された属性集合を比較する。Bound は別リクエスト・所有者・スコープ・試行・Manager・操作への転用を禁止する。各条件を一つずつ外した反例を要求する。実際の所属解決、トンネルの接続状態、永続化データの復号は TLC の対象外であり Go テストと専用 Preview の api.auth.attempt-state-machine で補う。

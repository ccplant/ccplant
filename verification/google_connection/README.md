# Google Connection の取得・確定と認可（#1023）

登録は backend/internal/app/router.go と auth.go。専用テーブル agentapi_google_connections、agentapi_google_identities、agentapi_google_oauth_states と共有の主体テーブルを維持する。SCIA の /integrations は別のリソース。

| 入口・操作 | 主体、従来の条件 | 許可証と検証点 | モデル・テスト |
|---|---|---|---|
| GET /admin/google-connections と /:id | 管理者権限 | GoogleList、GoogleRead で一覧または指定 ID を照合。秘密値は返さない | admin、TestGoogleAdminRequiresRoleAndPermission |
| POST、PATCH、DELETE 同上 | 管理者権限 | GoogleCreate、GoogleUpdate、GoogleDelete。saveGoogleConnection と削除の版条件、連携中は削除拒否 | admin、Change、TestGoogleConnectionPermissions |
| PUT・DELETE /:id/secret、POST /:id/test | 管理者権限 | GoogleSecretSet、GoogleSecretDelete、GoogleTest。指定接続の版を照合 | admin、TestGoogleGrantBinding |
| GET /google-connections、GET /users/me/google-identities | 本人、旧 session:read | GoogleListAvailable、GoogleIdentityList。本人の共有主体に限定 | identity、TestGoogleConnectionPermissions |
| POST /users/me/google-identities/link、DELETE /users/me/google-identities/:identity_id | 本人、旧 session:create | GoogleIdentityLink と createLinkState、GoogleIdentityUnlink と所有者・ID・版条件。ログイン中の連携は解除不可 | identity、TestCannotUnlinkGoogleConnectionUsedByCurrentLogin |
| GET /google-connections/login-options、POST /google-connections/login | 公開 | 有効・ログイン許可・資格情報設定済み。一覧は表示許可も必要。state に接続版を記録 | live、TestGoogleConnectionPermissions |
| GET /auth/google-connections/callback | 保存済みの一回限りの state | completeAuthorization がモードと期限を照合し版指定削除。接続照合後に資格情報を使い、nonce・audience・ドメイン検証後の googleOAuthGrant で resolveLoginPrincipal と linkIdentity を実行 | callback、OneUse、TestGoogleOAuthGrantFences |

v17 未満では対応する旧権限だけから復元する。混入した新権限は取り除く。新しい名前付きトークンは各操作を明示する。管理操作では管理者ロールまたは従来の明示的 admin 能力も必要。チーム専用主体と実行トークンは対象外。所属・トークン失効は次の認証から反映する。既存の共有主体は application_user_id、旧 internal: ID、主体 ID の順で照合する。連携開始後は発行時の主体を state に記録し、接続変更、主体変更、期限切れを再照合する。版情報がない旧 state は再認証する。

verify.sh は TLC で Binding と OneUse を検査し、復元、管理権限、要求、対象、所有者、世代、消費の各検査を外して反例も確認する。Change は対象版の変更、Revoke は次の認証時の失効を抽象化する。複数テーブル間の検査と書込は個別の操作であり、モデルはテーブル間の原子性を保証しない。実ストレージの版、OIDC 検証、v0–17 の復元は Go テストと専用 Preview の api.auth.google-connection-permissions で補完する。

ローカルユーザー用トークンを発行する管理者については LocalUserTokenCreate と発行者自身の Google 操作の両方を検証する。受領者も管理操作時に管理者要件を満たす必要がある。TestGoogleFixtureTokenDelegation で権限の追加委譲を制限する。TestGoogleOAuthConsumeBeforeExchange は LibSQL と模擬プロバイダーで並行消費を、TestGoogleUserCannotUnlinkForeignIdentity は別主体のレコードが変化しないことを確認する。

# GitHub Connection の認可境界

`verification/github_connection/verify.sh --mutations` で TLC を実行する。登録入口は
`internal/app/router.go`、実装は `internal/interfaces/controllers/github_connections_controller.go` と
`github_connection_authorization.go`。旧ルーターで判定していた操作は
`RequireGitHubConnectionOperation` が発行し、各 handler が `CheckGitHubActor` で再照合する。
下表の管理は System 所有で、従来の管理者条件と各操作権限の両方が必要。
管理者でも本人の Identity 操作では本人に限定する。共有主体や内部サービスに管理権限を与えない。

|入口・操作|主体と対象|取得・確定時の検証|テスト|
|---|---|---|---|
|GET /admin/github-connections、GET /:id|管理、一覧・単一|List、Get で list/read と ID|TestGitHubConnectionGrant|
|POST、PATCH /:id、DELETE /:id|管理、発行 ID または指定 ID|Create、Update、Delete と writeConnection、版条件|TestGitHubConnectionPermissions、TestGitHubConnectionGrant|
|PUT、DELETE /:id/secret|管理、接続の OAuth 秘密|UpdateSecret、DeleteSecret と writeConnection|TestCreateConnectionRequiresEncryptedKVForStoredSecret、TestGitHubConnectionGrant|
|PUT、DELETE /:id/github-app/private-key|管理、接続の鍵|UpdateGitHubAppPrivateKey、DeleteGitHubAppPrivateKey と writeGitHubAppPrivateKey|TestGitHubAppPrivateKeyAndBrokerRefresh|
|POST /:id/test、/:id/github-app/test|管理、接続または App|Test、TestGitHubApp で別権限|TestGitHubConnectionTestMode、TestGitHubAppPrivateKeyAndBrokerRefresh|
|DELETE /admin/principals/:principalId、POST 同 /repair|管理、Principal と関連 ID|DeletePrincipal、RepairPrincipal、対象再読込と版|TestDeletePrincipalWithEncryptedLibSQL、TestRepairPrincipalRequiresExplicitIdentityReassignment|
|GET /github-connections、GET /users/me/github-identities|ユーザー、公開可能な接続・本人|ListAvailable、ListIdentities、本人の Principal|TestGitHubConnectionPermissions|
|POST /users/me/github-identities/link、DELETE 同 /:identity_id|本人と選択した接続・Identity|StartLink、Unlink、所有者と版|TestGitHubConnectionTestMode、TestGitHubOAuthStateIsBoundToModeAndConnectionGeneration|
|GET login-options、POST login|匿名、ログイン公開先のみ|ListLoginOptions、StartLogin、login 用 state|TestGitHubAppUserConnection|
|OAuth callback|単回 state、login または link の主体と接続|CompleteLogin、Callback の authorizeCallback → consumeCallback、期限・版付き削除と接続世代|TestGitHubCallbackGrant、TestGitHubOAuthStateConsumedBeforeProviderExchange|
|認証・所属同期|認証済み外部 ID と紐付く本人、チーム|ResolveTeamMemberships、ResolveLiveTeamMemberships、loadMatchingGitHubIdentity|TestMembershipExpiryDoesNotRestoreSnapshotOnProviderFailure|
|Session 開始・再開、接続 URL、更新|利用権限、本人の接続または組織対応先|ResolveAccessToken、ResolveSessionConnection、authorizeGitHubUse、更新時の Identity 照合|TestResolveAccessTokenChecksOwnershipAndExpiry、TestResolveAccessTokenRefreshesGitHubAppUserTokenAndRotatesSecrets|
|Profile 作成・変更・復元、Schedule、Webhook と trigger 編集|編集者、変更した接続・リポジトリ|AllowsGitHubReference、変更のない参照は維持|TestGitHubUseBoundToRequestAndLease|
|Schedule、Webhook、SlackBot による開始|署名済み実行と保存済み User または Team|bindGitHubAutomation、githubAutomationSource で有効性・所有・設定を再取得。チーム実行で本人のリンクを使わない|TestGitHubAutomationSourceRechecked|
|Session 向け lease 作成|利用者または上記実行、対象 Session・接続・リポジトリ|IssueBrokerLeaseForRepositories、createBrokerLease、brokerTarget|TestGitHubAppPrivateKeyAndBrokerRefresh|
|GET /internal/sessions/:sessionId/github-credentials|lease 保持者、同一 Session・許可リポジトリ|BrokerCredentials、validateBrokerCredentialGrant で発行後も再照合|TestGitHubBrokerRejectsLeaseRevokedDuringTokenRequest、TestGitHubBrokerLeasePreview|
|終了・開始失敗・再調整|Session ライフサイクル、対象 Session|githubRevocation、RevokeBrokerLeases、版付き削除|TestGitHubUseBoundToRequestAndLease|
|POST /internal/worker/github-broker/cleanup|認証済み Worker、同 namespace の期限切れだけ|CleanupBrokerLeases、githubCleanupGrant、deleteExpiredLease|TestGitHubBrokerCleanup|

## モデルと互換性

- grant は用途、request は認証スナップショットまたは callback・broker 要求、scope と target は上表の所有と ID、principal は操作権限と主体の一致を抽象化する。worker と expired は清掃時だけ成立する。changed は認可後の対象変更、consumed は OAuth 消費を表す。TLC はこれらの条件を独立に外して反例を確認する。外部 API と永続化の競合は Go で検証する。
- API token v29 から利用は github_connection:use の明示付与。旧形式では session:create から復元し、未知だった use は破棄する。v4 以降の管理・Identity 権限は再展開しない。TestGitHubUsePermissionVersion で検査する。
- 旧 Principal は元の認証主体で再ログインした時に application_user_id を補う。所属は #1021 の 5 分間だけキャッシュし、期限後の再取得失敗では古い所属を使用しない。認証済み要求中の一般権限は開始時点のスナップショットを使用する。
- 新しい動的 lease は作成時の接続世代と版を記録し、対象を確認できない旧動的 lease は再発行が必要。固定先の旧 lease は保存されている条件を使用する。外部通信の完了後に lease が失効していたら資格情報を返さない。
- libSQL は agentapi_github_connections、agentapi_github_principals、agentapi_github_identities、agentapi_github_oauth_states、agentapi_github_broker_leases を維持する。所有移譲用の独立した API はない。

# API Token の認可 (#1024)

`internal/app/router.go` の登録に対応する。認証時に AuthMiddleware が主体、
解決済み所属、操作権限、発行可能な権限の判定を固定する。ハンドラーの
ユーザーを書き換えても発行上限は変わらない。共有リンクとトリガー実行からは
トークン管理権限を発行しない。個人 API キーの管理は #1020 の別経路。

|入口|旧判定|GrantAPIToken 発行時の操作|取得・確定する主体と範囲|主な Go テスト|
|---|---|---|---|---|
|POST /api-tokens|session:create、authorizeCreate、validatePermissionsSubset|CreateAPITokenUseCase / api_token:issue|本人または所属チーム。CreateGranted が所有者、発行者、サービスアカウント ID、全要求権限を検証|TestCreateAPIToken_PermissionsNoBroaderThanCaller、TestAPITokenDelegationSnapshot|
|GET /api-tokens|session:read、canAccessTeam|ListAPITokenUseCase / api_token:list|本人または所属チーム。Filter は検索ラベルに加えて各行の実 ID とスコープを照合|TestListAPIToken_TeamMembershipEnforced、TestAPITokenGrantBoundaries|
|GET /api-tokens/:tokenId|session:read、canAccessToken|GetAPITokenUseCase / api_token:read|Allows で ID と本人または所属を検証。越境は 404。メタデータだけ返す|TestAPITokenController_Get_NoSecret|
|DELETE /api-tokens/:tokenId|session:read、canDeleteToken|DeleteAPITokenUseCase / api_token:revoke|本人またはチーム内の発行者・管理者。Revoke と DeleteGranted で照合。対象外 ID は削除せず 204|TestDeleteAPIToken_TeamCreatorOrAdmin、TestAPITokenRevocationCAS|
|POST /admin/users/:id/api-tokens|管理者、LocalUserTokenCreate|CreateToken / local_user:token_create|管理者かつ指定された有効ユーザー。CreateGranted でロール既定分を含めて上限確認|TestAdminLocalUserCreateIssueTokenAndAuthenticate|
|GET /admin/users/:id/api-tokens|管理者、LocalUserTokenList|ListTokens / local_user:token_list|管理者かつ対象ユーザーの個人行だけを Filter で返す|TestAPITokenGrantBoundaries|
|DELETE /admin/users/:id/api-tokens/:tokenId|管理者、LocalUserTokenDelete|DeleteToken / local_user:token_delete|管理者かつ指定した個人とトークン ID の組のみ。Revoke と DeleteGranted で照合|TestAPITokenGrantBoundaries、TestAPITokenRevocationCAS|

- チームの管理者例外は通常の管理者だけ。個人用経路では管理者も他人の個人トークンを扱えない。
  サービスアカウントは明示した自チームだけ。署名付きセッションは署名内のチームのみで、
  個人・管理者経路と再発行を認めない。失効は署名内でも発行者に限る（TestAPITokenSignedSessionBounds）。
- 所属の変更は次の認証で反映する。発行者でも所属を失えばチームトークンを失効できない。
  処理中は認証済みのスナップショットを使い、キャンセル済みの要求は拒否する。
  失効は専用表 agentapi_api_tokens の現行行と保存版を再照合して条件付き削除する。
  初期版をランダム化し、同じ ID の再作成を区別する。削除成功後にローカル認証を失効させ、
  他レプリカには定期同期で反映する。
- v17 以前は従来未知だった api_token 権限を除去し、旧ルート権限だけを変換する。
  ローカル管理者は役割確定後に復元する。v18 以降は管理者の名前付きトークンにも明示権限が必要。
  管理者用の 3 操作には v16 の権限と LocalUserGrant を引き続き要求する（TestAPITokenManagementVersion）。
  旧個人キーとチームサービスアカウントの移行は migratedPermissions を通す。
  ブートストラップ、認証のキャッシュミス、定期同期は内部経路で、外部に token を返さない。
  ワーカー、Webhook、内部 RPC、所有権移譲経由のトークン管理 API はない。

## 検証

`./verify.sh` は TLC で Grant（権限・発行上限・所有範囲）、Use（転用・キャンセル）、
Commit（確定時の再照合）を探索する。旧権限だけでの発行、越境、上限超過、再作成を許す
変異モデルがそれぞれ Safe に違反することも確認する。寿命と認証処理中の失効は
`../token_lifecycle/verify.sh` を使う。Preview では api.auth.api-token-permissions、
api.auth.token-state-machine、api.auth.user-state-machine を検証する。

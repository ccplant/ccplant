# SM-18 User state machine

`User.tla` models the three persisted states and the authentication,
suspension, deactivation, restore preparation, and restore commit events.
Implementation correspondence:

- `User.Suspend` and the admin status controller implement `Suspend`;
- `User.Deactivate` and `active|suspended -> inactive` implement `Deactivate`;
- `AdminLocalUserController.TransitionStatus` authorizes `PrepareRestore`;
- `KubernetesLocalUserRepository.TransitionStatus` implements the
  resourceVersion-fenced `CommitRestore`;
- `SimpleAuthService.ValidateAPIKey` and the authentication use cases implement
  `Authenticate`.

The model checks known status vocabulary, active-only authentication,
admin-only restoration, `suspended` as the only restore source, and terminal
`inactive` state. The verifier also requires counterexamples for four realistic
mutations: removing the authentication guard, removing restore authorization,
allowing a wrong restore source, and committing a stale restore after
deactivation.

Run `verification/user/verify.sh` from the repository root.

## #1022 Local User の取得と確定

HTTP はすべて /admin/users 配下。従来の RequirePermission(admin) に加え、
AuthMiddleware が作った主体の管理者ロール、非チーム主体、操作権限を
AuthorizeLocalUser で検査する。本人に管理操作の例外はない。本人の /user/info は
既存の認証済み主体を返すだけで Local User の管理入口ではない。CLI も同じ HTTP を使う。
ワーカー、Webhook、共有・実行トークン、内部 RPC、チーム所属や移譲で管理権限は得られない。

|HTTP と従来条件|操作（local_user: 以下）|許可証の型引数とリポジトリ入口|テスト|
|---|---|---|---|
|POST / 管理者|create|LocalUserCreate → Create。発番 UUID と作成者、初期状態を固定|TestAdminLocalUserCreateIssueTokenAndAuthenticate|
|GET / 新設|list|LocalUserList → List。対象指定なし|TestLocalUserPermissions|
|GET /:id 管理者|read|LocalUserRead → Get|TestLocalUserGrant、TestLocalUserPermissions|
|PUT /:id 新設|update|LocalUserUpdate → Update。表示名・メールと expected_version のみ|TestLocalUserDeleteRecreateAndCAS|
|PUT /:id/status 管理者と変更前状態|suspend / resume / deactivate|LocalUserTransition → TransitionStatus。from と to が操作を決定|TestUserStateMachine、TestAdminLocalUserStatusTransitionAndStaleRestore|
|DELETE /:id 管理者|delete|LocalUserDelete → Delete。削除 UUID を記録|TestLocalUserDeleteRecreateAndCAS|
|POST /:id/api-tokens 管理者と active|token_create|LocalUserTokenCreate → ForTokenCreate。委譲は保有する操作に限定|TestLocalUserPermissions|
|GET /:id/api-tokens 管理者|token_list|LocalUserTokenList → ForTokenList と ListByOwner|同上|
|DELETE /:id/api-tokens/:tokenId 管理者と所有者一致|token_delete|LocalUserTokenDelete → ForTokenDelete。削除済みでも同 UUID の個人トークンを破棄可能|同上|
|認証前の内部照合|検証済みキーの所有者|LocalUserAuthenticator.LookupForAuthentication。停止・無効・削除を拒否|TestUserStateMachine、TestLocalUserPermissions|

LocalUser.tla の Acquire は上記の管理要求を一操作ずつ抽象化する。Role と Operation
は独立の必須条件。Substitute は異なる要求・対象・操作への転用を表す。
Commit は LocalUserGrant.Command の主体一致と値コピー、変更時の resourceVersion CAS
に対応する。ConcurrentWrite は競合更新・削除・同名再作成。Authenticate の NoFallback
は旧 UUID の外部ユーザー扱いへの復帰を禁じる。状態別の guard は User.tla が検証する。
トークン本体の別テーブルへの書き込みはこの CAS の対象外で、利用時に所有者を再照合する。

保存先は agentapi_local_users のまま。旧レコードでは UUID を初回版とし、書換えごとに
新しい版を発行する。最後の個人情報を削除しても同じ行に引退した UUID を保持する。
既に物理削除された過去の UUID は復元できない。認証済み要求の途中での失効は
次回認証から反映し、ステータス更新には必ず from を要求する。所属解除は管理権の根拠にしない。
v16 未満の未知の操作名は除去し、従来のローカル管理者に限り、旧 API の操作だけを復元する。
新規の一覧・更新は含まない。TestLocalUserPermissionVersion と TestLocalUserLegacyAdminOperations
で版境界と旧操作を確認する。Preview には旧形式を直接書き込む管理入口がないため、
旧データの復元は Go で、現行トークン・停止・再開・削除は専用 Preview で検証する。

TLC の探索結果は User が生成 125・固有 40 状態、LocalUser が生成 100・固有 81 状態。
既存の 4 変異に加えて role / permission / binding / cas / fallback の 5 変異を
それぞれ対応する不変条件で検出した。

一覧は復号済みの各行を個別に検証し、不正なプロフィールを返さない。
ID 指定では別人のプロフィール不備を切り離し、対象の検証失敗や UUID を判定できない
デコードエラーは認証失敗として扱う（TestLocalUserInvalidProfileIsolation）。

暗号化 KV の個人トークンは管理者ロールだけでは読み書きできない。
localTokenStorage は発行・一覧・取消の許可証を照合した上で、監査用の主体 ID と
対象のローカル UUID だけを持つ保存用コンテキストを当該呼び出しに限定して渡す。
TestAdminLocalUserEncryptedTokenBoundary が暗号化 LibSQL 上で通常の要求への漏れ、
他者トークンの取消拒否、対象トークンの発行・一覧・取消を検証する。

### Local User トークンの明示委譲

POST /admin/users/:id/api-tokens で権限を指定するときは旧 Session 4権限を補わない。省略時のみ従来の既定値を使い、管理者ロールの admin を含む最終集合も APITokenGrant.Allows で発行者の委譲範囲に制限する。LocalUser の Role、Operation、Binding、Fence に対応し、発行後の利用時には保存した操作別権限と現在の主体を改めて照合する。

- Session 操作を個別に指定できる。session:start と併せて session_pool:use、session_profile:read、credentials:use を個別指定できる。これらは自動付与しない。
- 通知設定を更新する場合は notification:configure と settings:write を両方指定する。後者は通常の設定書き込みにも使えるため単独では委譲できない。通知設定の更新対象は本人に限る。
- TestLocalUserSessionDelegation、TestAdminLocalUserEncryptedTokenBoundary、TestSessionMCPPermissions、TestNotificationPermissions で委譲元の不足、保存した権限、本人・別人の利用を確認する。

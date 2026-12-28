# Settings の認可 (#1005)

`./verification/settings/verify.sh` は TLC の有限モデルと12種類の検査欠落を実行する。
`cd backend && GOMAXPROCS=2 GOFLAGS=-p=2 go test ./pkg/auth ./internal/infrastructure/{repositories,services,kvstore} ./internal/interfaces/controllers -run 'Settings|SlackChallenge|SlackIdentity'` で実装を照合する。

## 入口と許可証

登録元は internal/app/router.go。通常操作は pkg/auth/settings_grant.go の
AuthorizeSettings が認証時のスナップショットから SettingsGrant を発行し、
KubernetesSettingsRepository が SettingsLookupAllowed または SettingsGranted を再検証する。
内部利用は internal/settingsaccess の用途ごとのコンテキストで、HTTP ヘッダーからは生成しない。

|入口・操作|従来の条件|主体・対象と現在の検査|対応テスト|
|---|---|---|---|
|GET /settings/managers|session:read、本人と GitHub 所属|settings:list と session_manager:available、候補ごとに本人または所属を照合。基底・管理者の越境なし|TestGetAvailableManagersReturnsExplicitlySelectableManagers、TestSettingsPermissions|
|GET /settings/:name|session:read と canAccess|settings:read と所有範囲。Secret と Slack の応答はそれぞれの許可証で制限|TestSettingsGrant、TestSettingsPermissions|
|PUT /settings/:name|session:create と canModify|settings:write と所有範囲。作成は不在、更新は読み込んだ版が必要。Slack 変更は両許可証|TestSettingsGrantAtStorage、TestUpdateSettings、TestSettingsPermissions|
|DELETE /settings/:name|session:create と canModify|settings:delete と所有範囲。Secret 残存時は拒否し、Slack 解除時には解除後の版を照合|TestSettingsGrantAtStorage、TestSettingsSecretSurvivesStaleSettingsSave|
|Secret と Slack Identity の専用ルート|各リソースの grant|Secret、Slack で対象を限定。変更は AppendSettingsSecrets、CommitSettingsSecret、SaveSlackIdentity の専用照合。Slack 単独では一般設定を保存しない|TestSettingsSecretPermissions、TestVerifiedSlackIdentityHasOneGlobalOwner|
|セッション起動、Manager、モデル接続、app/server|起動対象と参照先の選択|Launch で選択済みの個人・チーム、Base で基底を取得。readSettingsPatch は設定済みの基底のみ WithBaseSettingsRead で名前空間・キーを限定|TestResolveSettingsReadsEncryptedBaseFromLibSQLAsNonAdmin、TestSettingsLegacyResolution|
|Profile、Session Secret、Slack 投稿・bot・worker|各操作で決定した所有者・検証済み参照|Profile、Secret、Slack で1対象を指定。Slack と Profile は System 不可。Slack のホーム検索は HomeIndex、確認コードは ChallengeIndex で個人の必要項目だけ投影|TestSlackChallengeConsumeIsSingleUse、TestSettingsGrantAtStorage|
|Provisioner の外部 Manager 認証|トークン照合のための一覧|ManagerIndex で Manager 登録のみ投影して HMAC を照合。一般設定の変更不可|TestKubernetesSettingsRepository_List|
|共有・実行トークン、Webhook、コールバック、内部 RPC、移譲|Settings CRUD の専用入口なし|直接の CRUD 権限を発行しない。起動時の利用は上記の参照に限定。external_session_manager_controller.go の旧 CRUD はルート未登録|TestSettingsGrant|

## スコープと時点

- 本人、所属 team-ULID または org/slug に限定。従来の管理者例外は org/slug と基底だけで、他人の個人設定は不可。Team トークンは個人不可。所属と失効の反映は認証時点で、期限付き所属キャッシュの更新後は次の要求から反映する。処理中は同一主体のスナップショットを使い、キャンセルを検査する。
- 専用テーブル agentapi_settings を維持する。JSON の name を優先し、旧形式は settings-name ラベルそのものを用いる。区切り文字の逆変換や要求名による補完はしない。格納キー、ラベル、明示した scope の矛盾を拒否する。base のみ System。管理対象外の起動用パッチは設定済みの基底名も照合する。
- API token v28 より前は当時未定義だった権限名を捨て、旧ルートの read から一覧・参照、create から保存・削除を復元する。旧管理者例外は認証後の判定を用いる。v28 以降は明示した操作だけを許可する。TestAPITokenSettingsPermissionVersion は個人・チームの旧版と現行版を検査する。
- GET の ETag を If-Match に指定すると取得後の差異を 412 で拒否する。指定の有無にかかわらず、更新・削除は永続化直前に取得時の版を照合し、Kubernetes の resourceVersion または libSQL の世代を含む版で CAS する。外部通知や Manager の同期と DB 操作の分散トランザクションは扱わない。

## 形式モデルの範囲

Settings.tla の Init は認証済み主体、操作、許可、所有者、旧形式と競合を列挙する。
Check は発行、取得、確定時の検査を1遷移にまとめ、Safe は許可された場合の必要条件を独立に検査する。
launch は起動時の読み取りを表す。個別の内部用途の投影内容、暗号化、所属の取得処理、外部サービスの挙動はモデル外とし、Go と専用 Preview の api.settings.permissions で補う。

## 内部認証との統合

#1036 の serviceauth.FromContext で Worker を識別し、取得時には Matches で同じ有効な要求であることを確認する。
対話ユーザーとの混在は拒否する。両 Worker の起動経路は Launch、Profile、Base に限る。
SlackWorker にのみ Slack、HomeIndex、ChallengeIndex を追加する。管理用トークン検索や一般設定の書き込みには使用できない。
TestSettingsWorkerBoundary が種別と要求終了後の失効を、TestSettingsServiceGrants が対象の拘束と一覧の投影を検査する。

旧形式の起動パッチは管理対象の Settings とは別に扱う。JSON の名前・所有者ラベル・管理対象の印がすべてない場合のみ、選択済み org/slug の従来キー org-slug も許可する。この形式だけではキーの衝突を判別できないため、明示された所有者を上書きしない。TestLegacyTeamSettingsPatchOwnership と TestClientSendsBaseMCPFromAPIPersistence で照合する。

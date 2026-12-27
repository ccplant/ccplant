# Addon の認可境界

internal/app/router.go の全12ルートは RequireOperation を経由する。auth.attachStoragePrincipal が認証時に確定したリクエスト固有の主体を、各 controller の authorize と repository の readGrant.allows / mutationGrant.matches で再照合する。

|入口・操作|主体・対象|v21 以前の復元元|取得・確定とモデル|テスト|
|---|---|---|---|---|
|GET /addon-catalog|認証済み、所属内と公開範囲内|session:read|addon_catalog:list、Catalog.List、list|Catalog、TestAddonPermissions|
|GET /addon-catalog/:name/validate-manifest|同上、指定名のみ|session:read|addon:execute、approvedManifest の前後照合と shell の revision、execute|TestAddonExecutionRechecksGeneration、page.test.tsx|
|GET /team-addons|所属チームのみ|session:read|team_addon:list、List、list|TestAddonPermissions|
|POST /team-addons/manifest|所属チームと origin|session:create|team_addon:discover、discoverManifest、discover|TestAddonPermissions|
|POST /team-addons|所属チームと発行 ID|session:create|team_addon:create と approve、Create、create|TestAddonGrantRejectsReplayAndReplacement|
|PUT /team-addons/:id|既存の所属チームと ID|session:update|team_addon:update と approve、Get と Update、update|TestAddonPermissions|
|DELETE /team-addons/:id|既存の所属チームと ID|session:delete|team_addon:delete、Get と Delete、delete|TestAddonGrantRejectsReplayAndReplacement|
|GET /admin/system-addons|管理者、システム|admin|system_addon:list、List、list|TestSystemAddonManagement、TestAddonPermissions|
|POST /admin/system-addons/manifest|管理者、origin|admin|system_addon:discover、discoverManifest、discover|TestSystemAddonManagement|
|POST /admin/system-addons|管理者、名前|admin|system_addon:create と approve、Create、create|TestSystemAddonManagement|
|PUT /admin/system-addons/:name|管理者、名前|admin|system_addon:update と approve、Get と Update、update|TestSystemAddonManagement|
|DELETE /admin/system-addons/:name|管理者、名前|admin|system_addon:delete、Get と Delete、delete|TestSystemAddonManagement|

管理者ロールの旧トークンは従来の全操作を復元する。admin 権限による管理操作も維持する。管理者にもチーム所属を要求する。v22 では個別の明示権限が必要。TestAddonPermissionVersion で旧形式の無効名を除外した復元を確認する。実行トークンにはこの権限を発行しない。共有、ワーカー、Webhook、内部 RPC、移譲からの独立した登録操作はない。設定ファイルは読み取り専用。所属解除とトークン失効は次の認証時に反映し、処理中は主体のスナップショットを使う。既に起動した iframe の強制終了は行わない。

agentapi_team_addons と agentapi_system_addons に保存し、旧共通テーブルからは起動時のリソース移行を使う。旧所有者表記とストレージ由来のスコープはキーとラベルも照合する。別スコープとの origin 重複検査は真偽だけを返す。更新と削除は取得時の世代を照合する。再作成時の初期世代はランダム化する。

verify.sh は TLC で発行時の不成立条件（旧形式復元、所属、管理者、操作、承認）と発行後の変更（リクエスト、対象、世代、digest、有効状態）を集合として列挙する。admin は管理者限定の対象を表す。Binding は発行と確定の両方で必要条件が満たされることを検査する。各検査を単独で無効化したモデルには反例を要求する。具体的な権限名の対応やストレージの CAS は Go テストで確認する。

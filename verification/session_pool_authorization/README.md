# Session Pool の認可境界（#1032）

router.go の登録と照合した。以下の操作名は session_pool: に続く値。R は旧 session:read、W は旧 session:create。v0〜29 の復元時に R/W 別に変換し、保存されていた未知の Pool 権限は捨てる。旧管理者の例外は認証時に実ロールも確認する。v30 の名前付きトークンは管理者も明示権限が必要。対話ユーザーにはロール既定値を付与する。

HTTP は AuthMiddleware の AuthenticatedPrincipal を使う。各行とも RequirePermission に加え、SessionPoolController の runPoolOperation が poolGrant[操作型] を発行し、小文字の同名メソッドが matches で主体・要求・操作・対象・チーム指定を照合する。M は有効な本人または所属チームの manage、または管理者。U は有効な本人・対象チームの use（個別指定がなければ all の use）。管理者も利用時は U が必要。チームトークン・署名済みチーム範囲は対象チーム内に限定し、個人や管理者の例外を使えない。

|入口（P は /session-pools/:pool）|操作・旧判定|主体と対象、発行後の検証・確定|Go テスト（Test 接頭辞省略）|
|---|---|---|---|
|GET /session-pools|list R canAccessPool|本人・所属の binding または有効な all、管理者は全件。ListPools|UseBindingCanListPoolAndOnlyToggleOwnUsage|
|GET /available-session-pools|available R チーム所属|本人・所属・管理者指定チームの U と稼働供給元。AvailablePools|ListAvailablePoolsUsesSelectedTeamBinding|
|GET /session-pools/status|capacity R canManagePoolFromBindings|M のみ。ListManageablePoolStatus でトンネル応答後も再読込|ListManageablePoolStatusFiltersPoolsAndFetchesLiveManagerStatus|
|POST /session-pools|create W 管理者・所属|管理者または所属チーム指定。CreateLogicalPool と作成者の manage + use|CreateLogicalPoolRequiresAdministratorOrTeamMembership, PoolCreatorReceivesManageAndUseBinding|
|PATCH / DELETE P|update / delete W requirePoolManage|M。PatchLogicalPool / DeleteLogicalPool、稼働中の削除を拒否|PoolGrantRequestBoundary, DeleteLogicalPoolCascadesRelatedResources|
|GET P/suppliers|supplier_list R requirePoolManage|M。ListPoolSuppliers で対象限定|SessionPoolPermissions（E2E）|
|POST / PATCH / DELETE P/suppliers/:id|supplier_create / supplier_update / supplier_delete W 管理範囲|M かつ Manager が本人所有、所属チーム所有（管理者可）、system は管理者限定。supplierManager と各 PoolSupplier 操作|CreatePoolSupplierRequiresManagerAuthorization, PoolSupplierMutationRequiresManagerAuthorization|
|GET P/bindings|binding_list R 所有・管理|M は全件、他は自身に適用する行だけ。ListBindings|UseBindingCanListPoolAndOnlyToggleOwnUsage|
|POST P/bindings|binding_create W 管理・自己設定|M または有効な all use の自分用上書きのみ。CreateBinding|UseBindingCanCreateDisabledOverrideForGlobalPool|
|PATCH P/bindings/:bindingId|binding_update W 管理・自己設定|M または本人・所属の use の enabled のみ。PatchBinding|TeamUseBindingCanBeToggledByTeamMember|
|DELETE P/bindings/:bindingId|binding_delete W 管理|M。DeleteBinding と更新で最後の有効な管理者を保護|LastEnabledManageBindingCannotBeRemoved|
|POST /start（dry_run、明示 Manager、重み選択、実行委譲を含む）|use W ResolveRoute|Session の入口認可に加え AuthorizeSessionPoolUse が要求・主体に SessionPoolUseGrant を発行。PreviewSession / createSession が U を解決し、enqueuePoolAllocation で Matches と RevalidateRoute、上限を再検査|PoolSignedTeamBoundary, PoolAdmissionRechecksBinding, PoolRouteRevocation, PoolAdmissionSerializesQuota|

共有リンク、Webhook、コールバック、内部 RPC に Pool CRUD の別登録はない。署名済み実行経路はセッション実行主体に use だけを追加する。Codex / Antigravity のデバイス認証は esmcontrol の Launcher が認可済み操作の対象で ResolveRoute を使い、U と供給元を検査する（LauncherStartRoutesToFirstConnectedManager）。組み込み Manager の初期同期はサーバー設定による内部処理。Manager 削除による供給停止、認証済み heartbeat、Runner 登録・割当取得は各ライフサイクルの内部処理であり、外部に Pool 編集権限を発行しない（SessionManagerHeartbeatDisablesSupplierForDisabledLogicalPool, SessionPoolRunnerClaimLifecycle）。

## 保存と失効

専用テーブル agentapi_session_logical_pools、agentapi_session_pool_suppliers、agentapi_session_pool_bindings を維持。旧形式は binding の role / roles を NormalizeRoles で解決し、所有者不明から管理権限を推測しない。所属とトークン失効は次の認証で反映。既に受理した割当は取り消さない。Pool 編集と割当確定は WithPoolLock で同じ名前を直列化し、選択後に再作成された Pool・binding・supplier、所有変更、停止を再検査する。Manager 自体の更新は別のライフサイクルで、複数テーブルを横断するトランザクションではない。

## モデルと実行

./verify.sh は TLC で管理、容量、供給、利用の代表操作を検査する。Issue は操作権限・scope・binding・manager 所有の検査、Interleave は要求差替え、取消、世代変更、競合、Commit は再照合後の取得または保存に対応する。Safe は不正な確定を禁止する。正常モデルと各条件を除いた8変異を検査。自己設定、all の優先順位、最終管理者、旧版別の復元は Go で補完する（SessionPoolPermissionVersion, SessionPoolLegacyAdmin, ResolverDisabledExactBindingOptsOutOfAllBinding）。Preview は api.session.pool-permissions と api.session.pool-weighted-routing。旧版の保存レコードは公開 API から生成できないのでリポジトリと認証サービスのテストで検査する。

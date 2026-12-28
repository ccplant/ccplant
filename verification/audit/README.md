# 監査イベントの認可と保持

## 境界

テナントはサーバーが選択した KV namespace である。監査の読み取りは従来どおりそのテナントの管理者に限る。個人・チームの所有者であっても一般利用者は読めない。ユーザー入力で namespace を変更する経路はない。Store と発行時の認証スナップショットは同一インスタンスであることを要求する。DB の namespace、Secret の namespace、キー、種別、セッション、所有スコープを照合する。

認証時の役割または明示的な admin 権限を確認し、チームサービスアカウント、共有、実行トークンには監査権限を配らない。各操作は audit_event: 接頭辞の権限を要求する。v27 より前は無効だった権限名を一度除外し、admin に従来の読み取り 4 操作と sensitive を復元する。保持設定は新設のため継承しない。v27 以降の名前付きトークンでは管理者にも明示権限を要求する。失効は次の認証時に反映し、進行中の読み取りは当該要求の主体を使う。チーム所属情報から管理権限を導出しない。

## 入口と検証

internal/app/audit.go の setupAudit から internal/modules/auditlog の Register と APIRequests を登録する。管理経路は旧 RequirePermission(admin) から authorize と grant[T].valid に移行。対象を許可証内だけに持ち、取得先を別引数で指定できない。

|入口|主体と対象|取得・確定|Audit.tla の操作|検証|
|---|---|---|---|---|
|GET /admin/audit-events|管理者 list、カーソルと件数|listPage、一覧は常に引数を除外|page|TestAuditPageOmitsBashArgsUntilDetail、TestAuditPermissions|
|GET /admin/audit-events/:id|管理者 read、API イベント ID|get、ID の再照合|api|TestAuditTenantReplayAndRetention、TestAuditPermissions|
|GET /admin/audit-events/executor/:sessionId|管理者 executor_list、指定セッション|listExecutor、全件でセッションを照合|session|TestAuditRuntimeFencesReplacement|
|GET /admin/audit-events/executor/:sessionId/:id|管理者 executor_read、セッションとイベント|getExecutor、両 ID の再照合|executor|TestAuditRuntimeFencesReplacement|
|上記の追加開示|管理者 sensitive を併有|disclose で主体・所有者・IP・実行場所・引数を制限|full|TestAuditTenantReplayAndRetention、admin-audit-events.spec.ts|
|GET /admin/audit-events/retention|管理者 retention_read、System|readPolicy、namespace と System 設定を照合|policy|TestAuditPermissions|
|PUT 同上|管理者 retention_update、System|savePolicy、日数と版を許可証に束縛し作成または CAS|update|TestAuditTenantReplayAndRetention、admin-audit-events.spec.ts|
|全 HTTP 応答の記録|API 内部の記録処理のみ|APIRequests から appendEvent、要求・応答・監査 ID を確認|append の要求・対象検査|TestAuditAPIRequestsRecordsErrorAndTrustedClientIP|
|POST /internal/session-runtime/:sessionId/executor-audit-events|当該世代の runtime またはローカル session control|receiveExecutorAudit で資格情報を本文前と確定直前に確認。セッション、管理先、所有者、世代を比較し重複は作成競合|append|TestAuditRuntimeFencesReplacement|
|毎時の期限処理|サーバー内部のみ、保存済み設定と対象レコード|sweep から expire、設定と対象の版を再確認し条件付き削除|expire|TestAuditTenantReplayAndRetention|

認証されない API 要求の記録主体は API 自身で、明示的な System イベントを作る。認証された要求は本人またはチーム資格の所有者をスナップショットから取得する。実行記録は保存済みの session から所有者を解決する。旧記録は actor がある場合だけその個人に帰属させ、所有者欠落・未知のレコードを System に格上げしない。不正レコードは開示も期限削除もしない。Webhook、外部 Worker、内部 RPC、共有・移譲から監査データを直接取得・変更する入口はない。セッション削除後も監査記録は保持する。

イベントは agentapi_audit_events、設定は agentapi_audit_retention。保持設定の既定値は 0（無期限）。1〜3650 日を指定すると毎時 UTC の記録日時で判定する。設定変更と削除はテナント単位の WithRecordLock を共有する。削除ごとに設定と対象を読み直し、設定変更後の古い削除処理は中断する。

verify.sh は発行時と確定時の拒否条件を集合で列挙する。Binding は管理権限、個別権限、旧版復元、テナント、要求、対象、所有者、開示、世代、版、期限の各検査を外した変異で反例を要求する。具体的な旧形式と権限名の組合せは TestAuditPermissionVersion が v0〜27 を検証する。

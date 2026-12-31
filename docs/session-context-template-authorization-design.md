# Session Context Template の型付き認可

対象は [#1004](https://github.com/ccplant/ccplant/issues/1004)。Session Context Template と Workspace は同じリソースを参照し、既存の状態機械と API シナリオを共有している。入口ごとの権限と保存時の条件を一つの設計で定義する。[親イシュー #1000](https://github.com/ccplant/ccplant/issues/1000)

## 入口と操作

| 入口 | 許可証 | 照合内容 |
| --- | --- | --- |
| `GET /session-context-templates`、`GET /workspaces` | List | 主体から導出した個人・チームスコープと検索条件 |
| 両 API の個別 GET | Read | 対象 ID、所有スコープ、取得した版 |
| 両 API の PATCH、DELETE | Update、Delete | 対象 ID、所有スコープ、取得した版、操作 |
| セッションの templateize・Workspace 保存、起動時のソースセッションからの保存 | Create | 新規 ID と保存先。ソースセッションを使う場合は、その操作の Session 認可も要求 |
| Claude import | Import | 新規 ID と保存先、インポートするスナップショット |
| セッション起動時の ID 指定、Workspace selector、dry-run、SlackBot 経由の起動 | Use | 解決済み ID、版、ready 状態、スナップショット、起動先スコープ。selector の候補取得も Use の可視範囲で制限 |
| テンプレート化済みセッションの案内で行う検索 | Read（ID 指定）、List（検索） | 現在のリクエストで参照できるテンプレートだけを返す |
| preparing の確定・復旧、失敗時の後始末、利用回数の記録 | 操作ごとの内部許可証 | 対象の世代・版、元の処理を識別する情報、許された状態遷移または更新フィールド |

## 許可証の発行と消費

- API ミドルウェアで確立した `AuthenticatedPrincipal` を使う。発行処理はテンプレート固有の操作権限と所有スコープの両方を検証する。委任された起動は委任元の範囲内で Use を許可し、共有・実行トークンは明示的な Use 委任がある場合だけ受け付ける。管理者も既存の操作別ポリシーで判定する。
- `backend/pkg/auth` の既存の Profile 許可証と同様に、操作別の型と非公開フィールドでリクエスト、主体、対象、スコープを束縛する。発行に必要な所有者・状態・版は保存済みレコードから読み、認可済みの取得結果を返す境界と書き込みを確定する境界で許可証を検証する。生のリポジトリは認可付き実装の内部に閉じる。
- 個人リソースは所有者、チームリソースは対象チームを照合する。旧レコードの所有者解決は既存データから一意に解決できる形式に限定し、主体の入力で補完しない。Use では既存の `AllowsPersonalRestore` の条件を適用し、チームへのアクセス権と個人の起動先に対する Session 認可の両方を要求する。
- セレクターは、認可済み候補に対して既存の一意性判定を行う。確定した版とスナップショットを起動入力に固定し、起動確定直前に再照合する。重複解決、状態変更、削除・再作成の競合で別の版やスナップショットに自動で差し替えない。
- 許可証はリクエストをまたいで保持しない。チーム所属とトークンの失効は次のリクエストの認証に反映する。実行中は認証時の主体を維持し、確定前に対象ワークスペースの版と状態を再照合する。すでに確定した処理の復旧は、保存済みの処理識別子・対象・状態で束縛した内部主体で行う。内部許可証で利用者向け CRUD を実行する経路は設けない。

## 保存と競合

テンプレートリポジトリは Secret API 互換のインターフェースを使う。DB 構成では KubernetesAdapter を経由して application KV に保存する。移行前の構成では PostgreSQL の agentapi_secrets と libSQL の agentapi_extension_records が保存先だった。

親イシューの要件に合わせ、起動時に agentapi_session_context_templates を作成し、既存のテンプレート行を移行する。新規レコードもこのテーブルに保存される。既存行の所有スコープと版を保持する。DB 上の新規行には作成ごとに新しい版の初期値を割り当て、同一 ID の再作成で古い版を再利用しない。Kubernetes 直結時は UID と resourceVersion も照合する。PATCH と DELETE はリポジトリで条件付き操作として確定する。スナップショット削除は条件付きメタデータ削除の成功後に行い、副作用が失敗した場合はログに残す。

起動時に旧テンプレートから不足する起動メタデータを補う場合は、起動入力にだけ反映する。利用回数は Use の対象だった版が現行版と一致する場合に、現行行の利用回数と最終利用時刻だけを更新する。

## 権限移行と検証

1. 実装の最初に、現在のルート、認証ミドルウェア、起動・委任経路を通した実効権限を操作別に確定する。旧形式の API トークンを復元する境界でのみ、その表に従ってテンプレート権限を継承する。新規トークンには操作別の権限を明示する。セッション自体を操作する経路では、その Session 権限も引き続き照合する。
2. Go テストで許可証のゼロ値、別リクエスト・操作・対象・起動先への転用、旧トークンの実効権限、新規トークンの明示権限、版競合と削除・再作成を確認する。復旧と利用回数更新では、対象と更新可能なフィールドをテストする。
3. `verification/session_context_template/verify.sh` で既存のライフサイクルモデルと WorkspaceGrant モデルを実行する。後者は WorkspaceGrant.Matches と WorkspaceLaunchGrant.Matches、および DB の版照合に対応する。認証・所属判定が成功した後の許可証を起点に、別リクエスト、別操作、別対象、状態、世代、スコープ、古い版、別起動先の拒否を各 2 値で確認する。所属判定と復旧本体は Go テストで確認する。
4. 実装後に専用 Preview を作り、`e2e/scenarios/api/session_context_template_state_machine_test.go` の状態遷移に加えて、本人・チーム内の成功、個別 GET と一覧・selector の越境拒否、所属解除後の起動拒否、明示的な個人復元、旧・新トークンの差を検証する。競合は Go テストで確定順序を制御し、Preview では競合時の API 応答も確認する。

## 実装と検証の対応

`internal/app/router.go` と `SessionController.RegisterRoutes` の両 API 別名を照合した。個人は本人、チームは所属チームで判定する。チーム専用トークンには発行者の個人スコープを渡さない。管理者専用操作はない。管理者の個別チーム参照例外は維持し、名前付きトークンには操作の明示付与を要求する。空の scope は所有者 ID が一致し team_id が空の場合だけ個人として扱う。

| 入口と主体 | 移行前の判定 | 発行と消費 | 回帰テスト |
|---|---|---|---|
| 個人・チームの両 API での一覧、取得、編集、削除 | 認証と所有範囲 | AuthorizeWorkspaceList → Scope/Allows、AuthorizeWorkspace → Matches、更新・削除時の UID と版の条件 | TestWorkspaceAuthorization、TestUpdateWorkspaceReplacesTags、TestKubernetesSessionContextTemplateRepositoryCRUD |
| 本人・所属チームの templateize、workspace 保存、復旧 | 元セッションの変更権限 | Create → createWorkspace、finalizeWorkspaceReservation、rollbackWorkspaceReservation | TestSaveWorkspaceKeepsSource、TestRecoverPendingContextTemplateForLegacyTombstone |
| Claude import、src_session_id | セッション作成、所有範囲、元セッションの参照 | Import または Create と Use → 保存、起動 | TestWorkspaceAuthorization、TestResolveStartWorkspaceRejectsConflictingSources |
| /start と dry-run、委任起動 | セッション作成と復元先 | selector が選んだ Use の版を Get と照合し、LaunchGrant を checkWorkspaceLaunch と recordContextTemplateUse で照合 | TestWorkspaceSelectorRejectsChangedVersion、TestWorkspaceLaunchGrantBindsRequestDestinationAndVersion |
| Manager の template-snapshots PUT / GET | Manager 認証と runtime route | authorizeManagerSnapshot → saveTemplateSnapshot / loadTemplateSnapshot。PUT は preparing の元セッション、GET は割当済み ready のみ | TestManagerTemplateSnapshotBindsWorkspaceToSessionRoute、TestManagerSnapshotGrantBinding |

Workspace 権限の旧形式判定は保存済み permission_version が 3 未満の場合に限る。旧 CRUD と一覧は認証済み主体の所有範囲に限定し、Import と Use は旧作成権限を必要とする。TestAPITokenProfilePermissionVersion と TestWorkspacePermissionsRequireExplicitGrant で復元境界と実効権限を確認する。Preview の TestWorkspaceAuthorization は新規トークンと旧 API 別名を検証する。公開 API から旧形式のトークンは発行できない。

WorkspaceGrant.tla の request は認証スナップショット、operation は Go の型引数、target は ID と snapshot、generation は StorageUID と作成日時、scope は所有者・チーム、status は保存状態、version は ResourceVersion、destination は復元先に対応する。各照合を一つずつ無効化し GrantBinding の反例を確認する。

# Sandbox Domain の型付き認可

対象は [#1012](https://github.com/ccplant/ccplant/issues/1012)。[親イシュー #1000](https://github.com/ccplant/ccplant/issues/1000) に従い、稼働セッションの観測結果と、ポリシー単位の集計・除外リストのアクセスを操作別に定義する。実装前の基準は `2917873`。

## 実装の進捗

公開 API のセッション観測取得、ポリシー集計取得、除外リスト置換を操作別権限に切り替えた。ポリシーの取得と置換ではリポジトリが許可証を受け取り、対象を再照合する。ポリシーの所有版と集計レコードを一緒に確定する処理、親の削除・移譲に付随する処理、収集・内部 RPC の許可証は設計段階。現在の前後照合には親が照合と書き込みの間に変わる可能性があり、競合に関する完了条件は未達。

`verification/sandbox_domain_authorization/SandboxDomainAuthorization.tla` は、`InheritLegacySandboxDomainPermissions` と `sandboxDomainGrant.Matches` に対応する有限モデル。TLC で旧権限の復元、新版の明示権限、リクエスト・操作・対象の束縛を照合した。保存ストアの並行処理は今後のモデル拡張で扱う。

## 入口と認可

| 入口 | 操作と対象 | 主体・スコープ・現行判定 | 許可証の発行 → 検証 | 対応テスト |
| --- | --- | --- | --- | --- |
| `GET /sessions/:sessionId/sandbox-domains`（ローカル・ルーティングあり） | 稼働中のセッションの観測結果を取得 | 認証済み利用者・API キー・チームサービス。router の `session:read` と `GetSessionSandboxDomains` / `getRoutedSessionSandboxDomains` の `CanAccessResource` | `SessionSandboxDomainsReadGrant` を解決済みセッションに発行 → ランタイム取得前と返却前に検証 | G1、G3、E1 |
| `GET /sandbox-policies/:id/domains` | ポリシーの集計・除外リストを取得 | 同上。router の `session:read` と `GetSandboxPolicyDomains` の `canAccess` | `SandboxPolicyDomainsReadGrant` → ポリシー版と集計の対応を結果返却時に検証 | G1、G3、E1 |
| `PUT /sandbox-policies/:id/domains/ignored` | 除外リスト全体を置換し、その結果を取得 | 同上。router の `session:create` と `UpdateIgnoredDomains` の `canModify` | `SandboxPolicyDomainsReplaceIgnoredGrant` → `ReplaceIgnored` の確定とレスポンスで検証。現行どおり別途読み取り権限は要求せず、変更レスポンスの範囲を維持 | G1–G3、E1–E2 |
| `DELETE /sandbox-policies/:id` | 親の削除に伴う集計・除外リストの削除 | 同上。親ルートの `session:create` と `DeleteSandboxPolicy` の `canModify` | 親の削除認可から `SandboxPolicyDomainsCleanupGrant` を派生 → 親の削除と同じ確定境界で検証 | G1、G3、E3 |
| `POST /resources/transfer`（互換パス `/resources/*` の `transfer` も含む） | `sandbox_policy` の所有権移譲・dry-run。集計は親に追従 | `ResourceTransferController` の `session:create` と `transferSandboxPolicy` の移譲元・移譲先判定 | 親の移譲認可から `SandboxPolicyDomainsRebindGrant` を派生 → 所有権の条件付き変更と同じ境界で検証。dry-run で変更を許可する証は発行しない | G1、G3、E3 |
| `SandboxDomainCollector` と `routedSandboxDomainCollector` | ランタイム観測を読み、参照ポリシーの集計に追加 | サーバー起動時に配線される内部主体。現行はセッションまたは route の Sandbox 設定からポリシー ID を取得し、ポリシー ID ごとに `MergeObserved` | 内部の `SandboxDomainCollectGrant` → 観測元の取得境界。各観測元の証拠から `SandboxDomainMergeGrant` → `MergeObserved` 確定時 | G3–G4、E3 |
| `GET /internal/session-manager/v1/sessions/:sessionId/sandbox-domains` と `GET /api/v1/sessions/:sessionId/sandbox-domains` | 内部クライアント・ESM から特定ランタイムの観測結果を取得 | private listener の Bearer 認証（`sessionmanagerapi.Handler.authenticate`）、ESM の `hmacMiddleware` と control tunnel の route | 受信側で `SandboxDomainRuntimeReadGrant` を発行 → ローカルランタイム ID・世代を照合して取得 | G4、E1 |
| provisioner の `GET /sandbox-domains`（通常 mux と lifecycle listener）、network-filter の `GET /domains` | セッションに属する観測バッファーの取得 | 現行 provisioner は配置上の内部経路で、lifecycle の GET に独自のトークン要求はない。provisioner から filter には `authorizeNetworkFilter` | 内部クライアントから対象に束縛した既存の session control 認証を送信し、provisioner の両入口で証を発行 → 対象の filter の取得に限定。送信側を先に更新し、旧 Pod の入れ替え後に両リスナーで認証を必須化 | G4、E1 |
| network-filter の観測記録、起動・再開・stock 採用時のポリシー適用 | ランタイムでの観測記録。ポリシー定義の許可・拒否リストを filter に設定 | セッションに閉じた内部主体。 `resolveSandboxParams` と provisioner の `/sandbox-policy` を経由する。許可・拒否リストの編集は #1008 の Sandbox Policy 操作 | ランタイムで記録をセッション世代に固定。集計への昇格時に Merge 証を要求。ポリシー定義を使う起動は既存の起動・ポリシー参照認可を維持 | G4、E1–E3 |

ルートの照合元は `backend/internal/app/router.go`、`sessionmanagerapi/handler.go`、`modules/sessionmanager/handlers.go`、`backend/pkg/provisioner/server.go`。保存系の照合元は `sandbox_policy_controller.go`、両 collector、`resource_transfer/transfer.go`、`kvstore_sandbox_domain_repository.go`。ドメイン単体の作成・削除・移譲 API はなく、観測の追加は collector、除外の追加・削除は全置換、保存済みデータ全体の削除・移譲は親の操作で行われる。Webhook、コールバック、共有リンク、実行トークンにドメインの直接操作は登録されていない。Webhook 等から起動されたセッションの観測も内部 collector の経路を通る。共有・実行トークン単体から利用者向け操作の証は発行しない。

## 新権限と旧トークン

| 利用者向けの新権限 | 旧形式の復元で継承する条件 |
| --- | --- |
| `sandbox_domain:read_session` | 旧 `session:read` |
| `sandbox_domain:read_policy` | 旧 `session:read` |
| `sandbox_domain:replace_ignored` | 旧 `session:create` |

- 旧 `ValidatePermission` は文字列の完全一致または `IsAdmin()`。旧版の名前付き個人トークンで、認証時に管理者ロールが解決された場合も上表の三権限を復元する。チームトークンは明示されていた旧権限ごとに復元し、発行者の管理者ロールは引き継がない。ワイルドカード、未知の権限、旧形式レコードに偶然含まれていた新権限名からは継承しない。
- API トークンの `permission_version` を 4 から 5 に更新する。保存済みの 0–4 は `kubernetes_api_token_repository.go` で復元し、ロール依存の継承は旧版由来であることを保持して `validateAPITokenRecord` で評価する。legacy personal/team key から名前付きトークンを作る `api_token_migration.go` は、新版で保存する前に同じ変換を適用する。保存済み旧資格情報の直接認証経路も、読み込み時の実効権限から同じ変換を行う。認証済みの通常ユーザーと対話ログイン管理者には、既存ロールが許可していた操作に対応する新権限を認証時に付与する。
- バージョン 5 の名前付きトークンは三権限を個別に発行する。ロールで補完しない。発行 API、CLI・画面の選択肢、権限一覧を更新する。新しい権限を明示していないトークンで従来のドメイン操作を続けるには、その権限を含むトークンを発行する。
- 切り替え時に三つの公開ドメインルートの汎用権限チェックを削除する。利用者向けの Cleanup と Rebind は親の操作に付随していたため、単独で付与可能な権限は追加しない。親の削除・移譲ゲートは #1008 で専用権限に切り替える。内部の Collect、Merge、RuntimeRead は認証済みサービスの役割に限定し、公開トークンの発行候補に含めない。共有の `session:read` / `session:create` の定義と復元用の変換は、#1000 の全参照先の切り替えと旧版資格情報の移行後に廃止する。

## 所有スコープと確定境界

- `backend/pkg/auth` の `AuthenticatedPrincipal` と共通の `authzscope` を使い、サーバーが取得した対象情報で操作別に許可証を発行する。セッション側は既存 `AuthorizationContext` の意味を保持する。個人は本人のみ、チームは所属または現行の管理者例外。ポリシー側は `OwnsResource` と `IsMemberOfTeam` の意味を保持し、管理者でも無所属のチームを横断しない。チームサービスは現在のチーム ID と対象を照合する。対象に管理者専用の Sandbox Domain 公開操作は存在しない。管理者例外は実ロールで評価し、操作権限から管理者属性を導出しない。
- セッションの空 scope は現行どおり有効な所有者 ID を持つ場合に個人扱い。ポリシーの未知 scope、チーム ID や所有者の欠落は既存の解決規則に従って拒否する。集計の旧行はキーに含まれるポリシー ID から現存する親を解決し、親の scope を採用する。親不在の行や、同一 ID が再作成されて出自を確認できない行は公開せず、隔離して移行する。
- 証の内部フィールドに発行元の処理・主体、操作、型付きスコープ、対象 ID、世代と版を保持する。ルーティング先は manager ID と remote session ID も固定する。生の取得・変更は認可付きリポジトリの内側に置く。ゼロ値、別操作・別対象・別リクエスト、移譲・再作成後の証を拒否する。現行の越境応答は、セッション取得と除外変更が 403、ポリシー集計取得が 404。ポリシーの所有スコープを KV ストアが先に照合する構成では、越境した除外変更も対象の存在を隠して 404 を返す。未認証と権限欠落の応答も現行に合わせる。
- `agentapi_sandbox_domains` の専用ストレージを維持する。DB では集計行と親の世代・所有版を同一トランザクションで照合する。Kubernetes 構成では親 UID・所有版付きの子行を使い、親の条件付き更新で削除・移譲を確定する。変更結果は親の世代・所有版を再検証してから公開し、不一致の子行は再公開せず後処理対象にする。移譲時は同一世代の確定済み集計だけを移譲先で公開する。論理カットオーバー中の失敗は、操作 ID、期待版、確定状態を使って冪等に再開する。親の版に対する先行 CAS で操作 ID・期待版を予約し、競合する変更は待機または競合応答にする。子行の候補版を書いた後、親の CAS で公開対象の子版を切り替える。取得は確定済み子版だけを返す。途中で停止した処理は操作 ID に対応する候補だけを確定または破棄する。
- 観測のバッチは元セッションの世代とポリシー参照の由来を保持する。ランタイムが適用したポリシーの世代・所有版と集計先の現在値を照合し、移譲前や削除前の観測を新所有者または再作成したポリシーへ追記しない。再読込・CAS リトライ時も元の証を使って再照合する。除外置換と収集の競合では、現在の除外値を基準に既存のフィルタリング規則を適用する。
- 所属解除・トークンの期限切れや取り消しは、既存認証が変更を反映した後の次のリクエストから有効。外部の所属キャッシュがある場合はその鮮度に従う。実行中は認証済み主体のスナップショットを使い、確定時に対象の所有権と世代を再検証する。セッション削除・route 差替え・ポリシー移譲による対象側の失効は、そのリクエストの応答・書き込みにも反映する。内部主体の例外は収集、親操作から派生した処理、保存済み操作の復旧に限定する。

## 実装時の検証

| ID | 検証内容 |
| --- | --- |
| G1 | Go で旧ルート・ハンドラーの実効判定を固定し、新経路と全組合せを比較する。本人、別人、チーム所属・無所属、管理者例外、チームサービス、共有・実行資格情報を含め、HTTP ステータスと保存の有無を確認する。 |
| G2 | Go でバージョン 0–4 の復元とバージョン 5 の発行を比較する。read のみ、create のみ、両方、権限なし、旧管理者、名前付き個人とチーム、legacy key の変換を網羅する。新権限の混入とワイルドカードからの権限追加を拒否する。 |
| G3 | Go で操作・対象・スコープ・リクエストの転用とゼロ値を拒否する。同期点を設けて読取中の route 差替え、除外更新対収集、削除対収集、移譲対更新、同一 ID の再作成、途中失敗後のリトライを再現し、DB と Kubernetes の確定境界を確認する。 |
| G4 | Go で内部 RPC の認証失敗、別ランタイム宛ての要求、由来を失った集計バッチ、古いポリシー版からの追記、内部証による利用者用操作を拒否する。ルート登録と内部呼び出し元を表と突き合わせる。 |
| E1 | 専用 Preview で既存の `e2e/scenarios/api/sandbox_count_mode_domain_discovery_test.go` の観測→集計を実行する。本人・所属チームの成功、別人・別チームの拒否、セッション観測だけに適用される管理者の越境例外、除外後の集計を追加シナリオで確認する。 |
| E2 | 専用 Preview の追加 API シナリオで復元済み旧トークンと新規明示権限のトークンを使用し、新版の旧権限だけのトークンには拒否を期待する。所属解除・トークン取り消しを認証側が反映した後に再度 API を呼ぶ。 |
| E3 | 専用 Preview の追加 API シナリオで移譲後の旧所有者と新所有者、削除後の集計、観測元が古い版を使用した場合の再出現防止を確認する。タイミングの決定性が必要な競合は G3 で検証する。 |

既存の `verification/scope_authorization/ScopeAuthorization.tla` は型付き所有スコープ照合（`authzscope`）に対応する。Sandbox Domain の操作・資格情報の版・保存競合を扱うモデルを `verification/sandbox_domain_authorization/` に追加する。モデルの `Restore` はトークン復元、`Issue` は共通判定器、`Read` / `Commit` は認可付き取得・保存、`Transfer` / `Recreate` は親の所有版・世代変更に対応させる。旧版の認可一致、新版での非継承、許可証の転用拒否、所有版変更後の集計混入防止を不変条件とし、世代・操作・版の比較を外した変異が拒否されることも確認する。所属データの取得と伝播、HTTP エラー、ストレージ実装への対応は G1–G4 と E1–E3 で検証する。

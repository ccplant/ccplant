# Team 設定の認可（#1018）

`internal/app/router.go` の TeamConfigController 登録と対応する。全行で
`AuthMiddleware` が確定したリクエスト固有の主体を使う。
`IssueTeamGrant` が権限と対象を確認し、単体取得では `loadGrantedTeam`
が保存済み ID と範囲を `TeamGrant.Allows` で検証してから返す。
変更時には `TeamGrant.Mutation` が所有者集合、チーム ID、principal ID、
revision を固定し、`CommitTeam` で再取得した現行行に対して再検証する。

|入口|旧ルート権限と判定|新権限・発行箇所|取得・確定時の条件|Go テスト|
|---|---|---|---|---|
|GET /teams|session:read + canAccessTeamConfig|team:list / List|管理者・所有者・所属の各行だけを Allows で投影|TestTeamConfigControllerListIncludesTeamBoundToGitHubTeam|
|GET /teams/:team/config|session:read + canAccessTeamConfig|team:read / Get|一覧と同じ範囲の指定 ID|TestTeamGrantBoundary|
|POST /teams|session:create + 作成上限|team:create / Create|個人のみ。生成 ID と本人単独の初期所有者を固定し Create。管理者は件数制限免除|TestTeamConfigControllerCreateAndListAsRegularUser、TestTeamCommitConflicts|
|PATCH /teams/:team|session:create + canManageTeam|team:rename / Rename|管理可能な行の名前だけを Update|TestTeamConfigControllerRenameAndDelete|
|DELETE /teams/:team|session:create + canManageTeam|team:delete / Delete|管理可能な行を条件付き Delete。成功後に同じ principal の所属を削除|TestTeamCommitConflicts|
|PUT /teams/:team/config|session:create + canManageTeam + GitHub 所属|team:bind / Update|管理可能な行の手動連携だけを Update。追加する org/slug は管理者か認証時の GitHub 所属証拠が必要。自動検出分は保持|TestTeamConfigControllerUpdateRequiresExternalTeamMembership|

- 管理は管理者または保存済み所有者に限る。所有者のない旧行では従来どおり所属を使う。
  所有者設定の公開入口は作成時だけで、所有者を入れ替える API はない。
  チーム限定トークンは作成者の個人権限、管理者属性、間接的な GitHub 連携を使わない。
  署名付きセッションでは所有者でも起動時の許可チーム集合を越えられない（TestApplySessionTeamCapabilityRequiresValidSessionToken）。
  チーム ID または principal ID の完全一致が必要で、所有者付き行を管理できない
  （TestTeamOwnerlessServiceScope）。共有・実行トークンへの Team 権限発行はない。
- v0〜13 の保存済みトークンは未知だった Team 権限文字列を捨てて旧ルート条件を変換する。
  旧管理者の判定はローカルユーザー復元後に行う。v14 以降は管理者の名前付きトークンも
  明示権限を要する（TestTeamPermissionVersion）。対話ユーザーは従来のロール設定に従う。
- 所属・トークン失効は次の認証で反映する。処理中は認証時の所属を使用し、キャンセル後は
  発行・再検証とも拒否する。所有者移譲と更新は保存時の resourceVersion で競合にする。
  専用テーブル agentapi_team_configs の初期バージョンをランダム化して再作成を区別する。
- 内部の GitHub discovery は TeamMembershipResolver.ensureDiscoveredTeam、サービスアカウントは
  SimpleAuthService.CreateServiceAccountForTeam、旧データの補完は FindByTeamID / List を使う。
  これらは外部から所有者を指定しない内部経路で、Save も取得時の版を照合する。
  所属一覧と同期は #1021。Team 設定変更用の別ワーカー、Webhook、RPC、移譲ルートはない。

## 検証

`./verify.sh` は TLC で Issue（権限確認後の範囲判定）、Attempt（許可証の転用や失効）、
Commit（再照合と CAS）を探索し、所有者判定と再作成拒否を壊した各モデルの反例も確認する。
bind は新しい GitHub 連携の追加を表す。GitHub 証拠自体は
`../github_team_authorization/verify.sh` で検証する。Preview では
`api.settings.team-permissions` と `api.settings.team-creator-access` を使う。

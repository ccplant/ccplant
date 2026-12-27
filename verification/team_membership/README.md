# Team Membership (#1021)

## 入口と確定点

公開 API の相対パスは /teams/:team。登録は internal/app/router.go。
既存の判定は TestTeamMembershipScopeParity の旧判定器で比較する。
認証ミドルウェアが作る AuthenticatedPrincipal のみを利用する。
各操作は表の操作別権限と対象スコープをともに要求する。

|入口|主体・旧判定|取得と確定|検証|
|---|---|---|---|
|GET /members|所有者・所属者・全体管理者。旧 session:read と canAccessTeamConfig|team_membership:read、MembershipRead → 現行チームと Matches、一覧だけを返す|TeamMembershipScopeParity、TeamCreatorAccess|
|POST /members/sync|所有者・全体管理者。所有者のない旧チームは所属者。旧 session:create と canManageTeam|team_membership:sync、MembershipSync → membershipSync.matches → Replace|TeamMembershipScopeParity、KVStoreTeamMembershipRepositoryRejectsStaleOperation|
|POST /members|新規。所有者・全体管理者・所属管理者|team_membership:grant、MembershipAdd → BindMembershipChange → Change と Apply|MembershipGrantScopeAndRevision、MembershipDirectCASAndSyncIsolation|
|PATCH /members/:principal|新規。所有者・全体管理者|team_membership:role、MembershipRole → Change。member と admin の切替のみ|TeamMembershipAuthorization|
|DELETE /members/:principal|新規。所有者・全体管理者・所属管理者|team_membership:revoke、MembershipRemove → Change。直接付与だけを解除|TeamMembershipAuthorization|
|チーム作成、マッピング更新、チーム削除|旧チーム管理の権限と所有スコープ|TeamGrant → TeamMutation → CommitTeam。作成者を所有者として維持し、削除時だけ同じ TeamMutation で所属を削除|TeamGrantBoundary、TeamCreatorAccess|
|GitHub 認証とリンク完了|検証済みの OAuth コールバック。本人のライブ所属と保存済みバインドの一致|AutoSyncForPrincipalWithToken → 同期専用 membershipSync → リース取得・再照合・Replace|MembershipDirectCASAndSyncIsolation、GitHub チーム形式モデル|
|GitHub、Google、API キーと個人トークンの認証|認証した本人と連携済み ID|ResolveTeamMemberships、ApplicationMemberships、DirectTeamIDs → ResolveForPrincipal と SetResolvedTeamIDs|MembershipExpiryDoesNotRestoreSnapshotOnProviderFailure、MembershipAPIKeyRefreshAndDirectIsolation|
|GitHub のユーザー・チーム対応表|本人に対するプロバイダーの照合結果|GitHubAuthProvider と KubernetesUserTeamMappingRepository の期限判定|KubernetesUserTeamMappingRepository_Get_Expired、GitHubAuthProviderCachedTeamMemberships|

所属を直接変更する Worker、Webhook、内部 RPC、共有リンク、実行トークン、移譲の入口はない。
実行トークンには所属管理権限を付与しない。チームサービス資格情報は自身のチームだけに限定し、
個人の直接所属やチーム管理者の権限を継承しない。チーム所有の処理は作成者の脱退と独立する。
自動同期は外部から選択できる管理 API ではなく、認証成功後のプロセス内処理に限定する。

## 所属の種類と失効

- agentapi_team_memberships にチームの安定した Principal ID ごとのレコードを保存する。
  直接付与と GitHub 同期結果を分け、同期では直接付与を現行レコードから引き継ぐ。
  所有者は agentapi_team_configs の OwnerIDs を正とし、同期と直接付与のどちらでも変更できない。
- 直接付与には内部チーム ID と同じ Principal ID、所有者、対象ユーザーの UUID が必要。
  旧 org/slug、所有者がいない検出チームへの直接付与を拒否する。
  所属管理者は一般メンバーの追加・解除だけが可能。所有者権限や GitHub の所属証明は付与しない。
  複数の根拠がある場合、直接付与を解除しても有効な GitHub 所属は残る。
- 直接付与と所有者は毎回の認証で取得する。既存の agentapi_user_team_mappings と
  GitHub メモリーキャッシュ、永続同期結果は 5 分未満だけを信用する。
  キャッシュの読み出しで TTL を延長しない。時刻欠落・未来・期限到達は失効。
  外部所属の消失は最大 5 分遅れる。更新失敗から以前の所属を復元しない。
  一覧は最終同期の記録であり、それ自体を無期限の認可に使わない。
- 実行中の主体は要求開始時点で固定する。取消、対象チームの置換、ロール、世代、バインドは
  確定時に再照合し、所属レコードはバージョン条件付きで作成・更新する。
  チーム設定と所属は別レコードであるため、設定の再読と所属 CAS は単一トランザクションにはならない。
  認証時にも現在のチーム ID と Principal ID を照合し、削除されたチームの直接付与は使用しない。
- v26 未満のトークンには旧権限に対応する一覧・同期だけを復元する。
  旧形式で未使用だった権限名は捨てる。新しい直接操作は明示権限を要求する。
  TestMembershipPermissionVersion で個人とチームの旧形式、v26 の拒否と許可を検証する。

## 形式検証

verification/team_membership/verify.sh は 5 分の境界と更新の成功・脱退・失敗を検査する。
Bound は MembershipGrant.Matches、MembershipChange.Apply、membershipSync.matches、
更新リース、世代 CAS に対応する。Expiry は Fresh とプロバイダー再取得、Isolation は
直接付与を GitHubInfo.Teams に含めない認証処理に対応する。各条件を外す 11 変異を拒否する。
外部チームの検出規則は verification/github_team_authorization/verify.sh で検査する。
Preview は api.settings.team-membership を用いる。実在チームの所属は変更しない。

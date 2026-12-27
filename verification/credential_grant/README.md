# Credentials の認可境界（#1006）

`backend/internal/app/router.go` には /credentials/:name の GET、PUT、DELETE が登録されている。一覧・存在確認はリポジトリの内部 API に限る。移譲ルートはない。Slack Bot の worker credentials は別リソース。Codex と Antigravity の試行状態やキャンセルの権限は #1027、#1028 で扱う。

| 入口と操作 | 主体と対象 | 移行前 | 発行と確定 | 検証 |
|---|---|---|---|---|
| GET、Exists | 本人・所属チーム・管理者、チームトークンは当該チーム | session:read と canAccess | RequireCredentialPermission → AuthorizeCredentials(read) → FindByName / Exists | TestCredentialAuthorizationHTTP、TestCredentialPermissions、TestCredentialPrincipalDoesNotNormalizeOwner |
| PUT（作成・差替え・結果メタデータ） | 同上 | session:create と canModify | write → Save、FindByName で内容を除外 | TestCredentialPermissions、TestKubernetesCredentialsRepository_SavePreservesOtherFileTypes |
| DELETE | 同上 | session:create と canModify | delete → Delete の ResourceVersion 前提条件 | TestCredentialRecreationRejectsStaleVersion、TestCredentialPermissions |
| List | 同上、行ごと | KV の所有者判定 | list → List、内容を除外 | TestCredentialListFiltersOwnersAndValues |
| Codex / Antigravity 開始・結果 | 本人またはアクセス可能なチーム、結果は専用 worker | session:create、deviceAuthCredentialName、mutateWorker | 開始時 write、トークン照合と Finalizing 予約済み試行の CredentialAttemptContext → Save | TestAuthAttemptCredentialSaveReservesTransitionAcrossReplicas、TestCredentialGrantNeedsEvidence |
| /start、再起動、モデル選択、設定構築、旧 Secret の併合 | HTTP 主体、署名済みトリガー、割当 worker | credentialOwnersForRequest と KV | use → CredentialRuntimeContext → loadCredentialFiles、FindByName。worker は取得した割当の StatusAllocating、対象ユーザー・チームとソースを WithCredentialAllocation で照合 | TestCredentialGrantNeedsEvidence、TestBuildSessionSettings_CredentialsRepoMergesKVAndLegacySecret、TestResolveAutoAgentType |
| session-control / managed-files | セッション制御トークンと稼働セッションの所有者 | ValidateSessionControlToken、ManagedFileSyncOwner | CredentialSessionContext → SaveFiles / SaveFilesIfUnchanged | TestManagedFilesControllerSaveUsesSessionOwner、TestCredentialSyncRejectsOlderSessionSnapshot |
| Manager からの書き戻し | 認証済み Manager、同じ Manager のルートにある本人 | authenticateManager、route.UserID | CredentialManagerContext で登録トークンのハッシュとセッション別名を照合 → 同じ保存境界 | TestCredentialManagerGrant、TestCredentialSyncRejectsOlderSessionSnapshot |

認証時の所属と権限をリクエスト内で固定する。失効や所属解除は認証・所属解決に反映された後の次のリクエストから適用する。キャンセルされたコンテキストは拒否する。既に受理された割当や認証試行の完了は独立した一時的な権限で処理し、開始者のトークンを再利用しない。実行トークンは use に限定し、トリガーの委任先を署名済み claims から得る。共有による資格情報の公開はない。管理者には対象範囲の例外があるが、新しい名前付きトークンには操作権限が必要。

保存トークンの permission_version が 8 未満なら、新権限名をいったん全て除外し、session:read から read と list、session:create から write、delete と use を復元する。旧管理者はロール確認後に復元する。8 以降は明示された権限を使用する。TestAPITokenCredentialPermissionVersion が 0–8 の組み合わせを検証する。Preview の新規発行 API からは旧形式を指定できない。

専用テーブル agentapi_credentials を維持する。旧 credentials-name は元の注釈、次にラベルを完全一致で照合する。どちらもない旧 Secret は名前の変換で情報を失わない正規形だけを認める。所有者を復元できない旧データは移行時に原名の注釈が必要。CLI の migrate-credentials は HTTP 経由で呼べない管理用移行処理。

## 形式モデル

リポジトリ直下で `verification/credential_grant/verify.sh` と `verification/scope_authorization/verify.sh` を実行する。前者は Issue を AuthorizeCredentials、Interleave を別リクエスト・所有者変更・再作成・更新、Commit を CredentialGranted と保存時の版照合に対応させる。revision は初期世代とその後の更新を抽象化する。初期版をランダムに選び、更新時と削除時は取得版を指定する。競合後は別の版に対して自動再試行しない。クライアントは GET または PUT の version を expected_version に指定できる。

TLC は認証、リクエスト、対象、権限、操作の照合を一つずつ外した変異で反例を確認する。権限集合は代表例で、所属解決、外部トークン検証、保存層の原子性、版の乱数の一意性を仮定する。スコープ判定は後者のモデルと Go テストで補う。

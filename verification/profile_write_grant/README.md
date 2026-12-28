# Session Profile の認可境界

登録元は backend/internal/app/router.go。表の相対パスは /session-profiles 配下。
個人は本人、チームは所属メンバーと当該チームのサービスアカウントが対象。
RequireProfileRead と各 AuthorizeProfile 関数は認証時の AuthenticatedPrincipal を使う。
管理者のスコープ例外にもストレージ側の制約が適用される。名前付きトークンには操作権限が必要。
共有リンクや実行専用トークンに Profile API の権限は付与しない。

|入口と操作|従来の判定と対象|発行と最終照合|テスト|
|---|---|---|---|
|GET / 一覧|所属リスト、個人の利用設定|AuthorizeProfileCollection[ProfileList]、応答各行の Allows|TestListAvailableTeamProfilesMarksPersonalOptIn|
|POST /preview 選択|所属と既定値|AuthorizeProfileCollection[ProfilePreview]、候補の Allows|TestProfileReadGrant、TestSessionProfileWriteGrant|
|GET /:id 詳細|canAccess、本人または所属|AuthorizeProfileRead[ProfileDetail]、取得行の Allows|TestProfileReadGrant|
|GET /:id/versions 履歴|canAccess、現在の所有者|AuthorizeProfileRead[ProfileHistory]、AllowsProfileHistory で先頭と全版を照合|TestProfileHistoryGrant|
|POST / 作成|作成者と宛先チーム|AuthorizeProfileCreate、Create の Matches|TestProfileOperationPermissionsAndGrantBinding|
|PUT /:id 更新、DELETE /:id 削除|所有者と版|AuthorizeProfileUpdate / Delete、保存行の Matches|TestProfileWriteGrantRequiredAtRepository|
|POST /:id/rollback|所有者と保持版|AuthorizeProfileRollback、Rollback の版照合|TestSessionProfileVersioning|
|POST /resources/transfer|元と宛先の両スコープ|transferSessionProfile はコピー。AuthorizeProfileCopy と Copy で照合|TestSessionProfileWriteGrant|
|内部 TransferOwnership|移譲元と宛先。直接の公開ルートなし|AuthorizeProfileTransfer と TransferOwnership で照合、履歴破棄|TestSessionProfileOwnershipTransferDropsRestorableHistory|
|DELETE /settings/:name/secrets/:secretId|Settings 削除権限と参照元の Settings 所有者|AuthorizeProfileSecretDetach、DetachSettingsSecret。別スコープの参照も同じ所有者と Secret ID に限定|TestProfileSecretDetach|

作成・更新・復元の Secret 参照は validateProfileSecretReferences で検証する。
起動、再起動、ワーカーや Webhook からの実行時選択はセッション実行の内部処理であり、
過去版の GetVersion も含め Profile を直接返さない。専用の Profile RPC はない。

認証済みリクエストの所属は固定し、所属解除とトークン失効は認証側に反映された次のリクエストから適用する。
キャンセル済みコンテキストと別リクエストの許可証を拒否する。空の旧 scope は user_id で解決する。
権限形式 0 は旧 Profile 権限を継承し、1〜5 は参照解除だけを session:create から追加継承する。
6 以降は明示付与する。TestAPITokenProfilePermissionVersion で保存形式を検証する。

ProfileWriteGrant.tla の Issue は操作・主体の照合、Interleave は並行変更、
Commit は更新・削除の保存または取得行の開示に対応する。単一行の読み取りでは取得行の検査と開示を
一つの論理ステップとして扱い、履歴では最初の取得行と ListVersions の先頭の ID・所有者・版・作成時刻を照合する。
専用テーブル agentapi_session_profiles の更新はリソース版とグラフ全体の CAS に従う。
履歴保持と移譲は隣の session_profile_versioning モデル、追加操作の具体的な束縛は Go テストで確認する。

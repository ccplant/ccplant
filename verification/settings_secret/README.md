# Settings Secret の認可と競合

保存先は Settings 専用の agentapi_settings。所有者は URL のスラッシュを復元した名前と保存済みの name で照合し、旧形式で name が空の場合だけ検索名を使う。個人は本人、チームは所属者、サービスアカウントは所属先のみ。管理者は base と従来のスラッシュ形式のチームも扱える。他人の個人領域への特例はない。名前付きトークンは管理者でも操作権限が必要。認証時に権限と所属を固定し、次のリクエストから失効を反映する。キャンセルされた要求は拒否する。

## 登録と検証境界

|入口・主体|従来の判定|許可証と対象、確定箇所|テスト|
|---|---|---|---|
|router.go の GET settings/:name/secrets、本人・チーム・管理者|session:read と canAccess|AuthorizeSettingsSecret の list、所有者照合後に toSecretSettingResponse で値を除く|TestListSecretsDecodesTeamNameSlash、TestSettingsSecretValuePatch|
|同 POST、PATCH :secretId、PUT と PATCH :secretId/values、同じ主体|session:create と canModify|create、update、update_values。発行時に ID を固定し CommitSettingsSecret で SettingsSecretMutation.Apply を実行|TestSettingsSecretMutation、TestSettingsSecretPermissions|
|同 DELETE :secretId、同じ主体|session:create、canModify、Profile の detach|delete と session_profile:secret_detach。DetachSettingsSecret は同一所有者と ID の参照だけを全プロファイルから除く|TestSettingsSecretDeleteConflictAndRetry、TestProfileSecretDetach|
|Settings 全体の保存・削除|Settings の更新権限|保存は現在の Secret と解除待ち ID を保持。削除は先に個別削除が必要。ResourceVersion で競合検出|SettingsRepository のテスト|
|Session Profile 作成・編集、互換 API 移行、SlackBot 登録|各リソースの操作権限、所有者と参照検証|use を各 ID に要求。移行は create も AppendSettingsSecrets で照合|TestProfileEditDropsPreviouslyDeletedSecret、TestAppendSettingsSecretsKeepsExistingValuesOnRetry|
|HTTP セッション起動と継承|プロファイル選択時の所属・本人確認|AuthorizeProfileSettingsSecrets で親を含む所有者別の use。起動後は保存した参照が有効範囲|TestSettingsSecretGrant、api.session.profile-team-parent-secret|
|internal/session-control/:sessionId/settings-secrets と /:secretId|稼働状態、control token または runtime token と世代|issueRuntime の secretGrant と runtimeCurrent がリクエスト・セッション・一覧と値・保存済み所有者と ID を照合。旧 ID 配列は起動時の Settings 所有者に限定|TestSessionSettingsSecretRequiresPersistedCapability|
|ワーカー、Webhook、スケジュール、投影、互換 API、Slack 投稿と socket|内部起動経路、保存されたプロファイル・Bot・投稿許可証|実行主体は登録済み参照の範囲で利用。Slack 投稿は実行時も所属と現行ポリシーを確認。共有 URL に Secret 取得権限は付与しない|session_secret_controller_test、slack_posting_controller_test、model_connections_test|

権限バージョン 9 未満は当時無効の settings_secret 権限名をすべて除き、session:read から list、session:create から残りを復元する。旧管理者は従来の管理者判定を認証時に反映する。参照解除の移行境界は #1001 の版 6。TestAPITokenSettingsSecretPermissionVersion で個人とチームの各版を検査する。公開 API は旧版を発行できないため、Preview では新規トークンの旧権限拒否・明示権限・失効を検査する。

## 形式検証

verify.sh で TLC を実行する。Observe は操作・要求・所有者・ID・有効性を持つ許可証の取得、Read は一覧と値利用の分離、Race は他要求による更新、Delete は版と作成日時を再確認する保存 CAS、Detach は参照解除、Complete は解除待ち ID の除去に対応する。失敗・中断は状態を維持する。更新が先に確定した場合は参照を維持し、削除後の失敗は同じ DELETE の再試行で再開できる。値は最初の CAS で消える。別テーブル間の原子性や再試行の実行自体は仮定しない。有限モデルは単一対象の安全性を検査し、リクエスト・所有者・再作成・操作の照合は Go テストで補う。

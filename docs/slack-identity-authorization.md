# Slack 連携の認可 (#1014)

対象は本人の個人設定のみ。管理者、チーム所属による他人への委任はない。
チーム専用主体と base は拒否する。各リクエストで認証し直し、失効したトークンでは再取得できない。

|入口|取得|確定|SlackIdentity.tla の issued|
|---|---|---|---|
|設定と専用 GET|AuthorizeSlackIdentity[SlackRead]|Matches で照合し許可した項目のみ返す|read|
|設定と専用 PUT、challenge|AuthorizeSlackIdentity[SlackLink]|BindSlackLink → SaveSlackIdentity|link|
|連携 DELETE、設定削除時の解除|AuthorizeSlackIdentity[SlackUnlink]|BindSlackUnlink → SaveSlackIdentity|unlink|
|管理アプリの DM|worker またはローカルイベントから Complete、期限・試行数・コード照合後に VerifiedClaim|ClaimVerifiedSlackIdentity で一意予約し challenge を条件付き消費|verify|

v13 から slack_identity:read、link、unlink を個別に指定する。旧形式の復元時だけ
session:read から read、session:create から link と unlink を継承する。旧管理者は全操作を継承する。

agentapi_slack_identities は管理アプリ・ワークスペース・メンバーの専用対応表。
利用時には本人設定の dm_verified と対応表の両方を照合する。手動登録は custom 接続限定。
解除で対応表を削除し、古い設定の通常保存から連携が復活しないよう現在の連携情報を保持する。

verification/slack_identity/verify.sh は許可取得後の Target と利用時の used、
競合 Race と保存時の revision を比較する。Bound は別要求・別対象・別操作と更新競合を拒否し、
Consumed と Unlinked は消費・解除後の状態を検査する。照合を外したモデルでも反例を確認する。
一意予約は TestVerifiedSlackIdentityHasOneGlobalOwner、要求の取消は TestSlackGrantBoundToRequestAndTarget、
トークン失効と越境・競合は Preview の TestSlackIdentityPermissions で検査する。

処理中は認証時点の主体を使用し、要求の取消、設定の更新、challenge の失効は確定時に再確認する。
トークンの失効は次の認証から反映する。旧設定は保存名、ラベル、FindByName の取得キーの順で
所有者を解決し、取得キーと異なる所有者は拒否する。内部の DM 検証は本人が発行した challenge に限定し、
内部ワーカーに任意の所有者を指定させない。

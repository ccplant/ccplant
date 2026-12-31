# SCIA の Google 連携状態の照会（#1194）

**個別照会は互換用に維持する。** 新規の画面実装では `GET /integrations` を使う。
#1187 の調査（v0.3.717）では30日間に旧パスの利用が観測されず、リポジトリ内でも
`getGoogleOAuthStatus` の呼び出し元はなかった。個人設定画面は既に一覧を利用している。
外部クライアントの利用終了は未確認で、設定診断にも差があるため、廃止日・猶予期間は未設定。

## 移行時の対応

どちらの GET も本人の `session:read` が必要。旧 `GET /integrations/google-oauth/status` の項目を次のように扱う。

| 個別照会 | 一覧での取得方法と違い |
| --- | --- |
| enabled, health_ok, health_status | トップレベル。一覧取得に失敗すると health_status はそのエラーに置き換わる。 |
| client_configured | 代替なし。SCIA が有効で、既定値を含む credential が空でないことを表す。Google の認証成功は保証しない。 |
| proxy_configured | 代替なし。SCIA が有効で ProxyURL が空でないことを表す。health_ok から推測できない。 |
| credential, user_namespace | Google 項目の credential_id, namespace に相当する。旧形式は設定値または本人の名前空間から決定し、一覧は提供元の指定を優先する。 |
| connected | 同じ名前空間・credential の Google 項目で参照する。別の Google 接続の状態を流用しない。 |
| oauth_start_url, authorization_url_endpoint | 項目の start_url, authorization_url_endpoint に相当する。旧形式の生成 URL との一致は保証されない。 |

一覧の integrations は無効時や取得失敗時に null になり得る。画面では released の項目だけを表示し、
provider が google の対象を識別する。該当項目がない場合は未接続と断定しない。
認可 URL は選択した項目の id で `POST /integrations/:id/authorization-url`（session:read）、
解除は `POST /integrations/:id/revoke`（session:create）を使う。
[Google ログイン・ID 連携](google-auth-connection-design.md) は独立した経路で変更しない。

設定診断や一覧に出ない既定の接続情報が必要な利用者は個別照会を継続する。
廃止の再検討は、外部・旧版利用者の確認と旧パスの再計測を行い、固有情報の代替提供または不要の確認ができた後とする。
廃止する場合は移行方法と合意した猶予期間を告知し、期間中は互換性を維持する。
期間終了時に残存利用を再確認し、別変更で旧 GET が他のハンドラに転送されず 404 になることを検証する。

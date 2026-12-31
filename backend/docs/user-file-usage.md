# 個人の /files 利用確認（#1213）

対象は application KV の個人ファイルだけ。/storages/:id/files、認証ファイル、
プロファイルのファイルは集計外。管理 API のアクセス数や監査記録は使わない。

## 保存時点

既存の読み取り権限がある環境内で、対象 namespace の正本を一度だけ集計する。
暗号化 KV は既存の復号済み読み取り境界内で実施する。SQL の
agentapi_user_files は所有者単位で、最後の削除後も空行が残る。
実行 Pod の Secret やレプリカを加算しない。

リポジトリルートで、既存の信頼済み処理から Kubernetes 互換の完全な
SecretList JSON 一つを標準入力へ直接渡す。ユーザーファイルのラベルと
接頭辞を持つ有効なレコードだけを対象にする。入力をファイル化、転送、
画面表示しない。シェルトレースは切り、パイプ元の成功も確認する。
利用可能なら入力側で metadata.name の接頭辞以降を固定文字に置換し、
data は数字の添字の .id と .path だけ残して非空値を固定文字に置換できる。
他の属性は metadata.labels、metadata.deletionTimestamp、一覧の
metadata.continue 以外は不要。生の SQL 行、暗号文、部分一覧は渡さない。

```sh
sh scripts/user-file-usage.sh stored
```

user_files_stored は secretDataToUserFiles と同じく同一添字の ID とパスが
両方非空の項目数。Secret 参照も含むが参照先の解決や権限は検査しない。

## 起動時

更新済みの設定生成元（リモート割当では BuildRemoteProvisionSettings を
呼ぶ側）で期間を固定し、重複のない標準ログのメッセージ本文を一行ずつ
同じ環境内で標準入力に渡す。個別ログを持ち出さない。

```sh
sh scripts/user-file-usage.sh launch
```

reads は認可後の ForSession 成功回数（空を含む）、positive はそのうち
1 件以上を設定に追加した回数、user_files_embedded は追加ファイル延べ件数、
failures は読込失敗回数。未認可は対象外。再試行を含み、起動成功数や
ディスク書込完了数ではない。失敗、欠測、旧版混在、観測なしの場合は
未使用と判定しない。安全に入力を用意できない場合は未測定とする。

記録は次の集計単位に限定し、少数の個別イベントを公開しない。

|対象|保存時点 UTC|保存件数|観測期間 UTC|読込成功|適用あり|適用延べ件数|読込失敗|
|---|---|---|---|---|---|---|---|
|個人 /files|未測定|—|未測定|—|—|—|—|

ローカルでは sh scripts/test-user-file-usage.sh で合成データを検証する。
専用 Preview では api.settings.user-file-permissions と api.session.user-file-use
を直列に実行する。空の専用利用者で後者の許可時のみ 1 件の追加を確認し、
実ファイルの照合結果と合わせて記録する。テスト分は実利用集計から除く。

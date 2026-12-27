# 廃止済み Task の認可境界（#1035）

[PR #64](https://github.com/ccplant/ccplant/pull/64) は Task と Task Group の API、MCP、CLI、リポジトリ、画面を削除した。#1035 着手時点の 11a7e86 にも再登録はない。残っているのは agentapi_tasks 専用テーブルと、ConfigMap を扱う汎用永続化経路。旧データの有無・所有者・内容を開示せずに保持する。

## 入口と確定箇所

各行で本人・他人・所属チーム・他チーム・管理者・サービス・所有者不明を区別しても、アプリから Task を扱える組合せはゼロ。個人やチームの識別子が合致しても、操作が廃止済みなので許可証を発行しない。匿名・管理者・内部処理への例外も設けない。v35 やトークン継承を追加すると、廃止後に存在しなかった権限を作ることになる。

|入口と操作|従来の判定・所有範囲|現在の検査と保存・開示境界|確認|
|---|---|---|---|
|/tasks と /task-groups の POST、GET、個別 GET / PUT / DELETE|#64 より前の session:read、session:create は既に撤去済み。本人・チーム・管理者とも登録なし|Router.RegisterRoutes で未登録を維持。registerSessionProxyRoutes が旧パスの runtime 転送を拒否|app.TestRetiredTaskRoutes、api.auth.retired-task|
|MCP、CLI、共有・移譲、Webhook、内部 RPC、Task 実行・再実行|MCPServer.RegisterTools、rootCmd、resource_transfer、Worker 登録を確認。Task のハンドラーや実行 ID は存在しない|MCP と CLI に Task を登録せず、retry パスも session proxy に流さない。共有・移譲コンテキストでも下記 KV 制限を適用|TestRetiredTaskTools、TestRetiredTaskCommands、TestRetiredTaskApplication|
|アプリ API と Session Manager の ConfigMap 取得・一覧|旧名 agentapi-task-（group を含む）、旧ラベル agentapi.proxy/type の task / task-group。ラベルの欠落や所有者未解決の場合も保護|ApplicationPersistence、buildKVBackendContext の ForApplication が Get で拒否、List で除外。生の Scanner を公開しない。暗号化では復号前に経路メタデータ、復号後にも文書を確認|TestRetiredTaskNativeConfigMap、TestRetiredTaskEncryptedApplication|
|作成・上書き・パッチ・削除・複数件更新|汎用 KV の操作が利用可能だった。所有者指定やラベル除去による再分類を禁止|checkMutation が入力と既存行を照合し、同じ版でのみ更新。Patch は Get と Update、ApplyAtomically は全件を事前確認。KV アダプター外へ直接流れる Apply / Watch / DeleteCollection は拒否|TestRetiredTaskApplication、TestRetiredTaskNativeConfigMap|
|KV 複製と遅延再試行|複製 Worker はキーのみを受け取り、アプリ用の両ストアを参照。Task の実行処理はない|enqueue で除外。reconcile は送信元と送信先を再確認。アクセス拒否を欠損として扱わず、復元された行を消さない。finish で恒久拒否を再試行しない|TestRetiredTaskWorker|
|オフライン DB 移行、鍵更新、スキーマ初期化|管理用 DB・クラスタ接続を持つ運用者のみ。ユーザーの HTTP や Worker から実行不可|従来の生ストアと専用テーブルを維持。DDL で廃止行を削除せず、管理者トークンにも raw 接続を渡さない|TestRetiredTaskTableSurvivesReopen、TestRetiredTaskEncryptedApplication|

ACP の _session/async_task/stop と進捗イベントは [#855](https://github.com/ccplant/ccplant/issues/855) のセッション内ツール状態。Bridge.recordAsyncTask のメモリ状態であり、このテーブル・旧 Task ID を使用しない。Session 認可は #1003。Google Tasks は外部サービス。いずれも変更しない。

## モデル

./verify.sh で TLC を実行する。Init は操作・主体・識別方法、Queue は要求または複製キーの受領、Check は同一キーの復元や変更後の既存行の確認、Finish は開示・更新・転送の成否を表す。Safe は旧 Task または廃止パスへの確定を禁止する。通常モデルと prefix、label、embedded、current、replay、proxy、admin の検査を欠く変異を比較する。通常レコードの更新と競合は実ストアの Go テストでも確認する。

Preview では認証済みユーザー・個人トークン・チームトークンで /user/info の成功を確認してから、旧 API と再実行の 404、資格失効後の拒否を確認する。旧版の許可継承、所属変更後も継続する自動化、Prompt・Secret 参照更新、Task の成功実行と再割当は、廃止後に該当経路がない。

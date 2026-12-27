# Memory の認可 (#1037)

#368 で旧 API、MCP、CLI、自動保存が削除され、v22 以前の API トークンに有効な Memory 操作はない。復元と移行では未知だった memory 権限を破棄する。v23 から操作を明示する。対話ユーザーには既定の操作を付与する。実行トークンと共有リンクには付与しない。セッション、スケジュール、外部同期、Webhook、移譲、MCP からの Memory 操作は登録しない。バックアップ・移行は既存の専用テーブルを扱う管理処理のままとする。

## 入口と確定

internal/app/router.go から MemoryController に渡す。認証ミドルウェアが固定したリクエスト単位の AuthenticatedPrincipal と、auth.AuthorizeMemory が発行した MemoryGrant を照合する。個人は本人だけ、チームは現在の所属メンバーだけに許可し、管理者に越境を許さない。チーム専用主体は個人スコープを使用できない。所属と失効は次の認証時から反映する。キャンセル済みリクエストは拒否する。

|HTTP と権限|対象と照合|確定とテスト|
|---|---|---|
|POST /memories、memory:save|本文の scope と team_id、サーバー発行 UUID、作成者は本人|Save → AllowsRow → Create。TestMemoryEncryptedScopeAndVersion|
|GET /memories、memory:search|scope、team_id とタイトル・本文の部分一致 q を固定。結果は ID、タイトル、版のみ|Search → Matches → ラベル検索 → 各行の AllowsRow。TestMemoryGrantBinding|
|GET /memories/:memoryId、memory:read|上記のスコープと ID|Read → load → AllowsRow。TestMemoryEncryptedScopeAndVersion|
|PUT /memories/:memoryId、memory:update|同じ対象と If-Match。title、content、tags のみ変更可|Update → load → AllowsRow → 条件付き Update。TestMemoryGrant|
|DELETE /memories/:memoryId、memory:delete|同じ対象と If-Match|Delete → load → AllowsRow → 条件付き Delete。TestMemoryEncryptedScopeAndVersion|

GET、PUT、DELETE はクエリで scope=user（既定）または scope=team と team_id を指定する。作成・参照の ETag をそのまま If-Match に渡す。指定なしは 428、作成日時と保存版が一致しなければ 409。確認後の変更は KV の版比較で拒否する。ID は再利用しない。更新後は再取得する。

agentapi_memories は既存の ConfigMap 形式を使用する。旧行は memory.json 内の生 ID と注釈が一致するか、一方で補完できる場合にだけ解決する。ラベルのハッシュは検索と整合性検証に使う。曖昧な所有者やラベル不一致は拒否する。スコープ変更不可。

## 検証

`bash verification/memory_grant/verify.sh --mutations` で TLC を実行する。Init は権限確認後の一操作、Use は取得または変更の確定、ConcurrentWrite は別の変更による版の進行を表す。Bound はリクエスト、対象、スコープ、所属、操作の一致と更新・削除の版一致を要求する。ガードを一つずつ外して6つの反例を検出する。認証と実際の永続化は Go 側で検証する。TestMemoryPermissionVersion は v0〜23 を確認する。Preview は api.settings.memory-grant でランダムなテストデータと作成したチーム、トークンのみを使用する。

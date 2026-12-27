# 共有リンクの認可境界 (#1019)

`bash verification/share_grant/verify.sh --mutations` で TLC を実行する。
`Init` は認証とポリシー判定に成功した一つの操作を選ぶ。発行時の判定そのものは下表の Go テストで検証する。
`Change` は観測済みリンクの置換、取消、期限到達を表す。`Dispatch` の request は認証スナップショットの同一性、target はセッションとパス、scope は所有者・チームと共有先の一致を表す。
`Bound` は確定時点の観測値を検査する。作成では original は未登録状態、更新・取消では取得済み世代を指す。期限は実行アクセスと新しいリンクに適用し、期限切れ行の管理は許す。
各ガードを一つずつ取り除くと反例になる。TLC は永続化層やネットワークをモデル化しない。

|登録入口・従来の判定|主体と対象|発行と取得・確定|検証|
|---|---|---|---|
|POST /sessions/:sessionId/share、旧 session:update + UserOwnsSession|本人または管理者、共有先指定時は所属必須。teamOnly は同一所属チームのセッションと共有先に限定|AuthorizeShareSettings → FindForChange → AuthorizeShareWrite → Save。未登録は create、置換は update。workload identity は拒否|TestShareGrantBinding、TestShareLookupOperationAndTeamOnly、TestSharedSessionUsesEncryptedDirectRuntimeRoute|
|GET 同上、旧 UserOwnsSession|同じ管理範囲|read → FindBySessionID。view で設定取得不可|TestSharedSessionUsesEncryptedDirectRuntimeRoute|
|DELETE 同上、旧 session:update + UserOwnsSession|同じ管理範囲|revoke → FindForChange → AuthorizeShareRevoke → Delete|同上|
|GET /sessions/:sessionId/access、/:sessionId/{messages,status,session}、旧 session:read|通常アクセスは既存の CanAccessResource。共有経由は認証済み受取人、共有先指定時は所属必須|AuthorizeShareView → Runtime → GetSharedRoute → recheck。view は指定セッションの閲覧のみ|TestSessionShareRuntimePermissions、TestSharedRuntimeHonorsSessionRestartHold|
|POST /:sessionId/{message,rpc}、旧 read + update|同じ受取人、read_write のみ|view + prompt、allowsRuntime で本文を制限し転送前に再取得|TestSessionShareRuntimePermissions|
|/s/:shareToken/*、旧 bearer|旧形式の所持者のみ。GET/HEAD、OPTIONS は CORS|AuthorizeLegacyShare → FindByToken。双方向の対応と期限を転送直前にも確認|TestLegacyShareRequest|
|セッション削除、MCP、期限掃除|内部専用。呼び出し元で削除を認可済み|DeleteSessionAndShare の削除成功後のみ DeletedSession で CleanupSession。CleanupExpired は期限超過行のみ|TestLegacyShareCleanup|

ルーターの OPTIONS はデータを返さない。Webhook、ワーカー、内部 RPC に独立した共有設定操作はない。実行主体も HTTP では認証時に付与された権限と所有範囲に従う。共有の委譲専用入口はない。

専用テーブル agentapi_share_secrets を使用し、旧 agentapi_shares は Secret がない場合だけ読む。旧行は現在のセッションまたは経路から所有者を解決し、新規保存時に所有者とスコープを固定する。セッションの公開 ID は再利用しない前提。世代は非公開のリンクトークンで識別し、保存時に直前の世代と Secret の resourceVersion を比較する。競合時は再取得が必要。所属・API トークンの変更は次の認証から反映する。転送直前のリンク再検証後に開始したストリームは途中で切断しない。

v15 未満は未知だった session_share:* を除去し、管理用 read と上表の従来条件に対応する権限だけを復元する。旧管理者トークンは認証時に管理者として確認できた場合のみ従来の全共有操作を継承する。v15 以降は明示権限のみ。TestAPITokenSharePermissionVersion が組合せを検査する。専用 Preview の api.session.share-grant では本人の管理、共有先チームの閲覧・送信制限、管理越境、汎用権限のみの拒否、トークンとリンクの取消を確認する。

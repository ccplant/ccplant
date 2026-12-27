# ユーザーファイルの認可と確定

`bash verification/user_file/verify.sh` で UserFile.tla を TLC で探索する。
旧 /files は session:read（一覧・取得）と session:create（変更）を共用した。
v12 未満のトークンは当時未知の user_file:* を除去し旧権限からのみ導出する。
新規名前付きトークンは各権限を明示する。通常ログインの既定値は従来の利用範囲に合わせる。

|入口|従来の主体・範囲|Acquire の条件と許可証|Finish の入口|検証|
|---|---|---|---|---|
|GET /files|本人|user_file:list、UserFileList|List、メタデータのみ|TestUserFileAuthorizationHTTP、TestUserFilePermissions|
|GET /files/:fileId|本人|user_file:read、UserFileRead と ID|FindByID、メタデータのみ|同上|
|POST /files|本人|user_file:create、UserFileCreate と発番 ID|Create、重複拒否|同上|
|PUT /files/:fileId|本人|user_file:update、UserFileUpdate と ID|Update、差分適用後に検証|同上|
|DELETE /files/:fileId|本人|user_file:delete、UserFileDelete と ID|Delete、最終削除も空集合を保存|TestUserFileRepositoryGrantAndCAS、TestUserFilePermissions|
|起動・割当|従来は起動時の利用者 ID|user_file:use、本人のセッションまたは確保済み割当、UserFileUseGrant|ForSession、設定生成のみ|TestUserFileSessionGrant、TestUserFileSessionUse|
|GET / PUT / DELETE /credentials/:name|本人・所属チームまたは当該チーム専用主体|credentials:read / write / delete と対象に対応する CredentialGrant|GetCredentials / UploadCredentials / DeleteCredentials、既存の版検査|TestCredentialPermissions|
|PUT /internal/session-control/:sessionId/managed-files|セッション内部トークン|セッションと同期所有者を検証し ManagedFileGrant|管理側へ転送または SaveFiles 系|ManagedFile、Credential 系 Go テスト|
|PUT /internal/session-managers/:id/sessions/:sessionId/managed-files|Manager 内部トークン|担当経路・所有者検証後に ManagedFileGrant を再発行|SaveFiles / SaveFilesIfUnchanged|同上|

個人用操作は管理者も本人限定で、チーム専用主体やチームへの反映を拒否する。
チーム所属の再確認で個人領域を許可する経路はない。agentapi_user_files は
ラベルと所有者を検査し旧データは正規名に限定する。管理ファイルは従来の
agentapi_credentials に保持し、一般の credentials:write だけで同期は許可しない。

Acquire は認証時点の主体と許可を抽象化する。失効は次の認証から有効で、
受理済み起動は OmitUserFiles を引き継ぐ。Interleave の changed は主体・対象・
同期内容や期待値の差し替え、version は観測後の書換え（削除・再作成を含む）。
Finish では Matches または ManagedFilesGranted を検査する。個人領域は所有者単位の
resourceVersion CAS と任意の If-Match、同期は対象パスの期待値付き書込みをモデル化した。
期待値なしの同期、再試行、トークン検証自体や DB の実装は TLC の対象外。

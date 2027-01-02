# ccplant E2E

`api.session.profile-secret-keys` は `E2E_PROXY_SERVER_BINARY` と PATH 上の `redis-server` を使用し、一時 DB にシークレットとプロファイルを作成してキー指定の保存・検証を確認します。終了時に一時 DB ごと破棄します。

`frontend.settings.profile-secret-keys` はブラウザー内で API を模擬し、100 個のキーの折りたたみ、検索、個別選択と保存後の復元を確認します。外部リソースは作成しません。

`api.settings.secret-compose` は `E2E_PROXY_SERVER_BINARY` のローカル API と PATH 上の `redis-server` を使い、Secret の統合、分割、コピー、版競合時の一括拒否を確認します。終了時に一時 DB ごと破棄します。

`api.session.profile-environment-secret-removal` は `E2E_PROXY_SERVER_BINARY` の実 API、PATH 上の `redis-server` と一時 DB で、古い Secret 割り当てを含む更新後も Pi の環境変数が復活しないことを検証します。テスト終了時に DB ごと破棄します。

`api.session.profile-environment-removal` は一時的な個人プロファイルで環境変数を順に削除し、保存ごとに再取得してキーを確認します。終了時にプロファイルを削除します。

`api.integration.manual-schedule-profile-roles` は専用 Preview の `E2E_PARAM_POOL` と `E2E_PARAM_LIVE_SESSION=true` を使い、手動起動時のロール委譲拒否と所有者の起動成功を検証します。テスト用のトークン、セッション、スケジュール、プロファイルを終了時に削除します。

`frontend.session.workspace-save-errors` はブラウザー内で Workspace 保存の 422 と 503 を模擬し、ダイアログ内の理由表示と入力保持を確認します。実セッションは使用しません。

`frontend.session.force-delete` はブラウザー内で削除失敗と実行中のセッションを模擬し、チャット一覧の強制削除の表示条件、キャンセル、確認後の削除リクエストと再取得を検証します。実際のセッションにはアクセスしません。

`api.integration.webhook-team-profile-secrets` は `E2E_PROXY_SERVER_BINARY` のローカル API と一時 DB にチーム、シークレット、プロファイル、Webhook を作り、署名付き PR 配信から割り当てまでを検証します。実ランナーは起動せず、終了時に一時 DB を破棄します。

`api.auth.unified-token-api` は `E2E_PROXY_SERVER_BINARY` に指定した実 API の絶対パスと PATH 上の `redis-server` を使います。ローカルの GitHub fixture、一時 SQLite と Redis で旧キー経路の廃止、個人・チームのトークン権限、失効、期限切れを検証します。作成したチームとトークンはテスト終了時に削除します。

`api.integration.webhook-github-broker-selector` は E2E_PROXY_SERVER_BINARY で指定したローカルサーバーと一時 DB で親プロファイルのテスト用シークレットを継承した署名付き PR 配信、GitHub テスト接続の lease 発行、セッション割り当てを検証します。実際の runner は起動しません。

`api.auth.session-manager-control-frames` は Redis の Manager 制御キューを有効にした Preview API と、本人の Manager を登録・再発行・削除できる Bearer を使います。一時 Manager を登録して単数形・複数形の frames で空配列、未所有の要求、別 ID、資格失効の拒否を確認し、終了時に削除します。実セッションや配備済み Manager は使いません。

`api.smoke.manager-runtime-profile-openapi` は `E2E_TARGET_API_URL` の `/public/openapi.json` で旧プロファイル取得パスがなく、Manager 詳細取得が残っていることを確認します。認証やリソース作成は不要です。

`api.auth.session-manager-permissions` は一時チーム、短期トークン、未配備の専用 Manager だけを作成し、登録、越境、接続先、Runner 分離と両コマンド取得経路での空応答と失効後の拒否を確認します。既存 Manager の設定は変更しません。

`api.auth.session-manager-admin-logs-scope` は管理者認証で未配備の個人・system Manager を一時登録し、管理者ログが個人には 404、未接続の system には 503 を返すことを確認します。system の登録を完了し、接続トークンによる内部コマンド待機の空応答も確認します。登録は終了時に削除します。

`api.auth.local-user-permissions` と `api.auth.user-state-machine` は管理者認証が必要です。専用 Preview で一時ユーザーと短期トークンを作り、本人・他者・管理者の境界、プロフィール更新、停止・再開、競合と失効を検証します。変更・削除対象はテストが作成した UUID に限定し、削除済み UUID は再認証防止のため残ります。

`api.integration.notification-permissions` は一時利用者間の配信・設定・履歴・購読の隔離、再登録と失効を検証します。

`api.integration.notification-send` は管理者資格で一時ユーザーとトークンを作成し、送信 API の 403・失効後の 401・購読なしの成功・無効な Web Push 鍵による 500 と履歴 1 件を確認します。実端末は使わず、購読と一時リソースを削除します。

`api.settings.user-file-permissions` は一時ファイル、チーム、トークンを作成し、個人 CRUD、チームからの越境拒否、値の非開示、版競合、失効を検証します。

`api.session.user-file-use` は `E2E_PARAM_LIVE_SESSION=true` と専用 Preview の `E2E_PARAM_POOL` が必要です。個人プロファイルと codex-acp セッションを2組起動し、利用権限がある場合のみファイル内容が一致することを一時 Secret の消費で確認します。両シナリオとも作成したリソースを終了時に削除します。

`api.session.secret-permissions` は専用 Preview の `E2E_PARAM_POOL` と `E2E_PARAM_LIVE_SESSION=true` を使い、個人セッションで登録、一覧、再認可の分離と、チームトークン・旧権限だけの新規トークン・失効後の拒否を確認します。一時チーム、トークン、プロファイル、セッションは終了時に削除します。一時 Secret はランダム生成し有効期間は 300 秒です。

`api.auth.github-user-admin` は `E2E_PROXY_SERVER_BINARY` に指定した実 API を一時 SQLite、Redis、ローカルの GitHub API fixture で起動します。PATH に `redis-server` が必要です。preview の検証では対象 PR の preview image に含まれる `ccplant-server` の絶対パスを指定します。指定された数値 ID のユーザーはチーム所属なしで管理者専用 API を利用でき、通常のチームメンバーと設定外のユーザーには管理者権限が付かないことを確認します。GitHub への接続や実アカウントの認証は不要です。

`api.session.runner-go-bin` は専用 preview の起動済み runner Pod で、`GOPATH` と `GOBIN` の既定値、および `GOBIN` が `PATH` に含まれることを確認します。`E2E_PARAM_MANAGER_NAMESPACE` と `E2E_PARAM_RUNNER_POD` を指定します。`E2E_KUBECTL` には pods/exec が可能なコマンドを指定できます。Pod 内の設定やファイルは変更しません。

`api.session.share-expiry` は対象 Preview の API image から取り出した `ccplant-server` の絶対パスを `E2E_PROXY_SERVER_BINARY` に指定し、PATH 上の `redis-server` と一時 SQLite で起動します。3 種類の共有を一時 DB に入れ、約 15 分後に期限切れの共有とその索引だけが消えることを確認します。外部認証は不要で、終了時にプロセスと一時 DB を破棄します。

`api.session.share-grant` は `E2E_PARAM_LIVE_SESSION=true` と専用の `E2E_PARAM_POOL` を指定して実セッションを作成し、共有先チームの閲覧、読み取り専用時の送信拒否、設定更新と取消、API トークン失効を確認します。セッション、共有、チーム、一時トークンは終了時に削除します。

実backendを検証するGo APIシナリオと、実frontendを検証するPlaywrightシナリオを、共通のAPI・worker・操作画面で実行します。
`api.integration.slackbot-scope-authorization` は一時チームとチームトークンを作り、チーム SlackBot に対する所属内の操作と別チームからの拒否を確認します。Slack へ接続せず、作成したリソースは終了時に削除します。 また、停止中の個人 Bot を一時チームへ移譲し、API トークン失効と Slack ID・接続情報の独立した認可を確認する。
`api.integration.storage-grant` は一時チーム、API トークン、個人・チームの object_snapshot を作成し、操作別権限、越境拒否、添付拒否、失効、削除済みファイルの再保存拒否を検証します。終了時に作成物を削除します。

`api.session.profile-write-grant` は汎用権限のみでの一覧・詳細・履歴・プレビュー拒否、失効済みトークンの拒否も検証します。本人の一時トークンに `session:create` と `session_profile:read` だけを付与し、個人 Profile の取得は成功して更新と削除は拒否されることを確認します。別スコープのチームトークンによる変更の拒否と、Profile の明示的な権限によるコピー先チームでの操作も確認します。作成したリソースは終了時に削除します。

`api.settings.permissions` は Manager 一覧に `settings:list` と `session_manager:available` の両方が必要なことを確認する。本人・基底設定を参照し、一時チームの設定のみを保存・削除して、専用権限、越境拒否、失効、古い ETag の拒否を検証する。

`api.settings.secret-permissions` は個人・チームの一時トークン、プロファイルと Secret を作成し、操作別権限、越境拒否、更新競合、トークン失効、削除と参照解除の両権限を確認します。終了時に作成した Secret、プロファイル、トークン、チームを削除します。

`api.settings.profile-secret-detach` は一時トークンの settings_secret:delete のみでは削除が拒否され、session_profile:secret_detach を加えると個人 Settings Secret の削除で、Session Profile の通常の Secret、互換 API、Slack 投稿の参照が解除され、別の Secret を保持したまま編集できることを確認します。検証用の Secret とプロファイルは終了時に削除し、外部サービスには接続しません。

`api.integration.canceled-schedule-trigger` は起動を遅延させた実セッションで、有効な予約中の日時変更が 409 になり、手動実行を切断しても単発スケジュールの終了と履歴保存が完了することを確認します。`E2E_PARAM_LIVE_SESSION=true` と preview 専用の `E2E_PARAM_POOL` が必要です。作成したプロファイル、スケジュール、セッションは終了時に削除します。
 `api.session.profile-slack-posting-credentials` はプロファイルに既定 Bot とトークン Secret を順に保存し、無効な参照と複数指定の拒否を確認します。検証用プロファイルと Secret は終了時に削除し、Slack へは接続しません。
`frontend.integration.profile-slack-posting-credentials` は既定 Bot の選択、Secret の作成、自動選択と再表示をブラウザーで確認します。API の応答はブラウザー内で差し替えます。

 `api.session.slack-posting-broker-dry-run` は実 Session Pod の Pi スキル配置を確認し、provisioner ソケットにリッチ投稿の dry-run を送り、返却された ID で配送記録を再取得します。未許可チャンネルとプロファイル変更後の投稿拒否も検証します。`E2E_PARAM_LIVE_SESSION=true`、`E2E_PARAM_POOL`、`E2E_PARAM_MANAGER_NAMESPACE`、Pod を読み取り exec できる `E2E_KUBECTL` が必要です。他のセッションや待機 Pod がない専用 Namespace と Pool を指定します。Slack へは接続せず、作成した bot、プロファイル、セッションを削除します。配送記録は DB に残ります。
`api.integration.preview-parallel-build` は GitHub Actions の job 依存関係と、両イメージの出力が配備に渡ることをローカルの workflow 定義で検証します。接続先や認証は不要です。
`api.smoke.slackbot-openapi` は `E2E_TARGET_API_URL` の `/public/openapi.json` で旧 Slack イベント受信 POST の非掲載と SlackBot 作成・カスタム Webhook 受信の掲載を確認します。認証やリソース作成は不要です。

`api.smoke.preview-revision` は公開 API の `/health` で正常応答と配備済み release version を確認します。公開 API URL を `E2E_TARGET_API_URL` に、完全な release version を `E2E_PARAM_EXPECTED_VERSION` に指定します。認証やリソース作成は不要です。
`api.auth.request-tracing` は、存在しないセッションへの `/herdr/rpc` を送り、認証成功時は GitHub 認証とルーティング、401 時は API トークンのストア参照と拒否理由が同じリクエストトレースに出ることを確認します。OTLP 出力が有効な preview の API URL を `E2E_TARGET_API_URL` に、Tempo のクエリ URL（`/api/traces` の手前まで）を `E2E_PARAM_TEMPO_URL` に指定します。Tempo に Bearer 認証が必要な場合は `E2E_TEMPO_BEARER_TOKEN` を使用します。セッションや API トークンは作成しません。

`api.integration.scheduled-personal-authentication` は、チームプロファイルが Anthropic 互換モードを指定し、チーム設定の接続先が空の場合に、個人認証で手動起動でき、チーム認証では設定元を示して失敗することを検証します。専用 preview の個人スコープで利用できる `E2E_PARAM_POOL`、プロファイルを書き込める `E2E_PARAM_TEAM_ID`、`E2E_PARAM_LIVE_SESSION=true` を指定します。チームの Claude 接続設定は `base_url` を空にするか、未設定にしてください。個人またはチームに設定が存在しない場合は、テストが OAuth 設定を一時作成します。テストはモデルにメッセージを送信せず、作成したリソースを削除してプロファイルの個人設定を復元します。

`api.integration.scheduled-workload-identity` と `api.session.workload-identity-profiles` は他の操作と並行せず、専用のテストチームで実行してください。個人セッションがチームプロファイルを継承するために必要なチーム設定がない場合、テストが空の設定を作成し、終了時に削除します。既存のチーム設定は変更しません。

`api.integration.scheduled-workload-identity` は個人・チームのスケジュールからチームプロファイルを手動実行し、継承した WIF と通常タグ、および同じ WIF を個人スケジュールに直接指定した場合の拒否を検証します。専用 Manager に `analytics` を構成し、`allowedTeams` に `E2E_PARAM_TEAM_ID` のチームを指定し、`allowedUsers` は空にします。両スコープで使える `E2E_PARAM_POOL` と `E2E_PARAM_LIVE_SESSION=true` が必要です。外部クラウド API は呼び出しません。テストはスケジュール、プロファイル、起動したセッションを削除し、個人向けプロファイル設定を復元します。

`api.integration.concurrent-scheduled-triggers` は繰り返しスケジュールを同時に手動実行し、別々のセッションと成功履歴を確認します。専用 pool で同時に 2 セッションを起動できるようにし、`E2E_PARAM_LIVE_SESSION=true` と `E2E_PARAM_POOL` を指定してください。スケジュール、プロファイル、セッションはシナリオが削除します。


`api.integration.pprof-internal-only` は `E2E_PARAM_PPROF_URL` に指定した IPv4 ループバック URL でヒーププロファイルを取得します。Fly.io preview では API Machine 内で実行し、Kubernetes では Pod 内またはポートフォワード経由で実行できます。`E2E_TARGET_API_URL` には公開 API の URL、`E2E_PARAM_BACKEND_IP` にはテスト実行元から到達可能なバックエンドの非ループバック IP を指定します。`E2E_TARGET_FRONTEND_URL` を指定するとフロントの経路も検証します。Kubernetes で Pod IP からの取得も検証する場合は `E2E_PARAM_EXPECT_POD_PPROF=true` を指定します。HTTP リクエストは認証情報を送信せず、シナリオはリソースを作成しません。

`api.auth.api-token-permissions` は一時チームと短期トークンを作成し、発行時の権限上限、スコープ分離、管理者要件、メタデータの機密性、失効を検証します。チームとトークンは終了時に削除します。

`api.settings.team-permissions` は一時チームを2件作り、所有者の操作、チーム限定トークンの一覧・参照範囲、旧権限のみの拒否、GitHub 連携拒否とトークン失効を検証します。終了時に一時トークンとチームを削除します。

`api.settings.team-creator-access` はチーム、Session Profile、Credentials の操作権限を明示した一時個人トークンを発行し、同じ非管理者トークンでチーム作成直後の所属と admin ロール、チーム名の変更、チームの Session Profile の作成・削除、Settings と Credentials の保存・取得・削除、チーム削除後の所属解除と Settings・Credentials の読み書き拒否を確認します。検証用のリソースは終了時に削除します。
`api.integration.heartbeat-admission` は、認証済みの Manager heartbeat が本文を待つ間、同じ Manager の重複要求が 503 になり、切断後に再送できることを確認します。`E2E_TARGET_API_URL` には、本文をストリーミングできる単一の preview API インスタンスの URL を指定します。GitHub Bearer 認証で一時 Manager を作成し、終了時に削除します。

`api.integration.manager-heartbeat-slow-inventory` は `E2E_MANAGER_BINARY` に指定した Preview の ccplant をローカルで起動します。Kubernetes と親 API の fixture を使い、一覧取得の遅延中も生存通知が続き、新規割当の可否が復旧後に戻ることを検証します。

`api.integration.runner-liveness-writes` は管理者認証で一時 Manager、Pool、runner 登録を作成します。Manager をオフラインのままにし、runner がポーリングで認証された後に割り当てを拒まれる場合も、連続ポーリングで生存時刻が変わらず、1 分後には更新されることを確認します。作成したリソースは終了時に削除します。セッションや Pod は起動しません。

`api.integration.heartbeat-observability` は preview の API に直接接続し、Manager heartbeat、待機 runner の割り当てポーリング、実行中 runtime のポーリングが認証を拒否した際に相関 UUID を返すことを確認します。不正な形式の相関 ID は返しません。テストは認証情報を送信せず、リソースは作成しません。
`api.auth.github-broker-lease-preview` は `E2E_TARGET_API_URL` の preview API に対して、broker credential の省略と一意なテスト用 credential が 401 を返すことを確認します。GitHub 認証や実セッションは不要です。

`api.integration.github-broker-cleanup`は`E2E_BROKER_SERVER_BINARY`と`E2E_WORKER_BINARY`に指定した実 API と worker を、ローカルの隔離された SQLite と Redis で起動します。preview 検証では同じ PR の head SHA でビルドされた実行ファイルを指定します。認証なしの cleanup が拒否され、worker 起動で期限切れ lease が削除され、有効または期限不明の lease は残ることを検証します。PATH に`redis-server`が必要です。プロセスと一時 DB は終了時に破棄します。

`api.integration.github-broker-libsql-faults` は preview image から取り出した `ccplant-server` の絶対パスを `E2E_BROKER_SERVER_BINARY` に、実 libSQL サーバーの `sqld` の絶対パスを `E2E_BROKER_LIBSQL_BINARY` に指定します。一時ディレクトリの空の DB とローカル HTTP プロキシを使い、一時 503、持続 503、応答停止をテスト用 lease の読み取りにだけ注入します。応答コード・再試行回数・5 秒の応答期限を確認し、API・DB・Redis のプロセスは終了時に停止します。実行環境の PATH に `redis-server` が必要です。

`frontend.settings.admin-audit-events` は管理画面の監査ログ一覧でカーソル付きの次ページ、前ページへの復帰、Bash 引数の遅延取得を検証します。API の応答はブラウザー内で固定し、実環境の監査ログにはアクセスしません。

`frontend.settings.admin-settings-history` はブラウザー内で管理者と設定 API を模擬し、保存・復元時の送信内容と稼働設定が変わらない旨の表示を確認します。実際の履歴は変更しません。

`api.session.internal-poll-audit` は一時 Session Manager の単数形と旧複数形の両方のコマンド待機で、空応答に監査イベント ID が付かず、認証なしの応答は管理 API から監査イベントを取得できることを確認します。管理者認証には既定の認証または `E2E_AUDIT_ADMIN_BEARER` を使います。一時登録は終了時に削除し、セッションや Pod は起動しません。

`api.session.audit-events` は管理者認証で API の監査イベント ID から KV 上のメソッド・ルート・ステータス・IP を確認し、実 Session Pod の Bash を executor 経由で起動してセッション ID・引数・作業ディレクトリの保存を確認します。`E2E_PARAM_LIVE_SESSION=true`、executor を有効にした `E2E_PARAM_POOL`、`E2E_PARAM_MANAGER_NAMESPACE` が必要です。`E2E_KUBECTL` には Pod の読み取りと pods/exec ができるコマンドを指定できます。実行ユーザーに管理権限がない場合、preview 専用管理者の Bearer トークンを `E2E_AUDIT_ADMIN_BEARER` として実行プロセスに渡します。作成したセッションは削除し、監査イベントは KV に残ります。

`frontend.auth.github-app-user-organizations` は GitHub App user Connection の作成・編集画面で、入力欄に残った org が保存リクエストに含まれ、既存割り当てとの競合時に API のメッセージが表示されることを確認します。テストログインの完了がログイン画面に表示され、ログイン Cookie が作成されないことも検証します。API の応答はブラウザー内で差し替えます。

`api.auth.audit-permissions` は専用 Preview に限り、一時チーム・トークンを作成後に削除します。保持日数を変えずに設定の版を進め、同じ旧版による変更の拒否を検証します。

`api.auth.addon-permissions` は専用 Preview の API origin（https://ccplant-api-pr-番号.fly.dev） を addon_manifest_origin に指定し、一時チームとトークンで承認・実行・失効と越境拒否を検証します。同一 origin を使うシステム Addon テストは順番に実行してください。

`api.auth.sandbox-domain-permissions` は、一時ポリシーと個人トークンで観測結果の読み取りと除外リストの更新の分離、旧権限だけの新規トークンの拒否、失効を確認します。失効済みトークンと有効な主体で同時に置換し、有効な一方の一覧だけが残ることも確認します。作成したポリシーとトークンは削除します。`api.auth.sandbox-domain-team-scope` は一時チームとチームトークンを作成し、所属チームからの取得・更新と、別チームからの拒否を確認します。`api.auth.sandbox-domain-policy-transfer` は個人ポリシーの集計をチーム移譲の前後で照合し、dry-run で移譲されないことと親ポリシー削除後の取得拒否を検証します。

`api.auth.github-connection-grant` は `E2E_PARAM_POOL` に指定した専用 pool で一時的なテスト接続を作り、管理・利用の分離、dry-run、失効を確認します。外部認証は行いません。

`api.auth.github-connection-permissions` は管理者の認証で一時個人トークンを発行し、操作別の一覧権限、新規トークンでの旧権限の拒否、管理者専用操作の拒否、トークン失効を確認します。GitHub への接続は行わず、一時トークンは削除します。

`api.auth.github-connection-test-mode` は github.com と GHES のテスト用 Connection を OAuth 設定なしで作成します。公開ログイン API と認証済みアカウント連携 API が GitHub 認可 URL を発行せず、認証済みセッションの dry-run が Connection のダミー資格情報を選択して値をマスクすることを確認します。`E2E_PARAM_POOL` に preview 専用 Pool を指定します。セッションは起動せず、作成した Connection を削除します。

`api.auth.github-connection-catch-all` は preview 専用環境に完全一致用と `*` 用のテスト Connection を作成し、セッションの dry-run でそれぞれの repository owner に対する選択を確認します。`E2E_PARAM_POOL` に preview 専用 Pool を指定します。セッションは起動せず、作成した Connection を削除します。
`frontend.integration.design-system` はResource画面が縮まない共通20rem sidebar、更新ボタンを置かない新規作成操作、mobile drawerを検証します。新規作成操作はdesktopでは通常フローの右上、mobileではラベルを表示しない丸い「＋」としてdevice safe areaを避けた右下の固定ボタンになり、各Resource画面で同じ配置と48px操作targetを使います。加えてWorkspace・Storage・Addonが共通resource primitiveを使い、mobileでSession一覧と同じcanvas・surface・角丸・44px以上の操作target・本文後のrow操作配置になること、trusted shellから分離iframeへ渡すallowlist済みsemantic appearance tokenも同じv1契約で描画されることを検証します。

`frontend.integration.service-worker-routing` は旧push専用Service Workerから生成PWA Service Workerへの更新、旧`apis`・`others`・`cross-origin` cacheの削除、APIとSSEとlogin navigationのService Worker bypass、静的資産cache、offline document fallbackを実frontendで検証します。

`frontend.integration.custom-webhook-repository` は Custom webhook のクローン先を編集し、既存の設定の再表示、テンプレートの保存、削除を確認します。API の応答はブラウザー内で差し替えます。

Addon は `api.integration.addon-security-boundary` でcatalog認証とresource labelの分離を、`api.integration.team-addon-security-boundary` と `api.integration.system-addon-management` で外部permission manifestの取得・digest承認・永続化を検証します。APIシナリオには実manifestを返す公開HTTPS originを `E2E_PARAM_ADDON_MANIFEST_ORIGIN` で指定します。`frontend.integration.addon-trusted-shell` はiframe sandbox、実行直前のmanifest再照合、宣言変更時の起動拒否、team scope固定、固定タグ強制、非許可タグ拒否を検証します。`frontend.integration.addon-responsive-shell` はaddonのiframeを開いたまま、PCではトップバーとサイドバー、スマホではトップバーとナビゲーションドロップダウンが表示され続けることを検証します。`frontend.integration.team-addon-management` と `frontend.integration.system-addon-management` はmanifestに宣言されたcapability・tag policyを確認し、登録フォームから権限を直接指定せずdigestだけを承認登録することを検証します。`frontend.integration.addon-session-profile-selection` はprofile一覧を選択用fieldだけへ削減し、configやsecretをaddonへ渡さず、選択したprofile IDだけをWebhookへ反映します。`frontend.integration.code-review-addon-live` は実際に外部配備したCode Review addonをiframeで読み込み、ccplant認証を外部originへ送らず、`E2E_PARAM_ADDON_SCOPE=operator` のsystem-wide登録または`team`登録からskill限定Webhookを作成して自身で削除します。team登録時だけ`E2E_PARAM_TEAM_ID`が必要です。`frontend.integration.addon-resource-dropdown` はリソースドロップダウン内のaddonグループ表示を検証します。

`frontend.session.repository-history` は新規セッション画面でテーマ色の初期化と保存済みリポジトリの絞り込み・選択を確認します。ブラウザー内で API 応答と履歴を用意し、セッションは作成しません。

`frontend.session.list` は `/chats` でタグによる絞り込み、注釈の表示、更新日時の昇順・降順、SSE 切断後の再接続と状態反映を確認します。ブラウザー内で API と SSE の応答を差し替え、実セッションは作成しません。

`frontend.session.repository-chats` は旧 `/chats/orgs%2Fexample-repo` から現行一覧に移動し、同名の別所有者のセッションを除外することと、検索失敗時にデモ会話を表示しないことを確認します。ブラウザー内で API を差し替え、実セッションは作成しません。

`frontend.session.opening` はセッション一覧からチャットを開き、アクセス権の応答が届く前にチャットの見出しと一覧に戻るリンクが表示されることを確認します。API の応答をブラウザー内で差し替えます。

`frontend.session.legacy-session` は旧 /agentapi URL のログイン後のフォーク復帰、元の会話、ID なしの表示、共有権限と Webhook テスト結果からの遷移を確認します。ブラウザー内で API 応答を固定し、実セッションを作成しません。

`frontend.session.sharing` は通常のセッション URL を表示し、公開チームと権限を保存・再表示できること、閲覧者の権限に応じて ACP 履歴とメッセージ送信欄が表示されることを確認します。ブラウザー内で API 応答を固定します。

`api.session.share-inventory` は Preview イメージの `ccplant-server` の絶対パスを `E2E_PROXY_SERVER_BINARY` に指定し、PATH 上の `redis-server` を使います。一時 SQLite に合成した共有を投入し、実際の15分周期の削除前ログが期限別の旧共有と現行設定の件数だけを示すことを確認します（timeout 18m）。監査ログと実セッションは不要です。ログを表示せず、終了時にローカルプロセスと一時データを破棄します。

`api.session.sharing` は実セッションで、対象チームのメンバーと別チームのメンバーのアクセス、読み取りとメッセージ送信、全ログインユーザーへの公開、共有取り消しを確認します。`E2E_PARAM_LIVE_SESSION=true`、`E2E_PARAM_POOL`、`E2E_PARAM_TEAM_ID`、`E2E_PARAM_OTHER_TEAM_ID` が必要です。2 つのチーム ID は異なり、実行ユーザーは両方のチームで API トークンを作成できる必要があります。ACP プロンプトを 1 件送信し、作成したセッションとチームトークンを削除します。

`frontend.session.acp-plan-operations` は preview の実チャット画面で、固定 ACP SSE と履歴応答を使い、plan の ID ごとの置換・削除と従来のチェックリスト表示を検証します。実セッションは作成しません。
`frontend.session.acp-session-events` は preview の実チャット画面で、固定 ACP SSE と履歴応答を使い、compaction の ID ごとの状態と概要・エラーの開閉、notice の severity・詳細・安全な action を検証します。実セッションは作成しません。
`frontend.session.acp-config-options` は実チャット画面で真偽値の型タグ、文字列選択との互換性、現在値・推奨値・既定値の区別、再読み込みと更新拒否を検証します。API 応答はブラウザ内で固定し、実セッションは作成しません。

`frontend.session.acp-elicitation-form` と `frontend.session.acp-elicitation-url` は、チャット画面でフォームの複数選択・任意項目の選択解除・自由入力・取消・期限切れと、外部 URL の承認拒否時の遷移防止・承認後の遷移・完了通知・危険な URL の拒否を検証します。ブラウザー内で SSE、回答 API、外部サイトを固定します。実セッションや外部サービスへの接続は発生しません。

`frontend.session.acp-air-failures` と `frontend.session.acp-air-diff` は、実チャット画面で AIR の障害をライブ表示し、ツール実行行でファイル差分を開閉できることと、履歴から同じ内容を復元できることことを検証します。API 応答はブラウザー内で固定し、実セッションは作成しません。

`frontend.session.acp-pending-permission` は、画面を開く前に届いた ACP 承認依頼をモバイル幅の実チャット画面で開閉し、再読み込み後の復元、送信に失敗したときの再試行、回答後の消去を検証します。API 応答はブラウザー内で固定し、実セッションは作成しません。

`frontend.session.acp-air-terminal` は実チャット画面でツール結果にコマンド、作業ディレクトリ、出力、終了コードがライブ配信と履歴復元の両方で表示されることを検証します。API 応答はブラウザー内で固定し、実セッションは作成しません。

`frontend.session.acp-air-file-changes` と `frontend.session.acp-air-model-catalog` は、実チャット画面で変更レポートのパスと取得不能の表示、モデルの表示名と選択肢、再読み込み後の状態を検証します。API 応答はブラウザー内で固定し、実セッションは作成しません。

`frontend.session.acp-v2-display-terminal` はブラウザーでターミナルのツール紐付け、出力差し替え、終了後の追記、破棄、履歴再表示を検証します。固定の bridge API 応答を使用します。バックエンドでは `go test ./pkg/acp -run TestV2DisplayTerminal` でセッション所有権、ストリーミングサニタイズ、64 KiB 上限、順序付き wire 履歴からの状態復元を検証できます。

ACP v2 runtime のブラウザーは `/messages?view=browser` と `/sse?view=browser` を使います。確定済みの raw journal からツールとサニタイズ済み表示イベントを同じ順序で組み立て、履歴末尾の `lastEventId` から再接続します。通常の v2 negotiate 起動で利用できます。ネイティブクライアント向けの raw journal と sequence は従来どおりです。

`frontend.session.acp-v2-terminal-live` は `E2E_PARAM_POOL` で指定した Preview pool に一時セッションとプロファイルを作ります。模擬 ACP v2 adapter を同梱の `ccplant acp-server --negotiate-protocol` で起動し、実際のセッションの HTTP ルートとチャット画面を通じて表示、出力の置換と追記、破棄、カーソル再接続、履歴復元を検証します。モデル API は使用しません。作成したセッションとプロファイルは終了時に削除します。

`api.session.acp-plan-operations` は専用 Pool で Codex、Claude、Pi の実セッションを起動し、Codex の Plan モードから識別子付き Markdown、Claude から識別子付きチェックリスト、Pi から通常応答が得られることを履歴 API で検証します。Claude は `E2E_PARAM_CLAUDE_SESSION_PROFILE_ID` を指定すると、対話用の `plan` を有効にした認証済み Profile を使用します。未指定時は一時的な個人 Profile を作成し、セッション内のループバックで認証付き Messages API の応答を再現します。チェックリストの操作と plan イベントの生成は実際の Claude ACP アダプターで行い、一時 Profile はセッション終了後に削除します。`E2E_PARAM_LIVE_SESSION=true` と `E2E_PARAM_POOL` が必要です。シナリオが作成したセッションは終了時に削除します。

`api.session.github-broker-repository-routing` は preview の実 Session Pod で、`gh pr list --repo` と `gh api` の引数による追加リポジトリの選択、wrapper と Git credential helper の HTTP 403 診断、origin の拒否後に既定の broker リクエストを送る挙動を検証します。管理者認証と `E2E_PARAM_LIVE_SESSION=true`、`E2E_PARAM_POOL`、`E2E_PARAM_MANAGER_NAMESPACE` が必要です。GitHub には接続せず、一時テスト接続、プロファイル、セッションは終了時に削除します。

`api.session.personal-github-repository-routing` はテスト用のClaude履歴を個人・チームWorkspaceにインポートし、それぞれから個人スコープのClaude ACPセッションを起動します。組織に紐づくgithub.com接続を利用してcloneできることを確認します。`E2E_PARAM_LIVE_SESSION=true`、`E2E_PARAM_POOL`、`E2E_PARAM_MANAGER_NAMESPACE`、`E2E_PARAM_REPOSITORY`（`owner/name`）、`E2E_PARAM_CONNECTION_ID`（その組織に紐づくgithub.com接続）、`E2E_PARAM_TEAM_ID` が必要です。指定接続では、実行者の連携済み認証情報または対象リポジトリのGitHub App installationを利用できるようにしてください。previewのnamespace内でPodのログとgitのoriginを読み取り、作成したセッションとWorkspaceを削除します。

`api.session.runner-pod-resources` は、他のセッションが稼働していないチーム管理の preview 専用 pool で実 Session を作成し、runner Pod の `spec.resources` を確認します。preview Manager で `session.podResources.requests` に CPU `500m` とメモリ `1Gi`、`session.podResources.limits` に CPU `2` とメモリ `4Gi` を指定します。PodLevelResources が有効なクラスタと、`E2E_PARAM_LIVE_SESSION=true`、`E2E_PARAM_POOL`、`E2E_PARAM_MANAGER_NAMESPACE`、`E2E_PARAM_TEAM_ID` が必要です。`E2E_KUBECTL` で対象 Namespace を読み取れるコマンドを指定できます。作成した Session は終了時に削除します。

`api.session.runner-pod-annotations` は preview 専用 namespace で実 runner Pod の annotation を確認します。preview Manager の values に `session.podAnnotations: {example.com/runner-purpose: "development"}` を指定し、専用 pool の supplier で `min_idle: 1` 以上を設定します。`E2E_PARAM_MANAGER_NAMESPACE` に対象 namespace を指定し、必要に応じて Pod の読み取り用コマンドを `E2E_KUBECTL` に指定します。シナリオはセッションを作成せず、モデル認証も使いません。

`api.session.service-account` は Helm 管理の専用 ServiceAccount、実 Session Pod の割り当て、メインコンテナ内のトークンマウントを検証します。preview Manager で `session.serviceAccount.create=true` と `session.serviceAccount.automount=true` を設定し、`E2E_PARAM_LIVE_SESSION=true`、`E2E_PARAM_POOL`、`E2E_PARAM_MANAGER_NAMESPACE`、`E2E_PARAM_SERVICE_ACCOUNT_NAME` を指定します。`E2E_KUBECTL` には対象 Namespace の ServiceAccount と Pod の読み取り、および pods/exec が可能なコマンドを指定できます。トークンの内容は読み取らず、作成したセッションは終了時に削除します。

`api.session.admin-runners-unix-endpoint` は実 Session Pod のプロセスに渡された `AGENTAPI_PROXY_ENDPOINT` と、その値で実行した `ccplant admin runners` が Unix ソケット経由で HTTP 403 を受け取ることを確認します。`E2E_PARAM_LIVE_SESSION=true`、`E2E_PARAM_POOL`、`E2E_PARAM_MANAGER_NAMESPACE` が必要です。Pod の読み取りと pods/exec が可能な `E2E_KUBECTL` を指定でき、作成したセッションは終了時に削除します。

`api.integration.slackbot-team-settings-authorization` は個人 SlackBot の作成・更新時に未所属チームが拒否されることを検証し、一時 Bot を削除します。`api.integration.pool-supplier-authorized-lifecycle` は管理者認証で一時 Pool と登録待ち Manager を作成し、Supplier の作成・更新・削除を確認します。Manager の登録や Session の起動は行わず、作成したリソースを削除します。

`api.integration.internal-proxy-aliases` は、Kubernetes preview で、フロントの `/api/v1/internal` と `/api/proxy/internal` がフロント Pod の nginx から Go の heartbeat ハンドラーに到達し、認証なしのリクエストを拒否することを確認します。通常の `/api/config` は Next.js から応答を受けます。`E2E_TARGET_FRONTEND_URL` を指定します。Ingress をポートフォワードする場合は `E2E_PARAM_FRONTEND_HOST` に Ingress のホスト名を指定します。専用の internalIngress を有効にした場合はテストの実行元を許可 CIDR に含めます。フロント nginx の CIDR 拒否を確認する場合は `E2E_PARAM_EXPECT_IP_DENIED=true` を指定します。フロント全体の CIDR 拒否を確認する場合は `E2E_PARAM_EXPECT_FRONTEND_IP_DENIED=true` を指定します。`E2E_PARAM_FORWARDED_FOR` でテスト用の転送ヘッダーを指定できます。リソースは作成しません。

`api.session.profile-compatible-api-migration` は既存の互換 API 接続を保存時にシークレットへ移行し、通常の編集で設定が保持されること、古いリビジョンの移行が拒否されること、API キーが公開されないことを確認します。作成したプロファイルとシークレットは削除します。

`api.session.compatible-api-settings-secret` は `compatible-api-settings` タグ付きの Secret だけを取得し、同じ Secret を各プロバイダに指定したプロファイルで Claude・Codex・Pi の実 Session を起動します。Pod 内のループバック HTTP fixture で各エージェントの設定に入った認証情報とカスタムパスを検証します。`E2E_PARAM_LIVE_SESSION=true` と preview 専用の `E2E_PARAM_POOL` が必要です。外部のモデル API は呼び出さず、テストが作成した Session、プロファイル、Secret を削除します。

`frontend.settings.profile-compatible-api-secret-migration` は、保存済み接続の表示、移行先シークレット名の指定、保存および再表示を検証します。ブラウザーで API 応答を差し替えます。

`frontend.settings.profile-compatible-api-secret-selection` は preview のプロファイル認証画面で同じシークレットを使い回し、Codex・Claude Code・Pi のデフォルトモデルを個別に保存・再表示できることを検証します。API 応答をブラウザーで差し替えます。

`api.session.acp-air-instructions-terminal` は ACP 模擬アダプターで、Codex・Claude のカスタム指示と Pi のフォールバック、デバッグログへの非出力、ターミナル出力の順序・上限・履歴復元を確認します。モデル API は使いません。preview では `E2E_PARAM_LIVE_SESSION=true`、`E2E_PARAM_POOL`、`E2E_PARAM_MANAGER_NAMESPACE` と、必要に応じて `E2E_KUBECTL` を指定します。作成したセッションは終了時に削除します。ローカルでは Node.js と `E2E_PARAM_LOCAL_CCPLANT_BINARY` に指定した ccplant バイナリを使います。

`api.integration.kv-store-migrate-kms-cache` は `E2E_KV_SERVER_BINARY` に指定した `ccplant-server`（preview 検証では対象 API image のバイナリ）を実行します。一時 libSQL DB とループバック上の AWS KMS fixture を使い、129 スコープの移行で既定のキャッシュが鍵を再利用すること、`--branch-cache-max-entries=1` で再取得が起きること、0 が拒否されることを確認します。外部リソースは作成しません。

`api.integration.kv-store-migrate-progress` は `E2E_KV_SERVER_BINARY` に指定した `ccplant-server`（preview 検証では preview API image のバイナリ）で `kv-store migrate --dry-run` を実行します。リモート libSQL の初期化を停止させるほか、ループバック上の Kubernetes API が一覧取得、移行元の再読み取り、移行先の読み取りを個別に停止させ、タイムアウト、待機中の進捗、標準出力の JSON を確認します。外部リソースは作成しません。

`api.integration.kv-best-effort-writes` は `E2E_KV_SERVER_BINARY` に指定した `ccplant-server` を、preview 検証では対象 API image から取り出して起動します。一時ディレクトリの encrypted libSQL、encrypted PostgreSQL、Redis を使います。secondary のロックテーブルを SQL トランザクションで待たせた状態で、Session Manager の作成・更新・削除が 1.5 秒以内に応答することを確認します。worker の失敗をメトリクスで確認してからロックを解放し、キューが空になった後の差分を dry-run で照合します。PATH に `initdb`、`postgres`、`pg_ctl`、`redis-server` が必要です。DB と API は隔離したローカルプロセスとして起動し、外部のサービスには接続しません。

`api.integration.kv-secondary-best-effort-startup` は `E2E_KV_SERVER_BINARY` に指定した `ccplant-server`（preview 検証では preview image から取り出したバイナリ）を起動し、secondary の libSQL が 503 を返すときも `best_effort` で API の `/health` が 200 になることを確認します。primary は一時ディレクトリの libSQL DB を使い、API、Redis、障害注入用 HTTP サーバーは終了時に停止します。PATH に `redis-server` が必要です。

`api.integration.session-manager-lease-loss` は ccplant-session-dev 向けの `E2E_KUBECTL`、専用の `E2E_PARAM_MANAGER_NAMESPACE=ccplant-pr-<番号>`、`E2E_PARAM_LIVE_SESSION=true`、`E2E_PARAM_MANAGER_ID`、プレビュー API と管理者認証が必要です。現在の Manager リーダー Pod だけを UID 条件付きで削除し、Lease 交代、heartbeat 受理、オンライン状態、全レプリカの復旧を確認します。単独で実行してください。

`api.integration.session-manager-heartbeat-recovery` は対象 preview image から取り出した `ccplant` の絶対パスを `E2E_MANAGER_BINARY` に指定します。Kubernetes Lease と親 API はループバックの fixture を使い、起動時の 503、heartbeat の無応答と 503、複数 pool を返した後の再送、liveness および進行時刻メトリクスを検証します。プロセスと fixture は終了時に停止し、クラスタ資源や認証情報は使いません。

`api.integration.redis-control-startup-recovery` は対象 Preview の ccplant-server の絶対パスを `E2E_PROXY_SERVER_BINARY` に指定し、一時 DB を共有する API を2つ起動します。片方の Redis を遅れて起動し、API を再起動せずに Manager の生存通知と制御コマンド待機が回復することを検証します。PATH 上に `redis-server` が必要です。

`api.integration.worker-control-startup-backoff` は `E2E_WORKER_BINARY` に指定した `ccplant`（preview 検証では preview image のバイナリ）を `worker` コマンドで起動します。隔離した control API が最初の 2 回に 502 を返し、同一プロセスが間隔を広げて再試行し、API 復旧後に lease 取得を開始することを確認します。

## ローカル起動

`api.integration.kv-backfill-secret` は `E2E_KV_SERVER_BINARY` に指定した `ccplant-server`（preview 検証では preview image から取り出したバイナリ）を実行します。`E2E_KV_POSTGRES_BIN_DIR` に `initdb` と `pg_ctl` のディレクトリを指定し、非 root ユーザーで実行します。一時ディレクトリ内の libSQL と Unix ソケットで接続する PostgreSQL に別々の暗号鍵を設定します。Kubernetes API fixture からの初期コピー、バックエンドの自動選択、両方向のコピー、dry-run と再実行を確認し、テスト終了時に DB と fixture を破棄します。

`api.session.claude-async-task-status-under-burst` は preview 専用 Pool の Session Pod 内で、そのイメージの `ccplant acp-server` と模擬 ACP エージェントを起動します。Codex と Claude の profile で更新を集中させ、複数タスクの状態遷移、個別停止と進捗の保持、完了後の `stable` への復帰、再起動後の所有カーソルの復元を検証します。Pi の profile では AIR タスク通知を無視することを確認します。モデル API は呼び出さず、Session と一時ファイルはテストが削除します。preview では `E2E_PARAM_LIVE_SESSION=true`、`E2E_PARAM_POOL`、`E2E_PARAM_MANAGER_NAMESPACE` と、必要に応じて `E2E_KUBECTL` を指定します。ローカルでは `E2E_PARAM_LOCAL_CCPLANT_BINARY` に検証対象バイナリの絶対パスを指定します。Node.js と `mkfifo` が必要です。

`frontend.session.acp-air-async-tasks` はブラウザー内の ACP fixture を使い、ライブ更新と履歴再読み込みの両方で、複数の非同期タスクの状態と進捗がチャットに個別表示されることを検証します。

`api.integration.frontend-proxy-stdout` は、Helm でレンダリングしたサイドカー設定をローカルの nginx で起動し、アクセスログと上流エラーが stdout に出ること、正常なリクエストのクエリ文字列がアクセスログに含まれないことを確認します。Linux 上の PATH に Helm と nginx が必要です。`E2E_PARAM_LOCAL_NGINX=true` を指定してください。一時 Unix ソケットとループバックの上流サーバーはテスト終了時に破棄します。

```bash
docker compose -f compose.yaml -f e2e/compose.yaml up --build
```

- ccplant: <http://localhost:3000>
- E2E console: <http://localhost:3001>
- E2E API: <http://localhost:8081>

APIだけを開発する場合:

```bash
cd e2e
go run ./cmd/api
go run ./cmd/worker
```

## MCPから実行する

e2e APIサービスにはstdio MCPモードがあり、`start_e2e`と`reload_e2e_scenarios`を公開します。MCPモードでも同じプロセス内でworker向けAPIを起動するため、認証情報は既存の一時メモリ経由でworkerへ渡されます。対象URLと認証情報はtool引数ではなくMCPプロセスの環境変数へ渡します。

```json
{
  "mcpServers": {
    "ccplant-e2e": {
      "type": "stdio",
      "command": "go",
      "args": ["run", "./cmd/api", "mcp"],
      "cwd": "/path/to/ccplant/e2e",
      "env": {
        "E2E_TARGET_API_URL": "https://dev.ccplant.com/api/v1",
        "E2E_TARGET_FRONTEND_URL": "https://dev.ccplant.com",
        "E2E_AUTH_TYPE": "bearer",
        "E2E_AUTH_VALUE": "..."
      }
    }
  }
}
```

- `E2E_TARGET_API_URL`: シナリオの検証対象API。`start_e2e`には必須
- `E2E_TARGET_FRONTEND_URL`: Playwrightシナリオの検証対象frontend
- `E2E_AUTH_TYPE`: `none`、`bearer`、`api-key`。省略時はtokenがあれば`bearer`、なければ`none`
- `E2E_AUTH_VALUE`: 対象環境のtoken。MCP設定のsecret環境変数として渡す

`reload_e2e_scenarios`は`E2E_CATALOG`（既定値`scenarios/catalog.yaml`）を再読込し、検証に成功した場合だけ稼働中のカタログを差し替えます。すでに作成済みのrunは作成時のscenario定義を使用します。

## シナリオ追加

APIシナリオは`scenarios/api/*_test.go`、画面シナリオは`scenarios/frontend/*.spec.ts`へ追加し、`scenarios/catalog.yaml`へ安定ID、category、日本語description、実行対象を登録します。

## 任意環境を検証する

`api.integration.preview-lifecycle-workflow` は、PRコードやsecretへアクセスしない `pull_request` workflowを通知専用にし、default branchの `workflow_run` handlerだけが現在のPR状態を再取得してdeploy/destroyを決める境界を検証します。CIの成功・stale SHA・preview labelの有無・close・forkを網羅し、イベントの順序が前後しても現在状態へ収束することを確認します。対象APIのリソースは変更しません。

### API機能シナリオ

`api.auth.github-token-rejection` は旧方式が無効な環境で、有効な GitHub Token を `E2E_AUTH_TYPE=bearer` と `E2E_AUTH_VALUE` で渡し、ユーザー情報と認証状態の取得が 401 になることを確認します。旧署名付き認証情報と無効なブラウザトークンも検査します。リソースは作成しません。

`api.integration.runner-poll-revocation` は `E2E_MANAGER_BINARY` に指定した ccplant の絶対パスから agent-provisioner を起動します。ローカルの模擬 API が順に 503、204、401 を返し、401 でプロセスが終了することを確認します。一時ファイルとプロセスはテスト終了時に破棄します。外部認証やクラスタは不要です。

`api.auth.status-compatibility` は同じ Preview の認証必須 API (`E2E_TARGET_API_URL`) と信頼できる HTTPS Web origin (`E2E_TARGET_FRONTEND_URL`) を指定します。権限を持つ GitHub Bearer を Web のログイン API にも送信し、旧 API の本人情報と Web のログイン前後・Cookie 失効後の状態を確認します。Cookie はメモリ内だけで保持し、通知購読や OAuth 更新は行いません。

`api.auth.github-app-user-connection` は管理APIでGitHub App user-to-server Connectionを作成し、従来OAuth scopeが指定されても`offline_access`へ固定されること、secretがレスポンスへ露出しないこと、ログイン開始時のGitHub認可URLも`offline_access`だけを要求することを検証します。`E2E_TARGET_FRONTEND_URL`にはpreview frontend URLが必要で、作成したConnectionは成功・失敗時とも削除します。外部GitHub認可や実token発行は行いません。

`api.session.profile-versioning` は一時 Session Profile を5版まで更新し、現行＋直前3版だけが新しい順で保持されること、`session_profile_version` を指定した dry-run が過去版のタグを適用すること、過去版へのロールバックが版番号を再利用せず新しい最新版を作ることを検証します。実Sessionは起動せず、作成したProfileは成功・失敗時とも削除します。

APIシナリオは、認証済みユーザー・未認証拒否、セッション検索と作成dry-run、設定マネージャー一覧、プロファイル／スケジュール／Webhook／SlackBot一覧、プロファイル／スケジュール／WebhookのCRUD、不正プロファイル／cron式の拒否、healthを検証します。`api.integration.slackbot-state-machine`は専用SlackBotをpausedで作成し、event side effectがないこと、resume後のDM `help` がmentionなしで認識され、表示されないephemeralではなく通常メッセージで返信されること、`channel_type` が欠落したD-prefixのDMでも `link` が未登録チャンネル警告へフォールスルーしないこと、未登録DMには設定警告を返信しないこと、チャンネルのmentionなし `help` はproduction ingressで拒否されること、default接続がbot自身のmessageへ警告返信して再帰しないこと、app_mentionだけをadmitすること、再pauseとdelete後に復活しないことを検証して、作成した設定を自身で削除します。

`api.integration.slackbot-offline-delivery`はpausedのSlackBotへ`assume_active`付きsynthetic eventを注入し、Socket Mode workerを起動せずにproductionのSlackBot event handlerからSession Profileだけで指定したPR専用poolへ実sessionを作成します。runner inventoryでも同じpoolへの配置を確認し、同じSlack threadへの2件目が同じsessionを再利用すること、route経由の会話履歴に初回と再利用時それぞれの固有マーカーを含むagent返信が現れることまで検証します。Slack workspace、Slack API、実tokenは使用しません。内部Slack worker relayのroute-only認可境界はcontroller回帰テストで検証します。`E2E_PARAM_LIVE_SESSION=true`と`E2E_PARAM_POOL`が必要で、`E2E_PARAM_AGENT_TYPE`の既定値は`pi`です。作成したSession Profile、SlackBot、sessionは成功・失敗にかかわらず削除します。手動確認ではpaused Botに対して`ccplant client slackbot simulate <id> --assume-active`でdry-runし、さらに`--execute`を付けると同じSlack非依存経路で実sessionを作成できます。

`api.integration.slackbot-shared-credential-thread-reuse` は、Settings Secret を参照する paused SlackBot に synthetic event を送り、起動中を含め、起動者とは別の利用許可済みメンバーによる同じスレッドのメンションなし返信が既存セッションにルーティングされ、セッションが1件のままであることを確認します。実セッションを作成するため `E2E_PARAM_LIVE_SESSION=true` と PR 専用の `E2E_PARAM_POOL` が必要です。Slack API、管理者向けランナー一覧、モデルへのメッセージ送信は使用しません。一時的な Settings Secret、SlackBot、Session Profile、セッションはシナリオが削除します。

`api.integration.slackbot-initial-reply-replay` はApp Token を持たない専用 Bot を使います。初回返信が履歴に現れた後、停止中の内部 Slack worker SSE の拒否を確認し、購読時だけ Bot を有効化します。再停止後にも拒否を確認します。synthetic event の relay cursor で初回返信を取得し、同じスレッドの再利用時には履歴を要求しないことを確認します。既存の offline delivery のパラメータに加え、対象環境の `E2E_SLACK_WORKER_TOKEN` を実行プロセスの環境変数に渡してください。実 Slack 投稿は行わず、一時リソースはシナリオが削除します。
両シナリオで、対象環境の既定設定にモデル認証がない場合は、認証設定済みの参照元 Session Profile の ID を `E2E_PARAM_SOURCE_SESSION_PROFILE_ID` に指定してください。シナリオは参照元を継承した一時プロファイルを作成して削除します。
両シナリオで、本人のトークンに Runner 一覧の閲覧権限がない場合は、同じ Preview の管理者 Bearer を実行プロセスの環境変数 `E2E_RUNNER_ADMIN_BEARER` に渡してください。`/admin/session-runners` で指定 Pool に running の担当が 1 件だけあることを確認する際に限って使用します。未指定時は本人の認証で同じ検証を行います。Bot の操作と会話履歴は本人、内部 SSE は Slack Worker の認証を使用します。

`api.integration.slackbot-workspace-selector`はworkspaceへ任意タグを保存し、SlackBotにworkspaceの名前・タグselectorを保存して、起動dry-runで両方に一致するworkspaceが選ばれることを確認します。そのworkspaceを削除して同名・同タグのworkspaceへ入れ替えた後、SlackBot設定を更新しなくても新しいworkspaceへ解決されることまで検証し、作成したSlackBotとworkspaceを自身で削除します。previewでは認可済みのPR専用poolを`E2E_PARAM_POOL`へ指定してください。

`api.integration.slackbot-identity-policy`は、個人用機能を指定しないSlackBotがDM確認なしで従来どおり動作し、`allowed_user_ids`外のmemberを拒否することを確認します。さらに、DM本人確認を完了していない所有者がBot単位の`personal_features_enabled`を有効化できないことを検証します。

`api.settings.secret-values-patch` は一時 Settings Secret を作成し、既存値を読み返さずに未指定keyの保持、値の上書き、keyの追加・削除、削除keyのprojection除去、version conflictと全key削除の拒否を検証します。作成・更新・一覧レスポンスに値が含まれないことも確認し、作成したSecretを自身で削除します。

`api.settings.team-profile-personal-credentials` はAnthropic互換接続と`claude_auth_mode`を持つ一時team Session Profileを個人設定で有効化し、team所有とprofile由来の設定scopeを維持したまま、個人セッションの実効`credential_source`が`session_user`になり、team profileのauth modeとendpointが個人認証へ混入しないことをpreview dry-runで検証します。`E2E_PARAM_POOL`にpreview専用Poolが必要で、個人設定は元の値へ戻し、作成したProfileも削除します。

`frontend.settings.mcp-server-delete` は個人設定で最後の MCP サーバーを削除し、空の一覧が送信され、再読み込み後も削除済みであることを検証します。API 応答はブラウザ内で差し替えます。

`frontend.settings.secret-values-edit` は Secrets 設定画面を実frontendで開き、保存済み値がDOMへ現れないこと、既存値の空欄保持、値の上書き、keyの追加・削除が単一の差分PATCHとして送信されることを検証します。API応答だけをブラウザ内で隔離して、画面操作とrequest payloadを決定的に確認します。

`api.auth.current-user` は実際の `GET /user/info` で `usage.model` と `usage.runtime` がともに boolean であることも確認します。有効・無効の組み合わせは問いません。

`frontend.settings.usage-availability` は個人・管理者の利用統計をモデルのみ、稼働のみ、両方無効の構成で直接開き、表示・リンクと API 要求先を検証します。ブラウザー内で API 応答を固定し、実データは変更しません。

`api.settings.admin-usage-privacy` は管理者用 Usage API が全 principal の session runtime を合算し、レスポンスを総量と日別集計だけに制限して team、user、pool、session の次元を公開しないことを確認します。さらに `session:read` だけの一時 personal API token ではこの API を利用できないことを検証し、token は成功・失敗時とも削除します。`frontend.settings.admin-usage` は実 frontend 上で同じ管理画面を開き、team/session filter を送信せず全体集計だけを表示することをブラウザ内の固定 API 応答で確認します。

`frontend.settings.web-push` は個人設定で Web プッシュ通知の操作欄を切り替え、Slack DM の選択が維持されることを確認します。API はブラウザー内で差し替え、通知の購読や配信は行いません。

`frontend.settings.home-channel-link` は個人設定のSlack連携画面を実frontendで開き、member IDの入力欄がなく、空のchallenge開始リクエストから発行された `link CODE` をSlack DMへ送る導線になっていることを検証します。API応答だけをブラウザ内で隔離し、実Slack送信は行いません。

`frontend.settings.resource-navigation` は PC とモバイルの設定から Usage・Sandbox・Integrations を開けること、チーム設定の対象スコープ、旧URLの転送と OAuth 完了通知を検証します。API応答をブラウザ内で固定します。

`frontend.settings.agents-navigation` は旧 `/agents` からクエリを保持して個人設定へ転送されること、旧一覧 API を呼ばないこと、チーム・管理者設定を直接開けることを検証します。API 応答はブラウザ内で固定し、設定は変更しません。

`frontend.settings.pools-scope-navigation` はteam設定のサイドバーからPool操作画面へ移動し、設定シェル、選択中のteam scope、同一scopeの設定URLが維持されることを検証します。API応答だけをブラウザ内で隔離し、PoolやManagerは作成しません。

`frontend.settings.pools-legacy` は Chromium で /pools の個人・保存済みチーム・team 指定・所属外・履歴復元、未保存変更の保持と /admin/pools の独立性を確認します。API はブラウザ内で模擬し、実データを変更しません。

`frontend.settings.personal-managers` は個人プールの Manager タブで旧「運用管理」が表示されず、Heartbeat、個人用登録トークンの発行、接続トークンの再発行が機能することを確認します。API 応答はブラウザ内で模擬し、実際の Manager やトークンは変更しません。

`frontend.settings.storage-edit` は個人・チーム設定のStorage一覧と名前の更新、チームプロファイルからのStorage作成・更新、マウントとセッション情報の保存先の保存を検証します。API応答をブラウザ内で固定し、実StorageやProfileは作成しません。

`frontend.settings.team-session-profile-pool` はteam Session ProfileのPool設定画面を開き、候補取得リクエストにprofile所有teamの`team_id`が設定され、そのteamで利用可能なPoolが選択肢へ表示されることを検証します。API応答だけをブラウザ内で隔離し、ProfileやPoolは作成しません。

`api.integration.slackbot-shared-routing-validation`はdefault Slack credentialを共有する複数Botについて、同一channelでもuser allowlistが非重複なら同時にactive化できることと、create・update・resumeで複数Botが同時一致する設定を`409 Conflict`で拒否することを検証します。実Slack eventの配送は行わず、作成した設定を自身で削除します。

`api.auth.delivery-permissions` は管理者と一時個人トークンの配送 API 拒否を確認し、トークンを削除する。専用配備の `TestSlackWorkerAuthorizationBoundary` は Worker 資格で trace 読み取りと架空リース拒否を確認する。専用 pool が見える場合は一時 Bot と session を使って宛先違い、停止、再有効化後の配送失効を検証し、両方を削除する。Preview に実 Slack 資格情報は不要。

`api.integration.slack-worker-authorization`は通常のuser認証がSlack worker内部APIに使えないこと、`auth.test`で確認したmanaged workspaceの登録を模したworker専用リクエストが冪等であること、challenge開始時にmemberを入力せず、`E2E_SLACK_WORKER_TOKEN`で認証したSlack workerだけがDMイベント由来のworkspace/memberを確定できることを検証します。DM本人確認の完了だけで個人セッション操作が自動的に有効になり、検証済みidentityを解決できること、unlink直後に解決不能となること、challenge hash・salt・試行回数がsettings応答へ出ないことも確認します。workspaceは`E2E_PARAM_SLACK_WORKSPACE_ID`（既定`T-E2E`）で指定します。previewでは専用principalを使用し、Slack worker Secretの値はcatalog parameterへ保存せず、直接実行プロセスの環境変数として渡してください。実Slack DMは送信しません。

`api.integration.slack-session-attach`はDM確認済みの個人Slack identityで、永続SlackBot行を持たない`slack-home:<owner>`が署名付き`/start`のdry-runを認可できることと、live attachmentのない個人DM thread返信が新規session作成へフォールスルーせず再接続案内を返すことを検証します。さらにpreview pool上の実sessionがDMの`sessions`操作で「新しいスレッドで接続」Block Kit actionとして提示され、選択時にbotの新規root投稿が作られてその返却`ts`へsessionが永続的に割り当てられることをoffline simulatorで直接検証します。割当後はbot IDをまだ知らないproduction default workerと同じ検索条件でも、保存済みbot ID・session所有者・workspace/member本人確認をAPI側で再検証してexact attachmentだけを解決できることを確認します。DMに`thread_ts`のないトップレベル投稿が来た場合も、同じworkspace/member/channelのlive attachmentが一意なら保存済みthreadへ配送し、新規session作成へフォールスルーしないことをproduction simulator経路で確認します。異なるchannelからの直接配送を拒否し、個別secretを持たずdefault資格情報を明示選択する永続SlackBotへ再attachして、agent deliveryがAPIのoutboxへ`pending`で永続化された後、trace観測APIから連番に欠落のない`queued`・`claimed`・`delivered`イベント列を取得します。`E2E_EXPECT_DEFAULT_SLACK_CREDENTIAL_UNAVAILABLE=true`のpreviewではSlack deliveryも追加し、個別credential endpoint由来の空tokenではなく、明示したdefault credential経路で「default credential未設定」になることを検証します。この追加検証は実Slack APIを呼びません。`E2E_PARAM_LIVE_SESSION=true`、`E2E_PARAM_POOL`、`E2E_SLACK_WORKER_TOKEN`が必要で、session、検証用SlackBot、Slack identityは成功・失敗時ともcleanupします。

短命の個人 API トークンで実行する場合、DM のセッション選択には `slackbot:simulate` に加え `slackbot:identities` が必要です。既定接続の Bot を有効化するときは専用 DM と確認済みメンバーに対象を限定するため、`slackbot:connection` も必要です。同じ接続上に全イベントを受け取る Bot が存在すると 409 になるため、経路が重ならない専用環境を使用してください。連携の確認だけでは選択ボタンは表示されません。実起動時の認証情報の利用には `credentials:use`、テスト終了時の Session 削除には `session:terminate` が必要です。

```bash
cd e2e
E2E_TARGET_API_URL=https://dev.ccplant.com/api/v1 \
E2E_AUTH_TYPE=bearer \
go test -tags=e2e -v ./scenarios/api -count=1 -timeout 12m
```

`E2E_AUTH_VALUE`は実行プロセスの環境変数に渡してください。値をコマンド引数やファイルに記載しないでください。
CRUDはランダムな`e2e-`接頭辞を持つ専用リソースだけを作成・操作し、失敗時も`Cleanup`で削除を試みます。
スケジュールとWebhookは`paused`、Webhook triggerも無効、プロファイルは非defaultで作成します。
`api.session.schedule-suspend-resume`は実セッションを起動し、再利用スケジュールの発火、suspend、同一セッションのresumeを検証します。E2Eコンソールから単独実行すると自動的に有効になります。コマンドから実行する場合は`E2E_PARAM_LIVE_SESSION=true`を指定してください。必要なら`E2E_PARAM_SESSION_PROFILE_ID`で利用するプロファイルを指定できます。指定しない場合は対象環境のdefaultプロファイルを使います。

`api.integration.scheduled-session-admission` は XSM-05 専用として、停止中の期限到来済み one-shot が worker から実行されず手動実行も拒否されること、再開後の cron admission が実 SM-04 session を一つだけ起動すること、完了後の manual trigger と再有効化が拒否されることを検証します。`E2E_PARAM_LIVE_SESSION=true` と専用 Session Manager pool を指す `E2E_PARAM_POOL` が必要です。対象環境の schedule worker を有効にしてください。Pi セッションを一つ起動し、失敗時も実行タグから専用セッションを検索して削除します。

`api.integration.scheduled-session-runtime-failure` は schedule の `/start` 受付と runtime readiness を分離し、command wrapper で agent を `agent.sock` 作成前に終了させた実行が `failed/retryable` として記録されること、プロファイル修正後の手動 retry が新しい execution/session ID で成功すること、成功後は再び manual trigger が拒否されることを検証します。`E2E_PARAM_LIVE_SESSION=true` と `E2E_PARAM_POOL` が必要で、失敗・成功の Pi セッション、プロファイル、スケジュールを scenario-owned cleanup します。

`api.integration.notification-state-machine` は一時 Web Push subscription を作成し、決定的に失敗する鍵で2回配送を要求します。各要求が別 attempt として履歴に残る明示的 at-least-once 契約と、failed が delivered/clicked と同時に成立しないことを確認し、subscription を削除します。

`api.auth.webhook-permissions` は一時チームと個人・チーム API トークン、Custom Webhook を作成する。セッションを起動しない条件で受信、鍵の再生成、移譲と失効を確認し、作成したリソースを削除する。

`api.integration.webhook-config-state-machine` は一時 custom Webhook を paused で作成し、有効署名のイベントでもsessionが作られないこと、resume後だけPi sessionが1件永続化されること、再pause完了後のイベントが新しいsessionを作らないことを検証します。Webhook設定の検証をSession lifecycleから分離するためruntimeのactive到達は待ちません。`E2E_PARAM_LIVE_SESSION=true` と専用Session Manager poolを指す `E2E_PARAM_POOL` が必要です。Webhookとタグ付きsessionは成功・失敗を問わず削除します。

**PR 専用 Preview での Codex セッション復旧**

次の3件は `sessionPersistence.backend: volume` とワークスペース用 PVC がある専用 Preview で実行します。各シナリオは個人用プロファイル、ダミーの互換 API 用 Secret、実セッションを1件ずつ作成し、終了時に API から削除します。Codex の接続先は Pod 内のループバックに限定し、モデル API の応答を模擬します。

| シナリオ | 検証内容 |
| --- | --- |
| `api.session.volume-autosave-replacement` | 初回応答後に定期保存を待ち、Pod を強制交換します。保存済みアーカイブ、同一スレッド、元の応答、入力の重複がないこと、追加入力への応答を確認します。 |
| `api.session.unprompted-replacement` | 初回入力とアーカイブ作成の前に Pod を強制交換します。公開セッション ID と作業ファイルを引き継ぎ、初回入力できることを確認します。未入力の場合は Codex の内部スレッド ID の変更を許容します。 |
| `api.session.prompted-volume-suspend` | 初回応答後に同じ Pod で休止・再開し、元の会話と追加入力への応答を確認します。Pod の削除権限は不要です。 |

以下の値の `N` はすべて同じ PR 番号を指定します。実行前に `/health` のバージョンと配置先を照合します。

- `E2E_TARGET_API_URL` は `https://ccplant-pr-N.<subdomain>.workers.dev/api/v1` または `https://ccplant-api-pr-N.fly.dev` を使います。Runner 一覧を参照できる認証情報が必要です。
- `E2E_PARAM_EXPECTED_VERSION=preview.pr-N.<40桁のコミットSHA>`、`E2E_PARAM_POOL=ccplant-pr-N`、`E2E_PARAM_MANAGER_NAMESPACE=ccplant-pr-N`、`E2E_PARAM_LIVE_SESSION=true` を指定します。
- `E2E_KUBECTL` は引数と標準入力をそのまま転送する実行ファイルを指定できます。既定は `kubectl` です。対象 namespace で Pod の一覧取得と exec、PVC の参照が必要です。

**Pod 交換の2件だけ** `E2E_PARAM_ALLOW_POD_REPLACEMENT=true` と Pod の削除権限が必要です。`preview-pod-replacement` は実行ごとのタグ、Runner の所有関係、Pod、ワークスペース内の目印を照合し、対象の provisioner を一時停止して終了時の保存を抑止します。元の Pod だけを UID 条件付きで待ち時間ゼロで削除し、同じ ReplicaSet の別 Pod が同じ PVC に接続したことを検証します。PVC や namespace は直接削除しません。

`api.session.persistence-suspend-resume`も実セッションを起動する永続化E2Eです。Session Managerが2 replica以上、`sessionPersistence.backend: volume`、指定したACP agentが利用可能な環境を対象にします。実セッションを起動して課金されるチャットを1回行い、同時suspend、resume、会話履歴の復元を検証します。E2Eコンソールから単独実行すると自動的に有効になります。コマンドから実行する場合は`E2E_PARAM_LIVE_SESSION=true`を指定してください。`agent_type`の既定値は`claude-acp`です。

`api.session.suspend-restore-failure`は、suspendが有効な永続化対応Session Managerへ存在しないsnapshotを指定して実セッションを起動し、restore失敗をfresh stateとして受け入れてruntimeがactiveになることを確認します。`E2E_PARAM_LIVE_SESSION=true`とpreview専用の`E2E_PARAM_POOL`が必要です。既定agentは`pi`で、作成したsessionは失敗時も削除します。

`api.session.agent-cli-versions` は、preview 専用 pool で実 Session を起動し、Session Pod の `agentapi` container 内で Codex、Claude、`codex-acp`、`claude-agent-acp` の `--version` を実行して、image build 時に選択した4つのバージョンと一致することを確認します。`E2E_PARAM_LIVE_SESSION=true`、`E2E_PARAM_POOL`、`E2E_SESSION_MANAGER_NAMESPACE` と、期待値の `E2E_PARAM_CODEX_VERSION`、`E2E_PARAM_CLAUDE_VERSION`、`E2E_PARAM_CODEX_ACP_VERSION`、`E2E_PARAM_CLAUDE_ACP_VERSION` が必要です。作成した Session は成功・失敗時とも削除します。

`api.session.claude-idle-compaction` は preview 専用 pool に実 Claude ACP Session を起動し、Pod に導入された adapter が共通設定を読み込み、idle-compaction を無効と判定することを確認します。`E2E_PARAM_LIVE_SESSION=true`、`E2E_PARAM_POOL`、`E2E_SESSION_MANAGER_NAMESPACE` が必要です。Pod を特定できるよう、同じ pool で別の Session を並行起動しないでください。モデルへのリクエストは送信せず、作成した Session は成功・失敗時とも削除します。

`api.session.claude-workspace-import-resume`は、手元のClaude Codeが生成したJSONLを公開import APIへ送り、所有権付きWorkspaceから`claude-acp` sessionを開始して以前の会話markerを回答できることを検証します。`E2E_PARAM_LIVE_SESSION=true`、preview専用の`E2E_PARAM_POOL`、ローカルJSONLを指す`E2E_PARAM_CLAUDE_TRANSCRIPT_PATH`、その会話だけが知る非秘匿markerを`E2E_PARAM_CLAUDE_RESUME_MARKER`へ指定してください。必要ならClaude credentialを投影する一時profileを`E2E_PARAM_SESSION_PROFILE_ID`、既存connectionを`E2E_PARAM_CONNECTION_ID`で選べます。JSONL本文はログへ出力しません。作成したsessionとWorkspaceは成功・失敗にかかわらず削除します。

`api.session.workspace-authorization` は、個人・チームの Workspace を小さな JSONL から作成し、操作別トークンによる一覧・取得、別スコープと未付与操作の拒否、旧 API 別名での権限分離、selector の越境拒否・同名競合、起動用 API トークン失効を確認します。作成したチーム、Workspace、トークンを削除し、実セッションは起動しません。

`api.session.claude-workspace-import-infers-id`は、`sessionId`を含まないJSONLを`<claude-session-id>.jsonl`という名前で公開import APIへ送り、別の`session_id`指定なしでWorkspace名と復元用snapshotへIDが反映される経路を検証します。作成したWorkspaceは成功・失敗にかかわらず削除します。

`api.session.mcp-permissions` は /mcp の tools/call で個人 Session を作成し、検索・状態取得・履歴取得・送信・削除の許可と旧権限・別人・失効後の拒否を確認します。管理者認証、専用 E2E_PARAM_POOL と E2E_PARAM_LIVE_SESSION=true が必要です。pi に課金対象になり得る短いメッセージを1件送り、作成した一時ユーザー、トークン、セッションを終了時に削除します。

`api.session.grant` は専用 pool で個人セッションを開始し、操作別トークンの分離、旧汎用権限のみの拒否、チームからの越境拒否、失効を確認します。E2E_PARAM_LIVE_SESSION=true と E2E_PARAM_POOL が必要です。

`api.session.route-state-machine` は XSM-03/XSM-09 専用シナリオとして外部 Session Manager に実セッションを作ります。dry-runで選択poolのtransportが`direct_session_runtime`であることを先に確認し、検索でactiveが観測された直後に公開routeのstatusがruntimeの準備完了を返すことを起動時と再開時に確認します。割当先 Runner によるsuspend中はstatusがsuspendedを返し、読み取りのmessagesリクエストは転送されず再開中の応答になります。同じ公開IDの検索結果が一件であること、manager controlによるdelete後に検索とproxyの反復観測の両方からrouteが消えたままであることも確認します。チャットを送信せず、失敗時もセッションを削除します。`E2E_PARAM_LIVE_SESSION=true` と `E2E_PARAM_POOL` が必要です。previewではPR専用poolを指定してください。既定の`pi`はこのsuspend経路で会話のcheckpointを要求しません。`E2E_PARAM_AGENT_TYPE`で上書きできます。

`api.session.team-broker-identity` は team-pool と同じ専用チームと Manager、`E2E_PARAM_AGENT_TYPE=pi` を使います。一時的なチームポリシーと確認用シークレットを使い、API キーが環境に存在せず、Unix ソケット経由でチームポリシーを取得できることを検証します。終了時にポリシー、セッション、プロファイル、Pool、Supplier、未登録 Manager を削除します。

`api.session.pool-weighted-routing` は `E2E_PARAM_MANAGER_ID` の online Session Manager に、一意な allocator labelを共有する一時poolを2つ作成します。既定profileのpool指定を隔離する一時profileを使い、各creator bindingをweight 1と9へ更新し、weight 0が拒否されること、poolを明示しないdry-run 100回で両poolが選ばれ、weight 9側の選択回数がweight 1側を上回ることを確認します。厳密な比率は要求しません。実Sessionや課金チャットは作成せず、Profile、Supplier、Poolは失敗時も削除します。

`api.session.pool-supplier-weighted-routing` は同じ一時poolへ `E2E_PARAM_MANAGER_ID` と `E2E_PARAM_MANAGER_ID_2` の online Session Manager 2台をsupplierとして登録します。supplier weightを1と9へ設定し、weight 0が拒否されること、明示poolのdry-run 100回で両managerが選ばれ、weight 9側が多いことを確認します。厳密な比率は要求せず、実Sessionは作成しません。

`api.session.team-pool` は、`E2E_PARAM_MANAGER_ID` で指定したインストール済み Session Manager が `E2E_PARAM_TEAM_ID` のteam所有であることを確認します。専用のteam IDを必ず指定します。Pi の起動には個人認証を継承しない一時的なチームプロファイルを使い、終了時に削除します。一時的なteam manager登録と、同じteamへ`manage_and_use` bindingを持つPool、既存ManagerのSupplierを作成し、`available-session-pools` の選択team向け候補にそのPoolが現れることと、そのPoolを明示したteam scopeのPi Sessionがactive/runningになることを確認します。`E2E_PARAM_LIVE_SESSION=true`が必要です。Session、Supplier、Pool、一時Managerは失敗時も削除します。

`api.session.secret-authorized-routing` は XSM-06 専用シナリオです。一時profileが選択した settings Secret だけを実runtimeがroute capability経由で取得し、env/fileへ投影されることをone-time Secretとの照合で証明します。同じシナリオ内の独立したplain routeをsuspendして通常転送が拒否されること、resume後に同じ公開IDへ収束すること、delete後に検索とproxyから消えることを確認します。agent credentialの有無がroute guardの判定へ混ざらないよう2つのsessionを分離します。`E2E_PARAM_LIVE_SESSION=true` とpreview専用の `E2E_PARAM_POOL` が必要です。profile、settings Secret、sessionは成功・失敗を問わず削除します。

`api.session.oneshot-lifecycle`はFly開発pool上で隔離profileを使い、開始後のTTLを超えてagentが`running`でも削除されないこと、期待応答で`active`へ戻った後にTTLが開始され、その期限後に自動削除されることを検証します。health、認証、検索、dry-runは既存の個別シナリオを組み合わせてください。コマンドから実行する場合は`E2E_PARAM_LIVE_SESSION=true`と`E2E_PARAM_SESSION_PROFILE_ID`が必須で、`E2E_PARAM_POOL`の既定値は`fly-dev`です。

`api.session.runtime-lease` は `E2E_PROXY_SERVER_BINARY` に指定した Preview の ccplant-server と一時 SQLite・Redis で、接続確認だけが失敗する間は TTL セッションが残り、確認の復旧後に連続した切断を検出すると回収されることを検証します。ACL の変更はテスト用 Redis に限ります。

`api.session.ttl-deletion`はpreview専用poolに通常セッションを作成し、`active`観測後に1分の削除期限が開始されて自動削除されることを検証します。`E2E_PARAM_LIVE_SESSION=true`とpreview専用の`E2E_PARAM_POOL`が必要です。失敗時も作成したセッションを削除します。

`api.smoke.manager-allocation-openapi` は `E2E_TARGET_API_URL` の `/public/openapi.json` を取得し、旧 `/internal/external-session-manager/allocations/next` がなく、Pool 一覧とセッション作成の操作 ID が保持されていることを確認します。認証やリソース作成は不要です。

`api.session.allocation-request-state-machine`はSession Managerのprivate APIを通じてKubernetes-backed allocation queueへ要求を投入し、同一要求を同時claimして成功が1件だけになること、claim前の完了、割当先IDなしのassigned完了、二重完了が拒否されることを検証します。公開`/start`はrunner allocationを主に通るため、この状態機械の代替検証には使いません。`E2E_SESSION_MANAGER_API_URL`にprivate APIへ到達可能なorigin（route prefixを含めない）、`E2E_SESSION_MANAGER_API_TOKEN`にそのAPI専用Bearer tokenを指定してください。previewでは一時的なport-forwardを使い、tokenをログやコマンドラインへ出さず環境変数で渡してください。シナリオは一意なallocationとprovision requestだけを作成し、完了またはcleanupで削除します。

`api.session.allocation-request-handoff` は XSM-02 専用シナリオです。公開要求を PR 専用 pool へ投入し、SM-01 runner claim を経て同じ公開 ID の runtime が active/running へ収束することと、検索結果に target が一件だけ現れることを確認します。`E2E_PARAM_LIVE_SESSION=true` と `E2E_PARAM_POOL` が必須で、作成した session は失敗時も削除します。

`api.session.pool-stock-replenishment` は管理者認証、`E2E_PARAM_LIVE_SESSION=true`、制御チャネル接続済みの Preview 専用 `E2E_PARAM_MANAGER_ID` が必要です。一時 Pool（min_idle=1、max_runners=1）の待機 runner を削除し、別 ID の待機 runner が自動補充されることを確認します。終了時は一時 Pool と配下の登録を削除します。

`api.session.initial-manager-wait-recovery` は専用 Preview の API と `E2E_PARAM_LIVE_SESSION=true` を使います。一時 Manager が初回 heartbeat 後に停止した状況で、未取得セッションに待機期限とタイムアウト後の再試行案内が表示されることを確認します。15分の期限と照合周期を待つため最大24分かかります。専用 Pool、登録、セッションは終了時に削除します。

`api.session.runner-allocation-coordination` は XSM-01 専用です。`E2E_PARAM_LIVE_SESSION=true` と preview 専用の `E2E_PARAM_POOL` を指定して実 session を開始し、admin runner inventory 上で同じ session を所有する runner が常に高々1台で、allocation と runner がともに `running` へ収束すること、session 削除後に ownership 関連が消えることを確認します。失敗時も作成した session を cleanup します。

`api.session.allocation-grant-boundary` は専用 Preview の `E2E_PARAM_POOL` と `E2E_PARAM_LIVE_SESSION=true` を指定し、実 Runner の確定後に汎用トークン・別 Pool の Runner・Manager による取得や結果送信を拒否し、現担当が変化しないことを検証します。テスト専用の登録と Session を終了時に削除します。 別の Runner 登録・Manager 接続・汎用 API トークンによる managed-files と template-snapshots の保存・取得の拒否も確認する。

`api.session.resume-pod-loss` は `E2E_MANAGER_BINARY` に対象 Preview の ccplant の絶対パスを指定します。ローカルの親 API と Kubernetes の fixture で、再開中に Service が残ったまま Pod が消失・異常終了した場合と、起動途中の場合の報告を照合します。実クラスタは変更しません。

`api.session.missing-runner-recovery` は、接続中の preview Session Manager に一時 pool と fake runner を登録し、その runner が allocation を acknowledge したまま manager inventory に一度も現れない障害を決定論的に作ります。lease 期限後に allocation が再キューされ、旧 runner が admin inventory から `draining` tombstone として除外されることを確認します。`E2E_PARAM_LIVE_SESSION=true`、`E2E_PARAM_MANAGER_ID`、同じ manager の接続 Secret から安全に渡した `E2E_SESSION_MANAGER_CONNECTION_TOKEN` が必要です。token はログへ出力しません。session、runner、専用 pool／supplier は成功・失敗時とも cleanup します。

`api.session.dind-resources` は Docker を有効にした実 session を preview 専用 pool へ作成し、実 Pod の `docker-dind` container にある CPU／memory requests／limits が Session Manager の設定値と一致することを確認します。`E2E_PARAM_LIVE_SESSION=true`、`E2E_PARAM_POOL`、`E2E_SESSION_MANAGER_NAMESPACE` と、期待値を指定する `E2E_PARAM_DIND_CPU_REQUEST`、`E2E_PARAM_DIND_CPU_LIMIT`、`E2E_PARAM_DIND_MEMORY_REQUEST`、`E2E_PARAM_DIND_MEMORY_LIMIT` が必要です。メインの `agentapi` container も検証する場合は `E2E_PARAM_AGENTAPI_CPU_REQUEST`、`E2E_PARAM_AGENTAPI_CPU_LIMIT`、`E2E_PARAM_AGENTAPI_MEMORY_REQUEST`、`E2E_PARAM_AGENTAPI_MEMORY_LIMIT` を指定します。設定されていない項目を検証するには期待値に `absent` を指定します。kubectl は `E2E_KUBECTL` で差し替えられ、作成した session は成功・失敗を問わず削除します。

`api.session.dind-image` は `session.dind.image` を既定値以外に設定した preview Manager の専用 pool で、Docker を有効にした実 session Pod の `docker-dind` イメージを検証します。`E2E_PARAM_LIVE_SESSION=true`、`E2E_PARAM_POOL`、`E2E_SESSION_MANAGER_NAMESPACE`、期待する `E2E_PARAM_DIND_IMAGE` が必要です。`E2E_KUBECTL` で対象 namespace を参照できるコマンドを指定できます。作成した session は終了時に削除します。

`api.session.network-sandbox-enforcement` は preview 専用 pool の実 Pod に allowlist policy を適用し、proxy 環境変数を無視した直接 HTTPS でも許可先だけ成功すること、禁止先が失敗することを検証します。さらに、NFA が返した適用済み policy fingerprint を provisioner が照合したログと、policy とは独立した起動引数で設定された `.invalid` 宛ての実 HTTP proxy カナリアが、許可した `/API` とその配下に `204`、ルートや範囲外のパスに `403` を返すことを確認します。agent workload から nfa control API の参照・変更がともに `401` になること、Pod spec に deferred passthrough と control credential/socket の露出がなく、canary 起動引数があることも検査します。`E2E_PARAM_LIVE_SESSION=true`、`E2E_PARAM_POOL`、`E2E_SESSION_MANAGER_NAMESPACE` が必要です。実行前に稼働セッションがない専用 PR Namespace を使用し、権限を限定したトークンで観測結果を取得します。作成した session、profile、sandbox policy、トークンは終了時に削除します。

`api.session.sandbox-count-mode-domain-discovery` は preview 専用 pool の実 Pod に count mode の allowlist policy を適用し、拒否判定先への通信が継続すること、session の live domain API が拒否判定と count mode metadata を返すこと、remote Session Manager 越しの collector が同じ判定を application datastore の policy 集約へ永続化することを検証します。`E2E_PARAM_LIVE_SESSION=true`、`E2E_PARAM_POOL`、`E2E_SESSION_MANAGER_NAMESPACE` が必要で、作成した session、profile、sandbox policy は成功・失敗時とも cleanup します。

`api.session.dink` は `session.dind.mode=dink` の専用 Manager で実セッションを作成し、Docker CLI で子 Pod を起動して exec と再利用を確認します。`E2E_PARAM_LIVE_SESSION=true`、`E2E_PARAM_POOL`、`E2E_SESSION_MANAGER_NAMESPACE` と ServiceAccount の impersonation が可能な `E2E_KUBECTL` が必要です。終了時にセッションを削除します。

`api.session.dind-unprivileged` は `session.dind.mode=pod-userns` の Session Manager で、Docker を有効にした実 session が Kubernetes の Pod user namespace (`hostUsers: false`) で隔離され、`docker-dind` container に `privileged: true` がないことを確認します。その Pod の共有 workdir に fixture を作り、実際に Docker image を build し、通常の bridge network 上で nested container 間通信を行うため、非 privileged 化後も Docker が機能するところまで検証します。`E2E_PARAM_LIVE_SESSION=true`、`E2E_PARAM_POOL`、`E2E_SESSION_MANAGER_NAMESPACE` が必須です。kubectl は `E2E_KUBECTL` で差し替えられ、作成した session は成功・失敗を問わず削除します。

`api.session.s3-global-keyless-config` は preview の Session Manager Deployment と ServiceAccount を直接検査し、`s3` の共有 bucketを継承してWorkspaceだけが有効、session persistenceは無効、機能専用 bucketと静的AWS credentialがなく、ServiceAccount tokenと`eks.amazonaws.com/role-arn`が設定されていることを確認します。`E2E_SESSION_MANAGER_NAMESPACE`、`E2E_PARAM_S3_BUCKET`、`E2E_PARAM_S3_ROLE_ARN` が必要です。
`api.session.workload-identity-chart` はローカルで Helm を実行し、Manager と Session Pod の AWS ロール、Google Cloud 認証設定、トークンの audience が独立してレンダリングされることを検証します。Session Pod 専用 ServiceAccount の必須条件と既存 Pod テンプレートとの併用も検証します。`E2E_HELM` で Helm 実行ファイルを指定できます。クラスタやクラウド認証情報は不要です。

`api.session.workload-identity-profiles-chart` はローカル Helm で複数のプロファイル、専用 ServiceAccount の既定・明示作成と既存アカウントの参照 を検証します。`api.session.workload-identity-profiles` は同じ preview Manager の `artifacts`（実行者の個人 ID、ServiceAccount `wif-artifacts`、`stock: 2`）と `analytics`（テストのチーム ID、ServiceAccount `wif-analytics`）を使用します。テスト実行者には対象チームのプロファイルとワークスペースを作成・削除する権限が必要です。チーム所有の各リソースから WIF を継承する個人セッションも検証します。両スコープで使える専用 pool を用意し、Manager の AGENTAPI_SESSION_MANAGER_RUNNER_POOL にその pool を設定してください。検証中はこの pool を他のセッションで使用しないでください。セッション・待機 Pod を同時に起動できる容量、Pod と Service の参照および `wait --for=delete service/...` が可能な `E2E_KUBECTL` を用意してください。`E2E_PARAM_LIVE_SESSION=true`、`E2E_PARAM_POOL`、`E2E_PARAM_MANAGER_NAMESPACE`、`E2E_PARAM_TEAM_ID` を指定します。テストは起動したセッションを削除します。


`api.session.s3-projected-web-identity` は `awsWebIdentity.roleArn` を設定した preview Manager の実 Pod で、SDK の環境変数と投影トークンの audience・ServiceAccount subject を照合します。`E2E_SESSION_MANAGER_NAMESPACE`、`E2E_PARAM_S3_ROLE_ARN`、必要に応じて `E2E_PARAM_TOKEN_AUDIENCE`（既定 `sts.amazonaws.com`）を指定します。IAM がその ServiceAccount を信頼している場合は `E2E_PARAM_VERIFY_STS=true` で実際の AWS STS 交換も検証します。kubectl には Pod の読み取りと pods/exec が必要です。JWT 全体と STS の応答はログに出力しません。Kubernetes リソースは作成しません。


`api.session.runner-extra-containers` は preview 専用poolに実sessionを作成し、`extraContainers` のsidecarと `extraVolumes` のConfigMap volumeがSession Manager Podには付かず、生成されたrunner Podだけに付くことを検証します。sidecarがReadyで、read-only mountの実ファイルを読めるところまで確認します。`E2E_PARAM_LIVE_SESSION=true`、`E2E_PARAM_POOL`、`E2E_SESSION_MANAGER_NAMESPACE` と、期待する `E2E_PARAM_SIDECAR_NAME`、`E2E_PARAM_VOLUME_NAME`、`E2E_PARAM_CONFIGMAP_NAME`、`E2E_PARAM_MOUNT_PATH`、`E2E_PARAM_MOUNTED_FILE` が必要です。

`api.session.manager-secrets-only-install` は現在のリポジトリからビルドした `ccplant` を使い、preview APIへの一時Session Manager登録と pool 指定なしの `--secrets-only` installを実行します。接続用・内部API用・provisioner用の3つのSecretだけが作成され、接続Secretに manager ID が保存される一方で installer 固有の pool は保存されないこと、再実行で資格情報が再利用されること、Namespace、ServiceAccount、Deployment、Service、ConfigMap、RBAC、Leaseが作成されないことを確認します。`E2E_CCPLANT_BINARY` と `E2E_SESSION_MANAGER_NAMESPACE` が必要です。一時managerとSecretは成功・失敗時とも削除します。

`api.session.provision-request-state-machine` は PR 専用 Kubernetes Session Manager に対し、実際の pull API で競合 claim、別所有者と旧 request ID の拒否、ready/error のセッション反映、重複報告の無変更、ready からの条件付き再キューを検証します。単一 replica への port-forward を `E2E_SESSION_MANAGER_API_URL` に、private API 用 Bearer token を `E2E_SESSION_MANAGER_API_TOKEN` に設定してください。`E2E_SESSION_MANAGER_NAMESPACE` と、同じ manager の provisioner master token を `E2E_SESSION_MANAGER_PROVISIONER_TOKEN` に環境変数で渡します。kubectl の現在の context には、その専用 namespace に限り Service の作成・削除と Secret の読み取りが必要です。シナリオは workload や agent を起動せず、一意な Service と allocation/request を作成して cleanup します。

`api.session.secret-state-machine`はFly開発pool上に一時profileとセッションを作成し、ランダムなテスト値を登録して、`pending -> consumed -> authorized -> consumed`を実際のUnix socket経由で検証します。各認可の直後に2回目の取得が拒否されることも確認します。値そのものはログへ出力せず、課金されるチャットも送信しません。コマンドから実行する場合は実セッション起動を許可する`E2E_PARAM_LIVE_SESSION=true`を指定してください。`E2E_PARAM_POOL`の既定値は`fly-dev`、`E2E_PARAM_AGENT_TYPE`の既定値は`codex-acp`です。作成したセッションとprofileは成功・失敗にかかわらず削除を試みます。

`api.session.profile-secret-access`はFly開発pool上に一時Settings Secret、profile、セッションを作成し、profileで選択したSecretだけが`ccplant client list-secrets`に現れ、`get-secret`で取得できることを検証します。同時に、Secretのenv projectionと、相対pathからsession homeへ配置されるfile projectionも確認します。値そのものはログへ出力せず、課金されるチャットも送信しません。コマンドから実行する場合は`E2E_PARAM_LIVE_SESSION=true`を指定してください。`E2E_PARAM_POOL`の既定値は`fly-dev`、`E2E_PARAM_AGENT_TYPE`の既定値は`codex-acp`です。作成したSecret、profile、セッションは成功・失敗にかかわらず削除を試みます。

`api.session.profile-team-parent-secret`は、個人profileから所属teamのprofileを親として参照し、親が選択したteam Settings Secretと子が選択した個人Settings Secretの両方を、同じ実Sessionで`list-secrets`・`get-secret`・env/file projectionから利用できることを検証します。各Secretは元のSettings ownerに束縛された起動時snapshotとして扱われ、値はログへ出力しません。`E2E_PARAM_LIVE_SESSION=true`、preview専用`E2E_PARAM_POOL`が必要です。作成した2 Secret、2 profile、sessionは成功・失敗時とも削除します。

`api.session.profile-team-authorization`はPR専用pool上で個人profileからteam API readを許可し、実sessionのUnix socket brokerを通じてteam sandbox policyが見えることを検証します。profileから認可teamを除去しても起動済みsessionのsnapshotは変化しないこと、その後に起動したsessionでは旧team認可が拒否されることも確認します。未所属teamをprofileへ保存できない境界はcontroller testで検証します。`E2E_PARAM_LIVE_SESSION=true`と`E2E_PARAM_POOL`が必須です。外部agentへのmessageは送らず、profile、sandbox policy、sessionは成功・失敗時ともcleanupします。

`api.session.herdr-event-stream`は指定pool上で実ACPエージェントを起動し、HerdrのSSEを購読した状態でエージェントに一時terminalを作成させ、そのterminalがポーリングなしでストリームに現れることを検証します。課金されるチャットを1回送信します。コマンドから実行する場合は`E2E_PARAM_LIVE_SESSION=true`を指定し、previewではPR専用poolを`E2E_PARAM_POOL`へ指定してください。`E2E_PARAM_AGENT_TYPE`の既定値は`codex-acp`です。作成したセッションは成功・失敗にかかわらず削除を試みます。

`api.session.herdr-child-completion`はPR専用pool上で実ACPエージェントに子terminalを起動させ、子が`hc send`を使わず`working -> done`へ遷移したとき、`ccplant-session-agent`のbridgeが自動follow-upを親へ送り、親が第2 turnでのみ完了markerを返すことを検証します。`E2E_PARAM_LIVE_SESSION=true`と`E2E_PARAM_POOL`が必須です。親agentへの初回promptと自動follow-upによる課金turnを使用し、作成したsessionは失敗時も削除を試みます。

`api.session.acp-lifecycle-state-machine`はPR専用pool上で実ACPエージェントにshell tool callを実行させ、永続化されたACP transcriptでsession/tool ID ownership、toolの`running -> success/error/cancelled`が単調で、重複や終端後復活がないことを確認します。plan lifecycleは外部agentがplan機能を公開するかに依存させず、同じcatalog testの決定論的subtestで`pending -> in_progress -> completed/cancelled`、不正snapshotの原子拒否、終端後復活の拒否を常に検証します。実agentがnative ACP `plan` notificationまたは`codex-acp`の`update_plan` tool callを送った場合は、live transcriptでも同じ不変条件を追加検証します。`E2E_PARAM_LIVE_SESSION=true`と`E2E_PARAM_POOL`が必須で、`E2E_PARAM_AGENT_TYPE`の既定値は`codex-acp`です。作成したsessionは失敗時も削除を試みます。

`api.session.acp-cancel`はPR専用pool上の実ACPセッションでbash toolと同じ`executor-client`経路からTERMを無視するbash親子を起動し、さらにCodexへ実際の`sleep 300` terminalを開始させます。実ACP turnへの`session/cancel`後20秒以内にexecutor内のbash親子と`sleep 300`の全PIDが消滅し、tool call（adapterがasync taskを通知した場合はそのtaskも）が`cancelled`へ収束してbridgeが`stable`へ戻ることを確認します。`E2E_PARAM_LIVE_SESSION=true`、`E2E_PARAM_POOL`、`E2E_SESSION_MANAGER_NAMESPACE`が必須で、`E2E_PARAM_AGENT_TYPE`の既定値は`codex-acp`です。作成したsessionは失敗時も削除を試みます。

`api.session.acp-gateway-auth` は専用 pool の Codex、Claude、Pi セッションで gateway 認証の対応差、再接続後の状態取得、取消、期限、完了、応答・SSE・履歴・Pod ログへの資格情報の非露出を検証します。`E2E_PARAM_LIVE_SESSION=true`、`E2E_PARAM_POOL`、`E2E_SESSION_MANAGER_NAMESPACE` が必要です。対話用の能力として `auth.gateway` のみを指定した一時プロファイルで、各アダプターの初期化時の提示内容も確認します。専用のダミー資格情報を使い、モデルへの prompt は送信しません。

`api.session.acp-profile-launch-capabilities` は一時プロファイルを使って Pi を手動起動し、同じプロファイルのスケジュールも実行します。それぞれの ACP initialize に選択した capability が反映され、Pi 非対応の capability が送信されないことを確認します。`E2E_PARAM_LIVE_SESSION=true` と preview 専用の `E2E_PARAM_POOL` が必要です。作成したセッション、スケジュール、プロファイルは終了時に削除します。
`api.session.acp-launch-capability-defaults` は ACP 設定を省略した一時プロファイルで Codex を起動し、手動起動の initialize が質問機能だけを通知し、同じプロファイルのスケジュール実行ではすべて無効になることを確認します。同じ preview 専用 Pool と live session の設定が必要です。作成したリソースは終了時に削除します。

`api.session.acp-capability-profiles`はPR専用poolでCodex、Claude、Piの実sessionを順に起動し、各ACP handshakeが完了してruntimeが稼働すること、Session Podがagent別のinitialize capability profileを選択したこと、`GET /{sessionId}/session` がそのsession固有のnegotiated capability snapshotを返すことを検証します。標準のprompt・MCP・session・auth capabilityに加え、`providers`、`fork`など未知の拡張も欠落しないことを実adapter応答で確認し、wire payloadの完全なJSON shapeはbackendのagent別fixture round-trip testで固定します。`E2E_PARAM_LIVE_SESSION=true`、`E2E_PARAM_POOL`、`E2E_SESSION_MANAGER_NAMESPACE`が必須で、作成した3 sessionは成功・失敗時とも削除します。

`api.session.acp-protocol-negotiation` は runner image と同じバージョンの実アダプターで initialize を検証します。

| アダプター | バージョン | プロトコル選択 | v1 client capability profile |
| --- | --- | --- | --- |
| `codex-acp` | 2.14.1 | v2、対応する拒否または v1 選択時に v1 へ再接続 | filesystem、elicitation、plan、session 拡張、AIR |
| `claude-agent-acp` | 0.117.1 | v2、対応する拒否または v1 選択時に v1 へ再接続 | filesystem、elicitation、plan、session 拡張、AIR |
| `pi-acp` | 0.0.36 | 初回から v1 | filesystem の読み書きと `terminal: false` |

Codex と Claude は実バイナリの v2・v1 handshake を検証します。拒否や v1 選択を返す fixture では、通常起動の `ccplant acp-server --negotiate-protocol` がプローブ用プロセスを回収してから別プロセスを v1 で初期化し、`/session` を公開することを検証します。v1 profile では `nativeSubagentSessions` を含む必須の AIR capability を確認します。session capability がない v2 応答では、セッションを作成したり HTTP を待ち受けたりする前に起動エラーになります。session capability がある v2 接続でのセッション操作は、下記の lifecycle シナリオで検証します。

`api.session.acp-pi-v1` は通常起動の実 `pi-acp` と Pi CLI（image では 0.84.2）を使います。一時ホームとループバックのモデル応答を使い、v1 初期化、設定変更、prompt、実ファイル読み取り tool call、その結果を使った応答、stdin の EOF による終了、再起動後の `session/load` と履歴再生、古い session ID から新規作成へのフォールバックを検証します。`--negotiate-protocol` あり・なしの両方で v1 initialize を一度だけ送ります。

negotiation と Pi v1 の両シナリオを preview で実行する場合は `E2E_PARAM_LIVE_SESSION=true`、`E2E_PARAM_POOL`、`E2E_PARAM_MANAGER_NAMESPACE` を指定します。ローカル実行では `E2E_PARAM_LOCAL_CCPLANT_BINARY` に対象バイナリの絶対パスを指定し、Node.js と表の実アダプター、Pi CLI を PATH に置きます。

`api.session.acp-v2-lifecycle` は、同じ adapter プロセスでの v2 negotiation と session 作成、未知フィールドを含む通知の永続化、SSE の再接続、重複した state と古い state の扱い、再起動時の resume、完全な load、途中までの replay の拒否、fork、close を模擬 adapter で検証します。モデル API は使いません。ローカルでは Node.js と `E2E_PARAM_LOCAL_CCPLANT_BINARY` に指定したバイナリを使用します。preview では `E2E_PARAM_LIVE_SESSION=true`、`E2E_PARAM_POOL`、`E2E_PARAM_MANAGER_NAMESPACE` が必要です。一時ファイルと作成したセッションはシナリオが削除します。

`api.session.acp-air-instructions-terminal` の Pi fixture は、v1 初期化後の config 変更、prompt と tool call 通知、再起動時の session/load も検証します。

`api.session.codex-hidden-model-effort`はPR専用poolで`gpt-5.6-sol`など明示された同梱hidden modelの実Codex ACP sessionを起動し、`GET /{sessionId}/session` が`reasoning_effort`の候補を公開することと、`session/set_config_option`で`high`へ変更できることを検証します。チャットメッセージは送信しません。`E2E_PARAM_LIVE_SESSION=true`と`E2E_PARAM_POOL`が必須で、モデルは`E2E_PARAM_MODEL`（既定`gpt-5.6-sol`）で指定でき、作成したsessionは成功・失敗時とも削除します。

`api.session.acp-compaction-visibility`はPR専用の永続化pool上で実Codex ACP sessionに`/compact`を送り、標準`compaction_update`が記録される一方、compaction summaryが`user_message_chunk`（画面上のYou）や`Compact conversation` synthetic tool callへフォールバックしないことを確認します。さらにsessionをsuspend/resumeし、復元後のtranscriptにも compaction の ID・状態・イベント内容と同じ表示境界が維持されることを検証します。`E2E_PARAM_LIVE_SESSION=true`と`E2E_PARAM_POOL`が必須で、課金turnを使用し、作成したsessionは失敗時も削除します。

`api.session.storage-tag-namespace`は、一時StorageとProfileを作成し、同じStorageがrepositoryタグごとに別のnamespaceへ解決されることをdry-runと実セッションのファイル同期で検証します。さらに最初のrepositoryでセッションを再作成し、以前のファイルが復元されることと、別repositoryのnamespaceが維持されることを確認します。チャットメッセージは送信しません。既定では`fly-dev` pool、`codex-acp`、公開repositoryの`ccplant/ccplant`と`ccplant/addons`を使います。コマンドから実行する場合は`E2E_PARAM_LIVE_SESSION=true`を指定し、必要に応じて`E2E_PARAM_POOL`、`E2E_PARAM_AGENT_TYPE`、`E2E_PARAM_REPOSITORY_A`、`E2E_PARAM_REPOSITORY_B`を上書きしてください。

`api.integration.storage-state-machine`は、一時Storageがready時だけdry-run attachとfile writeを許し、削除後はattach・writeを拒否してmetadataが復活しないことを直接検証します。実セッションやSession Managerは使用せず、作成したStorageは成功・失敗時とも削除します。

`api.integration.storage-file-tombstone`は、一時Storageの同一pathへ複数のPUTとDELETEを競合させ、server-assigned revisionが単調に進み、最終manifestがtombstoneへ収束し、遅延PUTが409で拒否されrevisionも値も復活しないことを直接検証します。実セッションは使用せず、作成したStorageは成功・失敗時とも削除します。

`api.integration.storage-broker-restart` は専用 Preview のみで実行します。下記の Storage 同期テストと同じ設定に加えて `E2E_PARAM_RESTART_SIGNAL` に未作成の一時ファイルの絶対パスを指定します。`Storage synchronized` の表示後、セッションを残して Preview API だけを再起動し、health の復帰を確認してから3分以内に指定ファイルを作成してください。テストは同じセッションで削除の受信と結果のアップロードを検証し、作成したセッション、プロファイル、Storage を削除します。呼び出し元で一時ファイルを削除してください。

`api.integration.storage-tombstone-consistency` は XSM-07 専用です。PR専用poolの実SessionへStorageをattachし、同期中に変更され続けるdirty local fileへremote tombstoneを競合させます。tombstoneがlocal fileを除去して同期workerがconvergence markerを公開すること、遅延PUTが拒否されること、manifestにtombstoneが残ること、Storage全体の削除後に同じprofileからattachできずmetadataが復活しないことを検証します。`E2E_PARAM_LIVE_SESSION=true`、`E2E_PARAM_POOL`が必要で、既定agentは`pi`です。session、profile、Storageは成功・失敗時ともcleanupします。

`api.integration.resource-transfer-state-machine` は一時custom Webhook、個人Settings Secret、session profileをuser scopeで作成し、未認可teamへのprofileコピー拒否、team scopeへのdry-runがコピーを作らず解除warningを返すこと、実行時に元profileと個人Secret参照を保持したまま新しいIDのteam profileを作成すること、team側コピーだけが個人Secret参照を外して他の設定を保持すること、Webhook作成時のwrite-only secretがread/transfer responseへ現れないことを検証します。対象認証ユーザーには専用team bindingが必要です。実sessionは起動せず、作成したWebhook、Settings Secret、コピー元・コピー先profileは成功・失敗時とも削除します。

`api.session.lifecycle-state-machine` はKubernetes Session Manager上で実セッションを1つ起動し、稼働、suspend、同一IDでのresume、deleteを経て、終了後のresumeが拒否されることを確認します。previewでは `E2E_PARAM_POOL` にPR専用の永続化対応poolを指定し、`E2E_PARAM_LIVE_SESSION=true` を設定してください。`E2E_PARAM_AGENT_TYPE` の既定値は `codex-acp` です。メッセージ送信は行わず、作成したセッションは失敗時も削除を試みます。

`api.session.profile-model-endpoint-key` はwrite-onlyの一時API keyを持つAnthropic互換Session Profileを作成し、provision JSONで接続オブジェクトからkeyが除外された後も、プロセス専用環境のkeyを使ってカスタム`endpoint_path`リレーを起動できることを実Sessionで検証します。既定のBase URLは`https://ai-gateway.lolipop.jp/anthropic`、pathは`/v1/messages`、modelは`anthropic/claude-sonnet-5-5`です。モデルへのメッセージ送信は行わず、生成したkey、profile、sessionはテスト内だけで使用・削除します。previewでは`E2E_PARAM_LIVE_SESSION=true`とPR専用poolを`E2E_PARAM_POOL`へ指定してください。

`api.session.restart-state-machine` はKubernetes Session Manager上の実セッションで、manual pauseがcheckpoint完了後に`paused`となること、同じIdempotency-Keyの再送がrevisionを進めないこと、restart中の別ownerを拒否すること、settings applyとconversation resume完了後だけ`ready`となることを検証します。previewでは `E2E_PARAM_POOL` にPR専用pool、`E2E_PARAM_LIVE_SESSION=true` を指定してください。メッセージは送信せず、専用sessionは成功・失敗にかかわらず削除します。

`api.session.restart-coordination` は XSM-08 専用シナリオです。同じ PR preview と同じ digest の Kubernetes Session Manager / provisioner に対し、checkpoint後のpauseとconfiguration revision/idempotency fence、suspend/resume/deleteの終端性、provision requestのowner/generation/stale completion、provisioner restart ID/readiness/exit retryを一つのcatalog runで合成します。`E2E_PARAM_LIVE_SESSION=true`、`E2E_PARAM_POOL`、private manager API/token、namespace、provisioner master token、digest付き`E2E_PROVISIONER_IMAGE`が必要です。さらに catalog parameter `session_manager_persistence_backend=volume`（直接実行時は `E2E_PARAM_SESSION_MANAGER_PERSISTENCE_BACKEND=volume`）を指定し、実際のDeploymentにも同じbackendが設定されていることを開始前に検証します。remote clusterでは `E2E_KUBECTL=/path/to/kubectl-wrapper` を指定できます（shell引数を含めず、実行可能ファイル1個を指定）。restart subtestはcheckpointの前提としてagentへmarker応答を依頼し、永続化されたassistant応答を確認してからpauseします。各subtestは固有fixtureを成功・失敗時ともcleanupします。

canonical PR preview の Session Manager は、workspace PVCとconversation checkpoint backendの両方を明示してinstallします。

```bash
ccplant session-manager install \
  --upstream "https://ccplant-pr-<PR>.example/api/v1" \
  --namespace "ccplant-pr-<PR>" \
  --release "xsm-08-pr-<PR>" \
  --persistence \
  --persistence-backend=volume \
  --registration-token-file /path/to/token
```

`api.session.context-template-state-machine` はKubernetes Session Manager上の実ACPセッションをsnapshot化し、templateが`ready`になった時点でsourceのstatus APIが200を返すことと、同じsnapshotから新しいsessionへ会話履歴を復元できることを確認します。previewでは `E2E_PARAM_POOL` にPR専用の永続化対応pool、`E2E_PARAM_LIVE_SESSION=true` を指定してください。`E2E_PARAM_AGENT_TYPE` の既定値は `codex-acp` です。課金されるチャットを1回送信し、source session、復元session、context templateは成功・失敗にかかわらず削除を試みます。

`api.session.workspace-save-restore` は Workspace 用 S3 が有効な Preview 専用 pool（#1212 の再現条件は session persistence 無効・volume なし）を `E2E_PARAM_POOL` に指定し、`E2E_PARAM_LIVE_SESSION=true` で実行します。`E2E_PARAM_AGENT_TYPE`（既定 codex-acp）で会話し、POST /sessions/:id/workspace の初回成功、一覧と旧 API での取得、元セッションの継続、context_template_id での会話復元を検証します。課金対象のプロンプトを2回送り、両セッションと Workspace の削除を試みます。

`api.session.source-clone` はKubernetes Session Manager上の実ACPセッションを `src_session_id` に指定して新しいsessionを起動し、自動作成されたworkspaceから会話履歴が復元されることと、source sessionが削除・template化されず稼働状態と会話を維持することを確認します。previewでは `E2E_PARAM_POOL` にPR専用の永続化対応pool、`E2E_PARAM_LIVE_SESSION=true` を指定してください。`E2E_PARAM_AGENT_TYPE` の既定値は `codex-acp` です。課金されるチャットを1回送信し、source session、clone session、workspaceは成功・失敗にかかわらず削除を試みます。

`frontend.session.source-clone-ui` は active session の操作メニューから「このセッションから新しく開始」を選び、複製元を残す案内が表示され、開始リクエストへ `src_session_id` が設定されることをブラウザUIで確認します。API応答はブラウザ内で固定し、実sessionは作成しません。復元処理とsource保持のlive確認は `api.session.source-clone` が担当します。

`api.auth.attempt-state-machine` は一時チームと操作別の短期トークンを作り、両プロバイダーの旧汎用権限・チーム専用トークンの拒否、失効、Manager 指定を確認します。Antigravity は入力専用トークンでテスト文字列を送り、取消後に拒否されることも検証します。 `E2E_PARAM_MANAGER_ID` で指定した PR 専用 Kubernetes Session Manager で Codex と Antigravity の認証 worker を起動し、challenge、同一資格情報に対する競合開始の拒否、キャンセル、別 ID での再試行、旧試行を再キャンセルしても新試行が維持されることを確認します。Codex は本人の最初の試行で旧 POST が進行中に pending、取消後に denied の status だけを返し、同じパスの GET が 404 になることを確認します。実行中は同じ本人の別の Codex 認証を開始しないでください。対象 API には worker から到達可能な callback base URL が必要です。テストは外部プロバイダーにログインせず、作成した試行は失敗時もキャンセルします。preview のストアに残る終端試行レコードは環境の後片付けで確認してください。
`E2E_PARAM_AUTH_CHALLENGE_FIXTURE=true` の場合は `E2E_PARAM_MANAGER_NAMESPACE=ccplant-pr-<PR番号>` を指定し、当該試行の Pod 内でテスト用 challenge を通知します。worker の資格は Pod 外に取り出しません。

`api.auth.token-state-machine` は personal API tokenを短い期限付きで作成し、期限前だけ認証できること、期限到達後は拒否されること、別tokenを明示revoke/deleteした後に反復しても再受理されないことを検証します。実sessionやSession Manager poolは使用せず、作成したtokenは成功・失敗時とも削除します。

Antigravity CLI の外部ログイン待ちから状態遷移を切り離す場合は、`E2E_PARAM_AUTH_CHALLENGE_FIXTURE=true` と `E2E_PARAM_MANAGER_NAMESPACE=ccplant-pr-<PR番号>` を指定します。このモードは `kubectl wait` と `kubectl exec` で、その試行専用 Pod の中からログイン不要の challenge を callback に送ります。実 worker と同じ試行 ID と Pod 内の callback token を使い、token を Pod 外に取り出しません。対象 namespace の Pod の読み取りと exec が必要です。Codex は実 worker の challenge を使います。

workerを介さず直接実行する場合は、実セッションの起動を明示的に許可します。

`api.session.profile-roles` は隔離 Kubernetes 環境で入れ子のロールを作成し、プロファイルに割り当てたうえで実セッションを起動します。Pod 内の API ブローカーを通じ、ポリシーが許可する二つの読み取り操作のうち、ロールに含まれる一覧取得が 200、含まれない詳細取得が 403 になることを確認します。ロールとセッションの管理権限を持つテスト用認証情報、`E2E_TARGET_API_URL`、`E2E_PARAM_LIVE_SESSION=true`、`E2E_PARAM_KUBE_CONTEXT`、`E2E_PARAM_KUBE_NAMESPACE` が必要です。作成したリソースは終了時に削除します。

`api.session.native-state-machine` は Linux の検証ホストで専用の Native Session Manager と実 provisioner を起動します。HTTP fixture をエージェントとして使い、session 管理ログが `state/sessions/<id>/runtime/provisioner.log` から取得できること、稼働時の socket 転送、終了状態の保存、終了中の転送拒否、daemon の強制再起動後にプロセスグループ、状態ディレクトリ、route が消えることを確認します。課金されるチャットや親 API のリソース作成はありません。preview の完全な version を `E2E_NATIVE_EXPECTED_VERSION` に、同じ preview image から取り出した実行ファイルを `E2E_NATIVE_CCPLANT_BINARY` に指定し、`E2E_TARGET_API_URL` と `E2E_PARAM_LIVE_SESSION=true` を設定します。テストは preview の health と実行ファイルの version が指定値と一致することを検査します。検証用 daemon はループバックにだけ bind し、テストがプロセスと一時ディレクトリを削除します。

```bash
E2E_PARAM_LIVE_SESSION=true \
E2E_PARAM_AGENT_TYPE=claude-acp \
go test -tags=e2e -v ./scenarios/api -run '^TestSessionPersistenceSuspendResume$' -count=1 -timeout 8m
```
`api.integration.webhook-profile-roles` は `E2E_PROXY_SERVER_BINARY` の実 API を一時 SQLite、Redis、GitHub API fixture で起動します。PATH に `redis-server` が必要です。署名付き push のスキップと PR closed による起動を確認し、割り当てに保存されたセッション用ロールを検証します。実ランナーは起動せず、プロセスと一時 DB は終了時に破棄します。

`api.integration.webhook-delivery-state-machine`は認証元を`none`にしたGitHub webhookからPR専用poolへ実セッションを1つ作成し、payloadのsender metadataが`credential_source=github_sender`を付与しないことを確認します。同じ`X-GitHub-Delivery`を再送しても同一session IDが返り、delivery countが1かつ終端が`processed`のままであることも確認します。`E2E_PARAM_LIVE_SESSION=true`と`E2E_PARAM_POOL`が必要です。作成したsessionとwebhookは成功・失敗にかかわらず削除を試みます。

`api.integration.webhook-reuse-status`はPR専用poolへ実セッションを1つ作成するcustom Webhookを2回配送し、1回目のsessionがidleの`active`へ到達した後、2回目が同じsession IDを再利用して配送応答直後の検索statusを`running`として公開することを確認します。`E2E_PARAM_LIVE_SESSION=true`と`E2E_PARAM_POOL`が必要で、`E2E_PARAM_AGENT_TYPE`の既定値は`pi`です。作成したsessionとWebhookは成功・失敗にかかわらず削除します。

その他のシナリオは実セッション起動、課金されるチャット、スケジュール発火、Webhook配送、Slack送信を実行しません。
`frontend.session.progress-state-machine` はブラウザ上の実UIに対してsession作成APIとstatus SSEだけを決定的に置換し、作成中から完了への表示、SSE切断後の再接続、newerな`active`の後に届くold `error`の拒否を直接観測します。外部sessionは作成しません。
必要な機能が無効化されている環境や権限不足はskipせず失敗として報告します。
通常の`go test ./...`はネットワークシナリオを実行せず、helperとcatalogの整合性を検証します。

操作画面または`POST /api/v1/runs`で、対象のAPI URL、Frontend URL、認証方式（なし・Bearer・API key）を実行ごとに指定します。認証値はSQLite、run、event、ログへ保存されません。APIプロセスの一時メモリからworkerのclaim時に一度だけ渡され、直後に削除されます。5分以内にclaimされない場合も削除してrunをキャンセルします。API再起動やclaim時の通信断では復元できないため、認証情報を再入力して新しいrunを作成してください。

`api.session.provisioner-server-state-machine` は PR 専用 namespace に一時 Pod と ConfigMap を作成します。`E2E_SESSION_MANAGER_NAMESPACE` にその namespace、`E2E_PROVISIONER_IMAGE` に preview API の digest 付き image を指定します。kubectl の context には、この namespace 内で Pod と ConfigMap の作成・削除、Pod の読み取りと exec が必要です。実 provisioner と決定的な Unix socket 応答を返す子プロセスで、同一 restart ID の同時要求、旧プロセスの停止、新 ID の ready、ready 直後の接続を検証します。外部エージェント認証やチャット課金は発生しません。

`api.session.server-binary-split` は preview の2つの digest 付き image を一時 Pod で検証します。`ccplant-api` には CGO 動的リンクされた `ccplant-server` だけが存在して `kv-store` を公開し、`ccplant` image には静的 `ccplant` だけが存在して worker / Session Manager を公開します。`E2E_SESSION_MANAGER_NAMESPACE`、`E2E_API_IMAGE`、`E2E_CCPLANT_IMAGE` が必要です。

`api.session.executor-cancellation` は preview の digest 付き ccplant image を一時 Pod で起動し、監査ソケット未設定のコマンドは拒否され、監査を明示的に無効化すると executor 経由で実行できることを確認します。テスト用の Unix HTTP 監査先から保存応答を返すと、executor 経由で TERM を無視する親子プロセスを実行します。executor client へ SIGTERM を送った後に client と process group 内の全 PID が停止することを確認します。`E2E_SESSION_MANAGER_NAMESPACE` と `E2E_CCPLANT_IMAGE` が必要です。

`api.session.acp-filesystem-callbacks` は preview の digest 付き ccplant image と決定論的な ACP v1 fixture agent を一時 Pod で起動し、`fs/read_text_file` / `fs/write_text_file` の `sessionId`・`content`・行範囲 wire 形式、active session 所有権、絶対 path、workspace 外 path と symlink escape の拒否を検証します。`E2E_SESSION_MANAGER_NAMESPACE` と `E2E_CCPLANT_IMAGE` が必要で、fixture の Pod と ConfigMap は成功・失敗時とも削除します。

`api.integration.postgres-encrypted-secondary-chart` は Kubernetes または encrypted libSQL を primary として API の Helm chart をレンダリングし、PostgreSQL secondary の環境変数が生成されることと、接続先が未設定ならスキーマ検証で拒否されることを確認します。PATH 上の Helm または `E2E_HELM` に指定した実行ファイルを使用します。クラスタにリソースは作成しません。

`api.integration.postgres-encrypted-migration` は PR 専用 namespace に一時 PostgreSQL と preview API image の検証 Pod を作成します。旧 PostgreSQL の通常テーブルと、改名前後のパーティションから独立したリソーステーブルへ移行し、旧親テーブルの削除と既存行の保存を確認します。共用 Secret テーブルにある Session Context Template の行が、版・所有スコープ・値を保持したまま専用テーブルに移ることも確認します。既存の GitHub lease に対して、ネームスペースとセッションハッシュで複合インデックスを使えることを実行計画で確認します。異なるローカル鍵を使って `libsql-encrypted -> postgres-encrypted -> libsql-encrypted` を移行・照合し、PostgreSQL の raw 行が平文ではなく destination key ID を持つ envelope であることを確認します。`E2E_SESSION_MANAGER_NAMESPACE` と digest 付き `E2E_API_IMAGE` が必要で、Pod、Service、fixture Secret は成功・失敗時とも削除します。

`api.integration.postgres-database-migration` は一時 PostgreSQL と preview API image で database モードの COPY、異なる鍵での KV 照合、利用量とセッション統計の移行を検証します。環境変数と fixture の cleanup は encrypted migration シナリオと同じです。

`api.integration.postgres-encrypted-session` は Fly preview API が `postgres-encrypted` を primary、`libsql-encrypted` を rollback secondary として稼働する環境を対象にします。API経由で作成した一時Settings Secretの raw PostgreSQL行が指定key IDの暗号化envelopeで平文を含まないことを確認し、そのSecretを選択したprofileからPR専用poolへ実Sessionを起動して、env、相対pathのfile、`ccplant client get-secret` の3経路で同じ値を利用できることを検証します。`E2E_PARAM_LIVE_SESSION=true`、`E2E_PARAM_POOL`、`E2E_PARAM_POSTGRES_NAMESPACE`、`E2E_PARAM_POSTGRES_KEY_ID` と、Fly private networkへproxyされた接続URLをsecret環境変数 `E2E_POSTGRES_DATABASE_URL` で指定します。Session、profile、Secretは成功・失敗時とも削除します。

`api.session.restart-recovery` は対象 Preview の ccplant-server を `E2E_PROXY_SERVER_BINARY` に指定します。ローカルの GitHub fixture と一時 SQLite・Redis を使い、担当が停止した一時停止・再起動処理の復旧を実 API で検証します。

`api.session.provisioning-lifecycle-coordination` は XSM-04 専用シナリオです。同じ PR preview と同じ digest の Kubernetes Session Manager / provisioner image に対し、session の suspend/resume/delete、provision request の競合 claim・owner/generation・replacement・stale completion、provisioner の restart ID・AgentAPI probe・process exit/retryを一つの catalog run で検証します。`E2E_PARAM_LIVE_SESSION=true`、`E2E_PARAM_POOL`、private manager API/token、namespace、provisioner master token、digest 付き `E2E_PROVISIONER_IMAGE` が必要です。外部agent認証と会話応答を検証対象から分離するため既定agentは`pi`で、各 subtest は固有 fixture を作り、成功・失敗時とも独立して cleanup します。

## 手動プレビューのライフサイクル

`bash e2e/scenarios/preview/manual-lifecycle.sh <full-commit-sha>` は PR を
作らずに一意の ID で環境を配備し、API のバージョンと削除ワークフローの完了を
確認します。配備と削除を dispatch できる GitHub CLI 認証が必要です。両リポジトリの
`main` に手動入力が存在することを確認してから環境を作り、途中で失敗した場合も
同じ ID の削除を試みます。

`api.settings.pi-profile-output-limit` は個人用の一時 Session Profile に Pi のコンテキスト長と出力上限を保存し、コンテキスト長を超える値の拒否と、null による上限の解除を確認します。外部モデルには接続せず、作成した Profile は終了時に削除します。

`api.integration.postgres-encrypted-primary-chart` は PostgreSQL primary の単独構成、libSQL secondary を使う切り戻し構成、旧形式をレンダリングします。PostgreSQL セッション集計では認証トークンを省略し、接続先のない KV 構成ではスキーマ検証が失敗することを確認します。PATH 上の Helm または `E2E_HELM` を使います。

`api.integration.postgres-remote-cutover` は `E2E_KV_SERVER_BINARY` の `ccplant-server` と `E2E_BROKER_LIBSQL_BINARY` の `sqld` を使います。preview では対象 API image からバイナリを取り出して指定します。KV と統計を別々の HTTP libSQL から PostgreSQL へコピーし、11 秒待つ統計 COPY、ロールバック、CLI 出力の秘密情報の非表示を検証します。同じ PostgreSQL を primary とした API を起動し、Session Manager の作成と取得を確認します。PATH に `initdb`、`postgres`、`pg_ctl`、`redis-server` が必要です。テスト専用プロセスと一時データを使います。

`api.integration.frontend-webhook-ip-access` は Helm で生成した frontend-proxy
の設定をローカルの nginx で起動し、全体拒否、webhook の公開・CIDR 制限、
信頼済みプロキシ経由の IP 判定を確認します。PATH に `helm` と `nginx` が
必要です。HTTP の転送先にはローカル fixture を使います。認証やリモートの
リソース作成は不要です。

`api.session.slack-web-api-proxy` は preview の Session Pod から Slack の `auth.test` を Unix ソケット経由で呼び出し（curl の GET とフォーム POST、Node の GET）、ダミーの Bot トークンに対する Slack の応答が返ることを確認します。続いてプロファイルから汎用転送の許可を外し、同じセッションで 403 を確認します。Slack への投稿は発生しません。 `E2E_PARAM_LIVE_SESSION=true`、専用の `E2E_PARAM_POOL`、`E2E_PARAM_MANAGER_NAMESPACE` が必要です。作成したセッション、プロファイル、シークレットは終了時に削除します。

`api.auth.credential-permissions` は本人の資格情報のメタデータ取得と一時チームの資格情報の作成・取得・削除、個人への越境拒否、旧権限だけの新規トークンの拒否、失効を確認します。作成した資格情報・トークン・チームは終了時に削除します。
`api.auth.sandbox-policy-permissions` は個人ポリシーで作成・一覧・取得・更新・Profile 割当を個別に許可し、汎用権限、Domain 参照、失効済みトークンを拒否することを確認します。一時 Profile、Policy とトークンを削除します。`api.auth.sandbox-domain-team-scope` は Policy のチーム越境も検証します。

`api.auth.slack-identity-permissions` は未連携の専用 Preview 主体で一時カスタム連携を作成し、操作別トークンの許可・拒否、Settings の非開示、ワークスペース・メンバー・接続の変更競合、解除と失効を確認します。既存連携があれば中断し、自分で作成した連携とトークンを削除します。実 Slack への送信、Worker 資格情報、セッション起動は不要です。

`api.session.one-time-secret` は専用 Preview の pool と live_session=true で実行します。使い捨ての個人セッションで自動生成した値だけを消費し、v19 の権限分離、越境拒否、再認可時の有効期限上限と二重更新、トークン失効を確認します。

`api.auth.scia-google-status` は個人トークンを発行できる GitHub 認証で短期トークンを2つ作成し、SCIA の新旧照会と認可 URL 発行・解除の権限拒否を確認して削除する。SCIA 無効でも実行可能。

`frontend.settings.scia-google-status` はブラウザー内で一覧 API を差し替え、無効・未接続・接続済みの表示を確認する。Google への接続や設定変更は行わない。

### api.auth.google-connection-permissions

専用 Preview で一時的な管理者・一般ユーザー、各トークン、ログイン画面に表示しない架空の Google 接続を作成する。旧権限の拒否、管理者要件、本人の連携開始、接続無効化、state の再利用拒否、トークン削除後の拒否を検証する。実在ユーザーは連携しない。無効化後にダミーのコードで callback を呼び、外部交換前に拒否されることを確認する。作成した主体、接続、トークン、ユーザーは終了時に削除する。

`api.settings.team-membership` は管理者認証でテスト専用ユーザーとチーム、短期トークンを作成し、直接付与、ロール変更、競合、解除時のチームスコープとトークン失効を確認します。GitHub の所属や外部サービスを変更せず、テスト後に作成データを削除します。

`api.settings.system-settings-grant` は専用 Preview の管理者で一時トークンを発行し、参照・履歴一覧・更新の分離、失効、版競合を確認します。実環境の設定を保存しないよう更新には一致しない基底版を使用します。

### api.session.native-isolation

親 API 役が同じストレージの別々のパスを `.agents/skills` と `.memory` に割り当てます。隔離環境で両方を読み書きし、親への同期を確認してからセッションを削除します。新しいランナーで再作成し、更新後の内容を復元できることを確認します。同期は10秒間隔で、削除時点で未同期の変更は復元できません。

Linux 6.8 の Ubuntu preview 専用です。テストは実際の helper、非特権 Native Manager、provisioner を起動し、テスト実行ファイルをエージェントとして使います。2 セッション間のデータ、環境変数、UID、名前空間、tmpfs、通信の分離、権限、ツールの読み取り専用マウントを検証します。削除時に setsid した子の終了と cgroup の消滅を確認し、同じ UID で新規セッションを作成してデータが残っていないことを検査します。接続用トークンは毎回生成し、外部 API や課金サービスには接続しません。

ビルド環境の `e2e/` で `CGO_ENABLED=0 go test -tags=e2e -c -o native.test ./scenarios/api` を実行します。同じリビジョンの preview 用 ccplant、backend の `CGO_ENABLED=0 go build ./cmd/native-helper` の成果物、native.test を、PR 専用の短い絶対パス `$work`（実行可能な /run 配下、noexec の場合は /var/lib/ccplant-pr-<番号>-test-...）に配置します。ディレクトリと実行ファイルは root 所有 0755 とし、祖先も root 所有で group/other 書き込み不可にします。実行直前に preview の GET /health の JSON 応答を root 所有 0644 の `$work/health.json` に保存し、完全な期待バージョンを `$version` に指定します。テストはこの応答の status と version、ccplant --version を照合します。対象ホストに Go は不要です。

`delegated-cgroup-v2` は cpu、memory、io、pids を委譲できる使い捨て systemd unit を必要とします。管理用の `$manager` とセッション用の `$first`、`$first + 1` は互いに異なる未使用の予約済み UID/GID（10000 以上）を選びます。ユーザー作成は不要です。root で次のように実行します。

```bash
systemd-run --wait --pipe --collect --unit="pr${pr}-native-$$" \
  -p Delegate=yes -p PrivateNetwork=yes -p RuntimeMaxSec=210 \
  --setenv=E2E_PARAM_LIVE_SESSION=true \
  --setenv="E2E_NATIVE_WORK_DIR=$work" \
  --setenv="E2E_NATIVE_CCPLANT_BINARY=$work/ccplant" \
  --setenv="E2E_NATIVE_HELPER_BINARY=$work/native-helper" \
  --setenv="E2E_NATIVE_EXPECTED_VERSION=$version" \
  --setenv="E2E_NATIVE_MANAGER_UID=$manager" \
  --setenv="E2E_NATIVE_FIRST_UID=$first" \
  "$work/native.test" -test.v -test.run='^TestNativeIsolation$' -test.timeout=3m
```

テストは unit 内に driver と pool を作り、一時状態を終了時に削除します。systemd が unit 内の残存プロセスと cgroup を回収します。タイムアウト時の残存ファイルを含め、実行後は配置した PR 専用ディレクトリを破棄してください。

### api.session.native-isolation-darwin

外部接続を切った使い捨て macOS 検証機専用です。実ユーザーのデータ、認証情報、稼働中のサービスがない環境で実施します。root 管理下で、この試験専用の未使用・未登録の数値 UID/GID ペアを 3 組予約します。各組は UID と GID が同じ値で、管理用の `$manager` とセッション用の `$first`、`$first + 1` は互いに異なる 10000 以上の値とし、65534 は使いません。他の試験と共用しないでください。

同一リビジョンのリポジトリルートで対象の CPU に合わせてビルドします。以下は Apple Silicon 用です。Intel では `GOARCH=amd64` に変更します。

```bash
export CGO_ENABLED=0 GOOS=darwin GOARCH=arm64
(cd backend && mise x go@1.26.11 -- go build -o ccplant ./cmd/ccplant &&
 mise x go@1.26.11 -- go build -o native-helper ./cmd/native-helper)
(cd e2e && mise x go@1.26.11 -- go test -tags=e2e -c -o native.test ./scenarios/api &&
 mise x go@1.26.11 -- go build -o isoprobe ./cmd/native-isolation-probe)
```

検証機の `/private/var/ccplant-e2e/` に `ccplant`、`native-helper`、`native.test`、`isoprobe` を配置します。ディレクトリとファイルは root 所有の 0755、祖先も root 所有で group/other 書き込み不可とし、シンボリックリンクや書き込みを許可する ACL を使いません。root シェルで予約した値を指定して実行します。

```bash
umask 022
/usr/bin/env -i PATH=/usr/bin:/bin E2E_PARAM_LIVE_SESSION=true \
  E2E_NATIVE_DISPOSABLE=reserved-uid-gid \
  E2E_NATIVE_MANAGER_UID="${manager:?}" E2E_NATIVE_FIRST_UID="${first:?}" \
  /private/var/ccplant-e2e/native.test -test.v -test.count=1 \
  -test.run='^TestNativeIsolationDarwin$' -test.timeout=4m
```

試験は実際の helper、非特権 Native Manager、provisioner を起動し、専用の `isoprobe` を `tools/bin/isoprobe` にコピーし、コマンドラッパー経由で Unix ソケット上の模擬エージェントとして実行します。接続トークンは毎回生成します。同一所有者の A/B 間で HOME、TMPDIR、作業ディレクトリのマーカーを照合し、相手の絶対パスの読み書き、相手プロセスへのシグナル権限確認、ホストのループバックへの接続が拒否されることを検証します。A の削除後、setsid した子を含むプロセスと作業領域の消滅、B の応答、A の UID を再利用した C に古いマーカーがないことを確認します。

前提条件や sandbox の検証に失敗すると試験も失敗します。trusted モードへの切り替えはありません。終了時にセッション、起動したプロセス、一時領域を回収します。helper の恒久ロックは保持します。回収失敗やタイムアウト時は対象の UID/GID を再利用せず、隔離された作業領域と helper の管理記録を保全してください。

`api.session.native-runner-cycle` は Linux 上で `E2E_NATIVE_CCPLANT_BINARY` と `E2E_PARAM_LIVE_SESSION=true` を使用します。ローカルの親 API 役が最初の登録を失効させ、実際の Native Manager と provisioner でテスト用エージェントを2回起動・削除します。外部モデルや既存のプールは使用しません。

`api.session.native-three-sessions` は E2E_PARAM_LIVE_SESSION=true、E2E_PARAM_POOL、E2E_PARAM_MANAGER_ID、E2E_PARAM_SESSION_PROFILE_ID を指定します。管理者権限で対象の Native Manager と Runner を確認し、個人プロファイルで実セッションを3件起動します。全件の稼働中にそれぞれの /status 応答を確認し、作成した3件を削除して Runner の紐付けが消えることを確認します。

`api.session.native-runner-restart` は Linux で `E2E_NATIVE_CCPLANT_BINARY` と
`E2E_PARAM_LIVE_SESSION=true` を指定します。ローカルの親 API 役と実デーモンを使い、
待機中の強制終了後に同じ ID・認証情報で割り当てを受けること、稼働中の強制終了後も
元の provisioner と経路が生きていること、削除後に別のランナーを使えることを検証します。
外部 API は使用せず、プロセスと一時ディレクトリを終了時に回収します。

### Supplier 無効化時の Runner 回収

`api.settings.runner-authorization` はシナリオ専用の Supplier を無効化し、待機 Runner のポーリングが 204 → 403 → Manager heartbeat 後に 401 となることを検証します。作成した Runner、Supplier、Pool、Manager は終了時に削除します。

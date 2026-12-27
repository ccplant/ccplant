# System 所有と管理設定の認可（#1040）

## 所有と認証

`authzscope.ResourceScope("system", "", "")` だけが明示的な共有所有を表す。所有者欠落・不明な種別・ユーザー ID やチーム ID との併記は System に変換しない。スコープの一致だけでは許可しない。個人・チーム向けの旧形式の解決は従来どおり。

管理経路は従来の `RequirePermission(admin)`（管理者ロールまたは明示 admin）を維持する。認証時に同じ条件を専用フラグに保存し、操作別権限も固定する。共有リンク、実行トークン、内部 URL、主体の欠落は管理権限を与えない。所属だけではアクセスできず、チームトークンにも同じ管理条件が必要。失効・ロールの変更は次回認証時に反映し、処理中は同一の認証スナップショットを使う。キャンセル、別リクエスト、WithoutPrincipal は拒否する。

v25 未満の API トークンは未知だった操作名を除去し、従来 admin を持つものだけに 3 操作を展開する。ローカルユーザーのトークンも admin がなければ管理者ロールが付かない。v25 以降は admin に加えて操作を明示する。対話ログインの管理者には各操作を許可する。復元は TestSystemSettingsPermissionVersion、管理者条件は TestSystemSettingsNamedAdmin で検証する。

## 登録入口と取得・確定の対応

|入口と主体|操作・対象|判定箇所と検証|
|---|---|---|
|router.go GET /admin/system-settings、管理者|system_settings:read、現在または指定した版|AuthorizeSystemSettings → loadCurrent / loadVersion。TestAdminSettingsControllerVersionsAndMasksSecrets|
|同 GET /admin/system-settings/versions、管理者|system_settings:list_versions、履歴の版と日時のみ|listVersions。TestAdminSettingsControllerListsVersionsNewestFirst|
|同 PUT /admin/system-settings、管理者|system_settings:update、基底版を指定し現在の秘密値の省略分を内部で保持|loadCurrent → commit。TestSystemSettingsEncryptedCAS、TestSystemSettingsBoundary|
|server.go 起動、認証・設定既定値の取得|API は起動時の基底設定を取得|runtimeReader.Current → currentConfig。TestSystemSettingsServiceMatrix|
|server.go / session_manager_runtime.go で注入する Session Manager|基底設定、Agent 既定値の取得|SessionManager → Current / AgentDefaults。TestSystemSettingsServiceMatrix|
|server.go 通知サービス|通知 URL の取得のみ|NotificationURLResolver → notificationURL。TestSystemSettingsServiceMatrix|

保存先は専用テーブル agentapi_system_settings。旧行は予約キー、Secret の名前・種別、版、名前空間が一致する場合にだけ専用レコードとして扱う。別所有者や矛盾するラベルは拒否する。新規行には system ラベルも保存する。SQL は不変版の作成と head の CAS を一括実行する。Kubernetes 直接利用では同じ版の作成競合と resourceVersion で保護し、複数オブジェクト間の原子性はない。運用上の移行・バックアップは既存の管理経路を維持する。

実行時の管理設定オーバーレイは従来どおり無効。Provider は KV ハンドルを保持せず、Reload、Start、Apply は永続化や設定変更をしない。信頼した起動経路でサービスごとに読取口を渡し、呼出しごとに専用の許可証を発行する。Worker、Slack Worker は管理者の認証情報が併存しても拒否する（TestSystemSettingsRejectsWorkerEvenWithAdminContext）。Webhook、コールバック、非同期ジョブに管理設定の取得・変更経路はない。

## 検証方法

- `bash verification/scope_authorization/verify.sh` で共通判定と既存互換を確認。
- `bash verification/system_settings/verify.sh --mutations` で操作、リクエスト、対象、所有、管理者条件、主体、サービス、版のガードを個別に破壊し、Bound の反例を確認。Init は操作の指定、Use は取得・確定時の照合、ConcurrentWrite は競合する版の進行を表す。管理経路では対象が名前空間と版、内部経路では Provider インスタンス。認証方式と KV の実装は Go テストで確認する。
- 専用 Preview の api.settings.system-settings-grant は短命トークンで両条件の独立性、参照・一覧、更新の競合、失効を検証する。実環境の設定を保存しない。旧版復元と正常保存は隔離した Go テストで検証する。

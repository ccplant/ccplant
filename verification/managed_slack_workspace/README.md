# 管理対象 Slack Workspace の認可と検証（#1017）

管理対象は System 所有の単一接続。Team 所属・管理者ロールによる登録権限はない。個人向けの公開入口は本人設定の連携チャレンジに限る。従来どおり旧版は InheritLegacySlackIdentityPermissions の復元条件を維持し、新版は slack_identity:link が必要。公開操作の追加がないためトークン版は変更しない。

|入口と従来の条件|取得・確定時の照合|検証|
|---|---|---|
|本人のチャレンジ、Worker の ID 参照|SlackLink または SlackWorker から ManagedWorkspaceRead を発行。ManagedSlackWorkspaceID は設定、保存値、auth.test の順で解決し返却前にも照合|TestManagedWorkspaceReadRequiresPersonalLink、TestManagedSlackWorkspaceAuthorization、TestSlackIdentityPermissions|
|SlackWorker の初回登録|ManagedWorkspaceRegister を Register で再照合。設定済み ID と同値のみ再試行可能。異値の先着競合は拒否|TestManagedSlackWorkspaceConcurrentFirstRegistrationConverges、TestSlackWorkerAuthorizationBoundary|
|連携完了・Home の本人解決|ManagedWorkspaceComplete は Workspace・会員・イベント、ManagedWorkspaceHome は Workspace・会員を現在値と照合。チャレンジ消費は slack_identity モデル参照|TestSlackWorkerAuthorizationBoundary の異なる Workspace、正常完了、再送と解除|
|Worker の Bot 割当・配信|従来の Bot 許可、必要な本人連携と割当照合を維持し、共用接続には ManagedWorkspaceDispatch で Bot・会員・Workspace を要求。独自資格情報の Bot は個別接続に従う|TestManagedWorkspaceWorkerGrant、Slack Worker のスコープテスト|
|Socket Mode とチャンネル名取得・保存|auth.test 成功後の接続とイベントを照合。channelRead と channelWrite を分離し、接続失効と資格情報の一致を返却・書込時にも確認|TestManagedSlackChannelScope、TestManagedSlackRevokedDuringFetch、SocketWorker テスト|

agentapi_managed_slack_workspaces と agentapi_slack_channel_caches の専用テーブルを維持。旧キャッシュのチャンネル ID 単独キーには所有元の証拠がないため再取得する。新キーには Workspace、Bot、接続ユーザー、資格情報に由来するダイジェストとチャンネル ID を使う。

verify.sh は TLC で初回登録と競合を Register、許可証取得を Issue、照合条件の喪失を Invalidate、返却・書込を Commit として検査する。Bound は上書きと越境・失効後の成功を禁じ、PermitCurrent は条件を満たす要求の許可を検査する。各ガードを単独で外す 10 通りで反例を確認する。実際の資格情報や外部送信はモデルに含めない。

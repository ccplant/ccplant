# ステートマシン一覧

この文書は、コード上に明示的または暗黙的に存在するステートマシンを、形式検証へ段階的に移すためのバックログである。

ここでいうステートマシンは、状態によって次に許可される操作や振る舞いが変わるものを指す。HTTP ステータス、単なる表示用フラグ、状態を持たない種別 enum は対象外とする。

## 進め方

各項目を一度にモデル化せず、次の順序で個別に扱う。

1. 実装から状態、イベント、ガード、遷移を抽出する。
2. 安全性と活性の不変条件を定義する。
3. TLA+ など、対象に合う検証手段で最小モデルを作る。
4. 実装のテストケースとモデルのトレースを対応付ける。
5. 検証済み範囲、抽象化した範囲、未検証範囲をこの文書へ記録する。

優先度は、`P0` が分散競合や重複実行に直結するもの、`P1` が永続リソースのライフサイクル、`P2` が局所的または終端状態中心のものを表す。

## 一覧

| ID | ステートマシン | 主な状態 | 優先度 | 検証状況 |
|---|---|---|---|---|
| SM-01 | Session runner allocation | `pending`, `leased`, `claimed`, `running`, `completed`, `failed` | P0 | 実装済み (`verification/session_runner_allocation`) |
| SM-02 | Session runner | `idle`, `claiming`, `running`, `offline`, `draining` | P0 | 実装済み (`verification/session_runner_lifecycle`) |
| SM-03 | Session allocation request | `pending`, `allocating`, `assigned`, `error` | P0 | 実装済み (`verification/session_allocation_request`) |
| SM-04 | Session 本体 | `creating`, `starting`, `active`, `running`, `suspending`, `suspended`, `resuming`, `terminating`, `terminated`, `stopped`, `unhealthy`, `error`, `timeout`, `unknown` | P0 | XSM-03/XSM-05 合成検証済み (`verification/session_route_convergence`, `verification/scheduled_session_admission`) |
| SM-05 | Session route | `templated`, `starting`, `active`, `running`, `suspended`, `resuming`, `terminating`, `delete_failed`, `terminated`, `error` など | P0 | XSM-03 合成検証済み (`verification/session_route_convergence`) |
| SM-06 | Provision request | `pending`, `claimed`, `provisioning`, `ready`, `error` | P0 | 実装済み (`verification/provision_request`) |
| SM-07 | Provisioner server | `pending`, `provisioning`, `ready`, `error` と内部 `phase` | P1 | 実装済み |
| SM-08 | Native session | `starting/provisioning`, `running`, `terminating`, `stopped`, `error` | P1 | 実装済み (`verification/native_session`) |
| NS-01 | Network sandbox enforcement | `sidecar-starting`, `policy-pending`, `policy-applied`, `untrusted-running`, `ready`, `error` | P0 | 実装済み (`verification/network_sandbox_lifecycle`) |
| SM-09 | Schedule | `active`, `paused`, `completed` と pending execution | P1 | XSM-05 合成検証済み (`verification/scheduled_session_admission`) |
| SM-10 | Codex/Antigravity 認証試行 | `starting`, `waiting_for_user`, `authorized`, `denied`, `failed`, `cancelled` | P1 | 実装済み（[形式検証](../verification/auth_attempt)、専用E2E） |
| SM-11 | Session secret | `registered`, `authorized`, `consumed`, `expired/deleted` | P1 | 実装済み (`verification/session_secret`) |
| [#1020](https://github.com/ccplant/ccplant/issues/1020) | 個人 API キー | 未発行、発行済み、失効済み | P1 | [形式検証](../verification/personal_api_key)、専用 E2E、[PR #1042](https://github.com/ccplant/ccplant/pull/1042) |
| SM-12 | Storage | `pending`, `ready`, `deleting`, `error` | P1 | 実装済み |
| SM-13 | Session context template | `preparing`, `ready` | P1 | 実装済み（[形式検証](../verification/session_context_template)、専用E2E） |
| SM-14 | Notification | `pending`, `delivered`, `failed`, `clicked` | P1 | 実装済み（形式検証・変異検査・専用回帰） |
| SM-15 | Webhook 設定 | `active`, `paused` | P2 | 実装済み（[形式検証](../verification/webhook_config)、変異検査、専用E2E） |
| SM-16 | Webhook delivery | `processing` -> `processed`, `skipped`, `failed` | P2 | 実装済み（[形式検証](../verification/webhook_delivery)、専用E2E） |
| SM-17 | SlackBot 設定／接続 | `active`, `paused` および接続ライフサイクル | P2 | 実装済み（[形式検証](../verification/slackbot_connection)、変異検査、専用E2E） |
| SM-18 | User | `active`, `inactive`, `suspended` | P2 | 実装済み（[形式検証](../verification/user)、変異検査、専用E2E） |
| SM-19 | API token／share／execution token | `valid`, `expired`, `revoked/deleted` | P2 | 実装済み（[形式検証](../verification/token_lifecycle)、変異検査、専用E2E） |
| SM-20 | Storage file tombstone | `present`, `deleted` と revision | P1 | 実装済み（[形式検証](../verification/storage_file_tombstone)、変異検査、専用E2E） |
| SM-21 | ACP tool call／plan entry | `running`, `success`, `error`, `cancelled` など | P2 | 実装済み（[形式検証](../verification/acp_lifecycle)、専用E2E） |
| SM-22 | Frontend の作成進捗／SSE 接続 | 作成ステップ、`connecting`, `connected`, `stable`, `running`, `error` | P2 | TLA+ / unit / browser E2E (`frontend.session.progress-state-machine`) |
| SM-23 | Herdr RPC broker | 接続、pending ID 所有権、応答、cancel、切断 | P1 | 実装済み (`verification/herdr_rpc_broker`) |
| SM-24 | Session restart/checkpoint/apply | `waiting_idle`, `pausing`, `process_paused`, `restarting`, `resuming`, `ready`, `paused`, `failed` | P0 | 実装済み（[形式検証](../verification/session_restart)、変異検査、専用E2E） |
| SM-25 | Resource ownership transfer | `source ownership`, `transfer in-flight`, `target ownership` | P0 | 実装済み（[形式検証](../verification/resource_transfer)、変異検査、専用E2E） |
| SM-26 | Herdr child completion notification bridge | `startup`, `working`, `done/idle`, `blocked/error`, explicit report, fallback notified | P1 | 実装済み（[形式検証](../verification/herdr_notification_bridge)、5変異、専用統合テスト） |
| SM-27 | Session TTL deletion | `awaiting_active`, `scheduled`, `deleted` | P1 | 実装済み（[形式検証](../verification/session_ttl_deletion)、3変異、専用E2E） |
| XSM-09 | Manager control lifecycle | `queued`, `claimed`, `ok/error`, route適用 | P0 | 実装済み（[形式検証](../verification/manager_control_lifecycle)、5変異、`api.session.route-state-machine`） |

## XSM-09: Manager control lifecycle

- Session の通常 HTTP/ACP/worker traffic は public session ID で接続された direct runtime のみに流し、manager control connection への data-plane fallback は持たない。
- suspend/resume/restart/delete は登録 manager が処理する制御操作として残し、manager の切断中には成功適用しない。delete は成功結果の後だけ public route へ反映する。
- `verification/manager_control_lifecycle/verify.sh` は direct data plane、owner、成功前適用、終端結果一意性、削除後復活禁止を検査し、5 mutation を反例として検出する。
- SM-01/SM-02 から fenced runner を受け、SM-05 に制御結果を渡す。Native の process teardown は SM-08、restart 内部順序は SM-24 が担当し、本モデルはそれらの合成境界を検証する。

## SM-27: Session TTL deletion

- 実装: `backend/internal/modules/sessionttl/repository.go` の durable queue と `WorkerControlController.ExecuteSessionTTLDeletions`。
- 主経路: session作成時は `awaiting_active` とし、`active` 観測後に `scheduled` へ進んでTTL期限を設定し、期限時も `active` なら削除する。
- 再待機: 期限時に `creating` / `starting` / `running` / `suspending` / `resuming` なら削除せず `awaiting_active` へ戻し、次の `active` 観測後に完全なTTLを再設定する。v2 labelによりrolling update中の旧workerは新形式を処理せず、新workerはv1予約をTTL metadataから移行する。
- 不変条件: busy状態を削除しない、`active` 観測なしに削除期限を有効化しない、busyだった期限を次の`active`後に再利用しない。
- 形式検証: `verification/session_ttl_deletion/verify.sh`。正常系11 generated / 7 distinct states（深さ4）を全探索し、active前schedule、running中delete、期限切れdeadline再利用の3変異を対応不変条件で検出する。
- 回帰/E2E: repository CAS/rolling upgrade、worker二相遷移をrace付きGo testで検査する。専用 `api.session.oneshot-lifecycle` はTTLを超えて`running`の実sessionが保持され、応答後の`active`からTTL経過後に削除されることをpreviewで観測する。

## SM-01: Session runner allocation

- 実装: `backend/internal/core/sessionrunner/types.go`, `backend/internal/infrastructure/sessionrunner/lifecycle.go`, `backend/internal/infrastructure/sessionrunner/kv_store.go`
- 主経路: `pending -> leased -> claimed -> running -> completed`
- 失敗経路: 処理中状態から `failed`
- 再試行: `leased/claimed -> pending`、期限切れ lease の再取得
- 付随状態: `generation`, `lease_id`, `lease_expires_at`, `runner_id`, runtime token
- 検証候補:
  - 1つの generation が同時に複数 runner で running にならない。
  - lease 所有者以外が claim、complete、fail できない。
  - runtime 接続済み allocation は自動 requeue されない。
  - 古い generation の通知で新しい allocation が更新されない。
  - lease 失効後は、障害がなければ再割当可能になる。
- 検証結果:
  - TLA+ で runner 2台、lease ID 2個、generation 1〜3の全293状態を検査した。
  - 遅延した未起動回収が、同じ runner ID に再割当された新しい generation を巻き戻せる不具合を検出した。
  - `RequeueUnstarted` に generation fence を追加し、モデルと実装回帰テストで修正を確認した。
  - 再実行コマンドは `verification/session_runner_allocation/verify.sh`。

## SM-02: Session runner

- 実装: `backend/internal/core/sessionrunner/types.go`, `backend/internal/infrastructure/sessionrunner/lifecycle.go`, `backend/internal/interfaces/controllers/session_pool_controller.go`
- 主経路: `idle -> claiming -> running -> idle`
- 廃止経路: `idle -> draining`。heartbeat や workload の状態から `offline` も導出される。
- 検証候補:
  - `draining` runner が新規 allocation を claim しない。
  - 1 runner が同時に複数の有効 allocation を所有しない。
  - allocation の requeue と runner の復帰が不可分、または最終的に整合する。
  - 遅延した登録イベントが draining tombstone を idle に戻さない。
- 検証結果:
  - TLA+ で runner 1台、allocation 2件について claim、acknowledge、runtime start、開始前回収、retire、遅延登録の全9到達状態を検査した。
  - runner が同時に複数allocationを所有しないこと、draining中に所有・claimしないこと、retire tombstoneが遅延登録で解除されないことを確認した。
  - runner statusのCASを外すmutationで既存競合テストが失敗し、ガードを復元すると通過することを確認した。
  - 現行実装に新たな不具合は検出されなかった。
  - 再実行コマンドは `verification/session_runner_lifecycle/verify.sh`。

## SM-03: Session allocation request

- 実装: `backend/internal/core/sessionallocation/types.go`, `backend/internal/infrastructure/services/session_allocator.go`
- 主経路: `pending -> allocating -> assigned`
- 失敗経路: `pending/allocating -> error`
- 検証候補:
  - 同一要求に複数セッションが割り当てられない。
  - assigned は割当先 session ID を必ず持つ。
  - retry と外部 allocator の遅延応答が二重割当を起こさない。
- 検証結果:
  - TLA+ で allocation 2件、allocator 2台について claim、assigned/error completion、delete の全順序を検査した。
  - `allocating` を再度 claim 対象にしていたため、同一要求を順次2台へ渡せる不具合を検出した。
  - claim を `pending` のみに限定し、completion を `allocating -> assigned/error` に限定した。`assigned` には割当先 session ID を必須にした。
  - 実装回帰テストで二重 claim を検出し、修正後にモデルとテストの両方が通過することを確認した。
  - 再実行コマンドは `verification/session_allocation_request/verify.sh`。

## SM-04: Session 本体

- 実装: `backend/internal/domain/entities/session_status.go`, `backend/internal/infrastructure/services/kubernetes_session.go`, `backend/internal/infrastructure/services/kubernetes_session_manager.go`
- 正常系: `creating -> starting -> active <-> running`
- suspend/resume: `active/running -> suspending -> suspended -> resuming -> active/running`
- 終了系: `* -> terminating -> terminated`
- 異常系: `stopped`, `unhealthy`, `error`, `timeout`, `unknown`
- 正規化: `stable` は `active` として扱われる。
- 形式検証: `verification/session_lifecycle/verify.sh`。削除フェーズの後退禁止、status timestamp の単調性、正規化後の状態集合を検証する。
- 専用 E2E: `api.session.lifecycle-state-machine`。稼働、suspend、同一 ID での resume、削除後の resume 拒否を確認する。
- 検証済みの不変条件: `terminating` と `terminated` から削除前の状態に戻らず、古い status event が新しい状態を上書きしない。
- 追加検証候補: suspend 中の agent activity と checkpoint の競合で稼働中 session を停止しない。
- XSM-03: `verification/session_route_convergence` が同じ suspend/resume/delete 列を Redis、2 replica、route、SSE へ全順序で配送し、50,265 distinct state で timestamp 単調性、runtime readiness、resume workload、終端後復活禁止、allocation 解放を含む最終収束を検査する。session/route/SSE の stale guard、早期 ready、resume race、route 復活、最終配送欠落、allocation leak の8 mutationを反例として検出する。
- XSM-05: `verification/scheduled_session_admission` が schedule admission と `absent -> creating -> running/error -> terminated` を合成し、runtime ready 前の成功確定を拒否し、既知の終端 runtime failure だけを安全に再実行でき、terminated session を遅延状態で復活させないことを検査する。

## SM-05: Session route

- 実装: `backend/internal/usecases/ports/repositories/session_route_repository.go`, `backend/internal/interfaces/controllers/session_controller.go`, `backend/internal/interfaces/controllers/session_pool_controller.go`, `backend/internal/interfaces/controllers/session_route_reconciler.go`
- 主な経路: 配置時の `starting`、suspend/resume、`terminating -> terminated/delete_failed`、テンプレート化時の `templated`
- 形式検証: [verify-session-route](../.agents/skills/verify-session-route/SKILL.md) で、公開 ID ごとの route の一意性、suspended への通常転送の禁止、古い route 更新による削除後の復活の禁止、永続化 timestamp の逆転拒否、到達可能な remote の応答に基づく収束を確認する。
- E2E: `api.session.route-state-machine` が外部 Session Manager 上で同じ公開 ID の suspend、通常リクエストからの resume、削除後の消失を確認する。
- XSM-03 で route status の replica relay が timestamp を比較せず古いイベントを SSE へ再通知できる不具合を検出した。`deliverRemoteStatusEventLocal` に session ID ごとの timestamp fence と `terminated` fence を追加し、遅延・重複・終端後イベントの回帰を追加した。
- XSM-03 の統合 preview で suspend 直後の resume が、削除中の non-ready workload を既存 startup と誤認し、workload 消失後も `resuming` に留まる不具合を再現した。`suspended-at` がある場合だけ Pod/Deployment を UID precondition 付きで削除し、旧 UID の NotFound/置換を bounded wait してから settings 保持、annotation clear、単一 workload create へ進む。通常 startup 分岐は維持し、terminal cleanup は session runner allocation の削除完了まで確認する回帰を追加した。
- 合成検証: [Session Route Convergence](../verification/session_route_convergence/README.md) が SM-04/SM-05 の実装境界を結び、専用 E2E は suspend 中の転送拒否、resume 後の runtime ready、同じ公開 ID、delete 後の継続消失を観測する。

## SM-06: Provision request

- 実装: `backend/internal/infrastructure/services/provisioner_requests.go`, `backend/internal/infrastructure/services/native_session_manager.go`
- 主経路: `pending -> claimed -> provisioning -> ready`
- 失敗経路: `-> error`
- 再実行: 条件付きで `ready -> pending`
- 形式検証: `verification/provision_request/verify.sh`。Kubernetes は Secret の resourceVersion による競合、Native は mutex による直列化をモデル化する。
- 検証範囲: 1 request、2 provisioner、最大 2 世代。排他的 claim、所有者だけの status 更新、世代ごとの ready/error の一度の確定と、同一セッションオブジェクトへの重複反映防止、異なる Pod の connect による Kubernetes のみの ready 再キュー。
- モデルの前提: 対応 session が存在し、確定した結果をハンドラか監視処理が反映する。後続世代が先に反映された場合は古い反映を破棄する。Manager 停止後の復旧、レプリカ間の伝播、Pod 認証、セッション側の独立した状態遷移は対象外。
- 回帰検証: Go の競合・再送テストと専用 E2E `api.session.provision-request-state-machine`。

## SM-07: Provisioner server

- 実装: `backend/pkg/provisioner/server.go`, `backend/pkg/provisioner/restart.go`, `backend/pkg/provisioner/provision.go`
- 主経路: `pending -> provisioning -> ready`、失敗時 `-> error`
- 付随状態: `restart_id`, `phase`, agent process、cancel channel
- 検証済みの不変条件（`verification/provisioner_server/verify.sh`）:
  - 同一 restart ID の provisioning が並行実行されない。
  - 古い worker の完了通知が新しい restart の状態を上書きしない。
  - ready のとき agent process が利用可能である。

## SM-08: Native session

- 実装は `backend/internal/infrastructure/services/native_session_manager.go`、`backend/pkg/nativeexecution/start.go`、`backend/pkg/provisioner/provision.go`。
- 主経路は `creating -> provisioning -> running -> terminating -> stopped`。失敗時は `error` を公開し、process group と作業ディレクトリを cleanup する。
- 終了状態を保存する処理と agent 起動が同じファイルロックを取る。削除記録により、遅延 create と終了済みの復元を拒否する。
- TLC は単一 runner ID の起動、claim、削除、再起動の順序を探索し、終了後の起動拒否、proxy 転送の停止、process group と保存状態の収束を検査する。境界と実装の対応は `verify-native-session` スキルに記録した。
- 専用 E2E `api.session.native-state-machine` は終了中に daemon を強制停止し、再起動後の process group、状態ディレクトリ、proxy route を直接確認する。

## SM-09: Schedule

- 実装: `backend/internal/modules/schedule/kubernetes_manager.go` の claim・開始・確定、`handlers.go` の手動起動、`SessionController.StartSession` の dispatch guard。
- 設定状態: `active <-> paused`。開始を許可した one-shot は結果が不明でも `completed` となる。具体的な session が既知の終端 runtime failure に達した場合だけ、新 execution ID で手動再実行できる。
- 実行状態: `PendingExecution` の同じ ID を lease 期限切れ後も保持する。開始前の claim は引き継げる。開始許可を消費済みの claim は結果の確定だけを行う。
- 不変条件: execution ID ごとの dispatch・履歴は各一回まで。停止中・完了後の通常起動と結果不明時の再実行を拒否し、古い lease と古い設定スナップショットによる更新も拒否する。
- 検証: `verification/schedule/verify.sh` の単体 TLC と、XSM-05 `verification/scheduled_session_admission/verify.sh` の合成 TLC・race 回帰。専用 E2E は `api.integration.scheduled-session-admission`。

## SM-10: Codex/Antigravity 認証試行

- 実装: `backend/pkg/codexauth/types.go`、`codex_device_auth_controller.go`、`antigravity_auth_controller.go`、`kubernetes_codex_auth_attempt_repository.go`
- 主経路: `starting -> waiting_for_user -> authorized`。認証情報の保存前に試行を予約し、保存が成功した場合に `authorized` を確定する。
- 終端状態: `authorized`、`denied`、`failed`、`cancelled`。期限到達後は worker の書き込みを拒否し、状態の取得時に未予約の試行を `failed` にする。
- 不変条件: 終端状態の保持、callback token と試行 ID の照合、期限到達後の保存予約禁止、保存予約の排他。永続ストアの競合時は最新状態で条件を再判定する。
- 検証: [TLC と変異検査](../verification/auth_attempt)、[再実行手順](../.agents/skills/verify-auth-attempt/SKILL.md)、専用 E2E `api.auth.attempt-state-machine`。

## SM-11: Session secret

- 実装: `backend/internal/interfaces/controllers/session_secret_controller.go`
- 暗黙状態: `registered -> authorized -> consumed`、または `expired/deleted`
- 状態表現: Secret の存在、ラベル、認可情報、消費処理。
- 不変条件: secret value の公開回数は人間による認可回数を超えず、期限切れでは公開せず、削除済みは復活しない。
- 排他: Kubernetes resource version の compare-and-swap が、同じ認可に対する競合 consume の成功を1件に限定する。
- 検証: [TLC と変異検査](../verification/session_secret)、認可境界の既存検証 `verification/session_secret_authorization`、専用 E2E `api.session.secret-state-machine`。

## SM-12: Storage

- 実装: `backend/internal/domain/entities/storage.go`, `backend/internal/infrastructure/repositories/kubernetes_storage_repository.go`, `backend/internal/usecases/storageattachment/resolver.go`
- 状態: `pending`, `ready`, `deleting`, `error`
- 形式検証: `verification/storage/`（TLC、状態guard・削除fence・復活禁止の変異検査）
- 検証候補:
  - ready 以外の storage は session へ attach されない。
  - deleting 開始後に新しい書き込みや attach を許可しない。
  - delete と manifest update の競合で削除済み storage が復活しない。

## SM-13: Session context template

- 実装: `backend/internal/domain/entities/session_context_template.go`, `backend/internal/interfaces/controllers/session_context_template_controller.go`
- 主経路: `preparing -> ready`
- 連動状態: source route が `templated` になる。
- 検証候補:
  - snapshot 完了前に ready にならない。
  - ready でない template から session を開始できない。
  - 途中失敗で preparing に永久滞留した項目を識別・回収できる。

## SM-14: Notification

- 実装: `backend/internal/domain/entities/notification.go`
- 主経路: `pending -> delivered -> clicked`
- 失敗経路: `pending -> failed`
- 検証候補:
  - delivered でない通知が clicked にならない。
  - failed と delivered/clicked が同時に成立しない。
  - retry が重複通知を起こさない、または明示した at-least-once 契約を守る。
- 検証: `verification/notification/Notification.tla` と `verify.sh`。配送成功後の retry を拒否する at-most-once 状態契約、click guard、終端状態の相互排他を検査する。

## SM-15: Webhook 設定

- 実装: `backend/internal/domain/entities/webhook.go`, `backend/internal/modules/webhook/controller.go`, `backend/internal/modules/webhook/operation_gate.go`, `backend/internal/modules/webhook/custom_receiver.go`, `backend/internal/modules/webhook/github_receiver.go`
- 状態: `active <-> paused`
- 検証済み不変条件:
  - paused webhook はイベントから session を作らない。
  - pause 更新は先に admission された受信処理を待ち、応答後に旧 active 状態の処理が session を作らない。
  - pause 待機中の writer を後続deliveryが追い越さない。
- 形式モデル: `verification/webhook_config`。正常系 31 states / 21 distinct states、status guard除去、in-flight drain除去、writer fence除去の3変異を検出する。
- 製品回帰: `backend/internal/modules/webhook/operation_gate_test.go`, `backend/internal/modules/webhook/paused_receiver_test.go`。
- 専用E2E: `api.integration.webhook-config-state-machine`。paused受信、resume後の実session作成、再pause後の受信拒否を直接観測する。

## SM-16: Webhook delivery

- 実装: `backend/internal/domain/entities/webhook.go`, `backend/internal/modules/webhook/github_receiver.go`, `backend/internal/modules/webhook/launcher.go`, `backend/internal/infrastructure/repositories/kubernetes_webhook_repository.go`
- 状態: `unseen -> processing -> processed | skipped | failed`
- 不変条件:
  - Kubernetes Secret の原子的 create を線形化点として、1 delivery を高々1 workerだけが処理する。
  - 1 delivery は複数の相反する終端状態を持たない。
  - 同一 `X-GitHub-Delivery` の再送は既存結果を返し、sessionを重複作成しない。
- 検証: `verification/webhook_delivery`、`api.integration.webhook-delivery-state-machine`

## SM-17: SlackBot 設定／接続

- 実装: `backend/internal/domain/entities/slackbot.go`, `backend/internal/modules/slackbot/socket_manager.go`, `backend/internal/modules/slackbot/socket_worker.go`
- 設定状態: `active <-> paused`
- 暗黙の接続状態: `disconnected -> connecting -> connected -> reconnecting`、停止時は `stopped`。
- event / guard / side effect:
  - reconcileはactive botだけをcredential groupへ集約し、workerがないgroupだけleader electionを開始する。
  - pause/delete/manager stopはgroupを不要にし、worker contextをcancelして完了を待つ。paused/deleted/stopped中のretryは禁止する。
  - 接続喪失は指数backoffでretryし、context cancelはbackoffと再接続を中断する。
  - 設定更新はgroup内の最大`updated_at`を世代として旧worker停止完了後に新workerを開始する。同一Settings Secretの所有権はgroup worker 1つへ集約する。
- 時刻 / ownership:
  - repositoryが更新時に`updated_at`を進め、managerはcredential groupの最新値をworker世代snapshotとして保持する。
  - `running` mapとentry UUIDがbot keyの所有者を一意化し、自然終了した旧goroutineは同じUUIDのentryだけを削除する。
  - reconcile/Stop fenceにより停止と新規起動を直列化し、terminal stop後の復活を禁止する。
- 不変条件:
  - credential groupごとの有効なsocket workerは高々1つ。
  - 共有credential groupのeventは、発話ユーザーを含む全filterに一致するbotへ一度だけ配送し、不一致botへは配送しない。
  - 一意に一致するbotがあれば必ず配送し、複数botが一致する曖昧な設定は順序依存で選ばず拒否する。
  - create/update/resume時に同じcredential group内のchannel・event type・user filterが重複する設定を拒否する。
  - paused/deleted botおよび停止済みmanagerは再接続しない。
  - connecting/connected/reconnecting workerは現在の設定世代を所有する。
  - statusは`active`または`paused`だけで、未知status更新を永続化しない。
- 形式モデル: `verification/slackbot_connection`。正常系289 states / 90 distinct states、worker重複起動、inactive中retry、更新時の旧新worker重複の3変異を検出する。`verification/slackbot_routing`は共有credentialのユーザー別配送と設定受付を検査し、channel-only選択、2人目の取りこぼし、二重配送、重複設定受付の4変異を検出する。
- 製品回帰: `backend/internal/modules/slackbot/socket_manager_test.go`, `backend/internal/modules/slackbot/controller_test.go`, `backend/internal/modules/slackbot/event_handler_test.go`。paused worker維持、共有credential groupの再起動loop、Stop後の復活、未知status更新、共有credentialのユーザー別routingを検査する。
- 専用E2E: `api.integration.slackbot-state-machine`。pausedでside effectなし、resume後のみevent admission、再pauseとdelete後の非復活をAPI head上で直接観測する。

## SM-18: User

- 実装: `backend/internal/domain/entities/user.go`, `backend/internal/domain/entities/local_user.go`, `backend/internal/infrastructure/repositories/kubernetes_local_user_repository.go`, `backend/internal/infrastructure/services/simple_auth_service.go`, `backend/internal/usecases/auth/authenticate.go`, `backend/internal/interfaces/controllers/admin_local_user_controller.go`
- 状態: `active`, `inactive`, `suspended`
- 遷移: admin のみが `active -> suspended|inactive`, `suspended -> active|inactive` を実行できる。`inactive` は終端であり復元できない。
- guard / side effect: 認証と token 発行は active のみ。status 更新は LocalUser Secret の resourceVersion CAS を線形化点とし、競合した古い `suspended -> active` が新しい inactive 状態を復活させない。
- 失敗 / 回復 / 時刻 / ownership: repository 不調と CAS conflict は遷移を未完了のまま返す。時刻依存遷移はなく、操作 ownership は admin middleware、復元元は request の expected `from` と永続状態の一致で検証する。
- #1022 では管理者と操作権限、対象・要求の固定、版競合、削除後の認証拒否を LocalUser.tla と api.auth.local-user-permissions で検証する。
- 形式検証: [SM-18 User model](../verification/user/README.md) が状態語彙、active-only 認証、admin-only 復元、復元元、inactive 終端性を検証し、認証 guard、復元権限、復元元、stale fence の4変異を検出する。

## SM-19: API token／share／execution token

- 実装: `backend/internal/domain/entities/api_token.go`, `share.go`,
  `backend/pkg/executiontoken/execution_token.go`, API token use case、
  `SimpleAuthService`、share controller/repository。
- 状態: 永続credentialと認証cacheが存在し期限前なら `valid`、
  `now >= expires_at` で `expired`、明示削除後は `revoked/deleted`。期限は
  全3種とも排他的上限で、境界時刻そのものは無効。
- event/guard/side effect: create/loadは永続化後にcacheへ登録する。
  authenticationは存在・署名・origin・必須claim・期限を検査する。
  API token deleteはowner/team guard後に永続化を削除しcacheをrevokeする。
  share deleteはsession owner guard後にtoken索引を削除する。execution tokenは
  HMAC検証と3 originの排他を満たす場合だけ受理し、永続状態を持たない。
- concurrency/ownership: API tokenの認証、revoke、reconcileを同じRW lockの
  線形化領域に置く。認証中のrevokeは先行認証が完了するまで待ち、revokeが
  完了した後の新規認証を拒否する。reconcileのrepository snapshot取得と適用も
  revokeに対して直列化し、削除前のstale snapshotによる再受理を禁止する。
- 失敗/回復: create後のcache load失敗は永続tokenを返し、次回bootstrapで
  回復する。別replicaでcreateされたtokenはcache miss時にauthoritative repositoryを
  同期参照して即時受理し、periodic reconcile待ちの401を避ける。replica間revokeは
  定期reconcileで収束する。削除済みのmigrated
  legacy secretはsticky shadowによりlegacy mapへfallbackしない。
- 検証: `verification/token_lifecycle/verify.sh`。正常モデルは56 states / 22
  distinct statesで、`TypeOK`, `ExpiredCannotBeAdmitted`,
  `NoSuccessAfterRevoke`, `DeletedNeverRevives`を満たす。期限境界の取り違え、
  revokeのin-flight drain除去、削除後のstale reconcile復活という3変異を検出する。
- 回帰/E2E: entity・auth service・execution tokenのrace付きunit testと、専用
  `api.auth.token-state-machine`がvalid、expired、revoke/delete後の反復拒否を
  live APIで観測する。実装分析でcreate先と認証先が別replicaの場合に直後の
  valid tokenをreconcileまで拒否するgapを検出し、repository miss回帰testとともに修正した。

## SM-20: Storage file tombstone

- 実装: `backend/internal/domain/entities/storage.go`, `backend/internal/interfaces/controllers/storage_controller.go`, `backend/internal/infrastructure/repositories/kubernetes_storage_repository.go`, `backend/pkg/provisioner/storage_sync.go`
- 状態: `present -> deleted`。`deleted` はpath単位の終端状態。Storage全体のserver-assigned revisionを各commitで単調増加させ、batch内のfileへ同じrevisionを付与する。
- event: PUT/DELETEの開始、manifest取得、ConfigMap `resourceVersion` CAS commit、競合時の再読込。side effectはcontent blob PUT、manifest更新、同期先でのfile復元/削除。
- guard/ownership: Storage scopeの利用権限と`ready`状態を毎retryで再確認する。Kubernetes ConfigMapの`resourceVersion`が競合writerを排他し、`ApplyFiles`がtombstone後のpresentを拒否する。
- 失敗/回復/時刻: CAS conflictは最大8回再試行し、非競合永続化エラーは失敗する。`UpdatedAt`はserver commit時刻で、順序判定は時刻でなくrevision/CASに依存する。storage syncは失敗したpull/pushを次周期で再試行する。
- 不変条件: revision単調増加、古いrevisionによる値/tombstone上書き禁止、tombstone payload消去、削除後復活禁止、競合同期のdeleted収束。
- 検証: `verification/storage_file_tombstone/verify.sh` のTLCと5変異、domain/controller/repositoryのunit/integration test、専用E2E `api.integration.storage-file-tombstone`。

## SM-21: ACP tool call／plan entry

- 実装: `backend/pkg/acp/client.go`, `backend/pkg/acp/bridge/lifecycle.go`,
  `backend/pkg/acp/bridge/bridge.go`, `backend/pkg/acp/types.go`。agent由来の
  `session/update`をclientがsession ownerで検査し、bridgeがguard通過後だけ
  history JSONLへ永続化してSSE subscriberへ配信する。
- 状態/event: Tool callは`absent --tool_call--> running
  --tool_call_update--> success/error/cancelled`。ACP adapterの
  `pending/in_progress/completed/failed`は同じ4状態へ正規化してguardする。
  Plan entryは`pending -> in_progress -> completed/cancelled`で、plan snapshotが
  event、history appendとSSE broadcastがside effect。
- guard/ownership: tool callはagent割当の`toolCallId`をbridge内の単一sessionが
  ownership keyとして保持し、導入前update、空ID、ID再導入を拒否する。ACP plan
  entryにはIDがないため、snapshot内の`(position, content)`をowner keyとする。
  clientはnotificationの`sessionId`が現在のACP session IDと一致する場合だけ渡す。
- 失敗/回復/時刻: client channelが満杯ならeventをdropして明示logし、永続化前の
  guard状態はprocess再開時にhistory JSONLを順番にreplayして再構築する。
  protocol受信順を唯一のlogical clockとし、wall clockは配信時刻表示だけに使う。
  同一eventは再配信せず、遅延したrunning/in_progressや競合terminal eventは最初の
  terminal後に拒否する。session/load由来のreplayは既存historyがあれば配信しない。
- 不変条件: `TerminalNeverRevives`, `PlanTerminalNeverRevives`,
  `OwnerIsRequired`, `NoDuplicateDelivery`。`verification/acp_lifecycle/verify.sh`
  の正常モデルは697 states / 227 distinct states（深さ7）で全不変条件を満たし、
  tool終端後復活、plan終端後復活、foreign owner受理、重複配信の4 mutationを検出する。
- 回帰/E2E: package unit/race testが遅延・重複・履歴復元・foreign sessionと競合する
  success/errorを検査する。専用`api.session.acp-lifecycle-state-machine`は実ACP sessionで
  planとshell toolを生成し、永続transcriptのowner、単調遷移、終端、重複なしを観測する。
- 修正したproduct bug: 従来はforeign session ID、未知toolCallId、重複event、終端後の
  stale runningを無条件で永続化・配信できた。client ownership guardとbridge lifecycle
  guardを追加し、終端後復活を防止した。

## SM-22: Frontend の作成進捗／SSE 接続

- 実装: `frontend/src/types/sessionProgress.ts`, `frontend/src/app/components/SessionListView.tsx`, `frontend/src/app/components/AgentAPIChat.tsx`
- 作成進捗: `creating -> waiting-agent -> sending-message -> completed`、各段階から `failed`。単純版は `creating -> completed/failed`。
- SSE: `connecting <-> connected`。
- Agent: `stable <-> running`、失敗時 `error`。
- ownership: UIが選択中のsession IDと接続generationだけが状態を更新できる。切替・cleanupでgenerationを進め、旧EventSource callbackを無効化する。
- 時刻順序: sessionごとの最後のSSE timestampより厳密に新しいeventだけを適用する。同時刻と古いeventは無視する。
- side effect: accepted eventだけがcallback、SWR cache、session list表示を更新する。切断はbackoff timerを1本だけ予約し、cleanupはEventSourceとtimerを閉じる。
- 失敗/回復: streamは`disconnected -> connecting -> connected`で復旧する。作成の`completed`/`failed`とruntimeの`error`は同generation内で終端とし、遅延した競合結果から復活させない。
- 検証候補:
  - session 切替後に旧 SSE のイベントを新 session へ反映しない。
  - 新しいstatus適用後、遅延した古いtimestampの`error`でUIを巻き戻さない。
  - reconnect前の旧connection callbackを現接続の`connected`として扱わない。
  - 作成成功/失敗の最初の終端結果を、遅れて到着した逆側の結果で上書きしない。
- 検証: `verification/frontend_session_progress`（281 distinct states、4 invariants、4 mutations）と `frontend/src/lib/sessionProgressMachine.test.ts`。
  - reconnect で購読や timer が重複しない。
  - failed/completed の作成処理が途中状態へ戻らない。

## SM-23: Herdr RPC broker

- 実装: `backend/pkg/provisioner/herdr_rpc_broker.go`, `backend/pkg/provisioner/server.go`
- 形式検証: `verification/herdr_rpc_broker/verify.sh`。3要求について call、応答、cancel、切断、再接続の全順序（653状態、深さ8）を検査する。
- 検証済みの不変条件: pending中の内部IDは一意、応答は発信元のHTTP要求だけへ届く、cancel済み要求へ応答しない、切断後にwaiting要求を残さない。
- 変異検査: クライアントID再利用、切断時の要求取り残し、cancel時のpending残留が、それぞれ対応する不変条件を破ることを確認する。実コードの内部ID固定変異も並行回帰テストが検出する。
- 対象外: OS pipeの容量と書き込みタイミング、プロセス起動時間、JSONデコード、kernel I/O障害。
- 再実行コマンド: `verification/herdr_rpc_broker/verify.sh`。

## SM-24: Session restart/checkpoint/apply lifecycle

- 実装: `backend/internal/interfaces/controllers/session_restart_controller.go`、`backend/internal/infrastructure/services/kubernetes_session_restart.go`、`backend/internal/modules/sessionmanager/handlers.go`、`backend/internal/infrastructure/sessionmanagerapi/handler.go`、`backend/pkg/provisioner/server.go`、`backend/pkg/provisioner/restart.go`。
- 状態/event: `restart`/`pause`受付でconfigurationを`waiting_idle`へCAS更新し、idle確認後`pausing`、provisioner pauseとcheckpoint後にmanager Serviceを`process_paused`、settings永続化後`restarting/resuming`、同じrestart IDのruntime ready後だけholdを外して`ready`へ進む。manual pauseは`paused`でholdを保持する。
- guard/ownership: 親configurationの`Version`と任意`Revision`、Idempotency-Key/hash、Serviceの`restart-request` annotationが要求owner/generationを表す。別ownerは進行中holdで拒否し、同一ownerの再送は既存世代の完了へjoinする。
- side effect/時刻順序: old runtime停止 → credential/settings再解決 → checkpoint → complete settings Secret更新 → in-place processまたはworkload resume → Pod ready → provisionerの同一restart ID ready → hold解除、の順。古いcredential sync IDはholdまたはowner照合で拒否する。
- 失敗/回復: 各失敗は`failed`とholdを残し、stale操作の自動resumeを防ぐ。terminal `failed`から新ownerで再試行できる。12分を超えた親の非終端操作はinterrupted failureへ収束し、worker contextはHTTP切断から独立して10分で期限切れとなる。
- 不変条件: 同一ownerはruntime generationを一つだけ開始する、checkpoint前にsettingsを適用しない、runtime ready前にreadyを公開しない、失敗時holdを解除しない、進行中ownerを別要求が奪わない。
- 形式検証: `verification/session_restart/verify.sh`。正常モデル45 distinct states（91 generated、深さ11）と6 mutation（duplicate owner、apply順序逆転、early ready、failure unhold、owner theft、完了世代へのstale join）を検査する。同一ownerのrevision越えjoinはin-flightかつrequest ID/hash一致時だけ許可し、完了済み・別owner・古い世代・settings差分はrevision/idempotency fenceで拒否する。
- 回帰: manager同一ID同時再送race、controller CAS/idempotency、handler validationのGo test、および専用live E2E `api.session.restart-state-machine`。
- transport boundary: full provisioner APIはPod内Unix socketだけで公開する。managerがService DNSで利用するTCP lifecycle listenerはexact allowlist（`GET /status|/sandbox-domains`、`POST /sandbox-policy|/pause|/restart`）だけを持ち、mutationはsession別credentialでfail-closed、header/body上限を持つ。未知path、probe、debug、secret、broker APIはTCPで404となる。現行Cilium policyはsession Podのegressだけを制約しingress主体は限定しないため、TCP到達性ではなくcredentialと最小route面をsecurity boundaryとする。
- 検出した製品不具合: provisionerをUnix socket専用へ移行した後もrestart managerがService TCP 9001を呼び続け、live pauseが必ずconnection refusedで`failed`になっていた。restricted lifecycle listenerを明示的に起動し、Unix/TCP双方が同じserverのlifecycle mutex、restart ID、generation guardを共有するよう修正した。
- credential ownership bug: Session Podはmanager master keyからsession IDごとに導出したcredentialを所有する一方、restart managerはmaster key自体を送っていたため、listener到達後もpause/restartが401で失敗した。全TCP mutationで対象session ID由来credentialを生成し、別session credentialの横流しを拒否する。

## SM-25: Resource ownership transfer

- 実装: `backend/internal/usecases/resource_transfer/transfer.go`、resource transfer controller、Webhook/SlackBot/SessionProfile/SandboxPolicy の各 Kubernetes repository。
- 状態・event: 永続状態は `source ownership -> transfer in-flight -> target ownership`。event は認可済み開始、dry-run、原子的commit、delete、同一IDのreplacement create、競合失敗。dry-runと認可失敗は永続状態を変えない。
- guard / ownership: actorはsourceのuser ownerまたはsource team member（teamからuserはadminのみ）で、target user本人またはtarget team memberでなければならない。commitは読み取ったsource scope/owner/teamが永続値と一致するときだけ許可する。
- side effect / 秘密値: commitは所有権JSON、検索label/annotation、`updated_at`を同じSecret/ConfigMap上で更新する。Webhook secret、Slack token、SessionProfile接続情報を含む非ownership dataは最新永続objectから保持し、read/transfer responseへwrite-only値を公開しない。ただし個人SessionProfileをteamへ移管するときは、個人settingsを指す`secret_ids`だけを同じcommitで除去し、secret本体は変更しない。
- 失敗・回復・時刻順序: Kubernetes `resourceVersion` updateが線形化点。競合、delete、replacement create、repository失敗はcommitを失敗させ、部分更新しない。callerは最新ownershipから認可をやり直して再試行する。壁時計で順序判定せず、ABAは期待ownershipとresourceVersionの両方でfenceする。
- 不変条件: durable copyは高々1、成功commitでlossなし、dry-run/認可失敗はread-only、replacementをstale transferが上書きしない、secret保持、既知ownership状態のみ。
- 形式検証: `verification/resource_transfer/verify.sh`。正常系23 states / 12 distinct states、7不変条件。stale owner guard、認可guard、dry-run guard、commit loss、duplicate、secret lossの6変異を検出する。
- 製品回帰/E2E: use case race testとrepository integration testが並行transfer、delete/create ABA、write-only Slack token保持を検査する。専用E2E `api.integration.resource-transfer-state-machine` はlive APIでdry-run無変更、userからteamへのcommit、read response非公開を観測する。
- 修正した不具合: 従来の `Get -> Update` はUpdate内部で最新resourceVersionを再取得して古いentity全体を保存したため、並行transferのlost updateとdelete/create replacement上書きを許した。期待ownership付きCASへ置換した。

## SM-26: Herdr child completion notification bridge

- 実装: `backend/pkg/provisioner/herdr_notifications.go` の `RunHerdrNotificationBridge`、`watchHerdrChildCompletions`、`herdrCompletionMessages`。
- 状態・event: 子terminalは起動時 `turn=0` からtaskの `working` を経て `done/idle`、または `blocked/error/exit` へ進む。bridgeは `hc wait --children any` が返す未読newsだけを処理し、正常完了をACP promptへ変換する。
- guard: `turn > 0`、`ended=true`、statusが`done/idle`、同一terminalで過去通知turnより新しいことをすべて要求する。`blocked/error/exit`はHerdr Coreの既存parent noteに任せる。子が同じturnで明示的に`hc send`した場合、Herdr Coreがnewsを既読化するためfallbackは返らない。
- 失敗・回復: `hc wait`の一時失敗と不正JSONはbridgeを終了させず、1秒backoff後に再試行する。子がない即時応答もbackoffしbusy loopを防ぐ。bridge再起動後もHerdr Core側の既読newsは再配送されない。
- 不変条件: 起動時idleを通知しない、workingを経てsettleしたturnだけ通知する、明示報告済みturnをfallback通知しない、blocked/errorを正常完了通知しない、同一turnを高々一回だけ通知する。
- 形式検証: `verification/herdr_notification_bridge/verify.sh`。2 turn、`done/idle/blocked/error`、明示報告の全順序について正常モデル73 distinct states（157 generated、深さ7）を検査し、startup guard、status guard、working gate、explicit-report suppression、dedupeを壊す5変異を検出する。
- 製品回帰: fake `hc wait`とUnix socket ACP serverを使う専用統合テストで、未報告の正常完了が親promptへ届き、起動時idle・blocked・重複turnが届かないことを検査する。

## SM-27: Slack worker durable delivery outbox

- 実装境界: APIはagent向け・Slack向けcontentを共通`agentapi_deliveries` tableへ副作用前に永続化する。workerはrestricted APIをlong-pollし、claim済みrowだけをsession routeまたはSlack APIへ配送してcomplete/retryを返す。credentialはrowへ保存せず配送時に解決する。
- outbox状態: `pending -> leased(owner, generation, expiry) -> delivered|failed`。一時失敗はavailability delay付きで`pending`へ戻り、8回到達時は`failed`へ終端して無限retryを防ぐ。lease expiry後の再claimはgenerationを進める。complete/retry/failはcurrent owner/generationのCASを要求し、旧workerを拒否する。同じidempotency keyは同じ1 rowとなる。
- delivery semantics: 外部副作用成功後・complete前のcrashでは再送を許すat-least-onceであり、exactly-onceは主張しない。agent向けは必要ならturn stop後にpromptを送り、Slack向けはexact channel/threadへpostする。relay cursorはSlack rowのdurable enqueue成功後だけ進める。
- 形式検証: `verification/slack_worker_delivery/DeliveryOutbox.tla`を`verify.sh`から実行する。2 workers、lease expiry/takeover、retry、3 generations、状態とappend-only event journal／専用event table投影の一致を探索し、重複enqueue、ownerなしlease、claim前副作用、副作用前ack、旧generation完了、状態だけ更新、event table投影欠落の7変異を不変条件で検出する。
- relay handoff: ACP reply cursorはSlack外部投稿完了ではなく、対応payloadのdurable outbox enqueue成功後にだけ進める。delivery workerのretry/terminal failureはSSE readerと分離し、poison rowが後続chunkの永続化をhead-of-line blockしない。`verification/slack_worker_delivery/SlackDMRelayRecovery.tla`は正常系578 generated / 70 distinct states（深さ9）でdurable prefixとfailed row後の継続を検査し、enqueue前cursor更新とfailed rowによる停止の2変異を検出する。
- 製品検証: repositoryでidempotent enqueue・排他的claim・retry delay・lease takeover・stale completionを検証し、handler/relayで両方向がoutboxを迂回せず、relayがdelivery完了を同期waitしないこと、worker adapterでagent/Slack配送とcompleteを検証する。専用E2E `api.integration.slack-session-attach` はpreview上でagent delivery rowが`pending`からworker配送を経て`delivered`になるまで確認する。

### 旧 reply relay capability model

- 設計境界: Slack起点sessionのruntimeにはSlack固有process/tokenを置かず、APIが永続delivery bindingを作成し、server-sideで選択したbindingだけを独立Slack workerへ割り当てる。workerはsession IDを指定してclaimできず、割当session・lease generation・action・expiryに限定したcapabilityでACP JSON-RPC eventを読む。
- 状態: bindingは`pending -> active -> terminal`。`active`中だけ`unclaimed -> claimed(generation)`となり、lease expiry後はownerを失う。再claimはgenerationを進める。capability renewは同じowner/generation内でversionを進め、旧versionを失効させる。eventは`read -> Slack post accepted -> cursor ack`の順に処理する。
- ownership / authorization: live ownerは高々1。read/post/ackはactive binding、worker transport、live lease、sole owner、割当session、current generation、許可action、current capability versionの全一致を要求する。通常worker token、別session capability、旧generation/version、禁止actionは拒否する。
- delivery semantics: cursorは連続単調で、Slack post成功前に進めない。post成功後ack前のcrashでは再送を許すためat-least-onceであり、exactly-onceは主張しない。terminalは全event ack後だけ許可する。legacy acp-postsとworker transportの同時有効化は禁止する。
- 形式検証: `verification/slack_worker_delivery/verify.sh`。2 workers、Slack/通常session、2 events、2 lease generations、capability rotation/expiry/takeoverについて正常系10,102 generated / 3,458 distinct states（深さ18）を全探索した。二重transport、active前claim、二重owner、別session read、action混同、旧generation、rotation前token、lease喪失後post、post前ack、cursor skip/rollback、旧owner ack、早期terminalの13変異を各不変条件で検出する。
- 実装状況: 認可・cursor順序の形式契約として維持する。実配送の耐久性とworker ownershipは上記共通outboxが担う。

### SM-27a: Existing-session attachment / inbound send

- attachment: Slack threadとlive sessionの対応はruntime tagではなく永続`SlackAttachment`に置く。active対応はthread/sessionの両側で高々1件とし、切替は明示detach後のattachだけを許可して`attachment_generation`を進める。attach前の会話はSlackへreplayせず、attach時stream headをreply cursorの開始点とする。
- DM top-level ingress: `thread_ts`のないDMはexact workspace/member/channelにlive attachmentが一件だけある場合に限り、その保存済みthreadへrouteする。0件は通常DM処理へ戻し、複数件は曖昧配送せずfail-closedとする。channelのtop-level messageへこのfallbackを適用しない。`SlackDMRelayRecovery.tla`は保存済みthread、曖昧拒否、DM-onlyの3不変条件と対応する3変異を検査する。
- authorization: 共通/managed SlackはBot DMのsingle-use challengeを必須とする`dm_verified`、独自token経路は各ユーザー自身のsettingsに登録した`(custom slack_connection_id, Slack workspace/team ID, member ID)`をchallengeなしで信用する`manual_custom`とする。manual mappingはSlack本人確認済みを意味せず、同じconnection/workspace/memberの重複ownerを拒否し、共通/managed connectionや別custom connectionへ流用しない。両経路ともprincipalのsession user/team scope権限、独立した`SlackBot.allowed_user_ids` filter、session live/ACP対応、既存attachment不在をAPIが検査する。
- send: Slack event IDごとに、attachment/session/thread/generation/principal/event ID/`session:send`へ限定したone-time capabilityを発行する。APIはsend直前にattachment、generation、session status、actor authorization、event dedupを再検査する。同じSlack eventのretryは保存済み結果を返し、agent prompt side effectを再実行しない。
- capability separation: reply relay capabilityは`events:read`/renew/ack/failだけ、inbound capabilityは`session:send`だけとし、relay侵害からprompt injectionへ権限昇格させない。detach/reattach、session stop、access loss、expiryで未使用send capabilityを失効させる。
- 形式検証: `verification/slack_worker_delivery/SlackSessionAttachment.tla`。2 workers、allowed/denied actor、新規/既存/foreign/stopped session、2 threads、2 Slack events、2 attachment generationsについて正常系33,253 generated / 13,400 distinct states（深さ12）を全探索した。unauthorized actor/session、inactive attach、active attachment上書き、unauthorized send issue、event重複issue、wrong session/thread、stale generation、stopped send、one-time capability replayの11変異を検出する。
- identity形式検証: `verification/slack_worker_delivery/SlackMemberIdentity.tla`はself-owned settings登録、Slack challenge、workspace/member複合keyの一意解決、Bot allowlist、解決principalのsession authorizationを独立に検査する。正常系542,701 generated / 91,125 distinct states（深さ22）を全探索し、settings越権書換え、proof省略、重複owner、未検証/曖昧解決、workspace省略、allowlist迂回、session認可迂回の8変異を検出する。
- custom manual trust形式検証: `verification/slack_worker_delivery/SlackCustomIdentityTrust.tla`はchallengeなしの登録をexact custom connection/workspace/memberへ限定し、managed/default・別custom connectionへのtrust流用、settings owner上書き、session認可迂回を拒否する。正常系541 generated / 189 distinct states（深さ6）を全探索し、6変異を検出する。

## 横断的に検証すべき関係

個別モデルの後、次の組合せを合成して検証する。個別の状態機械と区別して追跡できるよう、横断モデルには `XSM`（cross-state-machine）の識別子を付ける。

| ID | 名前 | 対象 | 状況 |
| --- | --- | --- | --- |
| XSM-01 | Runner Allocation Coordination | `SM-01 allocation`、`SM-02 runner` | 実装済み (`verification/runner_allocation_coordination`) |
| XSM-02 | Allocation Request Handoff | `SM-03 allocation request`、`SM-01 session runner allocation` | 実装済み (`verification/allocation_request_handoff`) |
| XSM-03 | Session Route Convergence | `SM-04 session`、`SM-05 route` | 実装済み (`verification/session_route_convergence`) |
| XSM-04 | Provisioning Lifecycle Coordination | `SM-04 session`、`SM-06 provision request`、`SM-07 provisioner` | 実装済み (`verification/provisioning_lifecycle_coordination`) |
| XSM-05 | Scheduled Session Admission | `SM-04 session`、`SM-09 schedule` | 実装済み (`verification/scheduled_session_admission`) |
| XSM-06 | Secret-Authorized Session Routing | `SM-04 session`、`SM-05 route`、`SM-11 session secret` | 実装済み (`verification/session_secret_routing`) |
| XSM-07 | Storage Tombstone Consistency | `SM-12 storage`、`SM-20 storage file tombstone` | 実装済み (`verification/storage_tombstone_consistency`) |
| XSM-08 | Session Restart Coordination | `SM-04 session`、`SM-24 restart`、`SM-06 provision request`、`SM-07 provisioner` | 実装済み (`verification/session_restart_coordination`) |

### XSM-08: Session Restart Coordination

- 実装境界: 親 `Configuration` の `Version` CAS・`Revision`・request ID/hash、Session Service の resourceVersion・restart hold/request/phase・suspend owner、settings Secret、provision request Secret の request ID/generation/Pod owner、workload UID、provisioner restart ID/readiness、SM-04 suspend/resume/deleteを合成した。
- 順序: request admission → restart hold → old runtime pause → checkpoint → complete settings apply → provision request claim/terminal → old workload消失と新UID生成 → matching restart ID ready → hold解除。failureはholdを維持し、新revisionだけが回復を開始できる。
- 不変条件: restart ownerとsuspend ownerは同時成立しない、settingsは同revisionのcheckpoint後だけ適用、provision/runtime/readyは現configuration generationと一致、1 revisionのruntime startは高々1、failure中はhold維持、delete後はsession/workloadが復活しない、in-flight ownerは不変。
- 形式検証: `verification/session_restart_coordination/verify.sh`。正常系762 distinct states（1,714 generated、深さ19）を全探索し、dual ownership、apply-before-checkpoint、stale provision、stale ready、duplicate runtime、failure unhold、delete revive、owner theftの8変異を対応する不変条件で検出する。
- 回帰/E2E: `TestRestartAndSuspendOwnershipAreMutuallyExclusive` がService CAS境界の両方向競合を再現する。専用 `api.session.restart-coordination` は会話品質に依存せず、restart owner/revision、session終端、provision request generation、provisioner readiness/exitを同一previewで合成する。
- 修正した製品不具合: 通常suspendとrestartが別々のService annotation ownerを取得でき、checkpoint/settings applyとworkload削除が並走できた。通常suspendのclaimはrestart holdを拒否し、restart phase取得は有効なsuspend ownerを拒否する同一resourceVersion CASへ変更した。restart内部のworkload停止だけは既存hold ownerとして明示許可する。

### XSM-07: Storage Tombstone Consistency

- 実装境界: `storageattachment.Resolver.Resolve` のready/ownership attach guard、`StorageController.commitFile` のretryごとのready/owner再確認、`Storage.ApplyFiles` のpath tombstone、`KubernetesStorageRepository.Update` のConfigMap `resourceVersion` CAS、`StorageController.Delete` のdeleting fence、`provisioner.syncStorageOnce` のpull/push/reconcile cursorを合成した。
- 状態と線形化点: Storageは`pending -> ready|error -> deleting -> absent`、fileは`present -> deleted`。attachとwriterはStorage generationおよびConfigMap resourceVersionを保持し、metadata updateをCAS線形化点とする。file revisionはserverだけが増加させ、tombstoneは同じpathの終端である。Storage IDはUUIDで生成され、repository createは同名を拒否するため、削除済みidentityのreplacement/ABAを許さない。
- retry/reconcile/failure recovery: CAS loserは最大8回authoritative metadataを再読込し、deletingまたはtombstoneを観測した時点で停止する。同期pull失敗時はknown revisionを進めず次周期に再試行する。remote tombstoneはdirty local fileにも優先し、削除成功後だけcursorをackする。
- 不変条件: `AttachOnlyReady`、`OwnershipAndDeleteFence`、`TombstoneTerminal`、`TombstoneAckMeansApplied`、`FailedPullRemainsRetryable`、`NoReplacementABA`。正常モデルは5,209 generated / 1,427 distinct states（深さ14）で成立し、non-ready attach、resourceVersion無視、storage delete後write、file復活、dirty tombstone skip、pull失敗後cursor advance、replacement ABAの7変異を検出する。
- product bug / 回帰: storage syncがdirty localにremote tombstoneを適用せず、pull失敗後にもglobal revisionを進めるため永久に収束・再試行しない不具合を修正した。`TestStorageSyncTombstoneWinsOverDirtyLocalFile` と `TestStorageSyncRetriesFailedPullBeforeAdvancingRevision` が直接回帰を検査する。entity/controller/repository/resolverの既存race付き検査もCAS、owner、ready、revisionを覆う。
- 専用E2E: `api.integration.storage-tombstone-consistency`。PR専用同一digest Session Manager上の実Sessionでready attach、file create/update、dirty localとremote deleteの競合、local削除のconvergence marker、遅延PUT拒否、tombstone保持、Storage削除後のattach拒否と非復活を観測し、scenario-owned session/profile/storageをcleanupする。

### XSM-05: Scheduled Session Admission

- 実装境界: `Schedule.IsDue`、`KubernetesManager.claimSchedule/BeginClaim/BeginManualExecution/FinalizeClaim`、`Worker.executeSchedule`、`SessionController.StartSession`、`LaunchUseCase.Launch`、`KubernetesSession.canSetStatusLocked`。
- 状態と線形化点: cron は `due -> claimed/awaiting_start -> admitted`、manual は単一 conditional write で直接 `admitted` となる。Kubernetes Secret の resourceVersion 更新が claim/admission/finalization と pause の順序を決め、session は admission 後だけ `absent -> creating -> running | error` へ進む。
- expiry/失敗: 未消費 claim は同じ execution/session ID のまま reclaim できる。消費済み admission は reclaim 後も復活しない。応答消失など結果不明の one-shot は新 execution を開かず、具体的な session が `error` 等の終端 runtime failure に達した場合だけ手動再実行を許す。
- suspend/delete 競合: pause/delete が先なら新 admission を拒否する。admission が先なら既に消費した一件だけが進行し得るが、後続 execution は許可しない。session の `terminating/terminated` 後は SM-04 timestamp/deletion fence が stale runtime status による復活を拒否する。
- 不変条件: admission 前のsession side effect禁止、inactive/deleted scheduleの新規admission禁止、executionごとのdispatch/history高々一件、結果不明 one-shot の再実行禁止、lease owner finalization、session終端後の復活禁止、schedule の success 確定前の runtime ready 到達。
- 形式検証: `verification/scheduled_session_admission/verify.sh`。one-shot は 964 generated / 278 distinct states、recurring は 2,517 generated / 732 distinct states。inactive admission、delete後admission、admission前create、dispatch replay、reclaim時permission reset、結果不明one-shot retry、unfenced finalization、terminated session復活、runtime ready前のsuccess確定の9 mutationを検出する。
- 製品回帰: runtime readiness helper、local/remote schedule worker、manual trigger が `creating -> active` だけを success とし、`creating -> error` の status message と retryable を保存することを検査する。`early-success` 変異は、`creating` の受付だけでscheduleをsuccessにした後にsessionが`agent.sock` readiness未達のままerrorになり得る実装上の不整合を検出する。
- 専用E2E: `api.integration.scheduled-session-admission` に加え、`api.integration.scheduled-session-runtime-failure` が `agent.sock` 作成前のprocess exitを failed/retryable として記録し、profile修正後の手動再実行成功と、その後の409を観測する。いずれもscenario-owned resourceをcleanupする。

### XSM-02: Allocation Request Handoff

- 実装境界: `backend/internal/infrastructure/services/session_allocator.go` の request claim/terminal guard、`backend/internal/app/server.go` の pool handoff、`backend/internal/infrastructure/sessionrunner/kv_store.go` の target create/claim/rollback。
- 状態と所有権: source は `pending -> allocating/claimed -> assigned | error`、target は `absent -> pending -> leased`。source claim owner と request generation が target generation/creator に対応し、target の Kubernetes/libSQL KV version が rollback と runner claim の競合を裁定する。
- 不変条件: claim owner は一意、target 存在前に source を成功終端化しない、source/target generation は一致、generation ごとの target は高々1件、runner が lease 済みの target を遅延 rollback が削除しない。
- 失敗・再試行・replacement: target 作成前の失敗は source を error にし、部分作成後は `DeletePendingAllocation` が pending・generation・KV version をすべて照合してから削除する。削除後だけ次 generation を再試行でき、`Enqueue` の create-only semantics が同一 session ID の重複 target を拒否する。
- 形式検証: `verification/allocation_request_handoff/verify.sh`。正常系は 37 generated / 30 distinct states、深さ7。owner fence除去、target前の早期terminal、重複create、rollback前retry、lease済みtarget削除の5変異を各不変条件で検出する。
- 製品回帰: route保存失敗後に pending runner allocation が孤児化し、同じ公開IDのretryを恒久 conflict にする不具合を修正した。条件付きrollback、retry成功、generation違い/lease済みallocationの保持をGo回帰で検査する。
- 専用E2E: `api.session.allocation-request-handoff`。PR専用poolへの公開要求がrunner claimを経て同じ公開IDのactive runtime一件へ収束することを観測し、作成sessionをcleanupする。

特に session 状態は、KubernetesSession、Redis、replica 間通知、route、SSE に複製される。個々の遷移だけでなく、timestamp 順序と最終収束を別のモデルとして扱う必要がある。

### XSM-04: Provisioning Lifecycle Coordination

- 実装境界: `provisioner_requests.go` のSecret CAS・owner/request ID、`kubernetes_session_manager.go` / suspend経路のsession投影、`kubernetes_session.go` の終端・時刻fence、`pkg/provisioner/{server,restart,provision}.go` のrestart ID、process、probe、ready/exit順序を合成した。
- 状態と世代: sessionは`starting -> active -> suspending -> suspended -> resuming`と`terminating -> terminated`、requestは`pending -> claimed -> provisioning -> ready|error`、provisionerは`idle -> starting -> ready -> exited -> reported|paused`。request generation、claim Pod owner、provisioner restart IDを同じ世代として対応付ける。
- 不変条件: request owner/generationと起動workerが一致する、AgentAPI probeとlive process前にreadyを投影しない、process exit reportをdrainする前に次workerを開始しない、replacement後の旧世代completionをsessionへ反映しない、terminated sessionをready completionが復活させない、一世代のworkerを重複起動しない。
- 失敗・retry・replacement: process exitは先にerror/reportを記録し、report drain後だけ同じrestart IDのretryまたは次世代を開始する。ready requestは別Pod接続時だけ新request IDへrequeueし、同一Pod再接続はstutterする。旧owner/旧request IDの遅延報告とsession終端後のcompletionは拒否する。
- 形式検証: `verification/provisioning_lifecycle_coordination/verify.sh`。正常系208 distinct states（459 generated、深さ19）を検査し、generation install guard、early ready、stale completion、undrained restart、terminal revivalの5変異を対応不変条件で検出する。
- concrete regression: manager側のprovision request/suspend/resume/status orderingとprovisioner側restart/readiness/exitをrace付きfocused suiteで検査する。専用E2E `api.session.provisioning-lifecycle-coordination` は同一preview上でsession lifecycle、request replacement、provisioner restart/process lifecycleを独立cleanup付きsubtestとして実行する。
- product bug: 合成検証で新規の製品不具合は検出していない。既存の各machine回帰を合成境界の実装根拠として再実行する。

### XSM-06: Secret-Authorized Session Routing

- 実装境界: launch時にserverが解決した`SettingsName`とprofileの`AuthorizedSecretIDs`を`SessionRoute`へ保存する。runtimeはroute所有のtoken hashとgenerationを提示し、`SessionSecretController`がdirect-runtime transport、live session状態、settings scope、選択済みSecret IDをすべて照合する。caller入力からcapabilityを拡張しない。
- 状態/所有権: routeは`absent -> starting -> active/running -> suspended -> resuming`、または`terminating -> absent`。replacementはowner、runtime token、generationを同時に更新し、profile編集は実行中snapshotへ影響せず、次世代だけが新snapshotを取得する。
- 不変条件: route ownerは一意、capabilityはlaunch snapshotと一致、suspended/terminal/deleted routeは値を公開しない、旧tokenまたは旧generationはreplacementを認可しない、list応答はID/name/keyだけで値を含めない、delete後にstale capabilityで復活しない。
- 形式検証: `verification/session_secret_routing/verify.sh`。正常モデルは2世代、2token、2scope、2 Secret、launch/profile edit/suspend/replacement/delete/list/getを合成する。token fence、generation fence、inactive-state gate、replacement snapshot、request-driven expansion、list value disclosure、delete resurrectionの7変異を検出する。
- 製品回帰: 従来のsettings-secret route認可はtoken/generation/scope/IDを検査したが、`suspended`/`terminating` routeでも保持済みcapabilityを受理した。bootstrapに必要な`starting`/`resuming`を許可しつつinactive/terminal状態をfail closedにし、旧token・旧generation・route削除も同じcontroller回帰で検査する。
- 専用E2E: `api.session.secret-authorized-routing`。profile選択Secretだけを実runtimeが取得しenv/fileへ投影しないことをone-time Secret照合で確認し、同じ公開routeのsuspend転送拒否、resume収束、delete後の非復活まで観測する。

### XSM-01: Runner Allocation Coordination

- 状態と実装境界: allocation の `pending -> leased -> claimed -> running` と runner の `idle -> claiming -> running` を合成した。`ClaimNext` の runner CAS、allocation CAS、失敗時 rollback、および `transitionLease` の allocation CAS と runner CAS は別々の永続書き込みとしてモデル化した。retire は `idle -> draining` の tombstone、missing inventory recovery は `claimed -> pending` と generation 更新として扱う。
- event / guard: claim は pool/capability/manager authorization と runner `idle` CAS、acknowledge は同じ runner ID・lease ID・未期限 lease、runtime start は current generation、missing recovery は manager ownership・runner 不在・lease expiry・`claimed`・captured generation、retire は manager ownership と `idle` を要求する。
- ownership / generation / lease: active allocation は必ず runner owner と lease identity を持ち、同じ runner は runner CAS により一件だけを reserve する。lease reclaim、fail、missing recovery は generation を進め、遅延 recovery と旧 runtime を拒否する。draining runner は ownership を取得しない。
- failure / recovery: claim の allocation 書き込み前失敗は deferred rollback で runner を `idle` へ戻す。acknowledge は allocation commit 後に runner CAS が失敗し得るため、同一 `(runner, lease)` の再送が `claimed` / `running` allocation から runner を `running` へ修復する。missing runner の未開始 allocation は generation-fenced requeue で別 runner に引き継ぐ。
- 形式検証: `verification/runner_allocation_coordination/verify.sh`。runner 2台、lease 2個、最大3世代について 1245 generated / 673 distinct states、深さ17を検査し、owner/lease整合、draining非所有、ack gapの再試行可能性、stale lease拒否、recovery generation fenceを確認した。
- 変異検査: acknowledge retry repair除去、lease guard除去、recovery generation guard除去の3変異を、それぞれ `AckCommitIsRetryable`、`StaleAckRejected`、`RecoveryIsGenerationFenced` が検出する。SM-02 の既存検証は runner status CAS 除去も concrete race test で検出する。
- product bug / 回帰: allocation の `leased -> claimed` CAS 後に runner の `claiming -> running` 更新が失敗すると、再送 acknowledge が conflict となり、開始不能な allocation と runner が残っていた。同一owner/leaseに限定した冪等修復を追加し、注入した runner update failure 後の再送、stale runner、stale leaseを unit test で検査する。
- 専用 E2E: `api.session.runner-allocation-coordination`。preview pool で実 session を開始し、admin inventory から owner が常に高々1、allocation/runner が単一の `running` ownerへ収束し、session削除後に関連が消えることを観測する。

## 調査上の注意

- `SetStatus(string)` や直接代入が多く、型に現れない遷移が存在する。
- `stable` と `active`、`restoring` と `resuming`、`stopped` と `terminated` など、層ごとに状態語彙が異なる。
- enum に存在しても現行経路で生成されない状態がある。
- 状態を文字列ではなく、レコードの存在、時刻、boolean、ラベルで表現する暗黙状態がある。
- 形式モデルを作る際は、実装が意図する遷移と、実装が実際に許している遷移を分けて記録する。

## NS-01 Network sandbox enforcement lifecycle

- state: sidecar startup -> policy pending -> policy applied -> fingerprint verified -> live canary verified -> untrusted runtime -> ready; any verification failure terminates before runtime startup.
- implementation: `backend/pkg/provisioner/provision.go` and `backend/internal/infrastructure/services/kubernetes_session_manager.go`.
- invariants: user-controlled processes and ready sessions require the current enforced policy, an exact applied-policy fingerprint, and the expected real proxy canary outcome; a lookup, application, fingerprint, or canary failure never becomes ready.
- verification: `verification/network_sandbox_lifecycle/verify.sh` checks all 10 reachable states in the valid TLA+ model, detects seven realistic mutations, and runs focused Go regressions. Preview E2E is `api.session.network-sandbox-enforcement`.

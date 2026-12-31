# セッション障害と復旧の監視

API と Session Manager でそれぞれ `--metrics-port` を指定し、`/metrics` を収集する。既定の 0 は無効。直近 15 分の原因別件数は次の式で確認できる。

```promql
sum by (reason, outcome) (increase(agentapi_resilience_transitions_total[15m]))
```

- API の `control_redis` は制御用 Redis クライアントごとに、起動時の Ping を含む最初の異常を `degraded`、次のコマンドまたはパイプラインの成功（キーなしを含む）を `recovered` と数える。連続失敗は 1 件。同じ障害でも複数のクライアントで計上される。
- Manager の `runner_inventory` はローカルの一覧取得・状態更新で heartbeat の ready が false になってから、再び true になるまでを同様に数える。分割走査を含み、全件同期や親 API の受信成功は保証しない。
- API の `initial_claim_timeout`（timeout）、`resume_pod_missing`・`resume_pod_failed`（error、退避を含む）は状態保存に成功した件数。手動確認の対象であり、復旧件数には含まれない。

`agentapi_resilience_recovery_seconds` は degraded から recovered までの実測秒数。次の要求や走査までの待ち時間を含み、プロセス再起動をまたがない。`agentapi_resilience_stall_seconds` は初回作成の開始または resuming の状態更新から、上記の失敗状態に付けた時刻までの秒数。いずれも終了時に記録するヒストグラムで、進行中の待機時間は含まない。遷移カウンターは全組み合わせ（定義済みの 7 系列）を 0 で初期化する。初回スクレイプ以前の増分は increase では分からない。

Manager の `agentapi_session_manager_runner_snapshot_success` は各スクレイプで Kubernetes から Runner 数を取得できた場合に 1、エラーまたは 2 秒の期限切れで 0 になる。0 の場合は `agentapi_session_manager_runners` を省略し、他の指標の収集を続ける。欠測を Runner 0 台と解釈しない。heartbeat の ready とは別の観測である。

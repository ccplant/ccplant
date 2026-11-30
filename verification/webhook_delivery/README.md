# Webhook delivery state machine

`X-GitHub-Delivery` ごとの永続 claim と終端記録をモデル化する。

- `ClaimDelivery`: Kubernetes Secret の create を compare-and-set とし、`unseen -> processing` を一度だけ許可する。
- `CompleteDelivery`: `processing` から `processed` / `skipped` / `failed` の一つだけへ遷移する。
- provider retry: 既存 claim を返し、session side effect を再実行しない。

`verify.sh` は claim guard、終端 guard、retry side effect の3変異が不変条件により拒否されることも検査する。

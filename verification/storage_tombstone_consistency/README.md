# XSM-07 Storage Tombstone Consistency

This model composes SM-12 whole-storage lifecycle with SM-20 per-file
tombstones and the provisioner reconciliation cursor.

| Model boundary | Implementation |
|---|---|
| ready-only attach | `storageattachment.Resolver.Resolve` |
| ready-only file mutation and retry reload | `StorageController.commitFile` |
| ownership/CAS fence | Kubernetes ConfigMap `resourceVersion` in `KubernetesStorageRepository.Update` |
| storage delete fence before physical removal | `StorageController.Delete` |
| terminal per-path tombstone | `Storage.ApplyFiles` |
| remote tombstone wins over dirty local state | `syncStorageOnce` |
| failed pull retains reconciliation eligibility | `syncStorageOnce` cursor update |

TLC explores attachment, a file writer holding an old resource version, file
deletion, whole-storage deletion/removal, pull failure/retry, local convergence,
and a forbidden same-ID replacement. The verification requires seven realistic
mutations to fail: non-ready attach, resourceVersion bypass, write after delete,
file resurrection, dirty-local tombstone skip, cursor advancement after failed
pull, and replacement ABA.

Run `verification/storage_tombstone_consistency/verify.sh`.

## Storage 認可と確定境界（#1009）

ルート登録は backend/internal/app/router.go。以下のパスは /storages 基準。
各行で RequireStorage と AuthorizeStorage が同じ操作型を使用し、
認証済み主体の本人所有またはチーム所属を StorageGrant.Allows で検査する。
管理者も所有条件を満たす必要がある。チームトークンはそのチーム内だけで有効。
API の許可・拒否と失効は TestStorageGrant、保存形式は TestStoragePermissionVersion で検査する。

|入口|従来の権限|操作型と取得・保存時の確認|モデル・追加テスト|
|---|---|---|---|
|GET /|session:read|StorageList、各行と件数を絞る|BoundCommit|
|GET /:id|session:read|StorageRead、authorizedStorage で ID と実行主体を照合|BoundCommit|
|POST /|session:create|StorageCreate、サーバー発行 ID と初期状態を Create で照合|TestCreateStorageDefaultsScopeToUser|
|PATCH /:id|session:create|StorageUpdate、Update で版とメタデータ以外の不変性を照合|BumpMetadata、TestStorageWriteGrantBindsTransition|
|DELETE /:id|session:create|StorageDelete、削除中への遷移後に Delete で版を条件指定|OwnershipAndDeleteFence、TestDeleteStoragePersistsDeletingBeforeRemoval|
|GET /:id/files|session:read|StorageFileList、スナップショットの manifest と tombstone|TestStorageFileTombstoneStateMachine|
|GET /:id/files/*|session:read|StorageFileRead、パスと manifest 上の digest|BoundCommit|
|PUT /:id/files/*|session:create|StorageFilePut、オブジェクト保存後に commitFile で再照合|BeginWrite、CommitWrite|
|DELETE /:id/files/*|session:create|StorageFileDelete、同じ CAS で対象パスのみ削除|TombstoneTerminal、TestCommitFileCannotResurrectTombstoneAfterConflictRetry|
|/start と dry-run、Profile・タグ由来の選択|セッション作成|StorageAttach、Resolver.Resolve で ID、セッションの所有スコープ、ready、pool を照合|AttachOnlyReady、TestStorageTombstoneConsistency|

StorageGrant.tla は read・put・delete・attach を代表操作とし、Issue と Commit 間の
リクエスト・操作・対象（所有者、パス、世代）差し替えを検査する。
StorageWriteGrant は変更内容を固定し、Update で保存済み行と照合する。
再試行時は ID、所有者、作成時刻、パスと操作を固定し、版だけを取得し直す。
専用テーブル agentapi_storages の ConfigMap resourceVersion が CAS の条件となる。
オブジェクト自体の転送と認証サービスの動作はモデル外。

所属は認証時点のスナップショット。失効・所属解除の反映後の次回認証から拒否し、
キャンセル済みコンテキストでは許可証を使えない。旧行の所有者・チームは
KubernetesStorageRepository.decode の注釈と保存値に従う。
v11 未満は未知の Storage 権限を除去して従来の対応分を復元する。
新規トークンには明示付与が必要。署名済み実行トークンは添付のみ。
プロビジョナーの同期は同じファイル API を通る。共有リンク、移譲、内部 RPC、
Webhook に Storage 管理専用の入口はない。起動時の経路は同じ Resolver を通る。

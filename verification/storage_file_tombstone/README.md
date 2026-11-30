# SM-20 Storage file tombstone

This model extracts the per-path state machine implemented by
`entities.Storage.ApplyFiles`, `StorageController.commitFile`, and
`KubernetesStorageRepository.Update`.

| Model transition/guard | Implementation |
|---|---|
| `Begin1/Begin2` read `revision` | `commitFile` calls `StorageRepository.GetByID` |
| `base = revision` commit guard | Kubernetes ConfigMap `resourceVersion` CAS in `KubernetesStorageRepository.Update` |
| conflict reload and retry | `commitFile` retries Kubernetes conflicts up to eight times |
| server-assigned `revision + 1` | `Storage.ApplyFiles` |
| `present -> deleted`, payload cleared | `DeleteFile` supplies `Deleted: true`; `ApplyFiles` stamps the revision |
| deleted is terminal | `ApplyFiles` returns `ErrStorageFileDeleted` for later present content |

Two writers may hold the same revision and commit in either order. A losing
writer must reload; it cannot commit its stale value or tombstone. Once either
writer commits deletion, no delayed or newly started put can resurrect that
path. Tombstones remain in the manifest and are available to synchronizers via
`include_deleted=true`. Object-blob garbage collection and whole-Storage
deletion are outside this per-file model.

`verify.sh` checks the normal model and requires five realistic mutations to
fail: accepting a stale value, accepting a stale tombstone, resurrecting a
deleted path, reusing a revision, and retaining a value in a tombstone.

Run with:

```bash
verification/storage_file_tombstone/verify.sh
```

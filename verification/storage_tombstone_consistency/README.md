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

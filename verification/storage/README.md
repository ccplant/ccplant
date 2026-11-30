# SM-12 Storage lifecycle

The model tracks provisioning, readiness, attachment, manifest writes, deletion
fencing, and physical removal. `Resolver.Resolve` implements `AttachOnlyReady`;
`StorageController.commitFile` implements `WriteOnlyReady`; and the controller's
versioned `deleting` update before repository deletion implements the delete
fence. Kubernetes `resourceVersion` rejects writers holding the previous ready
version, while a retry reloads `deleting` and is rejected.

TLC explores all interleavings. Mutations cover non-ready attachment, a write
started after deletion, a stale write commit, omission of the versioned delete
transition, and recreation after removal. Object blob garbage collection and
permanent Kubernetes failures are outside this safety model.

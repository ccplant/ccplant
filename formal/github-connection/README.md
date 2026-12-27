# GitHub Connection state machines

Run from the repository root with mise and Java 21 available through mise.

```sh
scripts/verify-github-connection.sh
cd backend
go test ./internal/interfaces/controllers ./internal/infrastructure/kvstore \
  -run '^Test(GitHubOAuthState|GitHubBrokerRejects|SecretDeleteRejectsStaleResourceVersion)' -count=1
```

The script pins TLC to TLA+ tools v1.7.4 and verifies the release checksum.
It must pass all three baseline configurations and detect all five mutations.

## OAuth state

The model checks two concurrent callbacks against one state, with both
callback modes and both stored state modes. A callback can reach the provider
at most once for that state, and only the callback for its stored mode can
reach the provider.

| Model step | Implementation |
| --- | --- |
| `Read` | `CompleteLogin` and `Callback` read the persisted state and check its mode. An empty legacy link mode is treated as link. Expiry and callback-specific fields are checked at this read. |
| `RemoveState` | The state record can disappear after the read, before the caller attempts consumption. |
| `Exchange` | Both callbacks delete the state with a resource-version precondition before invoking `exchangeCode`. The KV adapter's versioned delete and the underlying storage's conditional deletion are the atomic operation. A failed delete prevents a provider request. |

The model abstracts expiry at the initial read and assumes unique state IDs.
It does not model GitHub's own one-time use of an authorization code.

## Broker lease

The model checks one token request with either an installation token or a
personal token. Lease, connection, and Identity can each become invalid at
any point. A credential can be returned only if all applicable checks
observed valid records after token acquisition.

| Model step | Implementation |
| --- | --- |
| `Start` | `BrokerCredentials` resolves the lease, validates its session and repository, and selects its connection. |
| `Invalidate` | Lease revocation or expiry, connection replacement or update, and unlinking can invalidate the corresponding check. |
| `TokenReady` | `resolveAccessTokenForPrincipal` or `mintGitHubAppToken` returns a token, including a token from cache. |
| `Validate` | `validateBrokerCredentialGrant` rereads the lease, compares the selected connection and its version, and checks that a personal Principal is still linked. |
| `Return` | The real credential is serialized only after validation succeeds. |

Validation uses separate reads. The model records the result at each read
and does not assume a single transaction across lease, connection, and
Identity. A change that happens after the corresponding check can be
observed by the next request. The model excludes synthetic test-mode
credentials and revocation of GitHub credentials already delivered to clients.

## Results and implementation checks

| Configuration | Distinct states | Checks |
| --- | ---: | --- |
| OAuth login | 24 | At most one exchange and correct mode |
| OAuth link | 24 | At most one exchange and correct mode |
| Broker | 140 | Lease, connection, and personal Identity observations |

TLC detects a violation for each removed guard: state consumption, mode
selection, lease recheck, connection recheck, and personal Identity recheck.

The controller tests use the libSQL-backed Kubernetes adapter and a local
provider stub. They force two callbacks to attempt deletion of the same state version and
verify that just one reaches the provider. They also verify that a provider
token is not returned if the lease is revoked during acquisition. The KV adapter test
checks that deleting with a stale resource version fails. The model was
matched against the controller implementation at commit
`17b4f75bbcb933343a762275a7405b2f6b2587a2`.

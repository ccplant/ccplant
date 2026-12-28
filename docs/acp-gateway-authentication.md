# ACP gateway authentication

ccplant advertises `clientCapabilities.auth._meta.gateway` to Codex and Claude on ACP v1. The bridge uses the gateway methods announced in the adapter's initialize response. Codex advertises the OpenAI protocol, and Claude can advertise Anthropic and Bedrock. Pi has no gateway method.

Send JSON-RPC requests to `POST /acp` with the ccplant session ID in `params.sessionId`. Gateway operations require the session owner to have session update permission.

| Method | Parameters alongside `sessionId` | Result |
| --- | --- | --- |
| `_ccplant/gateway_auth/start` | | Creates a challenge or returns the active challenge. |
| `_ccplant/gateway_auth/status` | Optional `challengeId` | Returns the challenge and its current outcome. Omit the ID to recover the latest challenge after reconnecting. |
| `_ccplant/gateway_auth/complete` | `challengeId`, advertised `methodId`, and `gateway` with `baseUrl` and optional `headers` and `providerName` | Submits the settings privately to the adapter and returns `submitting`. Poll status for `completed` or `failed`. |
| `_ccplant/gateway_auth/cancel` | `challengeId` | Cancels a pending challenge. |

Challenges expire after five minutes and accept one submission. Submit while the session is idle. The bridge retains only the latest challenge's ID, deadline, status and advertised method list. A bridge restart discards that state. Outbound runtime requests are sealed to the running bridge’s ephemeral key before entering the command queue. Gateway headers pass through the request to the adapter and are omitted from ccplant logs, responses, SSE and session history. Supply an HTTPS base URL and put credentials in headers.

Completion reports the adapter's acknowledgement of ACP `authenticate`. The adapter controls when gateway routing is applied and how it uses the credentials. Claude configures gateway routing when it creates a query, so an already-running Claude query can keep its previous routing. A bridge must already be reachable for this API. The session's launch configuration handles any credentials required before the bridge starts.

## URL elicitation

Use standard [ACP URL elicitation](https://agentclientprotocol.com/protocol/v1/elicitation) for an adapter-provided browser flow such as device sign-in, OAuth or external approval. The user approves the URL, opens it and completes the external flow. The adapter reports completion separately. The gateway extension supplies a base URL and private headers directly through `authenticate`, so it is needed when there is no browser flow and the adapter requires those settings. A URL elicitation response carries only the user's decision.

# Architecture map and work log

This SDK connects an editor to an agent speaking the pinned stable ACP grammar.
A change to a wire field starts in the schema. A change to when a session, turn
or resource becomes usable starts with the connection object that owns that
transition. The [design decisions](./design.md) give the reasons for those
boundaries.

## Package dependencies

These are the production imports within this module. The generator reads files
and emits source at development time. It has no runtime dependency on the SDK.

```text
examples/agent, examples/client -> acp
internal/cmd/interop            -> acp, jsonrpc
acp                             -> jsonrpc, internal/wire
jsonrpc, internal/wire          -> internal/jsonnumber
internal/cmd/schemagen          -> no local packages
internal/jsontest               -> no local packages (test support)
```

The compiler checks import cycles. Runtime features live together in the public
Go package because session handles, method bindings and generated payload types
share a protocol. The boundaries below identify where independent changes can
start within that package.

## State and change ownership

| Change | Owner and entry point | Evidence |
| --- | --- | --- |
| Message grammar, method names, direction and scope | The pinned schema and method directory feed the generator. The manifest defines Go-specific choices. | Generator check, generated round trips, dispatcher coverage, exported surface and schema obligations |
| JSON-RPC envelopes and integer spelling | `jsonrpc` handles envelopes. Both envelope and payload decoding use `internal/jsonnumber`. | Envelope tests, integer fuzzing |
| Object fields, unions and optional values | `internal/wire` implements codecs used by generated types. `Opt` owns presence and `Meta` owns private copies of extension data. | Wire tests, cross-SDK fixtures, fixed-point fuzzing |
| Handler configuration, authentication offers and capability gates | Peer constructors bind callbacks. The method gate table relates each method to its advertised capability. `negotiation` publishes the agreement per connection. | Handshake, capability and callback tests |
| Incoming work and outgoing calls | `queue` orders delivery. `requests` owns each answer claim and handler slot. `calls` owns correlation and late response delivery. | Limit, cancellation and request tests |
| Connection lifetime and transport | `lifetime` owns shutdown and the terminal error. The stream connection owns framing. Each transport owns its resources and release policy. | Shutdown, subprocess, framing and race tests |
| Session turns, permissions and cancellation | A session handle binds an ID. Client turns track prompts, permission requests and committed cancellations. Agent turns arbitrate the result against cancellation. | Turn and permission tests, editor transcripts |
| Terminal and elicitation lifetimes | Copies of a terminal handle share release state. The URL elicitation registry owns ID reservations per connection. Form compilation owns the constraints used to validate the reply. | Terminal creation, form and URL lifecycle tests |
| Errors, retry and diagnostics | The link maps handler failures to peer errors and local logger events. Terminal cleanup retries a capacity refusal that preceded the write. | Error privacy, write failure and cleanup tests |
| Workspace data and user interaction | The example client owns its directory handle and permission prompt. The example agent serializes note updates to a file. SDK applications supply their own handlers. | Tests in both example packages |
| Builds and reference evidence | Go modules own dependencies. Provenance owns shared pins. CI owns checker versions. Reference scripts record fixtures and transcripts in isolated checkouts. | CI, documentation tool tests and offline corpus replay |

The repository ships a library and command-line examples. UI layout, a design
system, database persistence, a distributed cache and production deployment are
outside its implementation. Process environment belongs to commands and recording
scripts. Library settings enter through configuration values.

## Work log and task pool

Baseline `08b2c94` passed `go test -race -count=1 ./...` and
`go run ./internal/cmd/schemagen -check` in a fresh worktree.

| Investigation | Finding at baseline | Status |
| --- | --- | --- |
| Callback ownership | Notification bindings accept the public callback signature and capture the function at construction. | Verified by changing the handler before opening a connection |
| Elicitation modes | Registration uses the negotiated mode before reserving an ID or invoking a handler. | Both explicit single-mode advertisements tested with both handlers installed |
| Prompt completion | Result selection removes the agent turn under its lock. The second commit, post-write release and unused admission hook were deleted. | Tested with the next prompt arriving during the first response write |
| Session announcements | The response worker retires its request slot and runs the callback as work already owned by the connection. | Shutdown during a successful write reproduced and fixed |
| URL completion | Both peers resolve the reservation from the create decision. The writer publishes it after encoding and before handing the response to the transport. | Reproduced lost completion and premature duplicate refusal with a paused response write |
| Generation scope | The checked method plan supplies all payloads. The handwritten list of 45 names and the empty probe mechanism were retired. | Generator integration test covers request, response, notification, extra root and excluded definition |
| Connection construction | Both peer types build the dispatcher, agreement and resource registries through one constructor. Limits resolve at configuration time and each registry reports its own bound. | Default and custom limits exercised on actual connections |
| Handshake agreement | Both peers give their accepted wire request and response to the negotiation. It owns the mapping to the immutable public snapshot. | Covered by identity, metadata, authentication filtering and repeated initialize tests |
| Extension operations | Both public connection types expose the shared connection's `Call` and `Notify` methods directly. | Public request, notification, reserved-name and handshake-order tests |
| Dispatcher coverage | The generated directory checks the actual bindings of two fully configured peers, including request and notification shape and link-owned cancellation. | A test-only overlay omitting a binding, reversing a shape and binding on the wrong peer was rejected on all three counts |
| Shutdown and delivery | The delivery loop selects the context when draining notifications. The queue no longer selects a handler context, and public `Wait` calls the lifetime owner directly. | Tested with shutdown both before and during notification delivery |

Review new candidates against the contract tests and the actual callers. Byte
stream and in-memory transports have distinct resource contracts. The reference
corpora are independent evidence and have their own recording tools. Keeping
those implementations independent preserves what their tests can detect.

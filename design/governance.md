# Architecture map and work log

This SDK connects an editor to an agent speaking the pinned stable ACP grammar.
A change to a wire field starts in the schema. A change to when a session, turn
or resource becomes usable starts with the connection object that owns that
transition. The [design decisions](./design.md) give the reasons for those
boundaries.

## Package dependencies

These are the production imports within this module. The generator reads files
and emits source at development time. CI builds it from its own package and the
module metadata, then checks the outputs against the original checkout.

```text
examples/agent, examples/client -> acp
internal/cmd/interop            -> internal/interop, acp, jsonrpc
internal/interop                -> acp (reference client scenarios)
acp                             -> jsonrpc, internal/wire
jsonrpc, internal/wire          -> internal/jsonnumber
internal/cmd/schemagen          -> no local packages
internal/jsontest               -> no local packages (test support)
```

The compiler checks import cycles. Lint checks that the envelope and payload
codecs stay independent and that production code cannot import the JSON test
assertions. Runtime features live together in the public
Go package because session handles, method bindings and generated payload types
share a protocol. The boundaries below identify where independent changes can
start within that package.

## State and change ownership

| Change | Owner and entry point | Evidence |
| --- | --- | --- |
| Message grammar, method names, direction and scope | The pinned schema and method directory feed the generator. The manifest defines Go-specific choices. | Generator check, generated round trips, dispatcher coverage, exported surface and schema obligations |
| JSON-RPC envelopes and integer spelling | `jsonrpc` handles envelopes. Both envelope and payload decoding use `internal/jsonnumber`. | Envelope tests, integer fuzzing |
| Object fields, unions and optional values | `internal/wire` implements codecs used by generated types. `Opt` owns presence and `Meta` owns private copies of extension data. | Public codec examples, cross-SDK fixtures, fixed-point fuzzing |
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

## Following a change through the SDK

The read loop reserves the request ID supplied by the peer. Ordered delivery
checks the method and reserves any turn or elicitation before a worker invokes
the application. Usually that worker claims the answer. A turn cancellation
can claim a pending permission answer first. The peer can reuse the ID during
the response write. The original request counts against the resource bound
until both its write and its handler finish. [Request lifecycle](./design.md#how-a-connection-is-put-together)

In the other direction, a session or terminal handle supplies its identifiers,
the connection checks the handshake agreement and the pending-call registry
correlates the reply. The delivery loop applies connection-owned effects before
delivering the next message. The waiting caller decodes its own result. A URL
interaction or terminal creation can still need its reply after the caller has
left. [Workspace access](./design.md#workspace-access) and
[URL interactions](./design.md#a-url-identifier-is-a-transaction)

| Work area | Start here | Integration to verify |
| --- | --- | --- |
| Protocol change | Pinned assets and provenance in `schema/`, then `internal/cmd/schemagen` | Regenerate. Bind the method on its serving side and classify its grant. The directory and capability tests name missing decisions. |
| Agent or editor behavior | The corresponding configuration and method binding in `agent.go` or `client.go` | Exercise the public operation with the other peer, including an explicit capability subset when supported. |
| Resource lifetime | The owner in `turns.go`, `terminal.go`, `elicitation_lifecycle.go` or `requests.go` | Check success, cancellation and the point at which the peer may observe the write. |
| Framing or process I/O | The affected transport and its public `Connection` contract | Exercise blocked reads, writes and close. Run subprocess tests on the affected platforms. |
| Form validation | `elicitation_form.go` compiles JSON Schema 2020-12 with the schema validator and ECMAScript engine pinned in `go.mod`. | Compare the accepted content with the original private form. |
| Tooling or documentation | Go checks in CI, Markdown checks in `.tools`, SDK provenance in `schema/provenance.json` | Run the relevant workflow commands. Only the reference recorder supplies new oracle answers. |

## Work log and task pool

Baseline `08b2c94` passed `go test -race -count=1 ./...` and
`go run ./internal/cmd/schemagen -check` in a fresh worktree.

| Investigation | Decision | Verification |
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

### Reviewed boundaries

All actionable items in this pass are closed. Three boundaries were examined
for consolidation and retained.

- Byte streams own framing and resource release. The in-memory transport
  exchanges messages directly. Revisit shared transport behavior if a second
  byte-stream implementation needs the same framing contract.
- A client turn tracks pending permission answers and sends cancellation. An
  agent turn decides which prompt result to send. Each side has independent
  wire events that can advance its own state.
- The TypeScript oracle and the editor transcripts supply independent evidence
  for the codec. Updating the stable schema pin triggers a review of the
  reference fixtures and transcripts.

### Verification for this pass

| Area | Observed result |
| --- | --- |
| Protocol and Go API | Schema checksums passed. Regeneration reproduced the tracked outputs. The 193 generated definitions, method table and exported names match `v0.4.0`. The pinned compatibility checker reported no API changes. |
| Runtime | Full race suites passed on macOS arm64 with Go 1.27.3 and 1.27.4. All four fuzz targets passed a 30-second run each. The example subprocess appended an approved note while preserving the existing file content. |
| Independent implementations | The pinned TypeScript SDK reproduced all 165 fixture expectations and five subprocess transcripts byte for byte. The Go suite replayed the three recorded Zed sessions. |
| Portability | Vet and build passed for Linux arm64, macOS amd64, Windows arm64, FreeBSD amd64 and two WebAssembly targets (System Interface and browser). Linux and Windows test sources also compiled. Native Linux and Windows race execution belongs to hosted CI. |
| Quality | Lint and callable reachability passed for all three supported desktop operating systems. Formatting, module tidiness, documentation checks and the single-iteration benchmarks passed. |
| Dependency scan | At the Go 1.27.3 floor, the scanner found no affected symbols. It listed standard-library advisory `GO-2026-6859` at module level. The scan with Go 1.27.4 reported no findings. |

## Transport, codec and generator review

The follow-up starts at `3db19c2`. Its full race suite and generation check
passed before editing. The package dependency map above also covers this pass.

| Investigation | Status and evidence |
| --- | --- |
| Correlating an invalid response | Fixed. The byte-stream test and JSON-RPC tests reproduced a lost call ID when the version was wrong or missing. A request with the same ID stays in the incoming namespace. |
| In-memory message and shutdown ownership | Fixed. Reusing a request, result or error buffer after a write used to change the peer's message. The write now hands off an independent envelope. One close signal releases blocked operations at both ends. |
| Transport setup and process release | All four transports use one rule to claim their first setup attempt. The command transport validates ownership before taking pipes and gives the existing stream release callback both pipe shutdown and process reaping. Concurrent closers observe the same diagnostic failure. |
| Generation consistency | Fixed. Six schema mutations were accepted by the old planner. The method plan now checks direction, role, request and response pairing, and coverage between annotations and peer envelopes. The pinned inputs reproduce the same generated outputs. |
| Generator configuration | Fixed. A null manifest entry could panic, an obsolete binding could escape review, and a trailing bracket in the method directory was accepted. The planner now reads the decoded manifest directly and checks every declared binding once before allocating names. |
| JSON-RPC identifier binding | Fixed. Narrowed integer or string ranges, exclusion of null and an added boolean could all escape the old check. The generator checks the complete bound union and uses the same exact numeric bounds as generated types. |
| Response decoding | Fixed. A discarded extension result could hide invalid JSON, and a malformed error could acquire an ACP error code. JSON-RPC now checks envelope shape and raw payload for typed consumers. ACP supplies the destination for remote errors. |
| Protocol error matching | Fixed. Matching an ACP error against a wrapped or joined target used to search inside that target. Code comparison now follows the Go error contract. Wrapping the reported error preserves sentinel and code matches. |
| Pending calls and terminal cleanup | Fixed. Cancellation during delivery could send a cancellation for a reply already in hand. The pending-call registry decides whether a remote reply is still owed and retains connection-owned observers. Terminal cleanup still retries only a local capacity refusal. |
| Go type compatibility | The release checker caught a function field that made the in-memory transport lose comparability. The endpoint now references the shared pair state. A compile-time assertion preserves the released type contract. |
| Generator dependency direction | CI builds the generator without the public SDK sources. In an isolated copy, an import of the SDK passed the previous generation check and failed the new one. A clean generation with only the pinned JSON inputs reproduced all four tracked outputs. |

### Follow-up verification

| Area | Observed result |
| --- | --- |
| Public contracts | Compared with `v0.4.0`, the pinned release checker reported one compatible addition, `(*jsonrpc.Response).DecodePayload`. The schema pin, four generated artifacts and 25 standard methods match the starting commit. |
| Runtime and interoperability | Full race suites passed on Go 1.27.3 and 1.27.4 on macOS arm64. Each of the four fuzz targets passed a 30-second run. Reference SDK 2.9.1 reproduced all 165 fixture expectations and five subprocess transcripts byte for byte. The three recorded Zed sessions replayed. |
| Process ownership | The example client connected to a real child process, approved the write, and appended the requested note while preserving the existing file content. |
| Portability and tooling | Six cross-target vet and build checks passed. Linux and Windows test sources compiled. Lint and callable reachability passed for Linux, macOS and Windows. Module tidiness, formatting, documentation checks and the benchmark entry points passed. |
| Dependency scan | Go 1.27.3 had zero affected symbols. Its standard library carries module-level advisory `GO-2026-6859`. The check with Go 1.27.4 reported no findings. |

### Remaining verification and review triggers

The investigations above are closed. Native Linux and Windows race execution
remains with hosted CI. A schema pin change reopens the routing, bound-type and
oracle checks. A change to subprocess shutdown reopens verification of signal
handling and inherited pipes on each native platform.

## Session, admission and generation review

Starting at `f6e1bb9`, generation and the uncached race suite passed. The
package and ownership maps above cover this pass. The working queue follows the
points where caller input, ordered delivery or the pinned schema changes hands.

| Area | Progress and regression evidence |
| --- | --- |
| Session reopening | Fixed. In the public two-peer test the agent reopened `original` while both client methods returned `next`. Both now take the handle identity from the request at send time. |
| Ordered admission | Fixed. Delaying a close handler left the preceding turn running and cancelled the next one. Delaying authentication used a later offer to explain a refusal. Deterministic tests drive registration and worker execution independently. |
| Permission offers | Both peers validate uniqueness while taking one snapshot of eligible IDs. The sender no longer reflectively copies an entire tool call. Raw-peer and UI tests cover duplicates, unoffered selections and edits to the original offer after delivery. |
| Schema fields and composition | Fixed. An undeclared required property crashed request planning and silently disappeared from a response. A changed content arm also lost its referenced payload. One field planner now covers structs, wrappers and open arms. Generation mutation tests and the unchanged pinned outputs verify both sides of the boundary. |
| Handshake configuration | Each peer owns one configured wire message. A connection selects its authentication offers from the private agent configuration. Construction, offer filtering, repeated initialization and public snapshot tests cover the ownership boundaries. |
| Extension metadata | Fixed. Invalid raw JSON text could be stored until a later send, and invalid key bytes could change the key on the wire. The metadata owner now validates before replacing data. A failed update and an explicit null are covered by a public contract test. |
| Object encoding | Typed maps and generated objects share the same JSON member writer. Maps own their sorted traversal, structs own schema order, and both use the same key escaping. Exact-byte and union round-trip tests cover the two paths. |
| Dependency direction | Lint rejects cross-imports between the envelope and payload codecs and production imports of JSON test assertions. An isolated generator build now has only its own source. Three temporary imports compiled in the full module and failed their respective new checks. |
| Reference and null semantics | Fixed. A reference with a tighter length and a reference combined with integer-or-null both lost part of their schema. Reference resolution now distinguishes a null-only branch from a nullable one and refuses constraints it cannot represent. |
| Session lifecycle tests | Removed pointer-address assertions left over from a handle registry retired before this pass. Public tests now observe session identity, late completion after a waiter leaves, and the single turn shared by independently reopened handles. |

### Verification of this revision

| Check | Result |
| --- | --- |
| Public SDK | The release comparison with `v0.4.0` reported the compatible `jsonrpc.Response.DecodePayload` addition from the preceding pass. This pass used the existing public interfaces. The pinned schema, generated sources, exported names and reference recordings match `f6e1bb9` byte for byte. |
| Runtime | The uncached race suite passed on macOS arm64 with Go 1.27.3 and 1.27.4. Five targeted session and admission tests also passed ten race-enabled repetitions. All four fuzz targets passed 30-second runs. |
| Independent protocol checks | TypeScript SDK 2.9.1 reproduced 165 fixture expectations and five subprocess transcripts. The three recorded Zed sessions replayed. The example client approved an append by a real child agent and preserved the existing note. |
| Build and tooling | All six CI cross-target vet and build pairs passed. Linux and Windows test sources compiled. Three-platform lint and callable reachability, standalone generation, module tidiness, formatting, documentation checks and the benchmark entry points passed. |
| Dependencies | The vulnerability checker reported zero affected symbols on Go 1.27.3 and one standard-library module advisory, `GO-2026-6859`. The Go 1.27.4 scan reported no findings. |

### Task pool after review

The actionable items in the table above are closed. Native Linux and Windows
race execution remains with hosted CI. A schema pin with a new field or union
shape reopens generator conformance against the reference SDK. A change to
session persistence reopens the application contract for close, delete and
resume. The SDK currently owns the connection and its turns, while the agent
owns stored history. That distinction also defines where parallel changes to
these behaviors belong.

## Test review

The [testing standard](../TESTING.md) places each guarantee at its observable
SDK or release boundary. The starting revision for this review is `6abdda8`.
The uncached race suite passed there before any tests were removed. The review
covers session cancellation, private wire helpers and generator checks against
their existing peer tests, recorded fixtures and release commands.

### Prompt cancellation

Only the handler of an admitted prompt can commit its session. The agent keeps
the cancel function until the first session cancellation consumes it and retains
the slot until that handler commits. The client captures the prompt-write signal
when it claims cancellation. An idle session needs no signal allocation.

A raw peer now exercises the result-commit race through an unbuffered transport.
It starts a successor while the previous response is blocked, reads the previous
response, observes a further overlap refused and cancels the successor. The full
race suite passed. Temporarily discarding the cancellation decision made both
this test and the public handler-abort test receive an internal error.

### Wire evidence

Tagged union arms now use the same object writer as flattened payloads. A
path error always has a property or index, and the generator only emits a
catch-all alternative check when the schema supplies alternatives. Both
previous exceptions were reachable solely by calling private helpers in tests.

The SDK's public encoders now carry the URI syntax corpus and the expected
bytes for form maps, including an escaped key and the empty map. Decoder and
encoder failures identify the offending environment key or prompt index. This
replaces stand-in unions and optional values, manually assembled path errors,
and tests of the JSON comparison helper already covered by the fixture verifier.
An intentionally wrong union tag failed the TypeScript fixtures, exact-byte
examples and Zed recordings. The notification encoder benchmark retained its
baseline 49 allocations per operation.

### Generated zero values

Removed the test registry and its emitter for 223 generated Go types. The sweep
allowed either an encoding or a refusal for each input and compared the codec
with itself. It could pass despite losing every field of a populated union.
Explicit examples now cover Go-only inputs such as a nil form map. Reference
fixtures, editor recordings and the two request-normalization fuzz targets
continue to check peer input. Regeneration and check mode reproduced all three
published outputs, and callable reachability was clean in a temporary checkout
without the sweep.

### Generator release behavior

The command test builds the real generator and runs it against inputs on disk.
It checks the exported method closure, a fresh and a stale check-mode run, and
failed schema changes that previously lost constraints, ownership or precision.
Every rejected change must preserve the three existing output files. This
replaces tests of private naming, line wrapping, allocation and planner shapes.
The planner now walks the element chain once to reject nested unions for which
the emitter has no codec. Temporarily bypassing that check made the command
publish the bad schema and the release test fail. A standalone build of the
generator reproduced the committed SDK and the restricted export list.

### Client cancellation at the peer

The old deadline test released its stub before its deadline expired. The
replacement waits for the caller's deadline while a real client is paused at
the prompt write, then checks both messages at the peer. The permissions test
observes the reply and the application callback before a cancellation starts,
during its write and after it completes, for active and idle sessions. These
tests replace manual turn registration and a transport that fabricated replies
by calling the client's private response registry. Removing the prompt-write
wait or allowing a cancelled turn to open a dialog failed the corresponding
peer test in each case.

### Scope and verification

Line counts are physical Go source lines relative to `6abdda8`. The generator
row includes its retired generated test registry. A negative value is a net
deletion.

| Area | Implementation | Tests |
| --- | ---: | ---: |
| Session turns and peer admission | -34 | -273 |
| Wire codecs and reference assertions | -34 | -812 |
| Schema generation | -103 | -1,087 |
| Total | -171 | -2,172 |

Top-level Go test functions went from 360 to 289. The command test contains
separate release scenarios; subtests and generated type entries are excluded
from that count.

- The uncached race suites passed on macOS arm64 with Go 1.27.3 and 1.27.4.
  The three changed cancellation scenarios passed ten race-enabled repetitions.
  All four fuzz targets passed bounded five-second runs.
- TypeScript SDK 2.9.1 reproduced 165 fixture expectations and five subprocess
  transcripts byte for byte. The suite replayed three recorded Zed sessions.
  The example client and child agent appended the approved note to an existing
  file. The pinned schema, published Go files and exported list match the
  starting revision.
- Vet and build passed for the six cross-targets in CI. Linux and Windows test
  binaries compiled. Lint and callable reachability passed for all three
  desktop targets. Native Linux and Windows race execution remains with CI.
- The release comparison with `v0.4.0` reported the earlier compatible
  `jsonrpc.Response.DecodePayload` addition. This round changed no public Go
  signature.

The review closed the session, wire and generation tasks above. A new peer
trace or changed protocol pin reopens the affected contract. Keep the remaining
ordered-admission and resource-lifetime regressions until a peer or OS-level
test can reproduce the same timing and failure.

## Stable v1 architecture review

The isolated baseline is `8b04674`. The package and ownership map above still
covers the library, examples, generator and release tools. The baseline race
suite and generation check passed on Go 1.27.3.

| Commit | Area | Change and evidence |
| --- | --- | --- |
| `faf3e65` | Configuration option decoding | The official v1.35.0 schema excludes the boolean tag from the string fallback. A raw client previously received a successful response for a tagged string. The generated arm now enforces the exclusion during decoding and the peer receives invalid params. Four new reference cases cover a boolean, a malformed boolean, a selection and a future tag. SDK 2.12.0 supplied 169 fixture outcomes and five subprocess recordings. |
| `b298fca` | Handle parameters | Fourteen argument types now bind directly to the canonical wire payload. Their 28 independent JSON methods were removed. The metadata example serializes a complete prompt request. Generation, terminal operations, TypeScript transcripts and recorded editor messages passed. |
| `16aa207` | Inbound dispatch | Admission binds the decoded request to its worker. The response registry and worker use the same request envelope. The queue accepts ordered actions. The second route lookup, untyped parameter slot and automatic-answer representation were removed. Both peer callbacks, late permission answers, repeated initialization and shutdown passed the race suite. The live TypeScript transcripts reproduced exactly. |
| `4ece029` | Elicitation scopes | Distinct tags for the same payload within one union still need wrappers. Reuse in separate unions can use the payload type directly. Both modes now reuse the same two schema scopes. Their constructors leave scope ownership with the sending operation and snapshot the form schema. Agent, callback, example and interop consumers use the new contract. |
| `6b60345` | Reference client | Live recording and offline replay run the same five Go scenarios. The committed messages and observations supply independent expectations. Replay checks the full result, preserves agent-owned response IDs and checks each advertised scenario has its recording. |
| `60c23fc` | Capability negotiation | The same selected boolean or optional object now supplies the gate and its advertisement. Terminal group completeness comes from bound methods and the protocol gate table. Elicitation validates a stated subset against the same modes derived from the callbacks. |
| `d501063` | Unregistered replies | Decode refusals and duplicate request IDs now use the ordered delivery queue. Parse errors and invalid requests retain their wire codes, correlated bad responses fail their own call, and the read loop stops at the queue limit. A real byte stream pipelines the errors and then completes a handshake. |
| `8a02fbf` | Handshake version | The method metadata now generates the typed public protocol version, as it does in the reference SDK. The generator refuses an unsupported major or a conflicting schema name before publishing output. Client and agent negotiation tests and the independent initialize recordings cover the wire value. |

### Integrated verification

- A clean archive of reference SDK 2.12.0 reproduced all 169 fixture expectations
  and five subprocess transcripts byte for byte. A reference TypeScript client
  also drove a Go agent over stdio. It observed a form correlated to the
  opening request, a URL tied to the session and tool call, completion, and
  the prompt result. Three Zed recordings replayed 178 payloads. Five existing
  URI cases follow the published schema's RFC 3986 format where the TypeScript
  validator applies WHATWG URL rules.
- The compiled example client started its Go agent, approved an append and
  preserved the existing note. In a private copy of the reference transcript,
  changing a permission reply's ID failed replay. An independent build of the
  generator reproduced the three tracked outputs from the pinned inputs.
- On macOS arm64 the complete race suite passed with Go 1.27.3 and 1.27.4.
  All four fuzz targets passed 30 seconds each and every benchmark ran.
  Six CI targets passed vet and build. Linux and Windows test binaries compiled.
  Lint and reachability passed for all three desktop platforms. Native Linux
  and Windows race execution remains a hosted CI check.
- Formatting, Go module tidiness and documentation checks passed. The
  dependency scan found zero affected symbols on the language floor, which
  includes the standard library advisory `GO-2026-6859`. Go 1.27.4 had zero
  findings.
- The Flame CLI and the ACP plugin backend built against this SDK in a private
  copy of Flame commit `fb76f8ed9`. Both module files still select v0.4.0.
  The release comparison against v0.4.0 reported the 28 removed parameter
  codecs, four retired scope wrappers, the removed Mode field and two new
  constructors. It suggested v0.5.0.

The capability-to-method table remains hand-written because the schema states
those relationships in prose. Its coverage test classifies every standard
method. JSON-RPC envelopes and ACP payloads retain separate codecs for distinct
grammars. The Go scenario driver owns the client's actions. The captured
TypeScript messages and the Zed recordings remain independent evidence.

The following commands reproduce the generation, runtime and reference checks
from the repository root with Go and the pinned Node major on PATH.

```sh
go generate ./...
go run ./internal/cmd/schemagen -check
go test -race -count=1 ./...
scripts/update-fixtures.sh
scripts/interop.sh
git diff --exit-code -- schema.gen.go methods.gen.go schema/exported.txt testdata
```

Set `ACP_TYPESCRIPT_SDK` to a local reference checkout containing the pinned
commit to run both scripts from that checkout. The portability, fuzzing,
documentation and static checks use the commands in the
[CI workflow](../.github/workflows/ci.yml).

## Dependency and lifecycle review

This pass started on `028385f` after the preceding work reached main. The
stable protocol and reference pins remained ACP v1.35.0 and SDK 2.12.0.

| Commit | Change and verification |
| --- | --- |
| `77338e0` | Updated the Go floor, Node major, dependency lock and six Go verification tools. All seven modules in `go.mod` and all 157 distinct locked npm packages matched their registry releases. The three GitHub Actions major tags resolved to their latest stable releases. A clean install, audit, documentation checks and reference recordings passed. |
| `7aad2e6` | Schema keyword presence, property order and default validation now come from the same typed decode. Two raw definition walks and the handwritten JSON token skipper were deleted. The generator rejects duplicate keywords and locates errors inside unreferenced map values. Its independent build reproduced all three published outputs. |
| `d7ce170` | A URL create that was declined at capacity used to discard an earlier acceptance on both peers. This intermediate change deferred eviction until acceptance. The final capacity policy preserves every outstanding ID. A real TypeScript client accepted one URL, declined the next and received the original completion from the Go agent before the prompt ended. |
| `93ef781` | The CLI and CI invoke one release checker. A hosted run had failed while fetching a third-party module through Git. A fresh module cache now uses Git only for ACP. An isolated release dry run and the published v0.4.0 check passed. A proposed v2.0.0 failed the module path check. |
| `6589d9c` | The form compiler extracts structural and pattern constraints in one property pass. Both validators read the same encoded answer. The shared object writer rejects malformed UTF-8 keys that previously collapsed two different Go map entries into one JSON name. Public codec and connected form tests cover the behavior. |

The full race suite passed on macOS arm64 with Go 1.27.4. Four fuzz targets
ran for 30 seconds each, all benchmarks ran, six cross-target vet and build
checks passed, and lint and reachability passed for Linux, macOS and Windows.
The Go and npm vulnerability checks reported no findings. Three editor traces
replayed. The reference SDK reproduced 169 fixture outcomes and five complete
subprocess transcripts byte for byte. Both Flame binaries built with the
working module in a private copy of Flame `fb76f8ed9`.

The Go module graph also lists five modules used only in upstream dependency
graphs. `go mod why -m` confirmed that none supplies a package to this module
or its tests. Adding explicit requirements for them and running `go mod tidy`
removed all five. The official SDK recordings use its own pinned lockfile.

The separate form matcher remains necessary to report cancellation and resource
limits. Handle parameters continue to follow their individual wire methods
through generation, so a future field reaches the corresponding caller. The
terminal handoff still owns a resource when a caller leaves during creation.
These boundaries serve different contracts.

Use the integrated verification commands above and `scripts/check-release.sh`
from a clean checkout with its release tags to repeat the checks. This pass raises the Go
floor to 1.27.4 and preserves the public method signatures.

### Protocol text review

The source for this review was the stable v1 guide accompanying the pinned
schema release. The TypeScript checkout supplied independent recordings.
[ACP schema-v1.35.0 protocol text](https://github.com/agentclientprotocol/agent-client-protocol/tree/065b57951b6b2a91ac5eddd249e145d1f6d54545/docs/protocol/v1)

| Commit | Rule and observed result |
| --- | --- |
| `0424d8d` | Accepted URL IDs remain unique on the connection until completion or disconnect. At capacity a new create fails, and the owner can still complete the oldest ID. A TypeScript client and compiled Go agent exercised decline, refusal at capacity, completion, and reuse of the freed slot over stdio. |
| `1c2c0d4` | The negotiated mode alone decides admission to `elicitation/create`. The example client with no advertised modes returned `-32602` for raw form and URL requests over stdio and continued its prompt. |
| `42ae658` | Omitted and null form content each mean no values were supplied. A raw client sent both to the Go agent, then supplied an empty object and a valid object. With a required field, only the empty object failed validation. |

The same review confirmed the advertised capability and JSON boolean required
for boolean configuration options, and UTF-8 on the transport. Five URI fixture
differences retain the published RFC 3986 syntax. The protocol leaves repeat
initialization unspecified. Accepting it in wire order is a Go SDK decision.
[Configuration options](https://agentclientprotocol.com/protocol/v1/session-config-options#boolean-config-options),
[transports](https://agentclientprotocol.com/protocol/v1/transports),
[URI format](https://json-schema.org/draft/2020-12/json-schema-validation#section-7.3.5)
and [initialization](https://agentclientprotocol.com/protocol/v1/initialization).

Reproduce the three repairs with the Go race suite and the focused checks below.
The commands above regenerate the independent TypeScript recordings.

```sh
go test -race . -run 'URL|ElicitationAdmission|AcceptedForm' -count=3
go test . -run 'Boolean|URI|UTF8|TheBytesARealEditorSent|FixturesAgree'
```

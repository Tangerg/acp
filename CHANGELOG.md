# Changelog

This file records caller-visible changes, newest first. The module is pre-1.0, so
a minor release may change its public API. Each released entry will include
migration instructions.

## v0.8.0 — 2026-12-28

- Generated names spell the protocol's initialisms the way Go APIs do. The JSON
  on the wire is unchanged. Rename the identifiers a program uses:

  | v0.7.0 | v0.8.0 |
  | --- | --- |
  | `McpServer`, `McpServerHTTP` | `MCPServer`, `MCPServerHTTP` |
  | `McpServerSse`, `McpServerStdio` | `MCPServerSSE`, `MCPServerStdio` |
  | `McpCapabilities`, the type and the field | `MCPCapabilities` |
  | `McpCapabilities.Sse` | `MCPCapabilities.SSE` |
  | `McpServers` | `MCPServers` |
  | `ClientCapabilities.Fs` | `ClientCapabilities.FS` |
  | `MimeType` | `MIMEType` |

- An error names this package once, at its start. Failures to encode params and
  to decode a result now say which operation they belong to.
- A refusal sent to the peer no longer starts its `message` with the `acp:`
  prefix. The codes are unchanged. Branch on `errors.Is`, `errors.As` or the
  error code; code that matches the text needs the new wording.

## v0.7.0 — 2026-12-12

- Use `turn.Cancel(ctx, params)` for actions tied to a particular prompt. If
  its answer has arrived, cancellation succeeds without writing to the peer.
  The next prompt is safe even if an earlier cancellation callback runs late.
  Keep using `session.Cancel` for an unconditional session notification.
- The minimum Go version is 1.27.5.

## v0.6.0 — 2026-12-10

- `ClientSession.Prompt` returns a `*PromptTurn` once the prompt is on the
  wire, and `PromptTurn.Wait` returns the agent's answer. A `Cancel` issued
  after `Prompt` returns now always names that turn, so a client no longer has
  to watch its transport to learn when a cancellation can follow the prompt.
  Replace `answer, err := session.Prompt(ctx, params)` with
  `turn, err := session.Prompt(ctx, params)` followed by
  `answer, err := turn.Wait(ctx)`. Cancelling the context passed to `Wait`
  still cancels the request but not the turn, and a later `Wait` still receives
  the answer.

- A prompt handler's context now ends with a cause that says why:
  `ErrTurnCancelled` for session/cancel, `ErrSessionClosed` for session/close,
  `ErrRequestCancelled` for `$/cancel_request` and `ErrConnectionClosed` when
  the connection ends. Read it with `context.Cause`. An agent that kept a turn
  alive across a lost connection by wrapping its transport can drop the wrapper
  and branch on the cause instead.

## v0.5.0 — 2026-12-03

- An accepted form can omit `content` or send `null` even when the form lists
  required properties. A submitted object still has to include those properties.
  Call `accepted.Content.Get()` to check whether the user supplied values.

- `elicitation/create` returns invalid params (`-32602`) for an unadvertised
  mode even when the client advertised zero modes. Clients previously returned
  method not found (`-32601`) in that case.

- Generated ACP payloads reject malformed UTF-8 in object keys before encoding.
  Distinct map entries and form fields retain their names on the wire.

- New URL elicitations at capacity now return `ErrLimitExceeded`. Complete an
  existing interaction and retry. Accepted IDs remain unique on their connection
  even when no completion has been sent.

- Building the module now requires Go 1.27.4 or later. Development and
  reference recording use Node.js 26.

- Replace a `CreateElicitationParams{Mode: ...}` literal with
  `NewFormElicitation(message, schema)` or `NewURLElicitation(message, id, url)`.
  Set `Meta` or the session's `ToolCallID` on the returned params as needed.
  Both modes expose `*ElicitationRequestScope` and `*ElicitationSessionScope`
  to client callbacks. These replace the four mode-specific scope wrappers.

- The 14 generated handle parameter types relinquish `MarshalJSON` and
  `UnmarshalJSON`. Pass `PromptParams` to `session.Prompt`; use
  `PromptRequest{SessionID: id, Prompt: blocks}` with `encoding/json`.
  The same migration applies to the session, workspace and terminal methods.

- Stable ACP v1.35.0 reserves `type: "boolean"` for JSON boolean values in
  `session/set_config_option`. Send `{"type":"boolean","value":true}` for a
  boolean or `{"value":"enabled"}` for a selection. A string with the boolean
  tag now receives invalid params. The reference SDK is 2.12.0.

- Loading or resuming a session returns a handle for the ID sent on the wire,
  including when the original input is reused after delivery.
- The agent applies a session close to the preceding prompt and checks
  authentication against the methods offered when the request arrived.
- Metadata rejects invalid UTF-8 in keys and raw JSON at insertion or decoding.
  A rejected update preserves the previous value.

- A response with a readable ID and an incorrect or missing JSON-RPC version
  now fails the call it answers. Other calls on the connection remain usable.
- An in-memory transport writer can reuse its envelope and payload buffers
  after `Write` returns. The reader owns the delivered message.
- A command with a preconfigured standard input or output is rejected before
  the transport takes any pipes or changes its shutdown settings.
- Direct-message transports validate response payloads even when an extension
  caller discards the result. Transport authors can use
  `jsonrpc.Response.DecodePayload` for the same checks.
- `errors.Is` compares a reported ACP error with the target's own code. Wrapped
  and joined errors on the reporting side retain their usual Go behavior.
- Cancelling a call while the connection is applying its response no longer
  sends a redundant cancellation to the peer.
- A client keeps the session update handler it was constructed with when its
  caller reuses the configuration for another client.
- A client that installs both elicitation handlers and advertises one mode
  enforces its stated choice on incoming requests.
- A successfully written session opening still invokes `SessionOpened` when
  connection shutdown overlaps the write. `Wait` covers the callback.
- The client recognizes a URL elicitation completion or identifier reuse as
  soon as the agent can read its create response, including during the write.

## v0.4.0 — 2026-11-24

### Protocol

- The schema pin moves from `schema-v1.29.1` to `schema-v1.34.1`, and the
  reference SDK to 2.9.1. Plans, state, subagent and session-message updates,
  system prompts and session cancellation capabilities are generated, and every
  new capability is enforced: an agent sends plan, subagent, notice and
  compaction updates only to a client that advertised them, and a client sends a
  system prompt only to an agent that advertised it.
- A second `initialize` renegotiates instead of being refused, as the reference
  implementation allows. Initialize is judged in wire order, so a request that
  follows it on the wire is always served under its agreement.
- `"params": null` is accepted wherever the method's params require no
  property, instead of being refused or, on an agent, crashing the process.
- A line that is not a valid message is answered with `-32700` or `-32600`, or
  fails the one call a malformed response names, and the connection keeps
  reading. A standard notification sent with an id is answered `-32601`. A request
  reusing the id of one still being served is refused alone instead of ending
  the connection.
- An `authenticate` with no handler is answered `-32601` before its method id is
  checked. Invalid `authMethods` entries in an initialize response are dropped and
  logged instead of failing the handshake.
- `session/close` and `session/delete` answered resource-not-found succeed,
  because the end state is the same.
- A notification this side does not recognise, `_`-prefixed or not, is ignored
  silently, as the protocol asks and the reference implementation does.
- A method the other peer serves is answered `-32601` naming that peer, without
  consulting a capability: an agent asked to read a file no longer blames the
  client's own `fs` advertisement.

### Breaking changes

- `ClientConn.Peer` and `AgentConn.Peer` are now `Negotiated`, returning a
  `Negotiated` value in place of the removed `PeerInfo`. The `ProtocolVersion`
  field is gone: a connection only ever speaks `CurrentProtocolVersion`. Rename
  `conn.Peer()` to `conn.Negotiated()`.
- Every client handler receives the `*ClientConn` the request arrived on, after
  its context: `SessionUpdate`, `RequestPermission`, `ReadTextFile`,
  `WriteTextFile`, the `TerminalHandlers` and `ElicitationHandlers` fields, and
  both fallbacks. An agent's `CallFallback` and `NotifyFallback` likewise receive
  the `*AgentConn`. One client can drive several agents that use the same session
  identifier, so only the connection says which agent is asking. Add the
  parameter, named `_` where the handler does not need it.
- Projection types follow their request names: `CloseParams` is
  `CloseSessionParams`, `SetModeParams` is `SetSessionModeParams`, and
  `SetConfigOptionParams` is `SetSessionConfigOptionParams`.
- A call or value the peer never advertised is refused with an error wrapping
  `ErrNotAdvertised` instead of an `*Error` carrying a wire code, so a local
  refusal cannot be mistaken for the peer's answer. Replace checks for
  `ErrorCodeMethodNotFound` or `ErrorCodeInvalidParams` on outbound calls with
  `errors.Is(err, acp.ErrNotAdvertised)`.
- `ErrTooManyPendingCalls` is replaced by `ErrLimitExceeded`, which every
  `Limits` breach wraps with the bound it names. `Limits.SessionHandles` is
  removed, because the connection no longer caches session handles;
  `Limits.OutstandingElicitations` bounds URL interactions awaiting completion.
- `Close` reports only a failure to release what the connection owns. Why the
  connection ended is `Wait`'s to report, so a deferred `Close` no longer returns
  an error this caller did not cause. An operation on an ended connection returns
  an error wrapping both `ErrConnectionClosed` and the failure that ended it.
- `CallFallback` returns `any`, which the connection encodes, instead of
  `json.RawMessage`. A fallback returning raw JSON keeps working unchanged.
- The transport constructors return their concrete types: `*CommandTransport`,
  `*StdioTransport`, `*IOTransport` and `*InMemoryTransport`. Each still
  satisfies `Transport`.
- Package `jsonrpc` defines its types instead of aliasing an internal package.
  `jsonrpc.Error` is removed; `Response.Error` is the raw error object, which
  `acp.Error` decodes. Build identifiers with `StringID`, `Int64ID` and `NullID`.
  A custom transport returns the `*jsonrpc.DecodeError` from `DecodeMessage` for
  an undecodable message, and the connection keeps reading.
- `ElicitationRequestScope` is exported. A client reads a request-scoped
  elicitation's `RequestID` from it, now a `jsonrpc.ID`; an agent still never
  sets the scope.
- `ClientConn.Authenticate` refuses an identifier the agent did not offer, or one
  naming a terminal method, with an error wrapping `ErrNotAdvertised` instead of
  an `*Error` carrying `-32602`, like every other local refusal. Replace checks
  for `ErrorCodeInvalidParams` on `Authenticate` with
  `errors.Is(err, acp.ErrNotAdvertised)`.

### Added

- `Meta.All` enumerates `_meta` entries, so a proxy can forward keys it does not
  understand.
- `AgentConfig.Cancel` is optional. The connection cancels the running `Prompt`
  handler's context whether or not it is set.
- `ErrResourceNotFound` matches a peer's `-32002`, the code the protocol gives
  a session or file the peer does not have.
- `AgentConfig.SessionOpened` runs once a successful `session/new`,
  `session/load` or `session/resume` answer is on the wire, with the session's
  handle. A `NewSession` handler has no session to update, and an update sent
  before the answer names a session the client does not know, so an agent had no
  way to announce its slash commands before the first prompt. Zed showed none
  for a new thread until then.

### Fixed

- An elicitation handler returning neither a response nor an error is answered
  `-32603`, as every other handler is, instead of putting `"result": null` on the
  wire.
- A client holds its handlers' responses to the negotiated capabilities, as an
  agent already did.
- A request identifier that is not a string, null or int64 is no longer echoed
  into the decode error, so a peer cannot write an arbitrarily large value into
  the logs.
- A request's `sessionId` is decoded once. A second, case-insensitive decoder
  let one message claim a session's turn and cancel another's.
- Opening more than 1024 sessions no longer ends the connection.
- `StdioTransport` never closes the process's standard streams, and `Agent.Run`
  returns when its context ends even while the client holds stdin open.
- A write honours its context only while it waits for the stream; cancelling one
  caller no longer tears down a connection other sessions share. An interrupted
  write is no longer reported as a clean close.
- `ClientSession.Cancel` is committed once it starts. Its context decides only
  whether it starts; a failure to send `session/cancel` after pending permission
  requests were answered ends the connection instead of leaving the peers
  disagreeing about the turn. A prompt started while a cancellation is being
  written waits for it instead of returning `ErrPromptInProgress`.
- A permission request whose answer cancellation already claimed is not handed to
  its handler, so the user is not shown a question nobody can answer.
- A cancelled prompt keeps the `_meta` of the response its handler returned.
- `Agent.Run` waits for running handlers even when closing fails.
- A form elicitation accepted without content is validated as `{}`, so required
  fields are enforced.
- A handler response the negotiated capabilities do not permit is logged with
  its method before the peer is answered `-32603`.
- A failed subprocess start reports the start error alone.
- Failure logs carry the method and error as attributes.
- URL elicitations awaiting completion forget the oldest at the bound instead of
  refusing new ones, because completing one is optional.

## v0.3.0 — 2026-10-22

### Fixed

- Inbound requests retain one identity through response settlement and handler
  completion. Automatic refusals use the same response path, remain bounded,
  and cannot release a reused request ID. Concurrent turn cancellations wait
  for the same pending permission responses before sending `session/cancel`.
- A peer may reuse a request ID as soon as it receives the response, even if the
  local write has not returned. Response claims own that transition; old handler
  and write completion cannot affect the successor.
- Turn cancellation waits for its prompt write to finish, so the notification
  cannot reach the agent before the prompt it cancels. An already-cancelled
  cancellation context does not change the turn or its pending permissions.
- Completed client turns release their records. Session handles follow ordered
  responses even after a caller stops waiting, including late close and delete
  successes. A handler editing its request cannot redirect prompt cancellation
  or session retirement to a different session.
- Extension result decoding runs in the waiting caller. A custom decoder can
  call the same connection, and cancellation cannot return its result object
  while that decoder is still modifying it.
- Shutdown drains the reader's final response before ending delivery. Nil
  messages from custom transports end the connection with an error. Notifications
  queued before shutdown drain without inheriting its cancelled context; queued
  requests retain cancellation, regardless of which batch delivers them.
- Byte-stream transports have one explicit release owner. A shared read/write
  resource is closed once, so normal shutdown no longer reports a second close
  as a failure. Concurrent closers observe the same release result.
- A failed outbound write returns its own error even when releasing the stream
  makes the read loop fail first. An interrupted call or notification retains
  its context error; `Wait` still reports the connection's first terminal error.
- Terminal operations serialize admission and sending with release. Waiting for
  an exit still permits kill and release; copied handles share the same release
  state. Request-scoped elicitations reject a context from another connection or
  an already answered request, and their writes complete before the parent
  response can release their scope. Form answers are validated against the
  original request even if a handler edits its form.
- Waiting for an admitted request-scoped elicitation write shares the parent's
  response deadline. A peer that stops reading cannot keep the parent blocked
  outside that deadline; shutdown settles the response and releases its records.
- A request cancelled through `$/cancel_request` still returns `-32800` when its
  handler's result cannot be encoded. Response construction applies cancellation
  after detecting result failures, while preserving valid completed results.
- Non-nullable array items and JSON-RPC error members reject `null` instead of
  silently becoming zero values. Error data preserves explicit null regardless
  of whitespace.
- Form validation and schema generation retain exact JSON numbers. Adjacent
  integers beyond float precision no longer collapse onto the same bound, and
  generation refuses narrower ranges that a Go scalar cannot enforce. Defaults
  are checked at every schema location with the same validator. The private form
  projection preserves ACP's null-as-absent options and the meaning of
  cardinalities beyond Go's address space without changing the wire model.
- Markdown checks use the maintained core API with Git's tracked file list,
  removing the CLI's vulnerable glob dependency chain while retaining the rule
  configuration. The math renderer is upgraded to KaTeX 0.19.0 throughout the
  dependency graph, fixing inherited trust settings rather than filtering the
  audit findings. The audit gate now rejects low-severity findings too, and
  executable regression checks cover renderer trust, math parsing, and Markdown
  violations in tracked hidden paths.

### Form validation contract

Patterns that the validator cannot compile now return a schema error. Previously
they were silently removed, allowing answers that violated the requested form.
Callers using unsupported patterns must supply a supported expression before
accepting an answer; no expression is weakened or accepted without validation.
`format` remains a JSON Schema annotation.

### Transport contract

**Breaking:** `NewIOTransport` now takes `*IOConfig` with required `Reader`,
`Writer`, and `Close` fields. The old two-argument constructor is removed. For a
shared connection or file, migrate to:

```go
transport := acp.NewIOTransport(&acp.IOConfig{
	Reader: stream,
	Writer: stream,
	Close:  stream.Close,
})
```

For separate streams, use `Close: func() error { return errors.Join(reader.Close(), writer.Close()) }`.
The configuration is copied. The callback owns release and runs once during
connection shutdown; setup failure leaves resource ownership with the caller.

`Connection.Close` must unblock pending reads and writes. Byte-stream writes now
honor cancellation while queued and close their owned streams when interrupted
after writing starts; that failure ends the connection because commitment is
uncertain. Already closed streams refuse further I/O, and short writes are
reported. `IOConfig.Close` must support this close behavior; a no-op callback is
suitable only when I/O cannot remain blocked.

## v0.2.4 — 2026-09-07

Nothing here is caller-visible: `gorelease` reports the exported surface
identical to v0.2.3, no exported signature changed, every refusal message is
byte-identical to the one it replaced, and the protocol target has not moved.
What changed is that several rules the code stated more than once now have one
statement each, and one promise the code made in prose is now held to by a test.

### Changed

- **An operation that duplicated the one it should have composed.**
  `ClientSession.Prompt` re-implemented `link.await`: the same three-way select
  over the answer, the connection ending and the caller's context, with the same
  branch for each. Its context arm was `await`'s arm for a call whose abandon
  callback is set — which a prompt's is, because that callback is what keeps the
  turn registered after the caller stops waiting. It composes `await` now.

- **The two elicitation modes were four loose strings.**
  `clientCapabilities.elicitation.form` and `.url` appeared as literals in three
  files and were built by concatenation in a fourth: one schema path, two
  spellings, nothing holding them together. A mode is one value that knows its
  wire spelling, its capability path and how to read it out of an advertisement,
  and the path is written once.

- **"Parameter capability" had a name in the prose and no type.** Each check
  spelled the concept out as three loose values assigned inside a switch and
  tested after it, where the default `true` — a content block with no arm must
  pass — was invisible. It is a type now, each arm answers where it decides, and
  an unnamed arm passes by not being named.

- **Three dispatchers had one body.** `dispatchCall`, `dispatchConnCall` and
  `dispatchSessionCall` differed by one line: which handle the scope hands over.
  The other two are adapters over the first.

- **Smaller ones of the same kind.** `deliverRequest` took two
  `context.Context` parameters that are never both used, so swapping them
  compiled; the delivery that already carries one now chooses. `publish` was one
  rule written twice. `authenticationMethod` returned two positional booleans.
  `TerminalHandlers.check` iterated a map keyed by its own field names and sorted
  afterwards to undo the iteration order. `link.call` and `beginGatedCall` both
  spelled out send-and-decode.

### Verification

- **The outbound capability gate is now tested for what it promises.** The
  existing test drove five gated operations against an agent that advertised
  nothing — but that agent refuses them too, with the same message, so it passed
  whether the client asked the gate or the agent did. Deleting the check from
  `ClientConn.Logout` left it green. `client.go` claims the call is never sent
  and that the round trip is the reason; a recording transport now holds it to
  that, and fails when the check is removed.

## v0.2.3 — 2026-09-05

Nothing here is caller-visible: `gorelease` reports the exported surface
identical to v0.2.2, no exported signature changed, and the protocol target has
not moved. What changed is a naming rule and the check that now holds it.

### Changed

- **Every production error that shadowed another is named for what it is.**
  `govet`'s shadow check was already enabled and this file's configuration
  claimed it enforced "the zero-shadowing property". It did not: the default rule
  reports only a shadow whose outer variable is read again afterwards, which is
  already a bug, and says nothing about the shape that merely reads like one.
  Strict mode found 57 outside tests.

  None was a bug, but one was worse than a naming problem. `objectKeys` wrote
  `key, ok := tok.(string)` inside a loop whose `tok` shadowed the outer
  delimiter token, so the line asserted on something other than what it appeared
  to. The rest now follow the convention the package already used in places —
  `decodeErr`, `scopeErr`, `reserveErr` — and strict mode is on, with tests
  excluded for a stated reason. The generator emits `invalid` for the validate
  call it writes, so the generated file stays clean without an exclusion.

- **Receivers are the type's initial rather than a whole word.** Twenty-one
  methods took `config`, `handlers`, `response`, `schema`, `msg` or `err` where
  the rest of the package used a letter. `ID` keeps `id`, which Go's own guidance
  allows as a two-letter abbreviation and which does not read as a loop index;
  the single-letter receivers that are not initials stay, because
  `urlElicitation`, `urlElicitations` and `urlElicitationCompletion` share both a
  file and a first letter, as do `handshake` and `handshakeAttempt`.

## v0.2.2 — 2026-09-04

No API change: `gorelease` reports the exported surface identical to v0.2.1, and
the protocol target has not moved. This release is repository engineering — the
checks that were not checking, and one bound that was wired by hand.

### Fixed

- **The release gate asked a question a published tag cannot answer.** On a tag
  push it ran `gorelease` in a mode that refuses a version which already exists:
  `-version` because the version is taken, and suggest mode because it needs the
  baseline to be the newest release, which the tag just pushed now is. So it
  failed on v0.2.0 and again on v0.2.1, both times for a reason that had nothing
  to do with the release it was guarding.

  Compatibility against the baseline is a pre-tag question, and
  `scripts/release.sh` is where it is asked, while the answer can still stop
  something. A tag push now asks what survives publication instead: whether the
  module can be released under this version at all, which catches a major bump
  whose module path was not bumped with it. `workflow_dispatch` keeps the full
  comparison, because a version named there does not exist yet.

- **`design/design.md` was not spell-checked**, and had not been since the commit
  that moved the design out of `docs/` rewrote the file list without it. The
  repository's longest prose document — the one README and the package
  documentation both send readers to — was linted and not spelled. `cspell.json`
  now takes markdownlint's set, so the two gates cover the same ten files or
  neither is a gate. The pull request template joins them: a `**` glob does not
  descend into a leading-dot directory, so it has to be named.

- **The bound on outstanding URL elicitations was wired by hand**, once per peer
  type, into a field whose zero value refuses every elicitation. It is now an
  argument, as it already was for the session-handle bound beside it. Nothing had
  tested that wiring end to end — deleting the assignment broke no test — so the
  bound now has a test that drives it through the public API.

### Changed

- `cspell.json`'s word list carried 58 entries no checked file used, one of them
  twice; they were Go-comment vocabulary, and no check reads Go comments. Pruned
  to the 42 the prose needs.
- `actions/setup-node` 6 to 7, and `cspell` 10.1.0 to 10.2.2.

## v0.2.1 — 2026-09-04

No API change: `gorelease` reports the exported surface identical to v0.2.0, and
the protocol target has not moved — still ACP version 1 against
`schema-v1.21.0`, whose two vendored assets remain byte-identical to the upstream
release. What this release corrects is what the repository says about itself.

### Fixed

- **The package documentation's account of the v2 draft.** It said version 2
  "drops eleven of the twenty-five methods rather than adding to them".
  `schema-v2.0.0-alpha.3` drops eleven and adds two — `auth/login` and
  `auth/logout`, the renamed `authenticate` and `logout` — which README.md's own
  table already listed. That claim is read on pkg.go.dev without opening the
  repository, so it now says eleven go and two return under new names.

- **README.md's own version and evidence.** The version table still named
  `v0.1.0` after v0.2.0 shipped, and the cross-SDK fixture count still said 147
  cases after the corpus grew to 154. Both are numbers a reader checks the
  repository against, and neither was checked by anything.

  `scripts/release.sh` now checks them. It already refused a dirty tree, an
  existing tag and a `replace` directive, on the grounds that a published tag
  cannot be corrected; the version the repository states about itself is in that
  same category, because a wrong one is only fixable by a further release. A tag
  therefore now also requires its `## vX.Y.Z` entry in this file and its own row
  in README.md's table.

The rest of the release is internal and has no caller-visible effect:
`awaitHandshake` named two opposite behaviours and now names one, and
`session/set_config_option` sits in the capability table's baseline section,
where its own classification and stated reason already placed it.

## v0.2.0 — 2026-09-03

This release serves every method in the pinned schema. It is the first to cover
elicitation, and the first with a breaking change: the agent's handler signatures,
under **Changed**. Every other entry is additive or a fix.

The protocol target has not moved. This module still speaks ACP version 1 against
`schema-v1.21.0`; see README.md on what it does when it meets a peer that also
speaks the v2 draft.

### Added

- **Elicitation**: `elicitation/create` and `elicitation/complete` are served, so
  the SDK now covers all 25 methods in the pinned schema.

  A client sets `ClientConfig.Elicitation` to an `ElicitationHandlers` whose
  `Form` and `URL` fields each advertise the mode they serve. Both modes arrive
  through one method, so a mode with no handler is refused with invalid-params
  rather than method-not-found. `Complete` is optional even alongside `URL`,
  because the protocol makes sending a completion optional. Setting `Complete`
  without `URL` is refused because no accepted URL interaction could reach it.

  The connection reserves a URL elicitation's identifier while its create request
  is unresolved and keeps it only when the response accepts the out-of-band
  interaction. Decline, cancellation, and failure release it. An accepted ID
  remains outstanding until `elicitation/complete`; clients ignore a completion
  for an ID they do not recognise or have already closed.

  An agent calls `AgentSession.CreateElicitation` to elicit within a session, or
  `AgentConn.CreateElicitation` to elicit within the request it is serving.
  The scope is the operation's and is never named by the caller —
  `ElicitationRequestScope` is not exported, because it holds a JSON-RPC request
  identifier and this API does not surface those.

  A client that advertised elicitation before this release was refused at
  construction; it is now accepted when the handlers back it.

  Both verification layers cover it: 22 cross-SDK fixture cases decided by the
  reference TypeScript SDK, and a recorded subprocess transcript of that SDK's
  agent eliciting from this package's client in both modes.

  The generated closure grows from 142 of the schema's 170 definitions to 153.
  `ElicitationRequestScope` is generated unexported, so the arms that carry it are
  exported types wrapping an unexported one: a client can tell a request-scoped
  elicitation from a session-scoped one without being handed the identifier.

- **`Limits`**: `ClientConfig.Limits` and `AgentConfig.Limits` bound what one
  connection will hold for protocol work — the delivery backlog, the inbound
  calls in flight, the cached session handles, and URL elicitations being created,
  accepted, or completed. A zero field takes the default it had as a constant
  (1024), so existing configurations are unchanged. A negative one is refused by
  `NewClient` and `NewAgent` rather than by the message that would breach it.

  Breaching one of the first three ends the connection: the peer drives those
  populations, so a breach means it is hostile or has run away from an application
  that cannot keep up. The elicitation bound is different — either peer may
  originate one, and a reservation can be refused before any interaction exists —
  so it fails that operation and leaves an otherwise healthy connection alone.

  The bound most applications may need to tune is `QueuedDeliveries`: a turn's
  `session/update` stream is produced by an agent and consumed by a
  `SessionUpdate` handler that may render it, and because a breach ends the
  connection, an application whose handler is slow now has somewhere to say so.

### Changed

- **Breaking: agent handlers take the handle their wire scope names.**
  `NewSession`, `Authenticate`, `Logout`, and `ListSessions` now take an
  `*AgentConn` between the context and the request. `DeleteSession` takes an
  `*AgentSession`, matching the `sessionId` required by its published request
  schema; `Prompt` and `Cancel` already took that session handle.

  A handler is given the handle its method is scoped to. Without it a
  connection-scoped handler could make no outbound call at all, which put the
  specification's own example of a request-scoped elicitation — an agent asking
  the user for something during authentication — out of reach.

  Migration is mechanical: add the corresponding handle parameter.

  ```go
  // before
  NewSession: func(ctx context.Context, request *acp.NewSessionRequest) (*acp.NewSessionResponse, error)
  // after
  NewSession: func(ctx context.Context, conn *acp.AgentConn, request *acp.NewSessionRequest) (*acp.NewSessionResponse, error)

  // before
  DeleteSession: func(ctx context.Context, request *acp.DeleteSessionRequest) (*acp.DeleteSessionResponse, error)
  // after
  DeleteSession: func(ctx context.Context, session *acp.AgentSession, request *acp.DeleteSessionRequest) (*acp.DeleteSessionResponse, error)
  ```

  The extension fallbacks and every `ClientConfig` handler are unchanged.

- `Opt` documents that two codecs decode it and how they differ. A generated field
  goes through the schema-directed codec, which leaves an unreadable optional
  property absent so the rest of a peer's message still arrives; an `Opt` in a
  caller's own type goes through `Opt.UnmarshalJSON`, which reports the failure the
  way `encoding/json` does. Behaviour is unchanged; only the difference was
  previously unstated.

### Fixed

- **A URL elicitation had no transactional lifetime.** IDs leaked after decline
  and cancellation, a completion removed its ID before the notification was known
  to be committed, and abandoning a caller could discard a late response that
  alone decided whether the interaction started. The connection now owns an
  explicit reserve → accepted → completing lifecycle: non-accept responses roll
  back, a confirmed-unsent completion is retryable, and stale rollbacks cannot
  touch a later reuse of the same wire ID.

- **Session scope was a handwritten method list.** It omitted `session/delete`,
  even though the published request requires `sessionId`. The generated method
  descriptor now derives scope from the schema, and the delete handler receives
  the `AgentSession` named by that request.

- **A typed nil could bypass generated union invariants.** An interface holding a
  nil arm is now rejected by every generated union encoder instead of becoming
  `null` or reaching an arm encoder that dereferences it.

- **An elicitation capability was only checked to the method.** An explicit
  `Capabilities` could advertise `form` while only a URL handler existed, and a
  present but empty `elicitation` object was read as advertising the method — so a
  client could say yes and then refuse every call for its mode. Modes are now
  checked against handlers at construction, and an empty object advertises
  nothing.

- **`ClientConfig.clone` shared the elicitation handlers.** The terminal group was
  copied and this one was not, so a caller who kept the pointer could change what a
  running client serves.

- **A typed nil in the mode interface panicked** instead of being refused as a
  parameter error.

- **A request-scoped elicitation could be taken from a session-scoped request.**
  The context proved a request was being served, not that it was one outside a
  session, so a prompt handler could produce a scope the schema defines as being
  for the phases before any session.

- **`format: "uri"` was dropped by the generator.** Every string became a plain
  string, so a URL that names no scheme was accepted in both directions. The
  generator now enforces it and refuses to generate for a format it does not
  implement, rather than ignoring one.

- **A custom mode's scope was checked by property name, not by value.** A numeric
  `sessionId` names what the session scope requires without being one. The catch-all
  arm now runs each candidate's own codec.

- **A boolean session configuration option could be set without the capability
  that grants it.** The schema gates the boolean option type through
  `clientCapabilities.session.configOptions.boolean`, and nothing read it:
  `ClientSession.SetConfigOption` sent a boolean value whatever the client had
  advertised. It is now refused before the write with invalid-params, naming the
  capability, like the three other parameter capabilities.

- **A custom elicitation mode was accepted without a scope.** Each mode carries a
  scope union — a session or a request — and the catch-all arm carries it too. The
  generator read a catch-all arm's declared properties and ignored the arm's own
  alternatives, so this package accepted a message the published schema rejects
  and handed an application an elicitation belonging to nothing. The alternatives
  are now enforced by the same `validate` that already checks the arm's `not`
  clause, in both directions.

- **A map whose values are a union did not survive the wire.** The discriminant
  belongs to the union rather than to the arm, and such a map was going to
  `encoding/json`: it encoded without the discriminant and could not be decoded at
  all. The schema's only such property is `ElicitationSchema.properties`, so
  nothing reached it until elicitation was served.

### Documentation

- **Form answers are checked against the form that asked for them**, on both
  sides, using `github.com/google/jsonschema-go/jsonschema`, the maintained
  validator used by the official MCP Go SDK. Supported `pattern` constraints are
  enforced. A valid ECMA-262 pattern that Go's regexp dialect cannot compile is
  left uninterpreted rather than making a valid ACP schema unusable; `format`
  remains an annotation because the validator does not assert it.

- **Three more runnable examples**: session configuration options, the session
  lifecycle (list, resume, delete, and the refusal for an unadvertised
  `session/load`), and a custom `Transport` — the extension point whose
  concurrency contract had prose but no demonstration.

- **The v2 draft**: README.md says what this module does when it meets a
  v2-capable peer, why there is no flag for it, and what the migration will be.
  The answer is measured rather than guessed: against the pinned v1.21.0,
  `schema-v2.0.0-alpha.3` keeps 14 of the 25 methods, dropping all five
  `terminal/*` and both `fs/*` among them.

- **The unstable channel**: upstream also publishes `schema.unstable.json`, which
  at v1.21.0 adds 95 definitions and 17 methods — `session/fork`, `nes/*`,
  `providers/*`, `document/did*`, `mcp/connect`. This module generates from the
  stable asset alone, so those are not reachable through it, not even by hand:
  none of the 17 names begins with `_`, and the extension API carries only names
  the protocol reserves for implementations. README.md says so where somebody
  choosing a library would look, and `design/design.md` says why the obvious
  middle course does not exist.

## v0.1.0 — 2026-09-02

This is the first release. It implements both peers of Agent Client Protocol
(ACP) version 1 against the published `schema-v1.21.0` assets.

### Added

- **Client and agent APIs**: `NewClient` and `NewAgent` build reusable peers
  from explicit `Config` structs. `ClientConn` and `AgentConn` represent logical
  connections, while `ClientSession`, `AgentSession`, and `TerminalHandle` bind
  protocol identifiers to the connection that owns them.
- **Turns and session lifecycle**: the SDK serves `session/new`, `session/load`,
  `session/resume`, `session/list`, `session/delete`, `session/close`,
  `session/prompt`, `session/cancel`, `session/set_mode`,
  `session/set_config_option`, `session/update`, and
  `session/request_permission`.
- **Authentication**: `authenticate` and `logout` support agent-managed
  authentication. `errors.Is(err, acp.ErrAuthRequired)` identifies the documented
  authenticate-and-retry flow from `session/new`.
- **Workspace operations**: agents can call `fs/read_text_file`,
  `fs/write_text_file`, and all five `terminal/*` methods through session and
  terminal handles.
- **Transports**: `NewCommandTransport` owns an agent subprocess and its bounded
  shutdown. `NewStdioTransport`, `NewIOTransport`, and `NewInMemoryTransports`
  cover stdio, custom streams, and peers in one process. Custom transports
  implement the documented `Transport` and `Connection` contracts.
- **Extension methods**: both peers can call, notify, and handle
  implementation-specific methods whose names begin with `_`. Standard and
  future reserved ACP method names cannot bypass typed dispatch.
- **Wire values**: `Opt` preserves absent, explicit-null, and present JSON states.
  `Meta` owns encoded extension JSON so configuration and `Peer()` snapshots
  remain immutable.
- **Protocol errors**: generated `Error` and `ErrorCode` types integrate with
  `errors.Is` and `errors.As`. `ErrRequestCancelled`, `ErrConnectionClosed`,
  `ErrPromptInProgress`, and `ErrTerminalReleased` cover local control flow and
  lifecycle boundaries.
- **Generated protocol surface**: `schema.gen.go` contains the transitive public
  closure for every implemented operation, currently 142 of 170 definitions.
  Generation uses committed release assets and runs without network access.
- **Resource limits**: each connection bounds message size, queued delivery
  count, inbound calls, session handles, and protocol-owned write waits.
  Exceeding a count limit ends the connection instead of silently dropping
  protocol state.
- **Runnable examples**: package examples cover turns, cancellation,
  authentication, terminals, extensions, `Opt`, and `Meta`. The `examples/`
  programs run the same client and agent over a subprocess pipe.

### Behavioural guarantees

- **Capability enforcement**: optional handlers derive advertisements. Explicit
  capability structs replace the derived advertisement and fail construction
  when they claim an unsupported method. Both inbound and outbound calls enforce
  the negotiated capability. Three capabilities gate parameters rather than
  methods, and the client checks them before sending: prompt content against
  `promptCapabilities`, `http` and `sse` MCP servers against `mcpCapabilities`,
  and `additionalDirectories` against `sessionCapabilities`.
- **Absolute paths**: the protocol requires every path it carries to be absolute,
  and the SDK refuses to send a relative one from a workspace call or a session
  setup. It accepts POSIX and Windows forms, because the path describes the
  peer's filesystem rather than the sending process's.
- **Handshake ordering**: `Client.Connect` returns only after a validated
  handshake. `Agent.Connect` starts reading before `initialize`, but its outbound
  calls wait until the response is written. Invalid initialize parameters do not
  poison the connection; attempts remain serialised in wire order.
- **Turn cancellation**: cancelling a prompt context stops the local caller
  waiting and sends `$/cancel_request`. `ClientSession.Cancel` instead ends the
  turn, resolves pending permission requests as cancelled, and requires the agent
  to answer the prompt with `StopReasonCancelled`.
- **Ordered notifications**: notification handlers retain wire order, and a
  response is delivered after preceding notifications. A notification handler
  must therefore not call the same connection and wait synchronously.
- **Session shutdown**: successful `session/close` cancels active work before the
  handler frees resources, and removes the connection's cached session handle. A
  client also drops its cached handle when `DeleteSession` succeeds.
- **Terminal release**: after a release request reaches the transport, every
  operation on that handle returns `ErrTerminalReleased`. A local refusal before
  transport delivery rolls the claim back.
- **Exact JSON-RPC envelopes**: member names are case-sensitive. Responses require
  exactly one of `result` or `error`; request identifiers preserve absent, null,
  string, and exact int64 values. Reusing an active request identifier ends the
  connection.
- **Error privacy**: only an explicit ACP `Error` reaches the peer. Other handler
  errors are logged through the configured logger and become `-32603 Internal
  error` on the wire.

### Changed before first release

- The vendored v1.21.0 schema now comes from the published release assets.
  Experimental provider, ACP-carried MCP, document sync, NES, session fork,
  compaction, and position-encoding definitions from a repository checkout are
  not part of the generated API.
- `Meta` is an owned JSON value rather than `map[string]any`. Use `NewMeta`,
  `Set`, `Decode`, and `Delete`.
- `jsonrpc.Response.Error` is `*jsonrpc.Error`, the only structured error shape a
  JSON-RPC response can carry.

### Verification

- 125 cross-SDK fixtures use TypeScript SDK validators generated from the pinned
  schema.
- Four subprocess transcripts run this client against an agent built with the
  reference TypeScript SDK.
- A recorded Zed 1.17.2 session exercises the agent side through a prompt, a
  command run through the editor's terminal, and cancellation from its stop
  button.
- Two fuzz targets require wire normalisation to reach a fixed point.
- Concurrency and shutdown run under `testing/synctest`, the race detector, and
  the Linux, macOS, and Windows build matrix.

### Migration

Nothing to migrate from: this is the first release.

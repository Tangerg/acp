# Testing the ACP SDK

Keep a test when its failure identifies a broken SDK promise or prevents a bad
release. Ground it in an explicit requirement, a recorded peer exchange or a
reproduced defect. In review, name the affected caller and the observable
failure. If two tests prove the same guarantee through the same observable
outcome, keep the clearer proof. A Go value built by a caller and a message captured from
an editor exercise different entry points. Take the expected bytes or decision
from the contract or recording.

Use the published stable ACP v1 protocol text for behavior and its pinned schema
for wire types. TypeScript SDK observations and editor recordings establish
interoperability. If an observation conflicts with the protocol, record the
relevant clause and exercise the specified behavior through a public entry point.
[ACP v1 protocol](https://agentclientprotocol.com/protocol/v1/overview)
and [schema](https://agentclientprotocol.com/protocol/v1/schema).

## Choose the boundary that owns the outcome

| Guarantee | Evidence |
| --- | --- |
| Session admission, cancellation, permissions and capabilities | Connect the SDK peers, or drive one peer with JSON-RPC messages. Observe the result, callback, error code or message order. A raw peer can send input the typed client prevents. |
| Public Go types and wire compatibility | Exercise the public codec with a pinned TypeScript fixture, a recorded editor message or an independently specified wire example. Check omitted fields, nulls, discriminants or exact bytes when the contract distinguishes them. |
| Transport and process lifetime | Drive the public transport. Use real pipes, a child process or a temporary filesystem when closing, reaping or file access is the guarantee. |
| Schema generation and distribution | Run the generator against the pinned inputs and check its published outputs. For an unsupported schema change, exercise the generator with the smallest input that used to produce a wrong artifact. Keep release, build and documented package-boundary checks. |

A private helper, a constructor branch, a planner's internal representation or
a mock's recorded answer is insufficient evidence by itself. For example, a
second prompt sent by a raw peer must receive an invalid-request response. A
second test that manually claims the same slot in a map adds no evidence about
what the peer receives. For Go exports, use a caller's expected result. A call
added solely to make a symbol reachable cannot establish that contract.

## Make failures reproducible

- Use recorded inputs for the default suite so it runs offline without credentials.
  Refresh independent reference evidence when the protocol pin changes.
- Install observers before starting work. Wait for the relevant write, reply,
  completion or teardown. Control a clock or pause an external I/O boundary only
  when its ordering matters. Bound a stalled wait and report which phase stalled.
- For a repaired defect, reproduce the original failure and then run the same
  check against the fix. Fixed sleeps, retries and wider timeouts hide ordering
  defects. A test-count target or an extra pattern linter cannot establish behavior.

See the [local verification commands](CONTRIBUTING.md#run-checks-locally)
and the [reference recording procedure](CONTRIBUTING.md#interoperability-evidence).

# Contributing

Engineering conventions that apply to every change live in [`AGENTS.md`](./AGENTS.md), and the rules unique to
this repository in [`PROJECT_RULES.md`](./PROJECT_RULES.md). This page covers only what a contributor needs
that neither of those states: the toolchain, the upstream protocol boundary, and how wire behaviour is
evidenced.

Design decisions live in [`design/design.md`](./design/design.md). API doc comments define caller-visible
contracts. Each repository check documents the failure it prevents in `.golangci.yml`, `ci.yml`, or its own
script.

For the dependency graph, state owners and current refactoring work, see the
[architecture map and work log](./design/governance.md).

## Requirements

- **Go at least as new as the `go` directive in [go.mod](./go.mod).** CI tests
  that exact floor and the latest patch in the same Go release, so a newer local
  toolchain cannot hide an unsupported language dependency. Concurrency and
  shutdown tests use `testing/synctest` to avoid sleeps.
- **Pinned checkers.** CI owns the `golangci-lint`, `deadcode`, `gofumpt`, `shfmt`
  and `govulncheck` versions in [its workflow](.github/workflows/ci.yml).
  [`schema/provenance.json`](schema/provenance.json) owns the shared Node and
  `gorelease` pins. Local recording and release scripts require `jq` to read it.
- **Node.js and npm** when changing Markdown or recording reference evidence. Use
  the Node major from the provenance file; `.tools/package-lock.json` pins the
  Markdown dependencies.
- Tests use the standard `testing` package.

This is one module at the repository root. There is no workspace file, and a plain checkout builds.

The Markdown toolchain installs into `.tools` rather than the repository root. Go's `./...` pattern walks every
directory that does not begin with a dot or an underscore, so a root `node_modules` would expose vendored Go
source from npm dependencies to `go build`, `go vet`, and the reachability gate. The npm scripts return to the
repository root before checking Markdown.

## Run checks locally

The focused development loop while editing:

```sh
gofumpt -w .
go generate ./...
go test ./...
```

The required checks before opening a pull request:

```sh
set -eu
unformatted=$(gofumpt -l .)
test -z "$unformatted"
shfmt -d scripts
go vet ./...
go test -race -count=1 ./...
golangci-lint run ./...
govulncheck ./...
scripts/check-reachability.sh
go mod tidy -diff
go run ./internal/cmd/schemagen -check
(cd .tools && npm ci && npm run docs:check)
```

CI additionally runs fuzz targets, the declared module floor, platform-specific
lint, and the cross-compilation matrix. Its generation check builds the tool
without the public SDK sources so generation can start from a fresh schema pin.
Run a fuzz target locally with:

```sh
go test . -run '^$' -fuzz FuzzName -fuzztime=30s
```

`docs:check` spell-checks and lints every tracked Markdown file. `.tools/lint-docs.mjs` passes Git's tracked
Markdown paths to the pinned `markdownlint` API; its rule configuration lives in that script. This includes
dot-directories without a glob dependency. `cspell.json` names `.github/**/*.md` separately because its `**`
glob does not descend into a leading-dot directory. Its word list carries only words the checked prose
actually uses; a term that lives solely in Go comments does not belong there, because no check reads them.

The same command audits every dependency at low severity, runs the toolchain's
regression tests, and checks that failed reference recordings preserve a supplied
checkout. Those script tests use Git, Bash, `jq` and `shasum`, with a temporary
local repository and a simulated failing npm command; they use no network.
KaTeX's version has one owner in `.tools/package.json`: the direct development dependency used by those
tests. The `overrides` reference makes the math extension resolve that same patched renderer, because its
upstream range still selects a version affected by the
[inherited-trust vulnerability](https://github.com/advisories/GHSA-238p-pmpm-9mq7). Remove the override when
the extension's declared range admits the pinned renderer. The remaining overrides keep the documentation
tools on the current upstream releases where their parents specify older versions. Retire each override
when the parent accepts that release. Check a clean install with `npm ci`, `npm outdated --all` and
`npm run docs:check` after updating the lockfile.

## The protocol is upstream

The wire grammar belongs to the [Agent Client Protocol
specification](https://github.com/agentclientprotocol/agent-client-protocol). A change to a message name,
field, or its meaning is a change to that specification and belongs in an issue there, not in a pull request
here. What belongs here is the Go shape of it: how the messages are typed, how a connection is owned, and what
a caller holds and for how long.

Say which schema version a wire-affecting change follows.

### The protocol types are generated

Do not edit `schema.gen.go` or `schema/exported.txt`. `internal/cmd/schemagen` writes both from
`schema/schema.json`, and CI regenerates and compares, so a hand edit is reverted by the next `go generate` and
reported by the gate before that.

- Method payloads enter generation through the pinned method directory and schema annotations.
  Record Go-specific roots, bindings and handle projections in the [generator manifest](./schema/manifest.json).
- To change how a shape is generated, change the generator. It refuses a construct it cannot represent instead
  of emitting code that merely compiles, so a new shape produces a generation failure that names the
  definition.
- To move the schema pin, follow [`schema/README.md`](./schema/README.md). It is a reviewable commit, never a
  build step.

## Interoperability evidence

Two Go endpoints can share the same wire bug, so wire behaviour is checked against implementations this
repository did not write. Three corpora do that, and none of them may be written by hand.

| Corpus | What it records | How it is produced |
| --- | --- | --- |
| `testdata/fixtures` | What TypeScript SDK validators make of each input | `scripts/update-fixtures.sh` |
| `testdata/interop` | This module's client against an agent on the reference SDK | `scripts/interop.sh` |
| `testdata/zed` | The agent side against a real editor | Manual, see below |

`go test` replays all three with no network and no Node.

**Fixtures.** The updater generates independent reference validators from this
repository's pinned published schema in the SDK's stable v1 lane. Add a case by
writing its `name`, `why`, and `input`, then run the updater to fill in the outcome.
It needs Node and either the network or `ACP_TYPESCRIPT_SDK` pointing at a checkout
that contains the pinned commit. Both recording scripts execute a clean archive
of that commit in their own temporary directory. They never install, generate or
clean up files in the supplied checkout, and its dirty files cannot change the
recorded oracle. The SDK package version is read from the archived source.

**Interop.** `scripts/interop.sh` runs the reference agent as a real subprocess from that isolated archive. Add
a scenario in `scripts/interop-agent.ts` and `internal/interop`, then record it with the script. Re-record
when the pin moves.

**Zed.** Recording the agent side against a real editor requires a person to drive Zed. Build an agent and put
a wrapper in front of it that tees both directions of the stream to files named for the process, because a
transcript is one connection and Zed starts another whenever the agent is reloaded:

```sh
go build -o /tmp/acp-agent ./examples/agent
cat > /tmp/acp-agent.sh <<'SH'
#!/bin/sh
exec tee -a /tmp/from-client-$$.jsonl | /tmp/acp-agent | tee -a /tmp/to-client-$$.jsonl
SH
chmod +x /tmp/acp-agent.sh
```

Register the wrapper in Zed's `settings.json`, open a scratch directory, and start a thread with it:

```json
{
  "agent_servers": {
    "acp-go": { "type": "custom", "command": "/tmp/acp-agent.sh", "args": [], "env": {} }
  }
}
```

Drive one conversation that includes a prompt, the permission dialog, and the stop button. Save both logs
beside the existing transcript, and record the date and the editor version from its `clientInfo` message.

This replay is a corpus rather than a gate: nothing in it can catch the editor changing. What it catches is
this package changing under bytes another implementation actually sent.

## Public API changes

Any exported change must include:

- A comment that defines behaviour and edge cases instead of restating the name.
- A test in the external package (`acp_test`) showing it from a caller's side. Tests go inside the package only
  in `*_internals_test.go`, and only for properties with no public form.
- Cancellation and concurrency semantics where they apply.
- A [CHANGELOG.md](./CHANGELOG.md) entry when existing callers must change.

A `deadcode` finding on an export asks for caller-side contract coverage. Removal additionally requires an API
review showing that the responsibility is misplaced, duplicated, or cannot be given a coherent contract.

Two changes are compatibility decisions rather than routine cleanup: adding a method to an exported interface
is breaking, and raising the `go` directive raises every dependent's toolchain floor.

## Write tests

Use the [SDK testing standard](TESTING.md) when adding, reviewing or removing tests.

## Create a release

Tags are immutable dependency promises; never move or recreate a published tag.

[`scripts/release.sh`](scripts/release.sh) is the only supported release path. It refuses a dirty tree, an
existing tag, a `replace` directive, and a version the repository's own prose does not claim — `CHANGELOG.md`
must have the entry and `README.md`'s table must name it, because a tag is the one statement of the version
that a later commit cannot correct. It then checks compatibility against the preceding tag before creating and
pushing the release.

Run `scripts/check-release.sh` from a clean checkout to compare its module with the latest tagged baseline.
To check a proposed version, run `scripts/check-release.sh proposed vX.Y.Z`. Both the release
script and CI use that command. CI also checks the module path on a published tag.
The checker reads this module's versions directly from Git and downloads its dependencies
through the configured Go proxy.

Inspect the dry run before enabling its only destructive mode:

```sh
scripts/release.sh X.Y.Z
scripts/release.sh X.Y.Z --execute
```

Do not create tags or edit versions by hand; that would introduce a second release path whose ordering and
failure semantics are not guarded.

## Pull requests

Keep commits reviewable and do not mix unrelated cleanup with behavioural change. Explain the problem, the
user-visible outcome, and the trade-offs. Support every performance claim with a benchmark.

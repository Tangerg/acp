// Command interop drives this module's client against an agent built on the
// TypeScript SDK, and records what crossed the wire.
//
// Two Go endpoints talking to each other share any wire bug they have, so they
// are not release evidence. This is the evidence: a real subprocess, speaking
// newline-delimited JSON, built on the reference implementation.
//
// It is not run by go test. scripts/interop.sh runs it against a pinned SDK
// checkout and commits the transcripts; go test replays those with no network and
// no Node, exactly as the fixture corpus works. The recorded bytes are the
// reference implementation's, so replaying them is still checking this package
// against another implementation rather than against itself.
//
// Usage:
//
//	go run ./internal/cmd/interop -dir testdata/interop -- node_modules/.bin/tsx interop-agent.ts
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"

	"github.com/Tangerg/acp"
	"github.com/Tangerg/acp/internal/interop"
	"github.com/Tangerg/acp/jsonrpc"
)

func main() {
	dir := flag.String("dir", filepath.Join("testdata", "interop"), "where to write the transcripts")
	sdkCommit := flag.String("sdk-commit", "", "the SDK commit the agent was built from")
	sdkVersion := flag.String("sdk-version", "", "the SDK package version")
	schemaTag := flag.String("schema", "", "the schema release the SDK was generated from")
	flag.Parse()

	// The agent is the positional arguments rather than one string to split,
	// because a temporary directory's path may contain a space and splitting on
	// whitespace would find it eventually.
	agentCommand := flag.Args()
	if len(agentCommand) == 0 {
		fmt.Fprintln(os.Stderr, "interop: the agent command is the positional arguments, after --")
		os.Exit(2)
	}
	provenance := interop.Provenance{Commit: *sdkCommit, Version: *sdkVersion, Schema: *schemaTag}

	if err := run(agentCommand, *dir, provenance); err != nil {
		fmt.Fprintf(os.Stderr, "interop: %v\n", err)
		os.Exit(1)
	}
}

func run(agentCommand []string, dir string, provenance interop.Provenance) error {
	for _, scenario := range interop.Scenarios {
		transcript, err := record(agentCommand, scenario, provenance)
		if err != nil {
			return fmt.Errorf("%s: %w", scenario.Name, err)
		}
		encoded, err := json.MarshalIndent(transcript, "", "  ")
		if err != nil {
			return err
		}
		path := filepath.Join(dir, scenario.File)
		if writeErr := os.WriteFile(path, append(encoded, '\n'), 0o600); writeErr != nil {
			return writeErr
		}
		fmt.Printf("interop: %s → %s (%d messages)\n", scenario.Name, path, len(transcript.Messages))
	}
	return nil
}

// scenarioBudget bounds one scenario, including starting the reference agent,
// which runs TypeScript through a transpiler on every start.
const scenarioBudget = 60 * time.Second

// record runs one scenario and returns what crossed the wire.
func record(
	agentCommand []string,
	scenario interop.Scenario,
	provenance interop.Provenance,
) (*interop.Transcript, error) {
	ctx, cancel := context.WithTimeout(context.Background(), scenarioBudget)
	defer cancel()

	cmd := exec.CommandContext(ctx, agentCommand[0], agentCommand[1:]...) //nolint:gosec // the command is this tool's own argument.
	cmd.Stderr = os.Stderr

	recorder := &recordingTransport{inner: acp.NewCommandTransport(&acp.CommandConfig{Command: cmd})}
	seen, err := scenario.Run(ctx, recorder)
	if err != nil {
		return nil, err
	}
	messages, err := recorder.messages()
	if err != nil {
		return nil, err
	}

	return &interop.Transcript{
		Comment: "Recorded by internal/cmd/interop against an agent built on the reference " +
			"implementation. Written by scripts/interop.sh; replayed by interop_test.go. Do not edit.",
		Scenario:   scenario.Name,
		Provenance: provenance,
		Observed:   seen,
		Messages:   messages,
	}, nil
}

// A recordingTransport logs every message in both directions.
type recordingTransport struct {
	inner acp.Transport

	mu       sync.Mutex
	log      []interop.Recorded
	writeErr error
}

func (t *recordingTransport) Connect(ctx context.Context) (acp.Connection, error) {
	stream, err := t.inner.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return &recordingConnection{inner: stream, transport: t}, nil
}

// record fails rather than leave a gap: a transcript missing a message would
// replay as a different exchange.
func (t *recordingTransport) record(from string, message jsonrpc.Message) error {
	encoded, err := jsonrpc.EncodeMessage(message)
	if err != nil {
		return fmt.Errorf("recording a message from the %s: %w", from, err)
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.log = append(t.log, interop.Recorded{From: from, Message: encoded})
	return nil
}

func (t *recordingTransport) writeFailed(err error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.writeErr == nil {
		t.writeErr = err
	}
}

// messages is the transcript, or the write failure that makes it untrue.
func (t *recordingTransport) messages() ([]interop.Recorded, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.writeErr != nil {
		return nil, fmt.Errorf("a recorded message was never written: %w", t.writeErr)
	}
	return t.log, nil
}

type recordingConnection struct {
	inner     acp.Connection
	transport *recordingTransport
}

func (c *recordingConnection) Read(ctx context.Context) (jsonrpc.Message, error) {
	message, err := c.inner.Read(ctx)
	if err != nil {
		return nil, err
	}
	if recordErr := c.transport.record("agent", message); recordErr != nil {
		return nil, recordErr
	}
	return message, nil
}

// Write records a message before writing it, because the agent may answer before
// the write returns and the transcript has to keep wire order. A failed write
// then makes the whole recording fail rather than hold a message the agent never
// read.
func (c *recordingConnection) Write(ctx context.Context, message jsonrpc.Message) error {
	if err := c.transport.record("client", message); err != nil {
		return err
	}
	if err := c.inner.Write(ctx, message); err != nil {
		c.transport.writeFailed(err)
		return err
	}
	return nil
}

func (c *recordingConnection) Close() error { return c.inner.Close() }

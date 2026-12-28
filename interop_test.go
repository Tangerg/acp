package acp_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"

	"github.com/Tangerg/acp"
	"github.com/Tangerg/acp/internal/interop"
	"github.com/Tangerg/acp/internal/jsontest"
	"github.com/Tangerg/acp/jsonrpc"
)

// The interoperability evidence: transcripts recorded against an agent built on
// the reference implementation, replayed here.
//
// Two Go endpoints talking to each other share any wire bug they have, so
// everything else in this package's tests could pass while the wire was wrong.
// These are the other implementation's bytes. scripts/interop.sh produced them by
// running a real subprocess; this replays them with no network and no Node, so
// the check runs on every push rather than when somebody remembers — the same
// arrangement as the fixture corpus, for the same reason.
//
// Replaying rather than re-running does give up one thing, and it is worth being
// precise about what: it cannot catch the reference implementation changing.
// Re-recording is what catches that, which is why the updater is pinned and meant
// to be run on a schedule.

func TestInteroperabilityWithTheReferenceImplementation(t *testing.T) {
	dir := filepath.Join("testdata", "interop")
	files, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil {
		t.Fatalf("filepath.Glob: %v", err)
	}
	if len(files) != len(interop.Scenarios) {
		t.Fatalf("%d transcripts for %d scenarios", len(files), len(interop.Scenarios))
	}
	for _, scenario := range interop.Scenarios {
		t.Run(scenario.File, func(t *testing.T) {
			//nolint:gosec // the scenarios declare filenames under testdata.
			raw, err := os.ReadFile(filepath.Join(dir, scenario.File))
			if err != nil {
				t.Fatalf("os.ReadFile: %v", err)
			}
			var recorded interop.Transcript
			if err := json.Unmarshal(raw, &recorded); err != nil {
				t.Fatalf("json.Unmarshal: %v", err)
			}
			if recorded.Scenario != scenario.Name || recorded.Provenance.Commit == "" || recorded.Provenance.Version == "" || recorded.Provenance.Schema == "" {
				t.Fatalf("missing provenance or wrong scenario in %s", scenario.File)
			}
			ctx, cancel := context.WithTimeout(t.Context(), deadlockGuard)
			defer cancel()
			script := &scriptedTransport{messages: recorded.Messages}
			observed, playErr := scenario.Run(ctx, script)
			if err := script.err(); err != nil {
				t.Fatalf("script.err: %v", err)
			}
			if playErr != nil {
				t.Fatalf("scenario.Run: %v", playErr)
			}
			if !reflect.DeepEqual(observed, recorded.Observed) {
				t.Fatalf("observations = %+v, want %+v", observed, recorded.Observed)
			}
		})
	}
}

// A scriptedTransport plays the recorded agent's side.
//
// It checks this client's outbound messages against the recording as they are
// written, and feeds the recorded agent messages back in order. Request
// identifiers are mapped rather than compared: this client mints its own, and
// insisting they match the recording's would be asserting an implementation
// detail rather than the protocol.
type scriptedTransport struct {
	messages []interop.Recorded
	mu       sync.Mutex
	position int
	failure  error
	// Only the client mints new IDs on replay. Its answers must echo the agent's IDs exactly.
	ourIDs  map[jsonrpc.ID]jsonrpc.ID
	inbound chan jsonrpc.Message
	closed  chan struct{}
	once    sync.Once
}

func (s *scriptedTransport) Connect(context.Context) (acp.Connection, error) {
	s.inbound = make(chan jsonrpc.Message, len(s.messages))
	s.closed = make(chan struct{})
	s.ourIDs = make(map[jsonrpc.ID]jsonrpc.ID)
	return s, nil
}

func (s *scriptedTransport) Read(ctx context.Context) (jsonrpc.Message, error) {
	select {
	case message := <-s.inbound:
		return message, nil
	case <-s.closed:
		return nil, acp.ErrConnectionClosed
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// Write checks one outbound message against the recording, then releases whatever
// the recording says the agent sent next.
func (s *scriptedTransport) Write(_ context.Context, message jsonrpc.Message) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failure == nil {
		s.failure = s.exchange(message)
	}
	return s.failure
}

func (s *scriptedTransport) exchange(message jsonrpc.Message) error {
	if s.position >= len(s.messages) {
		return fmt.Errorf("unexpected client message after the recording ended: %v", message)
	}
	expected := s.messages[s.position]
	if expected.From != "client" {
		return fmt.Errorf("expected the client at message %d, got %q", s.position, expected.From)
	}
	if err := s.compare(expected.Message, message); err != nil {
		return err
	}
	s.position++
	for s.position < len(s.messages) {
		entry := s.messages[s.position]
		if entry.From == "client" {
			break
		}
		if entry.From != "agent" {
			return fmt.Errorf("unknown sender %q at message %d", entry.From, s.position)
		}
		incoming, err := jsonrpc.DecodeMessage(entry.Message)
		if err != nil {
			return err
		}
		if reply, ok := incoming.(*jsonrpc.Response); ok {
			id, found := s.ourIDs[reply.ID]
			if !found {
				return fmt.Errorf("recorded response %s has no pending request", reply.ID)
			}
			delete(s.ourIDs, reply.ID)
			reply.ID = id
		}
		s.position++
		s.inbound <- incoming
	}
	return nil
}

func (s *scriptedTransport) compare(recorded []byte, sent jsonrpc.Message) error {
	if call, ok := sent.(*jsonrpc.Request); ok && call.IsCall() {
		expected, err := jsonrpc.DecodeMessage(recorded)
		if err != nil {
			return err
		}
		if original, ok := expected.(*jsonrpc.Request); ok && original.IsCall() {
			s.ourIDs[original.ID] = call.ID
			normalized := *call
			normalized.ID = original.ID
			sent = &normalized
		}
	}
	encoded, err := jsonrpc.EncodeMessage(sent)
	if err != nil {
		return err
	}
	equal, err := jsontest.Equivalent(recorded, encoded)
	if err != nil {
		return err
	}
	if !equal {
		return fmt.Errorf("the client sent\n  %s\nand the recording has\n  %s", encoded, recorded)
	}
	return nil
}

func (s *scriptedTransport) Close() error {
	s.once.Do(func() { close(s.closed) })
	return nil
}

func (s *scriptedTransport) err() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failure != nil {
		return s.failure
	}
	if s.position < len(s.messages) {
		return fmt.Errorf("the client stopped after %d of the recording's %d messages; the next was %s",
			s.position, len(s.messages), s.messages[s.position].Message)
	}
	return nil
}

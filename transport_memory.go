package acp

import (
	"bytes"
	"context"
	"io"
	"sync"

	"github.com/Tangerg/acp/jsonrpc"
)

// NewInMemoryTransports returns two transports connected to each other. A write
// hands the peer an independent message without encoding or framing it. Closing
// either end closes the pair.
func NewInMemoryTransports() (client, agent *InMemoryTransport) {
	toAgent := make(chan jsonrpc.Message)
	toClient := make(chan jsonrpc.Message)
	closed := make(chan struct{})
	closePair := sync.OnceFunc(func() { close(closed) })
	endpoint := func(read, write chan jsonrpc.Message) *InMemoryTransport {
		return &InMemoryTransport{conn: inMemoryConnection{
			read: read, write: write, closed: closed, closePair: closePair,
		}}
	}
	return endpoint(toClient, toAgent), endpoint(toAgent, toClient)
}

// An InMemoryTransport is one end of a pair from [NewInMemoryTransports].
type InMemoryTransport struct {
	singleUse
	conn inMemoryConnection
}

// Connect opens this end of the pair. Each end connects once.
func (t *InMemoryTransport) Connect(ctx context.Context) (Connection, error) {
	if err := t.claim(); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return &t.conn, nil
}

type inMemoryConnection struct {
	read      <-chan jsonrpc.Message
	write     chan<- jsonrpc.Message
	closed    <-chan struct{}
	closePair func()
}

func (c *inMemoryConnection) Read(ctx context.Context) (jsonrpc.Message, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	select {
	case <-c.closed:
		return nil, io.EOF
	default:
	}
	select {
	case message := <-c.read:
		return message, nil
	case <-c.closed:
		return nil, io.EOF
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (c *inMemoryConnection) Write(ctx context.Context, message jsonrpc.Message) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case <-c.closed:
		return ErrConnectionClosed
	default:
	}
	select {
	case c.write <- copyMessage(message):
		return nil
	case <-c.closed:
		return ErrConnectionClosed
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (c *inMemoryConnection) Close() error {
	c.closePair()
	return nil
}

// The sender can reuse its buffers as soon as the unbuffered send completes.
// Copy before handing off the envelope, preserving even malformed raw members.
func copyMessage(message jsonrpc.Message) jsonrpc.Message {
	switch m := message.(type) {
	case *jsonrpc.Request:
		if m != nil {
			copied := *m
			copied.Params = bytes.Clone(m.Params)
			return &copied
		}
	case *jsonrpc.Response:
		if m != nil {
			copied := *m
			copied.Result = bytes.Clone(m.Result)
			copied.Error = bytes.Clone(m.Error)
			return &copied
		}
	}
	return message
}

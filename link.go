package acp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"unicode/utf8"

	"github.com/Tangerg/acp/jsonrpc"
)

// A receiver serves what the peer sends over a link. There is one link type for
// both peers because the two directions are the same grammar read from opposite
// ends: an agent answering a prompt is simultaneously a caller.
type receiver interface {
	// register runs on the ordered delivery loop, before a call is dispatched,
	// so that the state it records follows the order the peer sent messages in
	// rather than the order goroutines happen to run. It must not block.
	register(call *inboundRequest) registration

	// serveNotification handles one notification on the ordered delivery loop,
	// or reports why it was refused. A notification has no response to carry a
	// refusal, so it is only logged.
	serveNotification(ctx context.Context, request *jsonrpc.Request) error
}

// A registration binds the answer to the request admitted in wire order.
// finished observes the result written by this worker after the request retires.
type registration struct {
	run      func() (any, error)
	finished func(written any)
}

func answered(result any, err error) registration {
	return registration{run: func() (any, error) { return result, err }}
}

// A link is one peer's end of a JSON-RPC connection. Its four collaborators each
// own one invariant: outbound calls must not be registered after the last
// delivery, inbound requests must not be forgotten before their answer is
// written, delivery must preserve arrival order, and the work pool must not grow
// after Wait has begun draining it.
type link struct {
	transport Connection
	receiver  receiver
	logger    *slog.Logger

	life     *lifetime
	calls    *calls
	requests *requests
	queue    *queue
}

func newLink(transport Connection, receiver receiver, logger *slog.Logger, limits Limits) *link {
	if logger == nil {
		// nil means discard and never a default: an agent's stdout is the
		// protocol stream, so a well-meant default logger would corrupt it.
		logger = slog.New(slog.DiscardHandler)
	}
	return &link{
		transport: transport,
		receiver:  receiver,
		logger:    logger,
		life:      newLifetime(),
		calls:     newCalls(limits.PendingCalls),
		requests:  newRequests(limits.InflightRequests),
		queue:     newQueue(limits.QueuedDeliveries),
	}
}

func (l *link) run() {
	l.life.start(l.readLoop)
	l.life.start(l.deliverLoop)
}

func (l *link) readLoop() {
	// Only the producer can certify that no more messages will enter the queue.
	defer close(l.life.readEnded)
	for {
		message, err := l.transport.Read(l.life.ctx)
		if decodeErr, undecodable := errors.AsType[*jsonrpc.DecodeError](err); undecodable {
			if !l.undecodable(decodeErr) {
				return
			}
			continue
		}
		if err != nil {
			// A Read unblocked by this side closing the transport is the owner
			// already inside terminate, and re-entering it would wait on itself.
			if l.life.ctx.Err() == nil {
				l.terminate(err)
			}
			return
		}
		if !l.admit(message) {
			return
		}
	}
}

// undecodable answers a message that framing delivered but JSON-RPC cannot read.
// A malformed response fails only the call it names; anything else is answered
// with an id-less error, without echoing the message back.
func (l *link) undecodable(decodeErr *jsonrpc.DecodeError) bool {
	if decodeErr.ResponseID.IsValid() {
		return l.enqueue(func() { l.calls.fail(decodeErr.ResponseID, decodeErr) })
	}
	code := ErrorCodeInvalidRequest
	if decodeErr.Syntax {
		code = ErrorCodeParseError
	}
	l.logger.Warn("an undecodable message was refused", slog.Any("error", decodeErr))
	return l.refuse(jsonrpc.NullID(), &Error{Code: code, Message: code.String()})
}

// refuse answers a message that has no admitted handler. The delivery queue
// orders the write with subsequent messages and accounts for it while the peer
// is still reading.
func (l *link) refuse(id jsonrpc.ID, failure *Error) bool {
	return l.enqueue(func() {
		ctx, cancel := l.life.detached()
		defer cancel()
		l.writeErrorResponse(ctx, id, failure)
	})
}

// admit is the only place messages enter, so every bound a peer can push against
// is reached from here. A false answer stops the read loop.
func (l *link) admit(message jsonrpc.Message) bool {
	switch message := message.(type) {
	case *jsonrpc.Response:
		if message == nil {
			l.terminate(errors.New("acp: transport returned a nil response"))
			return false
		}
		return l.enqueue(func() { l.calls.deliver(message) })
	case *jsonrpc.Request:
		if message == nil {
			l.terminate(errors.New("acp: transport returned a nil request"))
			return false
		}
		return l.admitRequest(message)
	default:
		l.terminate(fmt.Errorf("acp: transport returned an invalid message of type %T", message))
		return false
	}
}

func (l *link) admitRequest(request *jsonrpc.Request) bool {
	// Cancellation is the one message whose effect must overtake queued work;
	// making it wait behind the request it stops would defeat it.
	if request.Method == methodCancelRequest && !request.IsCall() {
		l.cancelInflight(request)
		return true
	}
	if !request.IsCall() {
		return l.enqueue(func() { l.deliverNotification(request) })
	}

	call, err := l.requests.accept(l.life.ctx, request)
	if errors.Is(err, errDuplicateRequestID) {
		return l.refuse(request.ID, newError(ErrorCodeInvalidRequest, "%s", err))
	}
	if err != nil {
		l.terminate(err)
		return false
	}
	// The request's own context carries its identity to a handler that names the
	// call it is answering without being handed one. See elicitation.go.
	call.ctx = withServingRequest(call.ctx, call)
	if !l.enqueue(func() { l.deliverCall(call) }) {
		call.settle()
		call.finish()
		return false
	}
	return true
}

func (l *link) enqueue(deliver func()) bool {
	if err := l.queue.push(deliver); err != nil {
		l.terminate(err)
		return false
	}
	return true
}

// deliverLoop owns the moment the connection becomes observably over: it is the
// last thing to stop, so nothing it still held is reported as lost.
func (l *link) deliverLoop() {
	defer l.life.finishDelivering(l.calls.close)
	for {
		batch := l.queue.take()
		for _, deliver := range batch {
			deliver()
		}
		if len(batch) > 0 {
			continue // something may have arrived while that batch ran
		}
		select {
		case <-l.queue.awake():
		case <-l.life.readEnded:
			// Drain what arrived before the read side ended: an agent's final
			// tool-call updates and the response after them arrive last.
			for _, deliver := range l.queue.take() {
				deliver()
			}
			return
		}
	}
}

func (l *link) deliverNotification(request *jsonrpc.Request) {
	ctx := l.life.ctx
	if ctx.Err() != nil {
		ctx = context.WithoutCancel(ctx)
	}
	if err := l.receiver.serveNotification(ctx, request); err != nil {
		l.logger.Warn("a notification was refused",
			slog.String("method", request.Method), slog.Any("error", err))
	}
}

func (l *link) deliverCall(call *inboundRequest) {
	entry := l.receiver.register(call)
	call.Params = nil // the bound handler now owns the parameters it needs
	l.life.start(func() {
		var written any
		if call.answerable() {
			result, err := entry.run()
			written = l.respond(call, result, err)
		} else {
			// Turn cancellation has claimed this permission. Wait for its write
			// without showing a dialog that already has its answer.
			<-call.settled
		}
		call.finish()
		if entry.finished != nil {
			entry.finished(written)
		}
	})
}

// cancelInflight acts on a $/cancel_request. One for a request already answered
// is not an error: the peer gave up as the answer was being written.
func (l *link) cancelInflight(request *jsonrpc.Request) {
	var params cancelRequestNotification
	if err := json.Unmarshal(request.Params, &params); err != nil {
		l.logger.Warn("a $/cancel_request could not be decoded", slog.Any("error", err))
		return
	}
	l.requests.cancel(params.RequestID)
}

func (l *link) terminate(cause error) bool {
	return l.life.terminate(cause, func() error {
		err := l.transport.Close()
		if err != nil {
			l.logger.Warn("closing the transport failed", slog.Any("error", err))
		}
		return err
	})
}

// close ends the connection and reports the error releasing its transport, if
// this call released it. It does not wait: messages already accepted are still
// delivered, and wait observes that finishing.
func (l *link) close() error {
	if !l.terminate(nil) {
		return nil
	}
	<-l.life.released
	return l.life.releaseErr
}

// done is closed once delivery has finished.
func (l *link) done() <-chan struct{} { return l.life.delivered }

// send registers and writes a call. It is separate from await because some calls
// settle connection-owned state after their caller stops waiting.
func (l *link) send(ctx context.Context, method string, params any, observer callObserver) (outboundCall, error) {
	if err := ctx.Err(); err != nil {
		return outboundCall{}, err
	}
	encoded, err := encodeParams(method, params)
	if err != nil {
		return outboundCall{}, err
	}
	call, err := l.calls.begin(observer)
	if errors.Is(err, ErrConnectionClosed) {
		return call, l.life.failure()
	}
	if err != nil {
		return call, err
	}
	request := &jsonrpc.Request{ID: call.id, Method: method, Params: encoded}
	if writeErr := l.transport.Write(ctx, request); writeErr != nil {
		l.calls.take(call.id)
		return call, l.writeFailure(ctx, writeErr)
	}
	return call, nil
}

// encodeParams encodes a params member, which a nil argument omits. Other JSON
// values, including null stored in extension metadata, have their own wire
// representation.
func encodeParams(method string, params any) (json.RawMessage, error) {
	if params == nil {
		return nil, nil
	}
	encoded, err := encodePayload(params)
	if err != nil {
		return nil, fmt.Errorf("acp: encoding the params of %s: %w", method, err)
	}
	return encoded, nil
}

func encodePayload(value any) (json.RawMessage, error) {
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	if !utf8.Valid(encoded) {
		return nil, errors.New("the encoded value is not valid UTF-8")
	}
	return encoded, nil
}

func (l *link) call(ctx context.Context, method string, params, result any) error {
	call, err := l.send(ctx, method, params, callObserver{})
	if err != nil {
		return err
	}
	return l.awaitInto(ctx, call, result)
}

// awaitInto waits for a call and decodes its result into a caller-owned value on
// the caller's goroutine: delivery may outlive a cancelled waiter, and a decoder
// may itself call this connection.
func (l *link) awaitInto(ctx context.Context, call outboundCall, result any) error {
	response, err := l.await(ctx, call)
	if err != nil {
		return err
	}
	return decodeResponse(response, result)
}

// awaitFor is awaitInto for a result this package allocates.
func awaitFor[Response any](ctx context.Context, l *link, call outboundCall) (*Response, error) {
	response := new(Response)
	if err := l.awaitInto(ctx, call, response); err != nil {
		return nil, err
	}
	return response, nil
}

// callObserved sends a call whose response settles connection-owned state in
// response order, even after its caller stops waiting.
func (l *link) callObserved(ctx context.Context, method string, params any, accept func(*jsonrpc.Response) error) error {
	call, err := l.send(ctx, method, params, callObserver{accept: accept})
	if err != nil {
		return err
	}
	_, err = l.await(ctx, call)
	return err
}

func (l *link) await(ctx context.Context, call outboundCall) (*jsonrpc.Response, error) {
	select {
	case result := <-call.completed:
		return result.response, result.err
	case <-ctx.Done():
		// Prefer an answer already delivered: arrival and cancellation are
		// routinely ready in the same scheduler turn.
		select {
		case result := <-call.completed:
			return result.response, result.err
		default:
		}
		if l.calls.cancel(call.id) {
			//nolint:contextcheck // the caller is done; cancellation needs its own budget.
			l.cancelRemotely(call.id)
		}
		return nil, ctx.Err()
	case <-l.life.delivered:
		select {
		case result := <-call.completed:
			return result.response, result.err
		default:
		}
		return nil, l.life.failure()
	}
}

func (l *link) notify(ctx context.Context, method string, params any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	encoded, err := encodeParams(method, params)
	if err != nil {
		return err
	}
	if l.life.ended() {
		return l.life.failure()
	}
	if writeErr := l.transport.Write(ctx, &jsonrpc.Request{Method: method, Params: encoded}); writeErr != nil {
		return l.writeFailure(ctx, writeErr)
	}
	return nil
}

func (l *link) cancelRemotely(id jsonrpc.ID) {
	l.life.start(func() {
		ctx, cancel := l.life.detached()
		defer cancel()
		params := &cancelRequestNotification{RequestID: id}
		if err := l.notify(ctx, methodCancelRequest, params); err != nil && !errors.Is(err, ErrConnectionClosed) {
			l.logger.Warn("telling the peer to cancel a request failed", slog.Any("error", err))
		}
	})
}

// writeFailure keeps the connection only when the transport returned the
// caller's exact context error, its proof that nothing was committed. Any other
// failure leaves commitment uncertain, and another write could corrupt the
// stream. The operation's own error is returned either way.
func (l *link) writeFailure(ctx context.Context, err error) error {
	if ctxErr := ctx.Err(); ctxErr != nil && err == ctxErr { //nolint:errorlint // exact identity is the no-commit signal.
		return err
	}
	l.terminate(err)
	return err
}

// respond claims and writes the answer, or waits for the claimant's write.
// It returns the result this worker wrote, or nil after an error or a lost claim.
func (l *link) respond(call *inboundRequest, result any, handlerErr error) any {
	claim, claimed := call.claim()
	if !claimed {
		<-call.settled
		return nil
	}
	defer call.settle()
	return l.writeResponse(call, claim, result, handlerErr)
}

func (l *link) writeResponse(call *inboundRequest, claim requestClaim, result any, handlerErr error) any {
	ctx, cancel := l.life.detached()
	defer cancel()
	if err := call.awaitSending(ctx); err != nil {
		l.terminate(fmt.Errorf("acp: awaiting request-scoped writes before responding: %w", err))
		return nil
	}
	encoded, err := l.encodeResult(call.Method, result, handlerErr)
	if err != nil {
		result = nil
	}
	if call.replyReady != nil {
		call.replyReady(result)
	}
	if err == nil {
		if l.write(ctx, &jsonrpc.Response{ID: call.ID, Result: encoded}) {
			return result
		}
		return nil
	}
	// Acting on $/cancel_request permits only a valid result or -32800.
	if claim.cancelled {
		err = newError(ErrorCodeRequestCancelled, "request cancelled")
	}
	l.writeErrorResponse(ctx, call.ID, l.wireError(call.Method, err))
	return nil
}

func (l *link) encodeResult(method string, result any, handlerErr error) (json.RawMessage, error) {
	if handlerErr != nil {
		return nil, handlerErr
	}
	if result == nil {
		return nil, newError(ErrorCodeInternalError, "request handler returned neither a result nor an error")
	}
	encoded, err := encodePayload(result)
	if err != nil {
		l.logger.Error("encoding a result failed", slog.String("method", method), slog.Any("error", err))
		return nil, newError(ErrorCodeInternalError, "response result could not be encoded")
	}
	return encoded, nil
}

func (l *link) writeErrorResponse(ctx context.Context, id jsonrpc.ID, failure *Error) {
	encoded, err := encodePayload(failure)
	if err != nil {
		l.logger.Error("encoding an error response failed", slog.Any("error", err))
		encoded, err = encodePayload(newError(ErrorCodeInternalError, "response error could not be encoded"))
		if err != nil {
			l.terminate(err)
			return
		}
	}
	l.write(ctx, &jsonrpc.Response{ID: id, Error: encoded})
}

func (l *link) write(ctx context.Context, response *jsonrpc.Response) bool {
	if err := l.transport.Write(ctx, response); err != nil {
		l.logger.Error("writing a response failed", slog.String("id", response.ID.String()), slog.Any("error", err))
		l.terminate(err)
		return false
	}
	return true
}

// wireError relays only an error the handler deliberately made an ACP [Error];
// arbitrary errors routinely contain paths and host details, so the peer gets
// -32603 and the detail goes to the log.
func (l *link) wireError(method string, err error) *Error {
	if chosen, ok := errors.AsType[*Error](err); ok && chosen != nil {
		return chosen
	}
	if sentinel, ok := errors.AsType[codeSentinelError](err); ok {
		return &Error{Code: ErrorCode(sentinel), Message: ErrorCode(sentinel).String()}
	}
	l.logger.Error("a handler failed", slog.String("method", method), slog.Any("error", err))
	return &Error{Code: ErrorCodeInternalError, Message: ErrorCodeInternalError.String()}
}

// decodeResponse maps a peer's error object to its ACP type.
func decodeResponse(response *jsonrpc.Response, result any) error {
	if response.Error != nil {
		failure := new(Error)
		if err := response.DecodePayload(failure); err != nil {
			return fmt.Errorf("acp: the peer answered with a malformed error: %w", err)
		}
		return failure
	}
	if err := response.DecodePayload(result); err != nil {
		return fmt.Errorf("acp: decoding the peer's result: %w", err)
	}
	return nil
}

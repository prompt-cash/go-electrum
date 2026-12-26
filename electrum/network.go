package electrum

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// ClientVersion identifies the client version/name to the remote server
	ClientVersion = "go-electrum1.1"

	// ProtocolVersion identifies the support protocol version to the remote server.
	// 1.5.x is required for BCH CashToken support (server.version must negotiate >= 1.5.0
	// before the server will return token_data / accept the token_filter argument).
	ProtocolVersion = "1.5.3"

	// defaultHandshakeTimeout bounds how long the automatic server.version negotiation
	// performed on connect may take, even if the caller passes a context without a deadline.
	defaultHandshakeTimeout = 15 * time.Second

	nl = byte('\n')
)

var (
	// DebugMode provides debug output on communications with the remote server if enabled.
	DebugMode bool

	// ErrServerConnected throws an error if remote server is already connected.
	ErrServerConnected = errors.New("server is already connected")

	// ErrServerShutdown throws an error if remote server has shutdown.
	ErrServerShutdown = errors.New("server has shutdown")

	// ErrTimeout throws an error if request has timed out
	ErrTimeout = errors.New("request timeout")

	// ErrNotImplemented throws an error if this RPC call has not been implemented yet.
	ErrNotImplemented = errors.New("RPC call is not implemented")

	// ErrMessageTooLarge is reported on Client.Error if the server sent more than MaxMessageSize bytes in one message.
	ErrMessageTooLarge = errors.New("server message is too large")

	// ErrDeprecated throws an error if this RPC call is deprecated.
	ErrDeprecated = errors.New("RPC call has been deprecated")
)

// Transport provides interface to server transport.
type Transport interface {
	SendMessage([]byte) error
	Responses() <-chan []byte
	Errors() <-chan error
	Close() error
}

type container struct {
	content []byte
	err     error
}

// replyHandler receives the reply to one request or batch.
type replyHandler struct {
	reply chan *container // buffered: listen() sends exactly one reply and never blocks
	batch bool

	// onReply, if set, handles a successful reply in the listen() goroutine, before any later
	// message is processed. It must not block.
	onReply func(content []byte) error
}

// Client stores information about the remote server.
type Client struct {
	transport Transport
	outgoing  chan []byte // messages for writeLoop()

	handlers     map[uint64]*replyHandler
	handlersLock sync.Mutex

	pushHandlers     map[string][]func(content []byte)
	pushHandlersLock sync.RWMutex

	// Error receives the reason when the connection fails. It is buffered, so the reason can
	// still be read after the client has shut down. Nothing is sent after a call to Shutdown().
	Error chan error
	quit  chan struct{}
	once  sync.Once //Ekliptor> fix channel close panic

	nextID uint64

	// serverVer / protocolVer hold the result of the server.version negotiation performed on
	// connect. They are written once (before the constructor returns) and read-only afterwards.
	serverVer   string
	protocolVer string
}

// negotiateProtocol sends server.version to identify the client and negotiate the protocol
// version. This must happen before any other request, or the server defaults to an older
// protocol (and, on BCH, will not return token_data / accept the token_filter argument).
func (s *Client) negotiateProtocol(ctx context.Context) error {
	hctx, cancel := context.WithTimeout(ctx, defaultHandshakeTimeout)
	defer cancel()

	serverVer, protocolVer, err := s.ServerVersion(hctx)
	if err != nil {
		return err
	}
	s.serverVer = serverVer
	s.protocolVer = protocolVer
	return nil
}

// NegotiatedProtocolVersion returns the protocol version negotiated with the server during
// connect (e.g. "1.5.3"), or "" if negotiation has not completed.
func (s *Client) NegotiatedProtocolVersion() string {
	return s.protocolVer
}

// ServerSoftwareVersion returns the server software identifier reported during the connect
// negotiation (e.g. "Fulcrum 2.0"), or "" if negotiation has not completed.
func (s *Client) ServerSoftwareVersion() string {
	return s.serverVer
}

// NewClientTCP initialize a new client for remote server and connects to the remote server using TCP
func NewClientTCP(ctx context.Context, addr string) (*Client, error) {
	transport, err := NewTCPTransport(ctx, addr)
	if err != nil {
		return nil, err
	}
	return newClient(ctx, transport)
}

// NewClientSSL initialize a new client for remote server and connects to the remote server using SSL
func NewClientSSL(ctx context.Context, addr string, config *tls.Config) (*Client, error) {
	transport, err := NewSSLTransport(ctx, addr, config)
	if err != nil {
		return nil, err
	}
	return newClient(ctx, transport)
}

func newClient(ctx context.Context, transport Transport) (*Client, error) {
	c := &Client{
		transport: transport,
		outgoing:  make(chan []byte),

		handlers:     make(map[uint64]*replyHandler),
		pushHandlers: make(map[string][]func(content []byte)),

		Error: make(chan error, 1),
		quit:  make(chan struct{}),
	}
	go c.listen()
	go c.writeLoop()

	// Negotiate the protocol version immediately, so token-aware calls work and every
	// reconnect (which recreates the client via this constructor) renegotiates.
	if err := c.negotiateProtocol(ctx); err != nil {
		c.Shutdown()
		select {
		case cause := <-c.Error:
			err = fmt.Errorf("%w: %w", err, cause)
		default:
		}
		return nil, err
	}

	return c, nil
}

// RPCError is an error reported by the server in reply to a request. Use errors.As to inspect it.
type RPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *RPCError) Error() string {
	return fmt.Sprintf("errNo: %d, errMsg: %s", e.Code, e.Message)
}

type response struct {
	ID     uint64          `json:"id"`
	Method string          `json:"method"`
	Error  json.RawMessage `json:"error"`
}

// rpcError returns the error in the response, or nil if there is none. The JSON-RPC 2.0 form is
// an object with a code and a message, but some servers send a plain string.
func (r *response) rpcError() error {
	if len(r.Error) == 0 || string(r.Error) == "null" || string(r.Error) == `""` {
		return nil
	}
	rpcErr := &RPCError{}
	if json.Unmarshal(r.Error, rpcErr) == nil {
		return rpcErr
	}
	var message string
	if json.Unmarshal(r.Error, &message) != nil {
		message = string(r.Error)
	}
	return &RPCError{Message: message}
}

// listen handles everything the server sends. It must never block on a caller or a subscriber.
func (s *Client) listen() {
	for {
		select {
		case <-s.quit:
			return
		case err := <-s.transport.Errors():
			s.fail(err)
			return
		case content := <-s.transport.Responses():
			s.dispatch(content)
		}
	}
}

// writeLoop is the only sender, so a server that stops reading cannot block callers or Shutdown().
func (s *Client) writeLoop() {
	for {
		select {
		case <-s.quit:
			return
		case message := <-s.outgoing:
			if err := s.transport.SendMessage(message); err != nil {
				s.fail(err)
				return
			}
		}
	}
}

// fail shuts the client down because of a connection error.
func (s *Client) fail(err error) {
	if !s.IsShutdown() {
		select {
		case s.Error <- err:
		default: // an earlier error has not been read yet
		}
	}
	s.Shutdown()
}

func (s *Client) dispatch(content []byte) {
	if trimmed := bytes.TrimLeft(content, " \t\r\n"); len(trimmed) > 0 && trimmed[0] == '[' {
		s.dispatchBatch(content)
		return
	}

	msg := &response{}
	err := json.Unmarshal(content, msg)
	if err != nil {
		if DebugMode {
			log.Printf("Unmarshal received message failed: %v", err)
		}
		err = fmt.Errorf("unmarshal received message failed: %w - response: %s", err, content)
	} else {
		err = msg.rpcError()
	}

	if msg.Method != "" {
		if err != nil {
			return
		}
		s.pushHandlersLock.RLock()
		handlers := s.pushHandlers[msg.Method]
		s.pushHandlersLock.RUnlock()
		for _, handler := range handlers {
			handler(content)
		}
		return
	}

	h := s.claimHandler(msg.ID)
	if h == nil && msg.ID == 0 && err != nil {
		// A server that rejects a whole batch replies with a single error without an ID.
		h = s.claimOnlyBatch()
	}
	if h == nil {
		return // nobody is waiting (anymore), e.g. the request timed out
	}
	if err == nil && h.onReply != nil {
		err = h.onReply(content)
	}
	h.reply <- &container{content: content, err: err}
}

func (s *Client) dispatchBatch(content []byte) {
	var msgs []response
	if err := json.Unmarshal(content, &msgs); err != nil && DebugMode {
		log.Printf("Unmarshal received batch failed: %v", err)
	}
	// The batch is registered under one of its IDs and the replies can be in any order.
	for _, msg := range msgs {
		if h := s.claimHandler(msg.ID); h != nil {
			h.reply <- &container{content: content}
			return
		}
	}
}

// claimHandler removes and returns the handler for a request ID, or nil if there is none.
// Whoever claims a handler must send it exactly one reply.
func (s *Client) claimHandler(id uint64) *replyHandler {
	s.handlersLock.Lock()
	defer s.handlersLock.Unlock()
	h := s.handlers[id]
	delete(s.handlers, id)
	return h
}

// claimOnlyBatch claims the pending batch if there is exactly one.
func (s *Client) claimOnlyBatch() *replyHandler {
	s.handlersLock.Lock()
	defer s.handlersLock.Unlock()
	var found *replyHandler
	var foundID uint64
	for id, h := range s.handlers {
		if !h.batch {
			continue
		}
		if found != nil {
			return nil
		}
		found, foundID = h, id
	}
	delete(s.handlers, foundID)
	return found
}

// handlePush registers a handler for the notifications of a method. It runs in the listen()
// goroutine, so it must not block.
func (s *Client) handlePush(method string, handler func(content []byte)) {
	s.pushHandlersLock.Lock()
	defer s.pushHandlersLock.Unlock()
	s.pushHandlers[method] = append(s.pushHandlers[method], handler)
}

type request struct {
	ID     uint64        `json:"id"`
	Method string        `json:"method"`
	Params []interface{} `json:"params"`
}

func (s *Client) request(ctx context.Context, method string, params []interface{}, v interface{}) error {
	content, err := s.call(ctx, method, params, nil)
	if err != nil {
		return err
	}
	if v != nil {
		return json.Unmarshal(content, v)
	}
	return nil
}

// call sends a request and returns the raw reply. See replyHandler for onReply. If call returns
// an error, onReply has not run or has returned that error.
func (s *Client) call(ctx context.Context, method string, params []interface{}, onReply func([]byte) error) ([]byte, error) {
	msg := request{
		ID:     atomic.AddUint64(&s.nextID, 1),
		Method: method,
		Params: params,
	}
	return s.roundTrip(ctx, msg.ID, msg, &replyHandler{onReply: onReply})
}

// requestBatch calls method once per entry of params in a single message. It returns the raw
// replies in the order of params, or an error if any of the calls failed.
func (s *Client) requestBatch(ctx context.Context, method string, params [][]interface{}) ([]json.RawMessage, error) {
	if len(params) == 0 {
		return nil, errors.New("batch can not be empty")
	}

	msgs := make([]request, len(params))
	for i := range params {
		msgs[i] = request{
			ID:     atomic.AddUint64(&s.nextID, 1),
			Method: method,
			Params: params[i],
		}
	}

	content, err := s.roundTrip(ctx, msgs[0].ID, msgs, &replyHandler{batch: true})
	if err != nil {
		return nil, err
	}

	var raw []json.RawMessage
	if err := json.Unmarshal(content, &raw); err != nil {
		return nil, err
	}
	byID := make(map[uint64]json.RawMessage, len(raw))
	for _, reply := range raw {
		var msg response
		if err := json.Unmarshal(reply, &msg); err != nil {
			return nil, err
		}
		if err := msg.rpcError(); err != nil {
			return nil, fmt.Errorf("batch request failed: %w", err)
		}
		byID[msg.ID] = reply
	}

	replies := make([]json.RawMessage, len(msgs))
	for i, msg := range msgs {
		reply, ok := byID[msg.ID]
		if !ok {
			return nil, fmt.Errorf("no reply to batch request %d of %d", i+1, len(msgs))
		}
		replies[i] = reply
	}
	return replies, nil
}

// roundTrip sends payload and waits for the reply to the request ID.
func (s *Client) roundTrip(ctx context.Context, id uint64, payload interface{}, h *replyHandler) ([]byte, error) {
	message, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	message = append(message, nl)

	if s.IsShutdown() {
		return nil, ErrServerShutdown
	}
	if ctx.Err() != nil {
		return nil, ErrTimeout
	}

	// Register before sending: the reply can arrive before the send returns.
	h.reply = make(chan *container, 1)
	s.handlersLock.Lock()
	s.handlers[id] = h
	s.handlersLock.Unlock()

	var resp *container
	select {
	case s.outgoing <- message:
		select {
		case resp = <-h.reply:
		case <-ctx.Done():
			err = ErrTimeout
		case <-s.quit:
			err = ErrServerShutdown
		}
	case <-ctx.Done():
		err = ErrTimeout
	case <-s.quit:
		err = ErrServerShutdown
	}

	if resp == nil {
		if s.claimHandler(id) != nil {
			return nil, err
		}
		// listen() claimed the handler first, so the reply is here or about to be.
		resp = <-h.reply
	}
	return resp.content, resp.err
}

// Shutdown closes the connection. Pending requests return ErrServerShutdown and all subscription
// channels are closed. It is safe to call more than once.
func (s *Client) Shutdown() {
	s.once.Do(func() {
		close(s.quit)
		_ = s.transport.Close()
	})
}

func (s *Client) IsShutdown() bool {
	select {
	case <-s.quit:
		return true
	default:
	}
	return false
}

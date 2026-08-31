package appserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"sync"
	"sync/atomic"
	"time"
)

const (
	jsonRPCVersion    = "2.0"
	overloadErrorCode = -32001
	maxCallAttempts   = 3
)

var ErrConnectionClosed = errors.New("app-server connection closed")

// RPCError is a JSON-RPC error returned by app-server.
type RPCError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (rpcError *RPCError) Error() string {
	return fmt.Sprintf("app-server error %d: %s", rpcError.Code, rpcError.Message)
}

// Notification is an app-server notification that does not require a response.
type Notification struct {
	Method string
	Params json.RawMessage
}

// ServerRequest is an app-server initiated request. M4 exposes it without
// implicitly approving or mutating anything.
type ServerRequest struct {
	ID     json.RawMessage
	Method string
	Params json.RawMessage
}

type rpcResponse struct {
	Result json.RawMessage
	Error  *RPCError
}

type wireMessage struct {
	JSONRPC string          `json:"jsonrpc,omitempty"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *RPCError       `json:"error,omitempty"`
}

// Client correlates concurrent JSON-RPC calls over one app-server transport.
type Client struct {
	transport io.ReadWriteCloser
	encoder   *json.Encoder
	decoder   *json.Decoder
	writeMu   sync.Mutex
	pendingMu sync.Mutex
	pending   map[int64]chan rpcResponse
	nextID    atomic.Int64
	notify    chan Notification
	requests  chan ServerRequest
	done      chan struct{}
	closeOnce sync.Once
	closeErr  error
	delay     func(context.Context, time.Duration) error
}

// NewClient starts a JSON-RPC reader over transport.
func NewClient(transport io.ReadWriteCloser) *Client {
	client := &Client{
		transport: transport,
		encoder:   json.NewEncoder(transport),
		decoder:   json.NewDecoder(transport),
		pending:   make(map[int64]chan rpcResponse),
		notify:    make(chan Notification, 256),
		requests:  make(chan ServerRequest, 32),
		done:      make(chan struct{}),
		delay:     sleepContext,
	}
	go client.readLoop()
	return client
}

// Notifications returns server notifications in receive order.
func (client *Client) Notifications() <-chan Notification { return client.notify }

// ServerRequests returns requests that require an explicit higher-level policy.
func (client *Client) ServerRequests() <-chan ServerRequest { return client.requests }

// Done is closed when the transport reader stops.
func (client *Client) Done() <-chan struct{} { return client.done }

// Call sends a request, correlates its response, and retries overload errors at
// most three total attempts with exponential jitter.
func (client *Client) Call(ctx context.Context, method string, params any, result any) error {
	if method == "" {
		return errors.New("app-server method is required")
	}
	for attempt := 0; attempt < maxCallAttempts; attempt++ {
		response, err := client.callOnce(ctx, method, params)
		if err != nil {
			return err
		}
		if response.Error == nil {
			if result == nil || len(response.Result) == 0 {
				return nil
			}
			if err := json.Unmarshal(response.Result, result); err != nil {
				return fmt.Errorf("decode %s response: %w", method, err)
			}
			return nil
		}
		if response.Error.Code != overloadErrorCode || attempt == maxCallAttempts-1 {
			return response.Error
		}
		base := 25 * time.Millisecond << attempt
		jitter := time.Duration(rand.Int64N(int64(base) + 1))
		if err := client.delay(ctx, base+jitter); err != nil {
			return err
		}
	}
	return errors.New("unreachable app-server retry state")
}

// Notify sends a JSON-RPC notification.
func (client *Client) Notify(method string, params any) error {
	if method == "" {
		return errors.New("app-server notification method is required")
	}
	return client.write(struct {
		JSONRPC string `json:"jsonrpc"`
		Method  string `json:"method"`
		Params  any    `json:"params,omitempty"`
	}{JSONRPC: jsonRPCVersion, Method: method, Params: params})
}

// Close closes the transport and fails outstanding calls.
func (client *Client) Close() error {
	client.finish(ErrConnectionClosed)
	return client.transport.Close()
}

func (client *Client) callOnce(ctx context.Context, method string, params any) (rpcResponse, error) {
	id := client.nextID.Add(1)
	responseChannel := make(chan rpcResponse, 1)
	client.pendingMu.Lock()
	select {
	case <-client.done:
		client.pendingMu.Unlock()
		return rpcResponse{}, client.connectionError()
	default:
	}
	client.pending[id] = responseChannel
	client.pendingMu.Unlock()
	defer func() {
		client.pendingMu.Lock()
		delete(client.pending, id)
		client.pendingMu.Unlock()
	}()

	err := client.write(struct {
		JSONRPC string `json:"jsonrpc"`
		ID      int64  `json:"id"`
		Method  string `json:"method"`
		Params  any    `json:"params"`
	}{JSONRPC: jsonRPCVersion, ID: id, Method: method, Params: params})
	if err != nil {
		return rpcResponse{}, err
	}
	select {
	case <-ctx.Done():
		return rpcResponse{}, ctx.Err()
	case <-client.done:
		return rpcResponse{}, client.connectionError()
	case response := <-responseChannel:
		return response, nil
	}
}

func (client *Client) write(message any) error {
	client.writeMu.Lock()
	defer client.writeMu.Unlock()
	select {
	case <-client.done:
		return client.connectionError()
	default:
	}
	if err := client.encoder.Encode(message); err != nil {
		client.finish(err)
		return fmt.Errorf("write app-server message: %w", err)
	}
	return nil
}

func (client *Client) readLoop() {
	for {
		var message wireMessage
		if err := client.decoder.Decode(&message); err != nil {
			client.finish(err)
			return
		}
		if message.JSONRPC != "" && message.JSONRPC != jsonRPCVersion {
			client.finish(fmt.Errorf("unsupported JSON-RPC version %q", message.JSONRPC))
			return
		}
		if message.Method != "" {
			if len(message.ID) != 0 {
				select {
				case client.requests <- ServerRequest{ID: message.ID, Method: message.Method, Params: message.Params}:
				default:
				}
			} else {
				select {
				case client.notify <- Notification{Method: message.Method, Params: message.Params}:
				default:
				}
			}
			continue
		}
		var id int64
		if err := json.Unmarshal(message.ID, &id); err != nil {
			client.finish(fmt.Errorf("invalid app-server response ID: %w", err))
			return
		}
		client.pendingMu.Lock()
		responseChannel := client.pending[id]
		client.pendingMu.Unlock()
		if responseChannel != nil {
			responseChannel <- rpcResponse{Result: message.Result, Error: message.Error}
		}
	}
}

func (client *Client) finish(err error) {
	client.closeOnce.Do(func() {
		if err == nil {
			err = ErrConnectionClosed
		}
		client.closeErr = err
		close(client.done)
	})
}

func (client *Client) connectionError() error {
	if client.closeErr == nil || errors.Is(client.closeErr, io.EOF) {
		return ErrConnectionClosed
	}
	return errors.Join(ErrConnectionClosed, client.closeErr)
}

func sleepContext(ctx context.Context, duration time.Duration) error {
	timer := time.NewTimer(duration)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

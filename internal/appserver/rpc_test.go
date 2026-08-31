package appserver

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestClientCorrelatesConcurrentResponses(t *testing.T) {
	clientSide, serverSide := net.Pipe()
	client := NewClient(clientSide)
	t.Cleanup(func() { _ = client.Close() })
	go func() {
		decoder := json.NewDecoder(serverSide)
		encoder := json.NewEncoder(serverSide)
		requests := make([]wireMessage, 2)
		_ = decoder.Decode(&requests[0])
		_ = decoder.Decode(&requests[1])
		for index := 1; index >= 0; index-- {
			_ = encoder.Encode(map[string]any{
				"jsonrpc": jsonRPCVersion,
				"id":      requests[index].ID,
				"result":  map[string]any{"method": requests[index].Method},
			})
		}
		_ = serverSide.Close()
	}()

	var wg sync.WaitGroup
	for _, method := range []string{"first", "second"} {
		method := method
		wg.Add(1)
		go func() {
			defer wg.Done()
			var response struct {
				Method string `json:"method"`
			}
			if err := client.Call(context.Background(), method, struct{}{}, &response); err != nil {
				t.Errorf("Call(%s): %v", method, err)
			} else if response.Method != method {
				t.Errorf("Call(%s) response = %q", method, response.Method)
			}
		}()
	}
	wg.Wait()
}

func TestClientRetriesOverloadAtMostThreeAttempts(t *testing.T) {
	clientSide, serverSide := net.Pipe()
	client := NewClient(clientSide)
	client.delay = func(context.Context, time.Duration) error { return nil }
	t.Cleanup(func() { _ = client.Close() })
	var attempts atomic.Int32
	go func() {
		decoder := json.NewDecoder(serverSide)
		encoder := json.NewEncoder(serverSide)
		for {
			var request wireMessage
			if decoder.Decode(&request) != nil {
				return
			}
			attempts.Add(1)
			_ = encoder.Encode(map[string]any{
				"jsonrpc": jsonRPCVersion,
				"id":      request.ID,
				"error":   RPCError{Code: overloadErrorCode, Message: "busy"},
			})
		}
	}()
	err := client.Call(context.Background(), "thread/list", struct{}{}, nil)
	var rpcError *RPCError
	if !errors.As(err, &rpcError) || rpcError.Code != overloadErrorCode {
		t.Fatalf("Call() error = %v, want overload RPCError", err)
	}
	if got := attempts.Load(); got != maxCallAttempts {
		t.Fatalf("attempts = %d, want %d", got, maxCallAttempts)
	}
}

func TestInitializeNegotiatesStableAPIAndForwardsNotifications(t *testing.T) {
	clientSide, serverSide := net.Pipe()
	client := NewClient(clientSide)
	t.Cleanup(func() { _ = client.Close() })
	go func() {
		decoder := json.NewDecoder(serverSide)
		encoder := json.NewEncoder(serverSide)
		var initialize wireMessage
		_ = decoder.Decode(&initialize)
		var params struct {
			Capabilities struct {
				ExperimentalAPI bool `json:"experimentalApi"`
			} `json:"capabilities"`
		}
		_ = json.Unmarshal(initialize.Params, &params)
		if initialize.Method != "initialize" || params.Capabilities.ExperimentalAPI {
			_ = serverSide.Close()
			return
		}
		_ = encoder.Encode(map[string]any{
			"jsonrpc": jsonRPCVersion,
			"id":      initialize.ID,
			"result": map[string]any{
				"userAgent":      "codex-cli/fixture",
				"codexHome":      "/tmp/codex-home",
				"platformFamily": "unix",
				"platformOs":     "linux",
			},
		})
		var initialized wireMessage
		_ = decoder.Decode(&initialized)
		if initialized.Method != "initialized" {
			_ = serverSide.Close()
			return
		}
		_ = encoder.Encode(map[string]any{
			"jsonrpc": jsonRPCVersion,
			"method":  "thread/status/changed",
			"params":  map[string]any{"threadId": "fixture"},
		})
	}()

	response, err := client.Initialize(context.Background(), "codex-agents", "0.0.0-test")
	if err != nil {
		t.Fatal(err)
	}
	if response.CodexHome != "/tmp/codex-home" || response.PlatformOS != "linux" {
		t.Fatalf("Initialize() = %+v", response)
	}
	select {
	case notification := <-client.Notifications():
		if notification.Method != "thread/status/changed" {
			t.Fatalf("notification method = %q", notification.Method)
		}
	case <-time.After(time.Second):
		t.Fatal("notification did not arrive")
	}
}

func TestClientFailsPendingCallOnDisconnect(t *testing.T) {
	clientSide, serverSide := net.Pipe()
	client := NewClient(clientSide)
	go func() {
		var request wireMessage
		_ = json.NewDecoder(serverSide).Decode(&request)
		_ = serverSide.Close()
	}()
	err := client.Call(context.Background(), "thread/list", struct{}{}, nil)
	if !errors.Is(err, ErrConnectionClosed) {
		t.Fatalf("Call() error = %v, want ErrConnectionClosed", err)
	}
}

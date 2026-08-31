package appserver

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"sync/atomic"
	"testing"
)

const testThreadID = "123e4567-e89b-12d3-a456-426614174000"

func TestListAllThreadsPaginatesAndPreservesDuplicateNames(t *testing.T) {
	pageOne := readFixture(t, "testdata/0.147.0/thread-list-page-1.json")
	pageTwo := readFixture(t, "testdata/0.147.0/thread-list-page-2.json")
	client, server := fixtureClient(t)
	go func() {
		decoder := json.NewDecoder(server)
		encoder := json.NewEncoder(server)
		for index, result := range []json.RawMessage{pageOne, pageTwo} {
			var request wireMessage
			_ = decoder.Decode(&request)
			var params ThreadListParams
			_ = json.Unmarshal(request.Params, &params)
			if request.Method != "thread/list" || (index == 0 && params.Cursor != nil) || (index == 1 && (params.Cursor == nil || *params.Cursor != "page-2")) {
				_ = server.Close()
				return
			}
			_ = encoder.Encode(map[string]any{"jsonrpc": jsonRPCVersion, "id": request.ID, "result": result})
		}
	}()

	threads, err := client.ListAllThreads(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(threads) != 2 || threads[0].Name == nil || threads[1].Name == nil || *threads[0].Name != *threads[1].Name {
		t.Fatalf("threads = %+v, want two duplicate display names", threads)
	}
	if threads[0].Preview != nil {
		t.Fatalf("missing preview decoded as %q", *threads[0].Preview)
	}
}

func TestListAllThreadsSendsExactCurrentFolderFilter(t *testing.T) {
	fixture := readFixture(t, "testdata/0.151.0/thread-list.json")
	client, server := fixtureClient(t)
	go func() {
		decoder := json.NewDecoder(server)
		encoder := json.NewEncoder(server)
		var request wireMessage
		_ = decoder.Decode(&request)
		var params ThreadListParams
		_ = json.Unmarshal(request.Params, &params)
		if params.CWD != "/workspace/current" {
			_ = server.Close()
			return
		}
		_ = encoder.Encode(map[string]any{"jsonrpc": jsonRPCVersion, "id": request.ID, "result": json.RawMessage(fixture)})
	}()
	cwd := "/workspace/current"
	threads, err := client.ListAllThreads(context.Background(), &cwd)
	if err != nil {
		t.Fatal(err)
	}
	if len(threads) != 1 || threads[0].Status.Type != "futureStatus" || threads[0].Preview == nil {
		t.Fatalf("forward-compatible thread decode = %+v", threads)
	}
}

func TestLatestTurnFallsBackWhenTurnsListIsUnavailable(t *testing.T) {
	client, server := fixtureClient(t)
	go func() {
		decoder := json.NewDecoder(server)
		encoder := json.NewEncoder(server)
		var turnsRequest wireMessage
		_ = decoder.Decode(&turnsRequest)
		_ = encoder.Encode(map[string]any{
			"jsonrpc": jsonRPCVersion,
			"id":      turnsRequest.ID,
			"error":   RPCError{Code: methodNotFoundCode, Message: "unknown method"},
		})
		var readRequest wireMessage
		_ = decoder.Decode(&readRequest)
		_ = encoder.Encode(map[string]any{
			"jsonrpc": jsonRPCVersion,
			"id":      readRequest.ID,
			"result": map[string]any{"thread": map[string]any{
				"id": testThreadID,
				"turns": []map[string]any{
					{"id": "turn-1", "status": "completed"},
					{"id": "turn-2", "status": "failed"},
				},
			}},
		})
	}()
	turn, err := client.LatestTurn(context.Background(), testThreadID)
	if err != nil {
		t.Fatal(err)
	}
	if turn == nil || turn.ID != "turn-2" || turn.Status != "failed" {
		t.Fatalf("LatestTurn() = %+v", turn)
	}
}

func TestSetThreadNameWaitsForSuccessfulResponse(t *testing.T) {
	client, server := fixtureClient(t)
	go func() {
		decoder := json.NewDecoder(server)
		encoder := json.NewEncoder(server)
		var request wireMessage
		_ = decoder.Decode(&request)
		var params struct {
			ThreadID string `json:"threadId"`
			Name     string `json:"name"`
		}
		_ = json.Unmarshal(request.Params, &params)
		if request.Method != "thread/name/set" || params.Name != "renamed" {
			_ = server.Close()
			return
		}
		_ = encoder.Encode(map[string]any{"jsonrpc": jsonRPCVersion, "id": request.ID, "result": map[string]any{}})
	}()
	if err := client.SetThreadName(context.Background(), testThreadID, "renamed"); err != nil {
		t.Fatal(err)
	}
	if err := client.SetThreadName(context.Background(), testThreadID, "  "); err == nil {
		t.Fatal("SetThreadName() accepted an empty name")
	}
}

func fixtureClient(t *testing.T) (*Client, net.Conn) {
	t.Helper()
	clientSide, serverSide := net.Pipe()
	client := NewClient(clientSide)
	t.Cleanup(func() {
		_ = client.Close()
		_ = serverSide.Close()
	})
	return client, serverSide
}

func readFixture(t *testing.T, path string) json.RawMessage {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestListTurnsReportsMethodUnavailable(t *testing.T) {
	client, server := fixtureClient(t)
	go func() {
		decoder := json.NewDecoder(server)
		encoder := json.NewEncoder(server)
		var request wireMessage
		_ = decoder.Decode(&request)
		_ = encoder.Encode(map[string]any{
			"jsonrpc": jsonRPCVersion,
			"id":      request.ID,
			"error":   RPCError{Code: methodNotFoundCode, Message: "missing"},
		})
	}()
	_, _, err := client.ListTurns(context.Background(), testThreadID, nil, 1)
	if !errors.Is(err, ErrMethodUnavailable) {
		t.Fatalf("ListTurns() error = %v, want ErrMethodUnavailable", err)
	}
}

func TestServiceReconnectRestartsAuthoritativePagination(t *testing.T) {
	var connections atomic.Int32
	service := NewService(func(context.Context) (*Client, error) {
		connectionNumber := connections.Add(1)
		clientSide, serverSide := net.Pipe()
		client := NewClient(clientSide)
		go func() {
			decoder := json.NewDecoder(serverSide)
			encoder := json.NewEncoder(serverSide)
			var request wireMessage
			_ = decoder.Decode(&request)
			if connectionNumber == 1 {
				_ = encoder.Encode(map[string]any{
					"jsonrpc": jsonRPCVersion,
					"id":      request.ID,
					"result": map[string]any{
						"data":       []map[string]any{{"id": testThreadID, "cwd": "/old", "status": map[string]any{"type": "idle"}}},
						"nextCursor": "disconnect-next",
					},
				})
				var secondPage wireMessage
				_ = decoder.Decode(&secondPage)
				_ = serverSide.Close()
				return
			}
			_ = encoder.Encode(map[string]any{
				"jsonrpc": jsonRPCVersion,
				"id":      request.ID,
				"result": map[string]any{
					"data":       []map[string]any{{"id": "223e4567-e89b-12d3-a456-426614174000", "cwd": "/new", "status": map[string]any{"type": "notLoaded"}}},
					"nextCursor": nil,
				},
			})
		}()
		return client, nil
	})
	threads, err := service.ListAllThreads(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if connections.Load() != 2 || len(threads) != 1 || threads[0].CWD != "/new" {
		t.Fatalf("reconnect result: connections=%d threads=%+v", connections.Load(), threads)
	}
}

func TestVersionedSchemaContractsMatchCompatibilityBranch(t *testing.T) {
	type contract struct {
		Version       string          `json:"version"`
		StableMethods map[string]bool `json:"stableMethods"`
		ThreadFields  []string        `json:"threadFields"`
	}
	for _, test := range []struct {
		path          string
		wantTurnsList bool
	}{
		{path: "testdata/0.147.0/schema-contract.json", wantTurnsList: false},
		{path: "testdata/0.151.0/schema-contract.json", wantTurnsList: true},
	} {
		data := readFixture(t, test.path)
		var fixture contract
		if err := json.Unmarshal(data, &fixture); err != nil {
			t.Fatal(err)
		}
		for _, required := range []string{"initialize", "initialized", "thread/list", "thread/read", "thread/name/set"} {
			if !fixture.StableMethods[required] {
				t.Errorf("%s is missing required stable method %s", fixture.Version, required)
			}
		}
		if fixture.StableMethods["thread/turns/list"] != test.wantTurnsList {
			t.Errorf("%s turns/list = %v, want %v", fixture.Version, fixture.StableMethods["thread/turns/list"], test.wantTurnsList)
		}
		if len(fixture.ThreadFields) == 0 {
			t.Errorf("%s has no thread field contract", fixture.Version)
		}
	}
}

func FuzzThreadListCatalogDecoder(f *testing.F) {
	for _, path := range []string{"testdata/0.147.0/thread-list-page-1.json", "testdata/0.151.0/thread-list.json"} {
		data, err := os.ReadFile(path)
		if err != nil {
			f.Fatal(err)
		}
		f.Add(data)
	}
	f.Add([]byte(`{"data":[],"nextCursor":null}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		var page ThreadListResponse
		if err := json.Unmarshal(data, &page); err != nil {
			return
		}
		for _, thread := range page.Data {
			// Unknown fields and enum values are intentionally accepted, but the
			// decoded collection must remain safely enumerable.
			_, _ = json.Marshal(thread)
		}
	})
}

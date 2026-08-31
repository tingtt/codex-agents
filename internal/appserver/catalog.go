package appserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/tingtt/codex-agents/internal/protocol"
)

const methodNotFoundCode = -32601

var ErrMethodUnavailable = errors.New("app-server method is unavailable")

// ThreadStatus is app-server-owned loaded-state evidence. Consumers must not
// infer external writer ownership from it.
type ThreadStatus struct {
	Type        string   `json:"type"`
	ActiveFlags []string `json:"activeFlags,omitempty"`
}

// Thread is the stable catalog subset used by codex-agents. Unknown response
// fields are intentionally ignored for forward compatibility.
type Thread struct {
	ID            string          `json:"id"`
	Name          *string         `json:"name"`
	Preview       *string         `json:"preview"`
	CWD           string          `json:"cwd"`
	CreatedAt     int64           `json:"createdAt"`
	UpdatedAt     int64           `json:"updatedAt"`
	RecencyAt     *int64          `json:"recencyAt"`
	ModelProvider string          `json:"modelProvider"`
	Source        json.RawMessage `json:"source"`
	Status        ThreadStatus    `json:"status"`
	Turns         []Turn          `json:"turns"`
}

// Turn is the persisted turn evidence needed for agent-state reduction.
type Turn struct {
	ID          string          `json:"id"`
	Status      string          `json:"status"`
	StartedAt   *int64          `json:"startedAt"`
	CompletedAt *int64          `json:"completedAt"`
	Error       json.RawMessage `json:"error"`
}

// ThreadListParams mirrors the stable pagination and exact-cwd subset.
type ThreadListParams struct {
	Cursor        *string  `json:"cursor,omitempty"`
	Limit         *uint32  `json:"limit,omitempty"`
	CWD           any      `json:"cwd,omitempty"`
	SortKey       *string  `json:"sortKey,omitempty"`
	SortDirection *string  `json:"sortDirection,omitempty"`
	SourceKinds   []string `json:"sourceKinds,omitempty"`
}

// ThreadListResponse is one authoritative catalog page.
type ThreadListResponse struct {
	Data       []Thread `json:"data"`
	NextCursor *string  `json:"nextCursor"`
}

// ListThreads fetches one thread/list page.
func (client *Client) ListThreads(ctx context.Context, params ThreadListParams) (ThreadListResponse, error) {
	var response ThreadListResponse
	if err := client.Call(ctx, "thread/list", params, &response); err != nil {
		return ThreadListResponse{}, err
	}
	return response, nil
}

// ListAllThreads follows opaque cursors and preserves duplicate display names.
// cwd nil lists all folders; non-nil applies the server's exact cwd filter.
func (client *Client) ListAllThreads(ctx context.Context, cwd *string) ([]Thread, error) {
	const pageSize uint32 = 100
	params := ThreadListParams{Limit: uint32Pointer(pageSize)}
	if cwd != nil {
		params.CWD = *cwd
	}
	seenCursors := make(map[string]struct{})
	threads := make([]Thread, 0)
	for {
		response, err := client.ListThreads(ctx, params)
		if err != nil {
			return nil, err
		}
		threads = append(threads, response.Data...)
		if response.NextCursor == nil || *response.NextCursor == "" {
			return threads, nil
		}
		if _, duplicate := seenCursors[*response.NextCursor]; duplicate {
			return nil, fmt.Errorf("thread/list repeated cursor %q", *response.NextCursor)
		}
		seenCursors[*response.NextCursor] = struct{}{}
		params.Cursor = response.NextCursor
	}
}

// ReadThread reads metadata and optionally persisted turns.
func (client *Client) ReadThread(ctx context.Context, threadID string, includeTurns bool) (Thread, error) {
	canonical, err := canonicalThreadID(threadID)
	if err != nil {
		return Thread{}, err
	}
	params := struct {
		ThreadID     string `json:"threadId"`
		IncludeTurns bool   `json:"includeTurns"`
	}{ThreadID: canonical, IncludeTurns: includeTurns}
	var response struct {
		Thread Thread `json:"thread"`
	}
	if err := client.Call(ctx, "thread/read", params, &response); err != nil {
		return Thread{}, err
	}
	return response.Thread, nil
}

// ListTurns fetches one persisted turn page on versions that support it.
func (client *Client) ListTurns(ctx context.Context, threadID string, cursor *string, limit uint32) ([]Turn, *string, error) {
	canonical, err := canonicalThreadID(threadID)
	if err != nil {
		return nil, nil, err
	}
	params := struct {
		ThreadID      string  `json:"threadId"`
		Cursor        *string `json:"cursor,omitempty"`
		Limit         uint32  `json:"limit"`
		SortDirection string  `json:"sortDirection"`
		ItemsView     string  `json:"itemsView"`
	}{
		ThreadID: canonical, Cursor: cursor, Limit: limit,
		SortDirection: "desc", ItemsView: "summary",
	}
	var response struct {
		Data       []Turn  `json:"data"`
		NextCursor *string `json:"nextCursor"`
	}
	if err := client.Call(ctx, "thread/turns/list", params, &response); err != nil {
		var rpcError *RPCError
		if errors.As(err, &rpcError) && rpcError.Code == methodNotFoundCode {
			return nil, nil, errors.Join(ErrMethodUnavailable, err)
		}
		return nil, nil, err
	}
	return response.Data, response.NextCursor, nil
}

// LatestTurn prefers paginated turns and falls back to the 0.147-compatible
// thread/read persisted history when the method is absent.
func (client *Client) LatestTurn(ctx context.Context, threadID string) (*Turn, error) {
	turns, _, err := client.ListTurns(ctx, threadID, nil, 1)
	if err == nil {
		if len(turns) == 0 {
			return nil, nil
		}
		return &turns[0], nil
	}
	if !errors.Is(err, ErrMethodUnavailable) {
		return nil, err
	}
	thread, err := client.ReadThread(ctx, threadID, true)
	if err != nil {
		return nil, err
	}
	if len(thread.Turns) == 0 {
		return nil, nil
	}
	latest := thread.Turns[len(thread.Turns)-1]
	return &latest, nil
}

// SetThreadName applies a non-empty name only after a successful response.
func (client *Client) SetThreadName(ctx context.Context, threadID, name string) error {
	canonical, err := canonicalThreadID(threadID)
	if err != nil {
		return err
	}
	if strings.TrimSpace(name) == "" {
		return errors.New("thread name must not be empty")
	}
	params := struct {
		ThreadID string `json:"threadId"`
		Name     string `json:"name"`
	}{ThreadID: canonical, Name: name}
	return client.Call(ctx, "thread/name/set", params, nil)
}

func canonicalThreadID(value string) (string, error) {
	identity, err := protocol.ParseProcessID(value)
	if err != nil {
		return "", fmt.Errorf("invalid thread ID: %w", err)
	}
	return identity.String(), nil
}

func uint32Pointer(value uint32) *uint32 { return &value }

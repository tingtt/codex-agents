package appserver

import (
	"context"
	"errors"
	"sync"
)

// Connect initializes a fresh app-server client before returning it.
type Connect func(context.Context) (*Client, error)

// Service reconnects idempotent catalog reads after transport loss. Mutations
// are never retried because the disconnected server may have applied them.
type Service struct {
	mu      sync.Mutex
	connect Connect
	client  *Client
}

func NewService(connect Connect) *Service { return &Service{connect: connect} }

// Close releases the current isolated app-server transport, if one exists.
func (service *Service) Close() error {
	service.mu.Lock()
	defer service.mu.Unlock()
	if service.client == nil {
		return nil
	}
	err := service.client.Close()
	service.client = nil
	return err
}

func (service *Service) ListAllThreads(ctx context.Context, cwd *string) ([]Thread, error) {
	client, err := service.current(ctx)
	if err != nil {
		return nil, err
	}
	threads, err := client.ListAllThreads(ctx, cwd)
	if !errors.Is(err, ErrConnectionClosed) {
		return threads, err
	}
	service.invalidate(client)
	client, err = service.current(ctx)
	if err != nil {
		return nil, err
	}
	// Always restart pagination so the returned list is one authoritative snapshot.
	return client.ListAllThreads(ctx, cwd)
}

func (service *Service) LatestTurn(ctx context.Context, threadID string) (*Turn, error) {
	client, err := service.current(ctx)
	if err != nil {
		return nil, err
	}
	turn, err := client.LatestTurn(ctx, threadID)
	if !errors.Is(err, ErrConnectionClosed) {
		return turn, err
	}
	service.invalidate(client)
	client, err = service.current(ctx)
	if err != nil {
		return nil, err
	}
	return client.LatestTurn(ctx, threadID)
}

func (service *Service) SetThreadName(ctx context.Context, threadID, name string) error {
	client, err := service.current(ctx)
	if err != nil {
		return err
	}
	err = client.SetThreadName(ctx, threadID, name)
	if errors.Is(err, ErrConnectionClosed) {
		service.invalidate(client)
	}
	return err
}

func (service *Service) current(ctx context.Context) (*Client, error) {
	service.mu.Lock()
	defer service.mu.Unlock()
	if service.client != nil {
		return service.client, nil
	}
	client, err := service.connect(ctx)
	if err != nil {
		return nil, err
	}
	service.client = client
	return client, nil
}

func (service *Service) invalidate(client *Client) {
	service.mu.Lock()
	defer service.mu.Unlock()
	if service.client == client {
		_ = service.client.Close()
		service.client = nil
	}
}

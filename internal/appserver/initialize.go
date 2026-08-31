package appserver

import "context"

// InitializeResponse describes the server runtime used for compatibility decisions.
type InitializeResponse struct {
	UserAgent      string `json:"userAgent"`
	CodexHome      string `json:"codexHome"`
	PlatformFamily string `json:"platformFamily"`
	PlatformOS     string `json:"platformOs"`
}

// Initialize performs the mandatory handshake without opting into experimental APIs.
func (client *Client) Initialize(ctx context.Context, name, version string) (InitializeResponse, error) {
	params := struct {
		ClientInfo struct {
			Name    string `json:"name"`
			Version string `json:"version"`
		} `json:"clientInfo"`
		Capabilities struct {
			ExperimentalAPI bool `json:"experimentalApi"`
		} `json:"capabilities"`
	}{}
	params.ClientInfo.Name = name
	params.ClientInfo.Version = version
	params.Capabilities.ExperimentalAPI = false
	var response InitializeResponse
	if err := client.Call(ctx, "initialize", params, &response); err != nil {
		return InitializeResponse{}, err
	}
	if err := client.Notify("initialized", struct{}{}); err != nil {
		return InitializeResponse{}, err
	}
	return response, nil
}

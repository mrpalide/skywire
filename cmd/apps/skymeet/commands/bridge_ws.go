//go:build !js

// Package commands cmd/apps/skymeet/commands/bridge_ws.go c4-app-meet
package commands

import (
	"context"
	"net/http"

	"github.com/coder/websocket"
)

// mediaWebSocket serves the bridge over a WebSocket. The library refuses an
// Origin other than the page's own, so another site cannot reach the bridge.
func (s *service) mediaWebSocket(w http.ResponseWriter, r *http.Request) bool {
	if r.Header.Get("Upgrade") != "websocket" {
		return false
	}
	c, err := websocket.Accept(w, r, nil)
	if err != nil {
		return true
	}
	defer c.CloseNow() //nolint:errcheck
	c.SetReadLimit(bridgeMessageMax)
	ctx := s.ctx
	s.bridgeRun(func() ([]byte, error) {
		_, m, err := c.Read(ctx)
		return m, err
	}, func(m []byte) error {
		return c.Write(context.Background(), websocket.MessageBinary, m)
	})
	return true
}

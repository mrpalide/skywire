//go:build js

// Package commands cmd/apps/skymeet/commands/bridge_js.go c4-app-meet
package commands

import "net/http"

// mediaWebSocket is absent in the browser build: a desk page uses the raw upgrade.
func (s *service) mediaWebSocket(http.ResponseWriter, *http.Request) bool { return false }

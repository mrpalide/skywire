//go:build js && wasm

// Package deskhost pkg/wasmhv/deskhost/desk_meet_js.go c3-vis-wasm
//
// The ☰ meet entry. SkyMeet is a visor app with a page of its own, so the
// entry starts it in this tab's visor when it is off and opens that page.
package deskhost

import (
	"time"

	"github.com/0magnet/desk"

	"github.com/skycoin/skywire/pkg/skyenv"
	"github.com/skycoin/skywire/pkg/visor/visorapi"
)

// meetURL is SkyMeet's page on this tab's visor, at the app's --addr on vnet.
const meetURL = "http://vnet:8020/"

func registerMeetApp() {
	desk.Register(desk.App{
		Name: "meet", Title: "meet",
		Help: "meetings over skywire: start one, or join one by its link",
		Run: func([]string) error {
			rpc := &visorRPC{timeout: 30 * time.Second}
			// Already running answers with an error, which is fine here.
			_ = rpc.call(func(a visorapi.API) error { return a.StartApp(skyenv.SkymeetName) }) //nolint:errcheck
			rpc.dropRPC()
			_, err := desk.Launch("browser", meetURL)
			return err
		},
	})
}

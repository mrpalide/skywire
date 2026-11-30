// Package visor pkg/visor/skymeet.go c3-vis-core
//
// The visor's side of the skymeet app (cmd/apps/skymeet). The CLI reaches
// the app's local API through MeetControl: in process when the launcher runs
// the app inside the visor, else over the address the app's --addr gives.
package visor

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"

	"github.com/skycoin/skywire/pkg/app/appserver"
	"github.com/skycoin/skywire/pkg/app/launcher"
	"github.com/skycoin/skywire/pkg/skyenv"
	"github.com/skycoin/skywire/pkg/visor/visorapi"
)

// errMeetNoAddr answers MeetControl for an app in its own process without --addr.
var errMeetNoAddr = errors.New("SkyMeet runs in its own process without --addr, so the visor cannot reach it")

// errMeetOff answers MeetControl while the app is not running.
var errMeetOff = errors.New("SkyMeet is not running on this visor. Start it with: skywire cli visor app start " + skyenv.SkymeetName)

// MeetControl implements visorapi.API.
func (v *Visor) MeetControl(req visorapi.MeetRequest) (*visorapi.MeetReply, error) {
	if !strings.HasPrefix(req.Path, "/meet/") {
		return nil, fmt.Errorf("%q is not a SkyMeet path", req.Path)
	}
	// The event stream never ends, so it is for the local API's own clients.
	if strings.HasPrefix(req.Path, "/meet/events") {
		return nil, errors.New("the SkyMeet event stream is served on the app's local address only")
	}
	ctx, cancel := context.WithTimeout(context.Background(), visorapi.MeetControlTimeout)
	defer cancel()
	r, err := http.NewRequestWithContext(ctx, req.Method, "http://"+skyenv.SkymeetName+req.Path, bytes.NewReader(req.Body))
	if err != nil {
		return nil, err
	}
	if req.Method == http.MethodPost {
		r.Header.Set("Content-Type", "application/json")
	}
	if h := launcher.GetHTTPHandler(skyenv.SkymeetName); h != nil {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		return &visorapi.MeetReply{Status: rec.Code, Body: rec.Body.Bytes()}, nil
	}
	if !v.meetAppRunning() {
		return nil, errMeetOff
	}
	addr := readAppArg(v, skyenv.SkymeetName, "--addr")
	if addr == "" {
		return nil, errMeetNoAddr
	}
	if strings.HasPrefix(addr, ":") {
		addr = "127.0.0.1" + addr
	}
	r.URL.Host, r.Host = addr, addr
	res, err := http.DefaultClient.Do(r) //nolint:gosec // the visor's own configured address
	if err != nil {
		return nil, fmt.Errorf("SkyMeet at %s: %w", addr, err)
	}
	defer res.Body.Close() //nolint:errcheck
	body, err := io.ReadAll(io.LimitReader(res.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	return &visorapi.MeetReply{Status: res.StatusCode, Body: body}, nil
}

func (v *Visor) meetAppRunning() bool {
	if v.appL == nil {
		return false
	}
	st, ok := v.appL.AppState(skyenv.SkymeetName)
	return ok && st.Status == appserver.AppStatusRunning
}

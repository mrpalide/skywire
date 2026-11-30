// Package visor pkg/visor/rpc_meet.go c3-vis-core
package visor

import (
	"github.com/skycoin/skywire/pkg/util/rpcutil"
	"github.com/skycoin/skywire/pkg/visor/visorapi"
)

// MeetControl passes one call to the SkyMeet app. See Visor.MeetControl.
func (r *RPC) MeetControl(in *visorapi.MeetRequest, out *visorapi.MeetReply) (err error) {
	defer rpcutil.LogCall(r.log, "MeetControl", in.Path)(nil, &err)
	rep, err := r.visor.MeetControl(*in)
	if err != nil {
		return err
	}
	*out = *rep
	return nil
}

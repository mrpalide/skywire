// Package climeet cmd/skywire-cli/commands/meet/meet.go c4-vis-cli
//
// `skywire cli meet` drives the SkyMeet app on a visor: start a meeting,
// join one by its link, let people in from the lobby, remove them, end it.
// Every command is one call to the app's local API through the visor's
// MeetControl RPC, so --via reaches a remote visor too.
package climeet

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	internal "github.com/skycoin/skywire/cmd/skywire-cli/cliutil"
	clirpc "github.com/skycoin/skywire/cmd/skywire-cli/commands/rpc"
	"github.com/skycoin/skywire/pkg/cipher"
	"github.com/skycoin/skywire/pkg/skymeet"
	"github.com/skycoin/skywire/pkg/skymeet/host"
	"github.com/skycoin/skywire/pkg/skymeet/member"
	"github.com/skycoin/skywire/pkg/visor/visorapi"
)

// RootCmd is `skywire cli meet`. Bare, it prints the visor's meeting.
var RootCmd = rootCmd()

func rootCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "meet",
		Short: "Meetings with SkyMeet: start, join, admit, remove, end",
		Long: `Meetings with SkyMeet, the Skywire meeting app.

A meeting lives on the visor that starts it. Its link carries that visor's
key and a secret, so only people with the link can ask to join. Who gets in
at once depends on the access mode: open lets anyone with the link in,
trusted (the default) lets contacts and invited keys in and makes everyone
else wait, restricted lets only invited keys in.

The SkyMeet app must be running on the visor:
  skywire cli visor app start skymeet

Without arguments, prints this visor's meeting and the rooms it hosts.

Examples:
  skywire cli meet new --title "Weekly sync"
  skywire cli meet join skymeet:sm1...
  skywire cli meet roster
  skywire cli meet admit 3
  skywire cli meet remove 3 --ban
  skywire cli meet end`,
		Run: func(cmd *cobra.Command, _ []string) { showState(cmd, true) },
	}
	c.AddCommand(newCmd(), joinCmd(), leaveCmd(), lsCmd(), rosterCmd(), linkCmd(),
		moderateCmd("admit", "Let someone in from the waiting list"),
		moderateCmd("deny", "Turn someone on the waiting list away"),
		removeCmd(), endCmd(), botCmd(), muteCmd(), statsCmd())
	return c
}

// stateReply mirrors the app's GET /meet/state.
type stateReply struct {
	Self    cipher.PubKey    `json:"self"`
	Meeting *member.Snapshot `json:"meeting"`
	Link    string           `json:"link"`
}

// meetCall makes one call to the app and decodes the answer into out.
func meetCall(cmd *cobra.Command, method, path string, body, out any) {
	c, err := clirpc.Client(cmd.Flags())
	if err != nil {
		internal.PrintFatalError(cmd.Flags(), err)
	}
	var raw []byte
	if body != nil {
		if raw, err = json.Marshal(body); err != nil {
			internal.PrintFatalError(cmd.Flags(), err)
		}
	}
	rep, err := c.MeetControl(visorapi.MeetRequest{Method: method, Path: path, Body: raw})
	if err != nil {
		internal.PrintFatalError(cmd.Flags(), err)
	}
	if rep.Status >= 300 {
		var e struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(rep.Body, &e) != nil || e.Error == "" {
			e.Error = http.StatusText(rep.Status)
		}
		internal.PrintFatalError(cmd.Flags(), errors.New(e.Error))
	}
	if out != nil {
		if err := json.Unmarshal(rep.Body, out); err != nil {
			internal.PrintFatalError(cmd.Flags(), fmt.Errorf("reading SkyMeet's answer: %w", err))
		}
	}
}

func showState(cmd *cobra.Command, withRooms bool) {
	var st stateReply
	meetCall(cmd, http.MethodGet, "/meet/state", nil, &st)
	text := renderState(st)
	if withRooms {
		var rooms struct {
			Rooms []host.RoomSummary `json:"rooms"`
		}
		meetCall(cmd, http.MethodGet, "/meet/rooms", nil, &rooms)
		text += "\n" + renderRooms(rooms.Rooms)
		internal.PrintOutput(cmd.Flags(), map[string]any{"state": st, "rooms": rooms.Rooms}, text)
		return
	}
	internal.PrintOutput(cmd.Flags(), st, text)
}

func newCmd() *cobra.Command {
	var title, access, invite, name string
	c := &cobra.Command{
		Use:   "new",
		Short: "Start a meeting on this visor and join it as the host",
		Args:  cobra.NoArgs,
		Run: func(cmd *cobra.Command, _ []string) {
			var invited []cipher.PubKey
			for _, s := range strings.Split(invite, ",") {
				if s = strings.TrimSpace(s); s == "" {
					continue
				}
				var pk cipher.PubKey
				if err := pk.Set(s); err != nil {
					internal.PrintFatalError(cmd.Flags(), fmt.Errorf("--invite %q: %w", s, err))
				}
				invited = append(invited, pk)
			}
			var st stateReply
			meetCall(cmd, http.MethodPost, "/meet/rooms", map[string]any{"title": title, "access": access, "invited": invited, "name": name}, &st)
			internal.PrintOutput(cmd.Flags(), st, renderState(st))
		},
	}
	c.Flags().StringVarP(&title, "title", "t", "", "meeting title")
	c.Flags().StringVarP(&access, "access", "a", string(skymeet.AccessTrusted), "who gets in at once: open, trusted or restricted")
	c.Flags().StringVarP(&invite, "invite", "i", "", "comma separated keys let in at once")
	c.Flags().StringVarP(&name, "name", "n", "", "your name in the meeting")
	return c
}

func joinCmd() *cobra.Command {
	var name string
	var companion bool
	c := &cobra.Command{
		Use:   "join <link>",
		Short: "Join a meeting by its link",
		Args:  cobra.ExactArgs(1),
		Run: func(cmd *cobra.Command, args []string) {
			var st stateReply
			meetCall(cmd, http.MethodPost, "/meet/join", map[string]any{"link": args[0], "name": name, "companion": companion}, &st)
			internal.PrintOutput(cmd.Flags(), st, renderState(st))
		},
	}
	c.Flags().StringVarP(&name, "name", "n", "", "your name in the meeting")
	c.Flags().BoolVar(&companion, "companion", false, "join without audio, as a second screen")
	return c
}

func leaveCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "leave",
		Short: "Leave the meeting",
		Args:  cobra.NoArgs,
		Run: func(cmd *cobra.Command, _ []string) {
			var st stateReply
			meetCall(cmd, http.MethodPost, "/meet/leave", nil, &st)
			internal.PrintOutput(cmd.Flags(), st, renderState(st))
		},
	}
}

func lsCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "ls",
		Short: "List the meetings this visor hosts",
		Args:  cobra.NoArgs,
		Run: func(cmd *cobra.Command, _ []string) {
			var rooms struct {
				Rooms []host.RoomSummary `json:"rooms"`
			}
			meetCall(cmd, http.MethodGet, "/meet/rooms", nil, &rooms)
			internal.PrintOutput(cmd.Flags(), rooms.Rooms, renderRooms(rooms.Rooms))
		},
	}
}

func rosterCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "roster",
		Short: "List who is in the meeting and who waits",
		Args:  cobra.NoArgs,
		Run: func(cmd *cobra.Command, _ []string) {
			var r struct {
				Roster []skymeet.Member `json:"roster"`
				Lobby  []skymeet.Member `json:"lobby"`
			}
			meetCall(cmd, http.MethodGet, "/meet/roster", nil, &r)
			internal.PrintOutput(cmd.Flags(), r, renderPeople(r.Roster, r.Lobby))
		},
	}
}

func linkCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "link",
		Short: "Print the meeting's link, to pass on",
		Args:  cobra.NoArgs,
		Run: func(cmd *cobra.Command, _ []string) {
			var st stateReply
			meetCall(cmd, http.MethodGet, "/meet/state", nil, &st)
			if st.Link == "" {
				internal.PrintFatalError(cmd.Flags(), member.ErrNotJoined)
			}
			internal.PrintOutput(cmd.Flags(), map[string]string{"link": st.Link}, st.Link+"\n")
		},
	}
}

func participantArg(cmd *cobra.Command, s string) string {
	n, err := strconv.ParseUint(s, 10, 16)
	if err != nil {
		internal.PrintFatalError(cmd.Flags(), fmt.Errorf("participant must be the number `meet roster` shows, not %q", s))
	}
	return strconv.FormatUint(n, 10)
}

func moderateCmd(action, short string) *cobra.Command {
	return &cobra.Command{
		Use:   action + " <participant>",
		Short: short,
		Args:  cobra.ExactArgs(1),
		Run: func(cmd *cobra.Command, args []string) {
			id := participantArg(cmd, args[0])
			meetCall(cmd, http.MethodPost, "/meet/participants/"+id+"/"+action, nil, nil)
			internal.PrintOutput(cmd.Flags(), map[string]string{"participant": id, "action": action}, action+" "+id+": done\n")
		},
	}
}

func removeCmd() *cobra.Command {
	var ban bool
	c := &cobra.Command{
		Use:   "remove <participant>",
		Short: "Send someone out of the meeting",
		Long: `Send someone out of the meeting. They may ask to join again and wait
for the host. With --ban they are refused from then on.`,
		Args: cobra.ExactArgs(1),
		Run: func(cmd *cobra.Command, args []string) {
			id := participantArg(cmd, args[0])
			meetCall(cmd, http.MethodPost, "/meet/participants/"+id+"/remove", map[string]bool{"ban": ban}, nil)
			internal.PrintOutput(cmd.Flags(), map[string]any{"participant": id, "action": "remove", "ban": ban}, "remove "+id+": done\n")
		},
	}
	c.Flags().BoolVar(&ban, "ban", false, "refuse them from then on")
	return c
}

func muteCmd() *cobra.Command {
	var off bool
	c := &cobra.Command{
		Use:   "mute",
		Short: "Mute this visor's microphone in the meeting, or unmute with --off",
		Args:  cobra.NoArgs,
		Run: func(cmd *cobra.Command, _ []string) {
			var st stateReply
			meetCall(cmd, http.MethodPost, "/meet/self", map[string]bool{"muted": !off}, &st)
			internal.PrintOutput(cmd.Flags(), st, renderState(st))
		},
	}
	c.Flags().BoolVar(&off, "off", false, "unmute")
	return c
}

// statsReply is GET /meet/stats.
type statsReply struct {
	Hosted []struct {
		Room        string `json:"room"`
		Forwarded   uint64 `json:"forwarded"`
		NotSpeaking uint64 `json:"not_speaking"`
		WrongSender uint64 `json:"wrong_sender"`
	} `json:"hosted"`
	Session *struct {
		Media         bool   `json:"media"`
		FramesDropped uint64 `json:"frames_dropped"`
	} `json:"session,omitempty"`
}

func statsCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "stats",
		Short: "What this visor's SkyMeet forwarded as host and received as member",
		Args:  cobra.NoArgs,
		Run: func(cmd *cobra.Command, _ []string) {
			var st statsReply
			meetCall(cmd, http.MethodGet, "/meet/stats", nil, &st)
			var b strings.Builder
			w := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
			if st.Session != nil {
				conn := "down"
				if st.Session.Media {
					conn = "up"
				}
				line(w, "Media conn\t%s\n", conn)
				line(w, "Frames that did not open\t%d\n", st.Session.FramesDropped)
			} else {
				line(w, "Not in a meeting\n")
			}
			for _, h := range st.Hosted {
				line(w, "Hosting %s\tforwarded %d, held back as not among the loudest %d, wrong sender %d\n", h.Room, h.Forwarded, h.NotSpeaking, h.WrongSender)
			}
			_ = w.Flush() //nolint:errcheck
			internal.PrintOutput(cmd.Flags(), st, b.String())
		},
	}
}

func endCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "end [room]",
		Short: "End a meeting this visor hosts, for everyone",
		Long: `End a meeting this visor hosts, for everyone in it. Without a room ID,
ends the meeting this visor is in, when it is the host.`,
		Args: cobra.MaximumNArgs(1),
		Run: func(cmd *cobra.Command, args []string) {
			var id string
			if len(args) == 1 {
				id = args[0]
			} else {
				var st stateReply
				meetCall(cmd, http.MethodGet, "/meet/state", nil, &st)
				if st.Meeting == nil || st.Meeting.State == member.StateEnded {
					internal.PrintFatalError(cmd.Flags(), member.ErrNotJoined)
				}
				if st.Meeting.Room.Host != st.Self {
					internal.PrintFatalError(cmd.Flags(), errors.New("this visor is not the host of the meeting it is in"))
				}
				id = st.Meeting.Room.ID.String()
			}
			meetCall(cmd, http.MethodPost, "/meet/rooms/"+id+"/end", nil, nil)
			internal.PrintOutput(cmd.Flags(), map[string]string{"ended": id}, "Ended meeting "+id+" for everyone.\n")
		},
	}
}

// line writes one tabwriter line. The strings.Builder under it cannot fail.
func line(w io.Writer, format string, a ...any) {
	fmt.Fprintf(w, format, a...) //nolint:errcheck,gosec
}

func renderState(st stateReply) string {
	m := st.Meeting
	if m == nil {
		return "Not in a meeting.\n"
	}
	var b strings.Builder
	w := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
	title := m.Room.Title
	switch {
	case title != "":
	case m.State == member.StateWaiting:
		title = "(the host shows it once you are in)"
	default:
		title = "(no title)"
	}
	line(w, "Meeting\t%s\n", title)
	line(w, "Room\t%s on %s\n", m.Room.ID, m.Room.Host)
	switch m.State {
	case member.StateJoined:
		line(w, "State\tin the meeting as %s, participant %d\n", m.Role, m.Me)
	case member.StateWaiting:
		line(w, "State\twaiting for the host to let you in, position %d\n", m.Position)
	case member.StateReconnecting:
		line(w, "State\treconnecting to the host\n")
	case member.StateEnded:
		line(w, "State\tended. %s\n", m.Reason)
	}
	if m.Room.Access != "" {
		line(w, "Access\t%s\n", m.Room.Access)
	}
	if st.Link != "" {
		line(w, "Link\t%s\n", st.Link)
	}
	_ = w.Flush() //nolint:errcheck
	if m.State == member.StateJoined || m.State == member.StateReconnecting {
		// This visor's own entry follows the session, which is ahead of the host's echo.
		roster := append([]skymeet.Member(nil), m.Roster...)
		for i := range roster {
			if roster[i].Participant == m.Me {
				roster[i].Muted = m.Muted
			}
		}
		b.WriteString(renderPeople(roster, m.Lobby))
	}
	return b.String()
}

func renderPeople(roster, lobby []skymeet.Member) string {
	var b strings.Builder
	w := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
	line(w, "\nIn the meeting\t%d\n", len(roster))
	for _, m := range roster {
		note := string(m.Role)
		if m.Role == skymeet.RoleParticipant {
			note = ""
		}
		if m.Muted {
			note = strings.TrimSpace(note + " muted")
		}
		if m.Away {
			note = strings.TrimSpace(note + " away")
		}
		line(w, "  %d\t%s\t%s\t%s\n", m.Participant, m.Name, m.PublicKey, note)
	}
	if len(lobby) > 0 {
		line(w, "Waiting\t%d\n", len(lobby))
		for _, m := range lobby {
			line(w, "  %d\t%s\t%s\t\n", m.Participant, m.Name, m.PublicKey)
		}
	}
	_ = w.Flush() //nolint:errcheck
	return b.String()
}

func renderRooms(rooms []host.RoomSummary) string {
	if len(rooms) == 0 {
		return "This visor hosts no meetings.\n"
	}
	var b strings.Builder
	w := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
	line(w, "ROOM\tTITLE\tACCESS\tIN\tWAITING\tLINK\n")
	for _, r := range rooms {
		line(w, "%s\t%s\t%s\t%d\t%d\t%s\n", r.Settings.ID, r.Settings.Title, r.Settings.Access, r.Present, r.Waiting, r.Link)
	}
	_ = w.Flush() //nolint:errcheck
	return b.String()
}

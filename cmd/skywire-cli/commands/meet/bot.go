// Package climeet cmd/skywire-cli/commands/meet/bot.go c4-vis-cli
package climeet

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/signal"
	"strings"
	"sync"
	"time"

	"github.com/spf13/cobra"

	internal "github.com/skycoin/skywire/cmd/skywire-cli/cliutil"
	"github.com/skycoin/skywire/pkg/cipher"
	"github.com/skycoin/skywire/pkg/dmsg/dmsg"
	"github.com/skycoin/skywire/pkg/dmsg/dmsgclient"
	"github.com/skycoin/skywire/pkg/logging"
	"github.com/skycoin/skywire/pkg/skymeet"
	"github.com/skycoin/skywire/pkg/skymeet/meetbot"
	"github.com/skycoin/skywire/pkg/skymeet/member"
)

func botCmd() *cobra.Command {
	var (
		count   int
		seconds int
		tone    float64
		name    string
	)
	c := &cobra.Command{
		Use:   "bot <link>",
		Short: "Join a meeting with synthetic participants that speak a tone",
		Long: `Join a meeting with synthetic participants, for tests and load. Each bot has
its own key and its own dmsg client, so the host sees separate people. Each
speaks a tone as real Opus, the louder the higher its number, and counts what
it hears. They run in this process, not on a visor. In a trusted room the host
has to admit them.`,
		Args: cobra.ExactArgs(1),
		Run: func(cmd *cobra.Command, args []string) {
			inv, err := skymeet.InviteParse(args[0])
			if err != nil {
				internal.PrintFatalError(cmd.Flags(), err)
			}
			ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
			defer stop()
			if seconds > 0 {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, time.Duration(seconds)*time.Second)
				defer cancel()
			}
			log := logging.MustGetLogger("meet_bot")
			dmsgclient.NoRegister = true // bots only dial out
			bots := make([]*meetbot.Bot, count)
			var (
				wg    sync.WaitGroup
				mu    sync.Mutex
				stops []func()
			)
			for i := 0; i < count; i++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					pk, sk := cipher.GenerateKeyPair()
					// The dmsg client outlives ctx, so the bot's leave still goes out.
					dc, stopDmsg, err := dmsgclient.InitDmsgWithFlags(context.WithoutCancel(ctx), log, pk, sk, nil, "")
					if err != nil {
						fmt.Printf("bot %d: dmsg: %v\n", i+1, err)
						return
					}
					mu.Lock()
					stops = append(stops, stopDmsg)
					mu.Unlock()
					dial := func(ctx context.Context, h cipher.PubKey, port uint16) (net.Conn, error) {
						return dc.Dial(ctx, dmsg.Addr{PK: h, Port: port})
					}
					b, err := meetbot.BotRun(ctx, pk, inv, meetbot.Options{
						Name: fmt.Sprintf("%s %d", name, i+1), Tone: tone, Amplitude: 0.1 + 0.05*float64(i), Dial: dial, Log: log,
					})
					if err != nil {
						fmt.Printf("bot %d: %v\n", i+1, err)
						return
					}
					bots[i] = b
				}()
			}
			wg.Wait()
			t := time.NewTicker(5 * time.Second)
			defer t.Stop()
			since := time.Now().UnixMicro()
			for {
				line := make([]string, 0, count)
				for i, b := range bots {
					if b == nil {
						line = append(line, fmt.Sprintf("%d: failed", i+1))
						continue
					}
					st := b.Session.Snapshot()
					line = append(line, fmt.Sprintf("%d: %s #%d sent %d heard %d", i+1, st.State, st.Me, b.Sent.Load(), b.Heard.Load()))
				}
				fmt.Printf("[%s] %s\n", time.Now().Format("15:04:05"), strings.Join(line, " | "))
				// The bots share this process's clock, so the delays are true one-way.
				var sent, heard []member.FrameTime
				for _, b := range bots {
					if b != nil {
						s, h := b.Session.FrameTimes()
						sent, heard = append(sent, s...), append(heard, h...)
					}
				}
				if d := member.FrameDelays(sent, heard, since); len(d) > 0 {
					at := func(p float64) float64 { return d[int(p*float64(len(d)-1))] }
					fmt.Printf("           one-way delay bot to bot through the host: n %d, p50 %.0f ms, p95 %.0f ms, max %.0f ms\n", len(d), at(0.5), at(0.95), d[len(d)-1])
				}
				since = time.Now().UnixMicro()
				select {
				case <-ctx.Done():
					wait := time.After(5 * time.Second)
					for _, b := range bots {
						if b != nil {
							select {
							case <-b.Session.Done():
							case <-wait:
							}
						}
					}
					for _, stop := range stops {
						stop()
					}
					return
				case <-t.C:
				}
			}
		},
	}
	c.Flags().IntVarP(&count, "count", "c", 3, "how many bots")
	c.Flags().IntVarP(&seconds, "seconds", "s", 0, "stop after this many seconds, 0 for until interrupted")
	c.Flags().Float64Var(&tone, "tone", 440, "pitch in Hz, 0 to join silent")
	c.Flags().StringVarP(&name, "name", "n", "Bot", "name prefix")
	return c
}

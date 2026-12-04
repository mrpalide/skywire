// Package commands cmd/apps/skymeet/commands/skymeet.go c4-app-meet
//
// skymeet is the meeting app. It hosts rooms on the control port over dmsg
// and skynet, joins rooms on other visors, and serves the local API the CLI,
// and later the UI, drive. The visor reaches the API in process.
package commands

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/0magnet/bottle/vnet"
	"github.com/0magnet/calvin"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/skycoin/skywire/pkg/app"
	"github.com/skycoin/skywire/pkg/app/appnet"
	"github.com/skycoin/skywire/pkg/app/appserver"
	"github.com/skycoin/skywire/pkg/app/launcher"
	"github.com/skycoin/skywire/pkg/buildinfo"
	"github.com/skycoin/skywire/pkg/cipher"
	"github.com/skycoin/skywire/pkg/cmdutil"
	"github.com/skycoin/skywire/pkg/logging"
	"github.com/skycoin/skywire/pkg/routing"
	"github.com/skycoin/skywire/pkg/skyenv"
	"github.com/skycoin/skywire/pkg/skymeet/host"
	"github.com/skycoin/skywire/pkg/skymeet/member"
)

// Name is the app's name in the launcher.
const Name = skyenv.SkymeetName

// emptyClose ends an instant room this long after the last person left.
const emptyClose = 5 * time.Minute

// skynetDialBudget is how long a dial tries skynet before it falls back to dmsg.
const skynetDialBudget = 10 * time.Second

type options struct {
	addr string
}

func (o *options) bind(fs *pflag.FlagSet) {
	fs.StringVar(&o.addr, "addr", skyenv.SkymeetAddr, "serve the local API on this address, empty for none")
}

var opts options

// RootCmd is the root command for skymeet.
var RootCmd = rootCmd()

func rootCmd() *cobra.Command {
	c := &cobra.Command{
		Use:                   "skymeet",
		Short:                 "skywire meeting application",
		Long:                  calvin.AsciiFont("skymeet"),
		SilenceErrors:         true,
		SilenceUsage:          true,
		DisableSuggestions:    true,
		DisableFlagsInUseLine: true,
		Version:               buildinfo.Version(),
		Run: func(_ *cobra.Command, _ []string) {
			if err := run(context.Background(), opts); err != nil {
				cmdutil.Fatal(err)
			}
		},
	}
	opts.bind(c.Flags())
	return c
}

var registerOnce sync.Once

// AppRegister makes skymeet an app the launcher runs in process. Call it
// from main before the visor starts.
func AppRegister() {
	registerOnce.Do(func() {
		launcher.RegisterApp(Name, RunSkymeet)
		launcher.RegisterAppFlags(Name, RootCmd.Flags())
	})
}

// Execute executes the root command.
func Execute() {
	cmdutil.RunRoot(RootCmd)
}

// RunSkymeet runs the app. The launcher passes the app's arguments.
func RunSkymeet(ctx context.Context, args []string) error {
	o := opts
	if len(args) > 0 {
		o = options{}
		fs := pflag.NewFlagSet(Name, pflag.ContinueOnError)
		o.bind(fs)
		if err := fs.Parse(args); err != nil {
			return fmt.Errorf("failed to parse flags: %w", err)
		}
	}
	return run(ctx, o)
}

func run(ctx context.Context, o options) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	appCl := app.NewClient(nil)
	defer appCl.Close()
	appCl.SetStatusOrLog(appserver.AppDetailedStatusStarting)
	log := appCl.Log()
	self := appCl.Config().VisorPK

	book := &contactBook{cl: appCl}
	rooms := host.RoomsNew(host.Config{Self: self, Trusted: book.has, Log: log, EmptyClose: emptyClose})
	defer rooms.Close()

	for _, port := range []uint16{skyenv.SkymeetControlPort, skyenv.SkymeetMediaPort} {
		serve := rooms.Serve
		if port == skyenv.SkymeetMediaPort {
			serve = rooms.MediaServe
		}
		listening := 0
		for _, n := range []appnet.Type{appnet.TypeDmsg, appnet.TypeSkynet} {
			lis, err := appCl.Listen(n, routing.Port(port))
			if err != nil {
				log.WithError(err).Warnf("SkyMeet: cannot take port %d over %s", port, n)
				continue
			}
			listening++
			go acceptLoop(ctx, lis, serve, log)
		}
		if listening == 0 {
			err := fmt.Errorf("cannot take port %d over dmsg or skynet", port)
			appCl.SetErrorOrLog(err)
			return err
		}
	}

	svc := serviceNew(ctx, self, rooms, appDialer(ctx, appCl, self, rooms), log)
	defer svc.close()
	h := svc.handler()
	defer handlerPublish(h)()
	if o.addr != "" {
		l, err := vnet.Listen("tcp", o.addr)
		if err != nil {
			err = fmt.Errorf("local API on %s: %w", o.addr, err)
			appCl.SetErrorOrLog(err)
			return err
		}
		srv := &http.Server{Handler: localHostsOnly(h, o.addr), ReadHeaderTimeout: 10 * time.Second}
		go srv.Serve(l)   //nolint:errcheck // ends with Close
		defer srv.Close() //nolint:errcheck
	}

	appCl.SetStatusOrLog(appserver.AppDetailedStatusRunning)
	<-ctx.Done()
	appCl.SetStatusOrLog(appserver.AppDetailedStatusStopped)
	return nil
}

// mounted gives the handler an identity. svc.handler returns a func, which
// ClearHTTPHandler's comparison panics on.
type mounted struct{ http.Handler }

// handlerPublish puts h in the launcher registry and returns what takes it out.
func handlerPublish(h http.Handler) (withdraw func()) {
	mine := &mounted{h}
	launcher.RegisterHTTPHandler(Name, mine)
	return func() { launcher.ClearHTTPHandler(Name, mine) }
}

func acceptLoop(ctx context.Context, lis net.Listener, serve func(context.Context, net.Conn, cipher.PubKey), log logging.FieldLogger) {
	go func() {
		<-ctx.Done()
		_ = lis.Close() //nolint:errcheck
	}()
	for {
		conn, err := lis.Accept()
		if err != nil {
			if ctx.Err() == nil {
				log.WithError(err).Warn("SkyMeet: accept stopped")
			}
			return
		}
		addr, ok := conn.RemoteAddr().(appnet.Addr)
		if !ok || addr.PubKey.Null() {
			_ = conn.Close() //nolint:errcheck
			continue
		}
		go serve(ctx, conn, addr.PubKey)
	}
}

// appDialer reaches a host's control port: this visor's own rooms through a
// pipe, others over skynet first and dmsg after.
func appDialer(appCtx context.Context, cl *app.Client, self cipher.PubKey, rooms *host.Rooms) member.Dialer {
	return func(ctx context.Context, h cipher.PubKey, port uint16) (net.Conn, error) {
		if h == self {
			a, b := net.Pipe()
			if port == skyenv.SkymeetMediaPort {
				go rooms.MediaServe(appCtx, b, self)
			} else {
				go rooms.Serve(appCtx, b, self)
			}
			return a, nil
		}
		start := time.Now()
		sctx, cancel := context.WithTimeout(ctx, skynetDialBudget)
		conn, err := dialWithin(sctx, cl, appnet.TypeSkynet, h, port)
		cancel()
		if err == nil {
			cl.Log().WithField("host", h).WithField("ms", time.Since(start).Milliseconds()).Info("SkyMeet: reached the host over skynet")
			return conn, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		conn, derr := dialWithin(ctx, cl, appnet.TypeDmsg, h, port)
		if derr != nil {
			return nil, fmt.Errorf("cannot reach the host over skynet (%v) or dmsg (%w)", err, derr)
		}
		cl.Log().WithField("host", h).WithField("ms", time.Since(start).Milliseconds()).WithField("skynet_error", err).Info("SkyMeet: reached the host over dmsg")
		return conn, nil
	}
}

func dialWithin(ctx context.Context, cl *app.Client, n appnet.Type, h cipher.PubKey, port uint16) (net.Conn, error) {
	type result struct {
		c   net.Conn
		err error
	}
	ch := make(chan result, 1)
	go func() {
		c, err := cl.Dial(appnet.Addr{Net: n, PubKey: h, Port: routing.Port(port)})
		ch <- result{c, err}
	}()
	select {
	case r := <-ch:
		return r.c, r.err
	case <-ctx.Done():
		go func() {
			if r := <-ch; r.c != nil {
				_ = r.c.Close() //nolint:errcheck
			}
		}()
		return nil, ctx.Err()
	}
}

// contactBook answers whether a key is in the visor's contact book, which
// lets it into a trusted room at once. It asks the visor at most twice a minute.
type contactBook struct {
	cl    *app.Client
	mu    sync.Mutex
	names map[string]string
	at    time.Time
}

func (b *contactBook) has(pk cipher.PubKey) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if time.Since(b.at) > 30*time.Second {
		names, err := b.cl.ContactNames()
		if err == nil {
			b.names, b.at = names, time.Now()
		} else if !errors.Is(err, context.Canceled) {
			b.at = time.Now()
		}
	}
	_, ok := b.names[pk.Hex()]
	return ok
}

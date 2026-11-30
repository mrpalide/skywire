// Package main cmd/apps/skymeet/skymeet.go c4-app-meet
package main

import (
	cc "github.com/0magnet/coloredcobra"

	"github.com/skycoin/skywire/cmd/apps/skymeet/commands"
)

func main() {
	commands.AppRegister()
	cc.Init(&cc.Config{
		RootCmd:         commands.RootCmd,
		Headings:        cc.HiBlue + cc.Bold,
		Commands:        cc.HiBlue + cc.Bold,
		CmdShortDescr:   cc.HiBlue,
		Example:         cc.HiBlue + cc.Italic,
		ExecName:        cc.HiBlue + cc.Bold,
		Flags:           cc.HiBlue + cc.Bold,
		FlagsDescr:      cc.HiBlue,
		NoExtraNewlines: true,
		NoBottomNewline: true,
	})
	commands.Execute()
}

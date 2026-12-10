package main

import (
	"fmt"
	"os"

	"github.com/AlexanderTal/order-service/cmd"
	"github.com/AlexanderTal/order-service/internal/app/constant"
	msentry "github.com/AlexanderTal/order-service/internal/app/monitor/sentry"
	"github.com/urfave/cli/v2"
)

func main() {
	app := &cli.App{
		Name:    constant.AppName,
		Version: constant.Version,
		Usage:   "Order management service",
		Commands: []*cli.Command{
			cmd.WebServer(),
		},
		Flags: []cli.Flag{
			&cli.BoolFlag{
				Name:  "no-json",
				Usage: "Enable simple log format instead of JSON",
			},
		},
	}

	defer msentry.Flush()

	if err := app.Run(os.Args); err != nil {
		fmt.Fprintln(os.Stderr, err)
	}
}

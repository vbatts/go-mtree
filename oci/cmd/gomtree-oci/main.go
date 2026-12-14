package main

import (
	"context"
	"os"
	"os/signal"
	"runtime/debug"

	"github.com/sirupsen/logrus"
	cli "github.com/urfave/cli/v2"
)

// Version is set at build time.
var Version string

// version returns the Version, or that of the module if it was built with
// "go install". It is also recorded in the artifacts.
func version() string {
	if Version != "" {
		return Version
	}
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" {
		return info.Main.Version
	}
	return "(devel)"
}

func main() {
	app := cli.NewApp()
	app.Name = "gomtree-oci"
	app.Version = version()
	app.Usage = "work with mtree specs of OCI images"
	app.Description = `This can be run directly, or as "gomtree oci".`
	app.Flags = []cli.Flag{
		&cli.BoolFlag{
			Name:  "debug",
			Usage: "Output debug info to STDERR",
		},
		&cli.StringFlag{
			Name:    "config",
			Usage:   "Read the default keywords from `FILE` (default: gomtree/oci.json in the configuration directory of the user, if it exists)",
			EnvVars: []string{configEnv},
		},
	}
	app.Commands = []*cli.Command{
		newCreateCommand(),
		newPushCommand(),
		newShowCommand(),
		newHistoryCommand(),
		newDiffCommand(),
		newValidateCommand(),
	}
	app.Before = func(c *cli.Context) error {
		// The info is for a single archive, where it is unusual for a hardlink to
		// be to a file that is not in it.
		logrus.SetLevel(logrus.WarnLevel)
		// "gomtree --debug oci" sets DEBUG=1 in the environment.
		if c.Bool("debug") || os.Getenv("DEBUG") == "1" {
			logrus.SetLevel(logrus.DebugLevel)
		}
		return nil
	}

	// Clean up on the first interrupt, and exit right away on the second one.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	context.AfterFunc(ctx, stop)

	if err := app.RunContext(ctx, os.Args); err != nil {
		logrus.Fatal(err)
	}
}

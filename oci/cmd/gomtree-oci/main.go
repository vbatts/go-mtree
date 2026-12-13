package main

import (
	"os"

	"github.com/sirupsen/logrus"
	cli "github.com/urfave/cli/v2"
)

// Version is set at build time.
var Version string

func main() {
	app := cli.NewApp()
	app.Name = "gomtree-oci"
	app.Version = Version
	app.Usage = "work with mtree specs of OCI images"
	app.Description = `This can be run directly, or as "gomtree oci".`
	app.Flags = []cli.Flag{
		&cli.BoolFlag{
			Name:  "debug",
			Usage: "Output debug info to STDERR",
		},
	}
	app.Before = func(c *cli.Context) error {
		// "gomtree --debug oci" sets DEBUG=1 in the environment.
		if c.Bool("debug") || os.Getenv("DEBUG") == "1" {
			logrus.SetLevel(logrus.DebugLevel)
		}
		return nil
	}

	if err := app.Run(os.Args); err != nil {
		logrus.Fatal(err)
	}
}

package main

import (
	"errors"
	"fmt"
	"os"

	"github.com/Marble-rnd/berth/internal/cli"
)

func main() {
	if err := cli.Root().Execute(); err != nil {
		var ee *cli.ExitError
		if errors.As(err, &ee) {
			if ee.Msg != "" {
				fmt.Fprintln(os.Stderr, "berth:", ee.Msg)
			}
			os.Exit(ee.Code)
		}
		fmt.Fprintln(os.Stderr, "berth:", err)
		if h := cli.Hint(err); h != "" {
			fmt.Fprintln(os.Stderr, "berth:", h)
		}
		os.Exit(1)
	}
}

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/go-logr/logr"
	"k8s.io/klog/v2"

	"github.com/Marble-rnd/berth/internal/cli"
)

func main() {
	// client-go logs transport errors ("use of closed network connection") through klog when a stream is cut, which is what Ctrl-C does;
	// berth returns the errors that matter itself
	klog.LogToStderr(false)
	klog.SetOutput(io.Discard)
	klog.SetLogger(logr.Discard()) // the "UnhandledError" lines come through the contextual logger, which SetOutput does not reach
	if err := cli.Root().Execute(); err != nil {
		if errors.Is(err, context.Canceled) {
			fmt.Fprintln(os.Stderr, "berth: interrupted")
			os.Exit(130)
		}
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

// Command watch prints events for a single pull request using the Go API.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/signal"
	"strconv"
	"time"

	"github.com/darron/prw"
)

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: watch owner/repo NUMBER")
		os.Exit(2)
	}
	n, err := strconv.Atoi(os.Args[2])
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	out := json.NewEncoder(os.Stdout)
	opts := prw.Defaults(prw.Target{Repo: os.Args[1], PR: n})
	err = prw.NewClient(os.Getenv("GH_TOKEN")).Watch(ctx, opts, nil, nil, func(u prw.Update) error {
		if u.Event != nil {
			return out.Encode(u.Event)
		}
		return nil
	})
	cancel()
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

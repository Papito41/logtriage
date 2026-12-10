// Command logtriage helps support and backend engineers find what is going
// wrong fast: it groups similar log errors together and checks API health.
package main

import (
	"fmt"
	"os"
)

const usage = `logtriage - find what's broken, fast

Usage:
  logtriage triage [flags] [file ...]   Group and rank errors in log files (or stdin)
  logtriage health [flags] [url ...]    Check API endpoints concurrently
  logtriage serve  [flags]              Start the web UI (http://localhost:8080)

Run "logtriage <command> -h" for the flags of each command.
`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}

	var err error
	switch os.Args[1] {
	case "triage":
		err = runTriage(os.Args[2:], os.Stdin, os.Stdout)
	case "health":
		var failed bool
		failed, err = runHealth(os.Args[2:], os.Stdout)
		if err == nil && failed {
			os.Exit(1)
		}
	case "serve":
		err = runServe(os.Args[2:], os.Stdout)
	case "-h", "--help", "help":
		fmt.Print(usage)
		return
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n%s", os.Args[1], usage)
		os.Exit(2)
	}

	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(2)
	}
}

package main

import (
	"os"

	"anicli-tui/internal/cli"
	"anicli-tui/internal/tui"
)

func main() {
	os.Exit(cli.Execute(tui.Run))
}

package main

import (
	"os"

	"server-locker/internal/cli"
)

func main() {
	os.Exit(cli.Run(os.Args[1:]))
}

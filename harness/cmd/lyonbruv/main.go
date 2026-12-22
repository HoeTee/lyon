package main

import (
	"os"

	"github.com/king-ly01/lyon-harness/internal/cli"
)

func main() {
	os.Exit(cli.Main(os.Args[1:]))
}

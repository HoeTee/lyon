package main

import (
	"os"

	"github.com/king-ly01/lyonex/internal/cli"
)

func main() {
	os.Exit(cli.Main(os.Args[1:]))
}

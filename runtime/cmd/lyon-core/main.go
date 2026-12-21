package main

import (
	"os"

	"github.com/king-ly01/lyon-core/internal/bootstrap"
)

func main() {
	os.Exit(bootstrap.Run(os.Args[1:]))
}

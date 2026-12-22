package main

import (
	"io"
	"os"

	"github.com/king-ly01/lyonex/internal/skydive"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	return skydive.RunCLI("lysen-skydive", args, stdin, stdout, stderr)
}

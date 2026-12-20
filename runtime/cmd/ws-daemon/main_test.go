package main

import (
	"testing"
)

func TestRunHoldCmdRequiresArgv(t *testing.T) {
	if err := runHoldCmd([]string{"--socket", "/tmp/unused.sock"}); err == nil {
		t.Fatal("expected error when argv is missing")
	}
}

func TestRunDaemonCmdRequiresTunnel(t *testing.T) {
	if err := runDaemonCmd([]string{"--mode=local", "--root", t.TempDir()}); err == nil {
		t.Fatal("expected error when --tunnel is missing")
	}
}

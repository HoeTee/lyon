package hands

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/king-ly01/lyon-core/api/proto/handsv1"
)

func TestCloudChildCannotReadDaemonThroughAlias(t *testing.T) {
	d, root := newTestDaemon(t, ModeCloud)
	d.cfg.IsolateExec = true
	d.selfBin = buildTestWsDaemonBinary(t)
	cmd := exec.Command(d.selfBin, "isolated-exec", "", "sh", "-c", "cat /dev/null && ! cat /proc/$PPID/environ >/dev/null 2>&1")
	if err := cmd.Run(); err != nil {
		t.Fatalf("stateless child isolation: %v", err)
	}
	if err := os.WriteFile(filepath.Join(d.stateDir, "private"), []byte("inaccessible"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(d.stateDir, filepath.Join(root, "alias")); err != nil {
		t.Fatal(err)
	}
	out, _ := d.Dispatch(t.Context(), &handsv1.HostFrame{Exec: &handsv1.ExecRequest{Argv: []string{"sh", "-c", "echo allowed > visible; cat visible; ! cat alias/private"}}})
	if out.Error != nil || out.Result.ExitCode != 0 || !strings.Contains(string(out.Result.PayloadJSON), "allowed") || strings.Contains(string(out.Result.PayloadJSON), "inaccessible") {
		t.Fatal(out.Error, out.Result)
	}
}

package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"unsafe"

	"golang.org/x/sys/unix"
)

// Install restrictions only on the child exec thread. A command cannot escape
// these rules by spelling a path differently, using a symlink or forking.
func isolatedExec(state string, argv []string) error {
	if len(argv) == 0 {
		return errors.New("missing executable")
	}
	runtime.LockOSThread()
	path, err := exec.LookPath(argv[0])
	if err != nil {
		return err
	}
	private := []string{"/proc", "/var/lib/ws-daemon", "/var/log/ws-daemon"}
	if state != "" {
		state, err = filepath.EvalSymlinks(state)
		if err != nil {
			return err
		}
		private = append(private, state)
	}
	// All filesystem rights through ABI 3, including hard-link and truncate.
	const access = (unix.LANDLOCK_ACCESS_FS_TRUNCATE << 1) - 1
	attr := unix.LandlockRulesetAttr{Access_fs: access}
	fd, _, errno := unix.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET, uintptr(unsafe.Pointer(&attr)), 8, 0)
	if errno != 0 {
		return errno
	}
	defer unix.Close(int(fd))
	var allow func(string) error
	allow = func(dir string) error {
		ancestor := false
		for _, excluded := range private {
			if dir == excluded {
				return nil
			}
			rel, err := filepath.Rel(dir, excluded)
			if err != nil {
				return err
			}
			ancestor = ancestor || filepath.IsLocal(rel)
		}
		if ancestor {
			entries, err := os.ReadDir(dir)
			if err != nil {
				return err
			}
			for _, e := range entries {
				if e.IsDir() {
					if err := allow(filepath.Join(dir, e.Name())); err != nil {
						return err
					}
				}
			}
			return nil
		}
		parent, err := unix.Open(dir, unix.O_PATH|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if errors.Is(err, unix.ENOENT) {
			return nil
		}
		if err != nil {
			return err
		}
		defer unix.Close(parent)
		rule := unix.LandlockPathBeneathAttr{Allowed_access: access, Parent_fd: int32(parent)}
		if _, _, errno := unix.Syscall6(unix.SYS_LANDLOCK_ADD_RULE, fd, unix.LANDLOCK_RULE_PATH_BENEATH, uintptr(unsafe.Pointer(&rule)), 0, 0, 0); errno != 0 {
			return errno
		}
		return nil
	}
	if err := allow("/"); err != nil {
		return err
	}
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return err
	}
	if _, _, errno := unix.Syscall(unix.SYS_LANDLOCK_RESTRICT_SELF, fd, 0, 0); errno != 0 {
		return errno
	}
	return unix.Exec(path, argv, os.Environ())
}

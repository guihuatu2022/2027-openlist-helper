//go:build !linux && !darwin

package media

import "os/exec"

func FreeDiskMB(dir string) (int64, error) {
	return 10240, nil
}

func SetProcessGroup(cmd *exec.Cmd) {}

func KillProcessGroup(cmd *exec.Cmd) {
	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}

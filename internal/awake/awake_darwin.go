package awake

import (
	"os"
	"os/exec"
	"strconv"
)

// caffeinate holds off idle sleep, and ends by itself when we do.
func hold() (func(), error) {
	cmd := exec.Command("caffeinate", "-i", "-w", strconv.Itoa(os.Getpid()))
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}, nil
}

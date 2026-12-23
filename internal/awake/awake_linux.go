package awake

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"time"
)

// settle is how long systemd-inhibit gets to say that it may not do this.
const settle = 500 * time.Millisecond

// hold lets systemd-inhibit run "cat" on a pipe from us: the pipe closes when we
// release it or end, then cat ends, and with it the hold.
func hold() (func(), error) {
	if _, err := exec.LookPath("systemd-inhibit"); err != nil {
		return nil, errors.New("there is no systemd-inhibit here; set the computer to never sleep")
	}
	// A user without a seat may not hold off suspend, but may hold off idle sleep.
	var err error
	for _, what := range []string{"sleep:idle", "idle"} {
		var stop func()
		if stop, err = inhibit(what); err == nil {
			return stop, nil
		}
	}
	return nil, err
}

func inhibit(what string) (func(), error) {
	cmd := exec.Command("systemd-inhibit", "--what="+what, "--who=WagyuBot", "--why=Trading with real money", "--mode=block", "cat")
	var said bytes.Buffer
	cmd.Stderr, cmd.Stdout = &said, io.Discard
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	ended := make(chan error, 1)
	go func() { ended <- cmd.Wait() }()
	select {
	case err := <-ended:
		return nil, fmt.Errorf("systemd-inhibit does not hold the computer awake: %v %s", err, strings.TrimSpace(said.String()))
	case <-time.After(settle):
	}
	return func() {
		_ = in.Close()
		select {
		case <-ended:
		case <-time.After(5 * time.Second):
			_ = cmd.Process.Kill()
		}
	}, nil
}

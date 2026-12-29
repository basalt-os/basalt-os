package runner

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

// ErrDeadline: a bounded run was stopped at its deadline.
var ErrDeadline = errors.New("stopped at its deadline")

// Bounded runs argv with a real deadline: when limit passes (or ctx ends)
// the whole process group is killed, children included (dnf's download
// helpers), and the result says ErrDeadline. Exec.Run has no deadline of
// its own (a confirmed change runs to its end); a check must not wait on a
// server that never answers.
func Bounded(ctx context.Context, limit time.Duration, argv ...string) Result {
	if len(argv) == 0 {
		return Result{Err: errors.New("empty command")}
	}
	bin, err := lookup(argv[0])
	if err != nil {
		return Result{Code: 127, Err: ErrNotFound}
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	c := exec.CommandContext(ctx, bin, argv[1:]...) //nolint:gosec // argv, never a shell string
	// Its own session, so its own process group: the deadline kills the
	// group, not only the first process.
	c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	c.Cancel = func() error {
		if c.Process == nil {
			return nil
		}
		return syscall.Kill(-c.Process.Pid, syscall.SIGKILL)
	}
	c.WaitDelay = 5 * time.Second
	c.Env = append(c.Environ(), "LANG=C", "LC_ALL=C", "SYSTEMD_PAGER=", "SYSTEMD_COLORS=0")
	out, err := c.CombinedOutput()
	res := Result{Out: strings.TrimRight(string(out), "\n")}
	if ctx.Err() != nil {
		res.Code, res.Err = -1, ErrDeadline
		return res
	}
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			res.Code = ee.ExitCode()
			return res
		}
		res.Code, res.Err = -1, err
	}
	return res
}

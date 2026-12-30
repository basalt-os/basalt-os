package runner

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A command that never ends (a dnf waiting on a server that never
// answers) and its child are both stopped at the deadline. Exec.Run, which
// the check used before, has no deadline of its own: the same command ran
// until the unit's limit killed everything.
func TestBoundedKillsTheGroupAtTheDeadline(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "child.pid")
	script := `sleep 300 & echo $! > ` + pidFile + `; echo started; wait`
	start := time.Now()
	res := Bounded(context.Background(), 700*time.Millisecond, "sh", "-c", script)
	if took := time.Since(start); took > 4*time.Second {
		t.Fatalf("took %s, the deadline was 0.7 s", took)
	}
	if !errors.Is(res.Err, ErrDeadline) || res.Code != -1 || !strings.Contains(res.Out, "started") {
		t.Fatalf("result %+v", res)
	}
	b, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	deadline := time.Now().Add(3 * time.Second)
	for syscall.Kill(pid, 0) == nil {
		if time.Now().After(deadline) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
			t.Fatalf("the child %d still runs after the deadline", pid)
		}
		time.Sleep(50 * time.Millisecond)
	}
	// The old way: Exec.Run with a Timeout does not stop it.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	done := make(chan Result, 1)
	go func() {
		done <- Exec{Timeout: 300 * time.Millisecond}.Run(ctx, Command{Argv: []string{"sleep", "1.5"}})
	}()
	select {
	case r := <-done:
		if r.Code != 0 || r.Err != nil {
			t.Fatalf("Exec.Run: %+v", r)
		}
	case <-time.After(1 * time.Second):
		// Expected: still running past its Timeout.
		<-done
	}
}

func TestBoundedExitCodes(t *testing.T) {
	if r := Bounded(context.Background(), 5*time.Second, "sh", "-c", "echo out; exit 3"); r.Code != 3 || r.Err != nil || r.Out != "out" {
		t.Fatalf("exit 3: %+v", r)
	}
	if r := Bounded(context.Background(), 5*time.Second, "true"); !r.OK() {
		t.Fatalf("true: %+v", r)
	}
	if r := Bounded(context.Background(), 5*time.Second, "no-such-program-here"); r.Code != 127 {
		t.Fatalf("missing: %+v", r)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if r := Bounded(ctx, 5*time.Second, "sleep", "5"); !errors.Is(r.Err, ErrDeadline) {
		t.Fatalf("cancelled: %+v", r)
	}
}

// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) 2026 ElcanoTek, Inc.

package runner

import (
	"context"
	"errors"
	"testing"
	"time"
)

// A command whose child inherits stdout and outlives it must not hold Run
// past its context: the doctor's 10s git ls-remote probe hung for minutes
// when git-remote-https kept the pipe open after the timeout killed git.
func TestExecRunReturnsWhenChildHoldsStdoutAfterTimeout(t *testing.T) {
	old := waitDelay
	waitDelay = 200 * time.Millisecond
	t.Cleanup(func() { waitDelay = old })

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := Exec{}.Run(ctx, Cmd{Name: "/bin/sh", Args: []string{"-c", "sleep 30 & sleep 30"}})
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("Run took %s after a 200ms timeout; want it bounded by waitDelay", elapsed)
	}
	var ee *ExitError
	if !errors.As(err, &ee) {
		t.Fatalf("Run error = %v; want an *ExitError for the killed command", err)
	}
}

// A command that exits 0 while a child still holds its stdout succeeded: Run
// returns its output and no error once waitDelay passes.
func TestExecRunSucceedsWhenChildOutlivesSuccessfulCommand(t *testing.T) {
	old := waitDelay
	waitDelay = 200 * time.Millisecond
	t.Cleanup(func() { waitDelay = old })

	start := time.Now()
	res, err := Exec{}.Run(context.Background(), Cmd{Name: "/bin/sh", Args: []string{"-c", "echo northwind; sleep 30 &"}})
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("Run took %s; want it bounded by waitDelay", elapsed)
	}
	if err != nil {
		t.Fatalf("Run error = %v; want nil for a command that exited 0", err)
	}
	if res.ExitCode != 0 || res.Stdout != "northwind\n" {
		t.Fatalf("Run result = %+v; want exit 0 and stdout %q", res, "northwind\n")
	}
}

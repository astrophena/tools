// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package internal

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
)

// prepareSudo authenticates before execution so prompts stay out of parallel output.
func (e *Engine) prepareSudo(ctx context.Context, w io.Writer, runs []taskRun) error {
	if e.Runtime == nil || !e.Runtime.NeedsSudo() {
		return nil
	}
	reasons := sudoReasons(runs)
	if len(reasons) == 0 {
		return nil
	}
	if w == nil {
		w = io.Discard
	}
	fmt.Fprintln(w, "Boot requests administrator permissions to run the following tasks and actions:")
	fmt.Fprintln(w, BulletList(reasons))

	return authenticateSudo(ctx, e.Runtime, w)
}

func authenticateSudo(ctx context.Context, rt *Runtime, w io.Writer) error {
	out, err := exec.CommandContext(ctx, "sudo", "-n", "-v").CombinedOutput()
	if err == nil {
		return nil
	}
	if !rt.Interactive {
		return sudoAuthError(err, out)
	}

	out, err = runInteractiveSudo(ctx, rt.Stdin, w)
	if err != nil {
		return sudoAuthError(err, out)
	}
	return nil
}

func runInteractiveSudo(ctx context.Context, in io.Reader, w io.Writer) ([]byte, error) {
	if in == nil {
		in = os.Stdin
	}
	var buf bytes.Buffer
	out := io.MultiWriter(w, &buf)
	cmd := exec.CommandContext(ctx, "sudo", "-v")
	cmd.Stdin = in
	cmd.Stdout = out
	cmd.Stderr = out
	err := cmd.Run()
	b := buf.Bytes()
	if len(b) == 0 || b[len(b)-1] != '\n' {
		fmt.Fprintln(w)
	}
	return b, err
}

func sudoAuthError(err error, out []byte) error {
	msg := strings.TrimSpace(string(out))
	if msg == "" {
		return fmt.Errorf("sudo authentication failed: %w", err)
	}
	return fmt.Errorf("sudo authentication failed: %w:\n%s", err, msg)
}

// sudoReasons prefers action-level reasons over task-level reasons.
func sudoReasons(runs []taskRun) []string {
	var reasons []string
	for i := range runs {
		r := &runs[i]
		if r.status != taskPending {
			continue
		}
		t := r.task
		start := len(reasons)
		for _, action := range r.prepared {
			if action.RequiresSudo {
				reasons = append(reasons, fmt.Sprintf("%s: %s", t.id, action.Summary))
			}
		}
		if len(reasons) == start && t.requiresSudo {
			reasons = append(reasons, fmt.Sprintf("task %s: %s", t.id, t.name))
		}
	}
	return reasons
}

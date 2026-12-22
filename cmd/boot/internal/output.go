// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package internal

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
)

type colorCode string

const (
	colorBold       colorCode = "\033[1m"
	colorDim        colorCode = "\033[2m"
	colorGreen      colorCode = "\033[32m"
	colorYellow     colorCode = "\033[33m"
	colorBoldYellow colorCode = "\033[1;33m"
	colorRed        colorCode = "\033[31m"
)

type printer struct {
	w     io.Writer
	color bool
}

func (p printer) paint(s string, code colorCode) string {
	if !p.color {
		return s
	}
	return string(code) + s + "\033[0m"
}

func (p printer) plan(runs []taskRun, verbose bool) {
	for i := range runs {
		r := &runs[i]
		if r.status == taskUnprepared || r.status == taskSkipped {
			continue
		}
		fmt.Fprintf(p.w, "[%d/%d] Planning task %s: %s\n", i+1, len(runs), r.task.id, r.task.name)
		if r.err != nil {
			fmt.Fprintf(p.w, "%s %s: %v\n", p.paint("fail", colorRed), r.task.id, r.err)
		}
		for _, action := range r.actions {
			switch {
			case action.err != nil:
				fmt.Fprintf(p.w, "%s %s: %s: %v\n", p.paint("fail", colorRed), r.task.id, action.description, action.err)
			case action.result == ResultChange:
				fmt.Fprintf(p.w, "%s %s: %s\n", p.paint("change", colorGreen), r.task.id, action.description)
			case verbose:
				fmt.Fprintf(p.w, "skip %s: %s\n", r.task.id, action.description)
			}
		}
	}
}

func (p printer) verbose(runs []taskRun) {
	for i := range runs {
		r := &runs[i]
		if r.status < taskPending && len(r.actions) == 0 {
			continue
		}
		fmt.Fprintf(p.w, "[%d/%d] Applying task %s: %s\n", i+1, len(runs), r.task.id, r.task.name)
		for _, action := range r.actions {
			if action.err != nil {
				continue
			}
			label := string(action.result)
			if action.result == ResultChange {
				label = p.paint(label, colorGreen)
			}
			fmt.Fprintf(p.w, "%s %s: %s\n", label, r.task.id, action.description)
		}
	}
}

func (p printer) summary(s summary, dryRun bool) {
	changed := "changed"
	if dryRun {
		changed = "would change"
	}

	parts := []string{
		fmt.Sprintf("%d %s", s.Tasks, plural(s.Tasks, "task", "tasks")),
		p.paint(fmt.Sprintf("%d %s", s.Changed, changed), colorGreen),
		fmt.Sprintf("%d skipped", s.Skipped),
	}
	if s.Warnings > 0 {
		warnings := fmt.Sprintf("%d %s", s.Warnings, plural(s.Warnings, "warning", "warnings"))
		parts = append(parts, p.paint(warnings, colorYellow))
	}
	if s.Failed > 0 {
		failures := fmt.Sprintf("%d %s", s.Failed, plural(s.Failed, "failure", "failures"))
		parts = append(parts, p.paint(failures, colorRed))
	}
	fmt.Fprintln(p.w, strings.Join(parts, " · "))
}

func (p printer) warnings(warnings []warning) {
	if len(warnings) == 0 {
		return
	}
	fmt.Fprintln(p.w, p.paint("Warnings", colorYellow))
	for i, w := range warnings {
		if i == 0 || w.TaskID != warnings[i-1].TaskID || w.Action != warnings[i-1].Action {
			fmt.Fprintln(p.w, "  "+actionHeading(w.TaskID, w.Action))
		}
		for line := range strings.SplitSeq(w.Message, "\n") {
			fmt.Fprintln(p.w, "    "+line)
		}
	}
}

func (p printer) failures(runs []taskRun, failed int) {
	if failed == 0 {
		return
	}
	fmt.Fprintln(p.w, p.paint("Failures", colorRed))
	for i := range runs {
		r := &runs[i]
		if r.err != nil {
			printFailure(p.w, r.task.id, "", r.err)
		}
		for _, action := range r.actions {
			if action.err != nil {
				printFailure(p.w, r.task.id, action.description, action.err)
			}
		}
	}
}

func printFailure(w io.Writer, taskID, action string, err error) {
	heading := actionHeading(taskID, action)
	fmt.Fprintln(w, "  "+heading)

	text := strings.TrimSpace(err.Error())
	const previewLines = 8
	lines := strings.Split(text, "\n")
	var logPath string
	if len(lines) > previewLines {
		if path, err := writeFailureLog(heading, text); err == nil {
			logPath = path
			lines = lines[:previewLines]
		}
	}
	for _, line := range lines {
		fmt.Fprintln(w, "    "+line)
	}
	if logPath != "" {
		fmt.Fprintln(w, "    log: "+logPath)
	}
}

func actionHeading(taskID, action string) string {
	if action == "" {
		return taskID
	}
	return taskID + " · " + action
}

func writeFailureLog(heading, message string) (string, error) {
	file, err := os.CreateTemp("", "boot-error-*.log")
	if err != nil {
		return "", err
	}
	_, err = fmt.Fprintln(file, heading+"\n"+message)
	if err := errors.Join(err, file.Close()); err != nil {
		os.Remove(file.Name())
		return "", err
	}
	return file.Name(), nil
}

func plural(n int, singular, plural string) string {
	if n == 1 {
		return singular
	}
	return plural
}

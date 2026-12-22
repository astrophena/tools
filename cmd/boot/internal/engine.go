// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

// Package internal runs boot Starlark recipes.
package internal

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"strings"
	"text/tabwriter"

	"go.astrophena.name/tools/internal/starlark/interpreter"

	"go.starlark.net/starlark"
	"go.starlark.net/starlarkstruct"
)

// Engine loads recipes and runs selected tasks.
type Engine struct {
	Runtime *Runtime
	Entry   string
	Modules []*starlarkstruct.Module

	tasks []*task
}

type task struct {
	id              string
	name            string
	tags            []string
	dependsOn       []string
	continueOnError bool
	requiresSudo    bool
	run             starlark.Callable
}

// Action brings the host toward a task's requested state. Apply may probe the
// host but must not change it when dryRun is true. It returns ResultChange only
// when it changed the host or would do so in dry-run mode.
type Action struct {
	// Title is the short progress label. It defaults to Summary.
	Title string
	// Summary describes the action in plan, verbose, and failure output.
	Summary string
	// Describe can refine Summary after probing the host.
	Describe func() string
	Apply    func(context.Context, bool) (Result, error)
	// Interactive marks actions that use the terminal; leading prompts run during preparation.
	Interactive bool
	// RequiresSudo marks an action as needing sudo during apply.
	RequiresSudo bool
	// Concurrent permits parallel execution with adjacent concurrent actions.
	Concurrent bool
}

func (a Action) description() string {
	if a.Describe != nil {
		if summary := a.Describe(); summary != "" {
			return summary
		}
	}
	return a.Summary
}

// Result describes what an action did.
type Result string

const (
	// ResultSkip means the host already matched the requested state.
	ResultSkip Result = "skip"
	// ResultChange means the action changed the host or would change it in dry-run mode.
	ResultChange Result = "change"
	// ResultStop stops the remaining actions in the task.
	ResultStop Result = "stop"
)

// Selection controls which tasks are listed or run.
type Selection struct {
	Only []string
	Skip []string
	Tags []string
}

// RunOptions controls task execution.
type RunOptions struct {
	DryRun      bool
	FailFast    bool
	Interactive bool
	Concurrency int
	Color       bool
	Verbose     bool
	JSON        bool
}

type summary struct {
	Tasks    int `json:"tasks"`
	Actions  int `json:"actions"`
	Changed  int `json:"changed"`
	Skipped  int `json:"skipped"`
	Warnings int `json:"warnings"`
	Failed   int `json:"failed"`
}

// Load executes the entrypoint and registers tasks. Modules are predeclared
// globals, and recipe files can load sibling Starlark files.
func (e *Engine) Load(ctx context.Context) error {
	predeclared := starlark.StringDict{
		"fail":   starlark.NewBuiltin("fail", fail),
		"host":   starlark.NewBuiltin("host", e.host),
		"task":   starlark.NewBuiltin("task", e.starlarkTask),
		"struct": starlark.NewBuiltin("struct", starlarkstruct.Make),
	}
	for _, mod := range e.Modules {
		predeclared[mod.Name] = mod
	}

	intr := &interpreter.Interpreter{
		Predeclared: predeclared,
		Packages: map[string]interpreter.Loader{
			interpreter.MainPkg: interpreter.FileSystemLoader(e.Runtime.Root),
		},
	}
	if err := intr.Init(ctx); err != nil {
		return err
	}
	_, err := intr.ExecModule(ctx, interpreter.MainPkg, e.Entry)
	if errors.Is(err, interpreter.ErrNoModule) || errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("recipe %s not found in %s", e.Entry, e.Runtime.Root)
	}
	return err
}

func fail(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var message string
	if err := starlark.UnpackArgs(b.Name(), args, kwargs, "message", &message); err != nil {
		return nil, err
	}
	return nil, errors.New(cmp.Or(message, "failed"))
}

// List writes selected task metadata.
func (e *Engine) List(w io.Writer, selection Selection) error {
	tasks, err := e.selected(selection)
	if err != nil {
		return err
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tNAME\tTAGS")
	for _, t := range tasks {
		fmt.Fprintf(tw, "%s\t%s\t%s\n", t.id, t.name, strings.Join(t.tags, ","))
	}
	return tw.Flush()
}

// Run prepares and executes selected tasks.
func (e *Engine) Run(ctx context.Context, w io.Writer, selection Selection, opts RunOptions) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if e.Runtime != nil {
		e.Runtime.Interactive = opts.Interactive
		e.Runtime.Color = opts.Color
		if opts.JSON {
			stdout := e.Runtime.Stdout
			e.Runtime.Stdout = io.Discard
			defer func() { e.Runtime.Stdout = stdout }()
		}
	}

	tasks, err := e.selected(selection)
	if err != nil {
		return err
	}
	runs := make([]taskRun, len(tasks))
	for i, t := range tasks {
		runs[i].task = t
	}

	warnings := &warningCollector{}
	var progress *runProgress
	if prepare(ctx, runs, opts, warnings) {
		stopSudo := func() {}
		if !opts.DryRun {
			promptOutput := w
			if opts.JSON {
				promptOutput = io.Discard
			}
			var err error
			stopSudo, err = e.prepareSudo(ctx, promptOutput, runs)
			if err != nil {
				if canceled := ctx.Err(); canceled != nil {
					return canceled
				}
				return err
			}
		}

		if opts.Interactive && !opts.DryRun && !opts.Verbose && !opts.JSON && !hasDeferredPrompt(runs) {
			progress = startProgress(w, len(runs))
		}
		execute(ctx, runs, opts, warnings, progress)
		stopSudo()
	}

	if err := ctx.Err(); err != nil {
		if progress != nil {
			progress.bar.Stop(false)
		}
		return err
	}

	s := summarize(runs)
	if progress != nil {
		progress.bar.Stop(s.Failed > 0)
	}
	collectedWarnings := warnings.all()
	s.Warnings = len(collectedWarnings)
	if opts.JSON {
		if err := printJSON(w, runs, s, collectedWarnings, opts.DryRun); err != nil {
			return err
		}
	} else {
		p := printer{
			w:     w,
			color: e.Runtime == nil || e.Runtime.Color,
		}
		if opts.DryRun {
			p.plan(runs, opts.Verbose)
		} else if opts.Verbose {
			p.verbose(runs)
		}
		p.summary(s, opts.DryRun)
		p.warnings(collectedWarnings)
		if !opts.DryRun {
			p.failures(runs, s.Failed)
		}
	}
	if s.Failed > 0 {
		return errors.New("one or more tasks failed")
	}
	return nil
}

func prepare(ctx context.Context, runs []taskRun, opts RunOptions, warnings *warningCollector) bool {
	byID := make(map[string]*taskRun, len(runs))
	for i := range runs {
		byID[runs[i].task.id] = &runs[i]
	}
	for i := range runs {
		if ctx.Err() != nil {
			return false
		}
		r := &runs[i]
		depFailed, _ := taskDependency(byID, r.task)
		r.prepare(ctx, opts, warnings, depFailed != "")
		if r.status == taskPrepareFailed && opts.FailFast && !r.task.continueOnError {
			return false
		}
	}
	return ctx.Err() == nil
}

func (r *taskRun) prepare(ctx context.Context, opts RunOptions, warnings *warningCollector, depFailed bool) {
	t := r.task
	var actions []Action
	thread := &starlark.Thread{
		Name: "boot:" + t.id,
	}
	CollectActions(thread, &actions)
	stop := context.AfterFunc(ctx, func() { thread.Cancel(ctx.Err().Error()) })
	_, err := starlark.Call(thread, t.run, nil, nil)
	stop()
	if err != nil {
		r.err = err
		r.status = taskPrepareFailed
		return
	}

	r.status = taskPending
	if !opts.Interactive || opts.DryRun || depFailed {
		r.prepared = actions
		return
	}

	// Run leading interactive actions before sudo prompting and parallel execution.
	firstNonInteractive := 0
	for firstNonInteractive < len(actions) && actions[firstNonInteractive].Interactive {
		if ctx.Err() != nil {
			return
		}
		result := r.runAction(ctx, &actions[firstNonInteractive], false, warnings)
		r.actions = append(r.actions, result)
		switch {
		case result.err != nil:
			r.status = taskPrepareFailed
			return
		case result.result == ResultStop:
			r.status = taskSkipped
			return
		}
		firstNonInteractive++
	}
	r.prepared = actions[firstNonInteractive:]
}

// Keep the progress bar from redrawing over a deferred input prompt.
func hasDeferredPrompt(runs []taskRun) bool {
	for _, r := range runs {
		for _, action := range r.prepared {
			if action.Interactive {
				return true
			}
		}
	}
	return false
}

func summarize(runs []taskRun) summary {
	s := summary{
		Tasks: len(runs),
	}
	for i := range runs {
		r := &runs[i]
		if r.err != nil {
			s.Failed++
		}
		s.Actions += len(r.actions)
		for _, action := range r.actions {
			switch {
			case action.err != nil:
				s.Failed++
			case action.result == ResultChange:
				s.Changed++
			case action.result == ResultSkip || action.result == ResultStop:
				s.Skipped++
			}
		}
	}
	return s
}

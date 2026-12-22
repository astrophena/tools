// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package internal

import (
	"context"
	"fmt"
	"slices"
	"sync"
)

type actionResult struct {
	description string
	result      Result
	err         error
}

type taskRun struct {
	task     *task
	prepared []Action
	status   taskStatus
	err      error
	actions  []actionResult
}

type taskStatus int

const (
	taskUnprepared taskStatus = iota
	taskSkipped
	taskPrepareFailed
	taskPending
	taskRunning
	taskSucceeded
	taskFailed
)

func execute(ctx context.Context, runs []taskRun, opts RunOptions, warnings *warningCollector, progress *runProgress) {
	limit := max(opts.Concurrency, 1)
	limits := executionLimits{actions: make(actionLimiter, limit), prompts: make(actionLimiter, 1)}
	results := make(chan *taskRun)
	byID := make(map[string]*taskRun, len(runs))
	for i := range runs {
		r := &runs[i]
		byID[r.task.id] = r
		if r.status != taskPending {
			progress.taskDone()
		}
	}

	active := 0
	stopping := false
	for {
		if !stopping {
			for i := range runs {
				if active == limit || ctx.Err() != nil {
					break
				}
				r := &runs[i]
				if r.status != taskPending {
					continue
				}
				dep, waiting := taskDependency(byID, r.task)
				if waiting {
					continue
				}

				if dep != "" {
					r.err = fmt.Errorf("dependency %s failed", dep)
					r.status = taskFailed
					progress.taskDone()
					if opts.FailFast && !r.task.continueOnError {
						stopping = true
						break
					}
					continue
				}

				r.status = taskRunning
				active++
				go func() {
					r.execute(ctx, opts, warnings, limits, progress)
					results <- r
				}()
			}
		}

		if active == 0 {
			return
		}

		r := <-results
		active--
		if ctx.Err() != nil {
			continue
		}
		r.status = taskSucceeded
		if slices.ContainsFunc(r.actions, func(a actionResult) bool { return a.err != nil }) {
			r.status = taskFailed
			stopping = stopping || opts.FailFast && !r.task.continueOnError
		}
		progress.taskDone()
	}
}

func (r *taskRun) execute(ctx context.Context, opts RunOptions, warnings *warningCollector, limits executionLimits, progress *runProgress) {
	actions := r.prepared
	for start := 0; start < len(actions) && ctx.Err() == nil; {
		end := start + 1
		if opts.Concurrency > 1 && actions[start].Concurrent && !actions[start].Interactive {
			for end < len(actions) && actions[end].Concurrent && !actions[end].Interactive {
				end++
			}
		}

		offset := len(r.actions)
		r.actions = append(r.actions, make([]actionResult, end-start)...)
		batch := r.actions[offset:]
		if len(batch) == 1 {
			batch[0] = r.apply(ctx, &actions[start], opts.DryRun, warnings, limits, progress)
		} else {
			var group sync.WaitGroup
			for i := range batch {
				group.Go(func() {
					batch[i] = r.apply(ctx, &actions[start+i], opts.DryRun, warnings, limits, progress)
				})
			}
			group.Wait()
		}

		for _, action := range batch {
			if action.result == ResultStop && !opts.DryRun ||
				action.err != nil && opts.FailFast && !r.task.continueOnError {
				return
			}
		}
		start = end
	}
}

func (r *taskRun) apply(ctx context.Context, action *Action, dryRun bool, warnings *warningCollector, limits executionLimits, progress *runProgress) actionResult {
	if action.Interactive && !dryRun {
		// Hold the prompt slot across both presenting the question and reading its answer.
		if err := limits.prompts.acquire(ctx); err != nil {
			return actionResult{description: action.description(), err: err}
		}
		defer limits.prompts.release()
	}
	if err := limits.actions.acquire(ctx); err != nil {
		return actionResult{
			description: action.description(),
			err:         err,
		}
	}
	defer limits.actions.release()
	progress.startAction(action)
	defer progress.finishAction(action)
	return r.runAction(ctx, action, dryRun, warnings)
}

func (r *taskRun) runAction(ctx context.Context, action *Action, dryRun bool, warnings *warningCollector) actionResult {
	result, err := action.Apply(warnings.context(ctx, r.task, action), dryRun)
	return actionResult{
		description: action.description(),
		result:      result,
		err:         err,
	}
}

func taskDependency(byID map[string]*taskRun, t *task) (failed string, waiting bool) {
	for _, dep := range t.dependsOn {
		switch byID[dep].status {
		case taskPending, taskRunning:
			waiting = true
		case taskPrepareFailed, taskFailed:
			return dep, false
		}
	}
	return "", waiting
}

type executionLimits struct {
	actions actionLimiter
	prompts actionLimiter
}

type actionLimiter chan struct{}

func (l actionLimiter) acquire(ctx context.Context) error {
	select {
	case l <- struct{}{}:
		if err := ctx.Err(); err != nil {
			l.release()
			return err
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (l actionLimiter) release() { <-l }

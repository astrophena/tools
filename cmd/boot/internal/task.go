// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package internal

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"go.starlark.net/starlark"
)

// selected returns matching tasks in dependency order. It rejects selections
// that omit a selected task's dependencies.
func (e *Engine) selected(selection Selection) ([]*task, error) {
	tasks := slices.Clone(e.tasks)
	taskIDs := make(map[string]bool, len(tasks))
	for _, t := range tasks {
		taskIDs[t.id] = true
	}
	var unknown []string
	for _, id := range append(slices.Clone(selection.Only), selection.Skip...) {
		if !taskIDs[id] {
			unknown = append(unknown, id)
		}
	}
	if len(unknown) > 0 {
		slices.Sort(unknown)
		unknown = slices.Compact(unknown)
		return nil, fmt.Errorf("unknown task id(s): %s", strings.Join(unknown, ", "))
	}
	if len(selection.Only) > 0 {
		tasks = slices.DeleteFunc(tasks, func(t *task) bool {
			return !slices.Contains(selection.Only, t.id)
		})
	}
	if len(selection.Skip) > 0 {
		tasks = slices.DeleteFunc(tasks, func(t *task) bool {
			return slices.Contains(selection.Skip, t.id)
		})
	}
	if len(selection.Tags) > 0 {
		tasks = slices.DeleteFunc(tasks, func(t *task) bool {
			return !t.hasAnyTag(selection.Tags)
		})
	}
	if len(tasks) == 0 {
		return nil, errors.New("no tasks selected")
	}
	if err := validateSelectedDependencies(tasks); err != nil {
		return nil, err
	}
	return sortTasks(tasks)
}

func validateSelectedDependencies(tasks []*task) error {
	selected := make(map[string]bool, len(tasks))
	for _, t := range tasks {
		selected[t.id] = true
	}
	missingByTask := make(map[string][]string)
	for _, t := range tasks {
		for _, dep := range t.dependsOn {
			if !selected[dep] {
				missingByTask[t.id] = append(missingByTask[t.id], dep)
			}
		}
	}
	if len(missingByTask) == 0 {
		return nil
	}
	parts := make([]string, 0, len(missingByTask))
	for taskID, deps := range missingByTask {
		slices.Sort(deps)
		deps = slices.Compact(deps)
		parts = append(parts, fmt.Sprintf("%s depends on unselected task(s): %s", taskID, strings.Join(deps, ", ")))
	}
	slices.Sort(parts)
	return fmt.Errorf("selected task dependencies are incomplete: %s", strings.Join(parts, "; "))
}

// sortTasks orders tasks after their dependencies, retaining recipe order among
// tasks with no dependencies.
func sortTasks(tasks []*task) ([]*task, error) {
	inDegree := make(map[string]int, len(tasks))
	graph := make(map[string][]*task, len(tasks))
	for _, t := range tasks {
		inDegree[t.id] = 0
	}
	for _, t := range tasks {
		for _, dep := range t.dependsOn {
			if _, ok := inDegree[dep]; ok {
				graph[dep] = append(graph[dep], t)
				inDegree[t.id]++
			}
		}
	}

	ready := make([]*task, 0, len(tasks))
	for _, t := range tasks {
		if inDegree[t.id] == 0 {
			ready = append(ready, t)
		}
	}

	for i := 0; i < len(ready); i++ {
		for _, next := range graph[ready[i].id] {
			inDegree[next.id]--
			if inDegree[next.id] == 0 {
				ready = append(ready, next)
			}
		}
	}
	if len(ready) != len(tasks) {
		return nil, errors.New("cycle detected in task dependencies")
	}
	return ready, nil
}

func (t *task) hasAnyTag(tags []string) bool {
	for _, tag := range tags {
		if slices.Contains(t.tags, tag) {
			return true
		}
	}
	return false
}

// starlarkTask registers a task so selection can run before its body.
func (e *Engine) starlarkTask(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var (
		id              string
		name            string
		tags            *starlark.List
		dependsOn       *starlark.List
		continueOnError bool
		requiresSudo    bool
		run             starlark.Callable
		when            = true
	)
	if err := starlark.UnpackArgs(
		b.Name(), args, kwargs,
		"id", &id,
		"name", &name,
		"run", &run,
		"tags?", &tags,
		"depends_on?", &dependsOn,
		"continue_on_error?", &continueOnError,
		"requires_sudo?", &requiresSudo,
		"when?", &when,
	); err != nil {
		return nil, err
	}
	if !when {
		return starlark.None, nil
	}
	if id == "" {
		return nil, fmt.Errorf("%s: id cannot be empty", b.Name())
	}

	tagStrings, err := unpackStrings(b.Name(), "tags", tags)
	if err != nil {
		return nil, err
	}
	depsStrings, err := unpackStrings(b.Name(), "depends_on", dependsOn)
	if err != nil {
		return nil, err
	}

	if slices.ContainsFunc(e.tasks, func(t *task) bool { return t.id == id }) {
		return nil, fmt.Errorf("%s: duplicate task id %q", b.Name(), id)
	}

	e.tasks = append(e.tasks, &task{
		id:              id,
		name:            name,
		tags:            tagStrings,
		dependsOn:       depsStrings,
		continueOnError: continueOnError,
		requiresSudo:    requiresSudo,
		run:             run,
	})
	return starlark.None, nil
}

func unpackStrings(builtin, field string, list *starlark.List) ([]string, error) {
	if list == nil {
		return nil, nil
	}
	out := make([]string, 0, list.Len())
	for i := range list.Len() {
		s, ok := starlark.AsString(list.Index(i))
		if !ok {
			return nil, fmt.Errorf("%s: %s[%d] is not a string", builtin, field, i)
		}
		out = append(out, s)
	}
	return out, nil
}

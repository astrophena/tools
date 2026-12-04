// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package internal

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"sync"

	"go.astrophena.name/base/ctxkey"
)

var warningSinkContextKey = ctxkey.New[func(string)]("boot.warningSink", nil)

// WithWarningSink returns a context that sends warnings to sink.
func WithWarningSink(ctx context.Context, sink func(string)) context.Context {
	return warningSinkContextKey.WithValue(ctx, sink)
}

// Warn reports a non-fatal problem discovered while running an action.
func Warn(ctx context.Context, message string) {
	message = strings.TrimSpace(message)
	if message == "" {
		return
	}
	if sink := warningSinkContextKey.Value(ctx); sink != nil {
		sink(message)
	}
}

type warning struct {
	TaskID   string `json:"task_id"`
	TaskName string `json:"task_name"`
	Action   string `json:"action"`
	Message  string `json:"message"`
}

type warningCollector struct {
	mu       sync.Mutex
	warnings []warning
}

func (c *warningCollector) context(ctx context.Context, t *task, action *Action) context.Context {
	return WithWarningSink(ctx, func(message string) {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.warnings = append(c.warnings, warning{
			TaskID:   t.id,
			TaskName: t.name,
			Action:   action.description(),
			Message:  message,
		})
	})
}

func (c *warningCollector) all() []warning {
	c.mu.Lock()
	defer c.mu.Unlock()
	warnings := slices.Clone(c.warnings)
	slices.SortStableFunc(warnings, func(a, b warning) int {
		return cmp.Or(
			cmp.Compare(a.TaskID, b.TaskID),
			cmp.Compare(a.Action, b.Action),
			cmp.Compare(a.Message, b.Message),
		)
	})
	return warnings
}

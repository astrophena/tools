// © 2025 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package admin

import (
	"context"
	"net/http"
	"os"
	"strconv"
	"sync/atomic"
	"time"
)

const idleCheckInterval = 30 * time.Second

// tracker cancels the admin server after a period without requests.
type tracker struct {
	lastActivity atomic.Int64
	inFlight     atomic.Int64
	isActive     func() bool
	exitIdleTime time.Duration
	cancel       context.CancelFunc
}

func newTracker(cancel context.CancelFunc, isActive func() bool) *tracker {
	if !isSocketActivated() {
		return nil
	}
	exitIdleTime, err := time.ParseDuration(os.Getenv("EXIT_IDLE_TIME"))
	if err != nil || exitIdleTime <= 0 {
		return nil
	}
	t := &tracker{
		isActive:     isActive,
		exitIdleTime: exitIdleTime,
		cancel:       cancel,
	}
	t.lastActivity.Store(time.Now().UnixNano())
	return t
}

func isSocketActivated() bool {
	if os.Getenv("FORCE_SOCKET_ACTIVATED") == "1" {
		return true
	}
	// See https://man.archlinux.org/man/sd_listen_fds.3.en#ENVIRONMENT
	if os.Getenv("LISTEN_PID") != strconv.Itoa(os.Getpid()) {
		return false
	}
	fds, err := strconv.Atoi(os.Getenv("LISTEN_FDS"))
	return err == nil && fds > 0
}

// handler records activity across the lifetime of each request.
func (t *tracker) handler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.inFlight.Add(1)
		t.lastActivity.Store(time.Now().UnixNano())
		defer func() {
			t.lastActivity.Store(time.Now().UnixNano())
			t.inFlight.Add(-1)
		}()
		next.ServeHTTP(w, r)
	})
}

func (t *tracker) run(ctx context.Context) {
	ticker := time.NewTicker(idleCheckInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			active := t.inFlight.Load() > 0 || (t.isActive != nil && t.isActive())
			if !active && time.Since(time.Unix(0, t.lastActivity.Load())) > t.exitIdleTime {
				t.cancel()
				return
			}
		case <-ctx.Done():
			return
		}
	}
}

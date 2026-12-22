// © 2025 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package admin

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"testing"
	"testing/synctest"
	"time"
)

func TestTracker(t *testing.T) {
	t.Setenv("LISTEN_PID", strconv.Itoa(os.Getpid()))
	t.Setenv("LISTEN_FDS", "1")
	t.Setenv("EXIT_IDLE_TIME", "1m")

	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		tr := newTracker(cancel, nil)
		if tr == nil {
			t.Fatal("newTracker() = nil, want non-nil")
		}
		go tr.run(ctx)

		time.Sleep(45 * time.Second)
		synctest.Wait()
		if ctx.Err() != nil {
			t.Fatal("context canceled before idle timeout")
		}

		// Request refreshes activity timestamp.
		h := tr.handler(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))

		time.Sleep(45 * time.Second)
		synctest.Wait()
		if ctx.Err() != nil {
			t.Fatal("context canceled despite recent activity")
		}

		time.Sleep(45 * time.Second)
		synctest.Wait()
		if ctx.Err() == nil {
			t.Fatal("context was not canceled after idle timeout")
		}
	})
}

// © 2024 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package main

import (
	"bufio"
	"cmp"
	"context"
	_ "embed"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"go.astrophena.name/base/cli"
	"go.astrophena.name/base/filelock"
	"go.astrophena.name/base/logger"
	"go.astrophena.name/base/syncx"
	"go.astrophena.name/base/tgbot"
	"go.astrophena.name/base/version"
	"go.astrophena.name/tools/cmd/tgfeed/internal/admin"
	"go.astrophena.name/tools/cmd/tgfeed/internal/diff"
	"go.astrophena.name/tools/cmd/tgfeed/internal/state"
	"go.astrophena.name/tools/cmd/tgfeed/internal/stats"

	"github.com/mmcdole/gofeed"
)

//go:embed defaults/error.tmpl
var defaultErrorTemplate string

var (
	errAlreadyRunning = errors.New("already running")
	errNoFeed         = errors.New("no such feed")
	errNoEditor       = errors.New("environment variable EDITOR is not defined")
)

const (
	deliveryDrainTimeout  = 30 * time.Second
	finalStateSaveTimeout = 30 * time.Second
)

type messageSender interface {
	Send(ctx context.Context, msg tgbot.Message) ([]int, error)
}

func main() { cli.Main(new(fetcher)) }

type fetcher struct {
	running atomic.Bool
	init    sync.Once

	// configuration
	adminAddr     string
	chatID        string
	dry           bool
	errorThreadID int64
	ghToken       string
	remoteURL     string
	stateDir      string
	tgToken       string

	// initialized by doInit
	fp             *gofeed.Parser
	httpc          *http.Client // trusted service APIs
	feedHTTPClient *http.Client // configured feed URLs
	logf           func(string, ...any)
	slog           *slog.Logger
	slogLevel      *slog.LevelVar

	// loaded from state
	config        string
	feeds         []*feed
	errorTemplate string
	stateMu       sync.RWMutex
	state         map[string]*state.Feed

	stats  syncx.Protected[*stats.Run]
	sender messageSender
	store  *state.Store

	runLock *os.File
}

func (f *fetcher) Flags(fs *flag.FlagSet) {
	fs.BoolVar(&f.dry, "dry", false, "Enable dry-run mode: log actions, but don't send updates or save state.")
	fs.StringVar(&f.remoteURL, "remote", "", "Remote admin API URL (e.g., 'http://localhost:8080' or '/run/tgfeed/admin-socket').")
}

func (f *fetcher) Run(ctx context.Context) error {
	env := cli.GetEnv(ctx)

	f.adminAddr = cmp.Or(f.adminAddr, env.Getenv("ADMIN_ADDR"), "localhost:3000")
	f.chatID = cmp.Or(f.chatID, env.Getenv("CHAT_ID"))
	if f.errorThreadID == 0 {
		if id, err := strconv.ParseInt(env.Getenv("ERROR_THREAD_ID"), 10, 64); err == nil {
			f.errorThreadID = id
		}
	}
	f.ghToken = cmp.Or(f.ghToken, env.Getenv("GITHUB_TOKEN"))
	f.stateDir = cmp.Or(f.stateDir, env.Getenv("STATE_DIRECTORY"))
	if f.stateDir == "" {
		stateDir, err := defaultStateDir(env)
		if err != nil {
			return err
		}
		f.stateDir = stateDir
	}
	f.tgToken = cmp.Or(f.tgToken, env.Getenv("TELEGRAM_TOKEN"))

	if len(env.Args) == 0 {
		return fmt.Errorf("%w: command is required, see -help for usage", cli.ErrInvalidArgs)
	}
	if f.remoteURL != "" && (env.Args[0] == "admin" || env.Args[0] == "run") {
		return fmt.Errorf("%w: -remote cannot be used with %q", cli.ErrInvalidArgs, env.Args[0])
	}
	if f.needsLocalStateDir(env.Args[0]) {
		if err := os.MkdirAll(f.stateDir, 0o700); err != nil {
			return err
		}
	}

	f.init.Do(func() { f.doInit(ctx) })

	if f.dry {
		f.slogLevel.Set(slog.LevelDebug)
	}

	switch env.Args[0] {
	case "admin":
		reader := stats.OpenReader(f.stateDir)
		defer reader.Close()
		return admin.Run(ctx, admin.Config{
			Addr:       f.adminAddr,
			Store:      f.store,
			StatsStore: reader,
			ValidateConfig: func(ctx context.Context, content string) error {
				_, err := f.parseConfig(ctx, content)
				return err
			},
			IsRunLocked: f.isRunLocked,
			LockRun:     f.tryLockRun,
		})
	case "feeds":
		return f.listFeeds(ctx, env.Stdout)
	case "edit":
		return f.edit(ctx)
	case "run":
		const maxRunTime = 10 * time.Minute
		rctx, cancel := context.WithTimeout(ctx, maxRunTime)
		defer cancel()
		if err := f.run(rctx); err != nil {
			if f.dry {
				return err
			}
			return errors.Join(err, f.errNotify(ctx, err))
		}
		return nil
	case "reenable":
		if len(env.Args) != 2 {
			return fmt.Errorf("%w: reenable command expects a feed URL", cli.ErrInvalidArgs)
		}
		return f.reenable(ctx, env.Args[1])
	default:
		return fmt.Errorf("%w: no such command %q", cli.ErrInvalidArgs, env.Args[0])
	}
}

func defaultStateDir(env *cli.Env) (string, error) {
	xdgStateHome := env.Getenv("XDG_STATE_HOME")
	if xdgStateHome == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		xdgStateHome = filepath.Join(home, ".local", "state")
	}
	return filepath.Join(xdgStateHome, "tgfeed"), nil
}

func (f *fetcher) needsLocalStateDir(command string) bool {
	return f.remoteURL == "" || command == "admin" || command == "run"
}

func (f *fetcher) run(ctx context.Context) error {
	if !f.running.CompareAndSwap(false, true) {
		return errAlreadyRunning
	}
	defer f.running.Store(false)

	if err := f.acquireRunLock(); err != nil {
		return err
	}
	defer f.releaseRunLock()

	f.stats = syncx.Protect(&stats.Run{
		StartTime: time.Now(),
	})
	statsStore := stats.OpenWriter(f.stateDir)
	defer statsStore.Close()
	if err := statsStore.Bootstrap(ctx); err != nil {
		return fmt.Errorf("bootstrapping stats database failed: %w", err)
	}

	if err := f.loadState(ctx); err != nil {
		return fmt.Errorf("loading state failed: %w", err)
	}

	if !f.dry {
		for _, fd := range f.feeds {
			if fdState, ok := f.existingFeedState(fd.url); ok && fdState.DisabledNotifyPending {
				err := disabledFeedError(fd.url, fdState.ErrorCount, nil)
				if nErr := f.errNotify(ctx, err); nErr != nil {
					f.slog.Warn("failed to send pending error notification", "feed", fd.url, "error", nErr)
				} else {
					fdState.DisabledNotifyPending = false
				}
			}
		}
	}

	var (
		updatesMu     sync.Mutex
		queuedUpdates []*update
	)
	enqueue := func(u *update) {
		updatesMu.Lock()
		queuedUpdates = append(queuedUpdates, u)
		updatesMu.Unlock()
	}

	fetchWg := syncx.NewLimitedWaitGroup(fetchConcurrencyLimit)
	for _, fd := range shuffleFeeds(f.feeds) {
		if ctx.Err() != nil {
			break
		}
		fetchWg.Go(func() {
			f.runFeedFetch(ctx, fd, enqueue)
		})
	}
	fetchWg.Wait()

	runErr := f.deliverUpdates(ctx, queuedUpdates)
	if err := ctx.Err(); err != nil {
		runErr = errors.Join(runErr, err)
	}

	f.cleanState()

	stateSnapshot := f.feedStateSnapshot()
	stateBytes, marshalErr := state.MarshalStateMap(stateSnapshot)

	var m runtime.MemStats
	runtime.ReadMemStats(&m)

	f.stats.WriteAccess(func(s *stats.Run) {
		s.Duration = time.Since(s.StartTime)
		s.TotalFeeds = len(f.feeds)
		if s.SuccessFeeds > 0 {
			s.AvgFetchTime = s.TotalFetchTime / time.Duration(s.SuccessFeeds)
		}
		s.FetchLatencyMS = stats.PercentilesMS(s.FetchLatencySamples)
		s.SendLatencyMS = stats.PercentilesMS(s.SendLatencySamples)
		s.FinalizeRequestTimingStats()

		for _, st := range stateSnapshot {
			s.SeenItemsEntriesTotal += len(st.SeenItems)
		}
		if marshalErr == nil {
			s.StateBytesWritten = len(stateBytes)
		}

		s.TopSlowestFeeds = stats.TopFeedStats(s.FeedStatsByURL, func(a, b *stats.FeedStats) int {
			return cmp.Or(cmp.Compare(b.FetchDuration, a.FetchDuration), strings.Compare(a.URL, b.URL))
		})
		s.TopErrorFeeds = stats.TopFeedStats(s.FeedStatsByURL, func(a, b *stats.FeedStats) int {
			return cmp.Or(cmp.Compare(b.Failures, a.Failures), strings.Compare(a.URL, b.URL))
		})
		s.TopNewItemFeeds = stats.TopFeedStats(s.FeedStatsByURL, func(a, b *stats.FeedStats) int {
			return cmp.Or(cmp.Compare(b.ItemsEnqueued, a.ItemsEnqueued), strings.Compare(a.URL, b.URL))
		})
		s.MemoryUsage = m.Alloc
	})

	f.slog.Debug("fetch finished", "all_count", len(f.feeds))

	if f.dry {
		return runErr
	}

	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), finalStateSaveTimeout)
	defer cancel()
	saveErr := marshalErr
	if saveErr == nil {
		saveErr = f.store.SaveStateJSON(saveCtx, stateBytes)
	}
	if saveErr != nil {
		runErr = errors.Join(runErr, fmt.Errorf("saving state failed: %w", saveErr))
	}

	f.stats.ReadAccess(func(s *stats.Run) {
		if err := statsStore.SaveRun(saveCtx, s); err != nil {
			f.slog.Warn("failed to save stats", "error", err)
		}
	})

	return runErr
}

func (f *fetcher) deliverUpdates(ctx context.Context, updates []*update) error {
	deliveryCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	defer cancel()

	var drainTimer atomic.Pointer[time.Timer]
	stop := context.AfterFunc(ctx, func() {
		drainTimer.Store(time.AfterFunc(deliveryDrainTimeout, cancel))
	})
	defer func() {
		stop()
		if t := drainTimer.Load(); t != nil {
			t.Stop()
		}
	}()

	errs := make([]error, len(updates))
	wg := syncx.NewLimitedWaitGroup(sendConcurrencyLimit)
	for i, item := range updates {
		wg.Go(func() {
			errs[i] = f.sendUpdate(deliveryCtx, item)
		})
	}
	wg.Wait()
	return errors.Join(errs...)
}

func (f *fetcher) runFeedFetch(ctx context.Context, fd *feed, enqueue func(*update)) {
	var retries int
	for {
		shouldRetry, rateLimited, retryIn, cause := f.fetch(ctx, fd, enqueue)
		if !shouldRetry {
			break
		}
		if !f.retryFeedFetch(ctx, fd, retries, retryIn, rateLimited, cause) {
			break
		}
		retries++
	}

	if retries > 0 {
		f.stats.WriteAccess(func(s *stats.Run) {
			s.FeedsRetriedCount++
		})
	}
}

func (f *fetcher) retryFeedFetch(ctx context.Context, fd *feed, retries int, retryIn time.Duration, rateLimited bool, cause error) bool {
	if ctx.Err() != nil {
		return false
	}
	if retries >= retryLimit {
		err := fmt.Errorf("retry limit exceeded after %d retries", retries)
		if cause != nil {
			err = fmt.Errorf("retry limit exceeded after %d retries: %w", retries, cause)
		}
		f.handleFetchFailure(ctx, fd.url, err)
		return false
	}
	if retryIn > maxRetryTime {
		f.slog.Warn("feed retry time is too long, not retrying at all",
			"feed", fd.url,
			"retry_in", retryIn.String(),
			"max_retry_time", maxRetryTime.String(),
		)
		f.handleFetchFailure(ctx, fd.url, fmt.Errorf("retry wait %s exceeds max retry time %s", retryIn, maxRetryTime))
		return false
	}

	f.stats.WriteAccess(func(s *stats.Run) {
		s.FetchRetriesTotal++
		s.BackoffSleepTotal += retryIn
		s.FeedStats(fd.url).Retries++
		if rateLimited {
			s.SpecialRateLimitRetries++
		}
	})
	f.slog.Warn("retrying feed",
		"feed", fd.url,
		"retry_in", retryIn.String(),
		"retries", retries+1,
		"retry_limit", retryLimit,
	)
	return sleepContext(ctx, retryIn)
}

func sleepContext(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func (f *fetcher) cleanState() {
	keep := make(map[string]struct{}, len(f.feeds))
	for _, fd := range f.feeds {
		keep[fd.url] = struct{}{}
	}
	f.pruneFeedState(keep)
}

func (f *fetcher) listFeeds(ctx context.Context, w io.Writer) error {
	if err := f.loadState(ctx); err != nil {
		return err
	}

	var sb strings.Builder
	for _, fd := range f.feeds {
		st, hasState := f.feedStateCopy(fd.url)
		sb.WriteString(fd.url)
		if !hasState {
			sb.WriteString(" \n")
			continue
		}

		sb.WriteString(" (")
		if fd.title != "" {
			fmt.Fprintf(&sb, "%q, ", fd.title)
		}
		fmt.Fprintf(&sb, "last updated %s", st.LastUpdated.Format(time.DateTime))
		if st.ErrorCount > 0 {
			fmt.Fprintf(&sb, ", failed %s, last error was %q", pluralize(int64(st.ErrorCount)), st.LastError)
		}
		if st.FetchCount > 0 {
			fmt.Fprintf(&sb, ", fetched %s", pluralize(st.FetchCount))
			if st.FetchFailCount > 0 {
				failRate := (float32(st.FetchFailCount) / float32(st.FetchCount)) * 100
				fmt.Fprintf(&sb, ", failure rate %.2f%%", failRate)
			}
		}
		if st.Disabled {
			sb.WriteString(", disabled")
		}
		sb.WriteString(")\n")
	}

	_, err := io.WriteString(w, sb.String())
	return err
}

func pluralize(n int64) string {
	if n > 1 {
		return fmt.Sprintf("%d times", n)
	}
	return "once"
}

func (f *fetcher) edit(ctx context.Context) error {
	env := cli.GetEnv(ctx)

	editor := env.Getenv("EDITOR")
	editorParts := strings.Fields(editor)
	if len(editorParts) == 0 {
		return errNoEditor
	}
	// A literal executable path may itself contain spaces.
	editorPath, err := exec.LookPath(editor)
	var editorArgs []string
	if err != nil {
		editorPath, err = exec.LookPath(editorParts[0])
		if err != nil {
			return fmt.Errorf("invalid EDITOR %q: %w", editor, err)
		}
		editorArgs = editorParts[1:]
	}

	if err := f.loadState(ctx); err != nil {
		return err
	}

	tmpfile, err := os.CreateTemp("", "tgfeed-config*.star")
	if err != nil {
		return err
	}
	defer os.Remove(tmpfile.Name())

	if _, err := tmpfile.WriteString(f.config); err != nil {
		return err
	}
	if err := tmpfile.Close(); err != nil {
		return err
	}

	stdin := bufio.NewReader(env.Stdin)
	for {
		cmd := exec.Command(editorPath, append(slices.Clone(editorArgs), tmpfile.Name())...)
		cmd.Stdin = env.Stdin
		cmd.Stdout = env.Stdout
		cmd.Stderr = env.Stderr
		if err := cmd.Run(); err != nil {
			return err
		}

		edited, err := os.ReadFile(tmpfile.Name())
		if err != nil {
			return err
		}
		if string(edited) == f.config {
			f.logf("No changes made to config.star, exiting.")
			return nil
		}

		f.logf("You've made these changes:")
		f.logf("%s", diff.Diff("old", []byte(f.config), "new", edited))
		if !f.ask("Do you want to save?", stdin, env.Stdout) {
			return nil
		}

		_, err = f.parseConfig(ctx, string(edited))
		if err != nil {
			f.logf("Invalid config.star: %v", err)
			if f.ask("Do you want to try editing again?", stdin, env.Stdout) {
				continue
			}
			return err
		}

		f.config = string(edited)
		break
	}

	if f.remoteURL == "" {
		release, err := f.tryLockRun()
		if err != nil {
			if errors.Is(err, filelock.ErrLocked) {
				return fmt.Errorf("%w: lock file exists at %s", errAlreadyRunning, f.runLockPath())
			}
			return err
		}
		defer release()
	}
	return f.store.SaveConfig(ctx, f.config)
}

func (f *fetcher) reenable(ctx context.Context, url string) error {
	if f.remoteURL != "" {
		err := f.store.ReenableFeed(ctx, url)
		if errors.Is(err, state.ErrFeedNotFound) {
			return fmt.Errorf("%q: %w", url, errNoFeed)
		}
		return err
	}

	release, err := f.tryLockRun()
	if err != nil {
		if errors.Is(err, filelock.ErrLocked) {
			return fmt.Errorf("%w: lock file exists at %s", errAlreadyRunning, f.runLockPath())
		}
		return err
	}
	defer release()

	if err := f.loadState(ctx); err != nil {
		return err
	}

	fdState, ok := f.existingFeedState(url)
	if !ok {
		return fmt.Errorf("%q: %w", url, errNoFeed)
	}

	fdState.Reenable()
	return f.saveFeedState(ctx)
}

func (f *fetcher) ask(prompt string, r *bufio.Reader, stdout io.Writer) bool {
	for {
		fmt.Fprintf(stdout, "%s (y/n): ", prompt)
		input, err := r.ReadString('\n')
		if err != nil && (!errors.Is(err, io.EOF) || input == "") {
			return false
		}

		switch strings.TrimSpace(strings.ToLower(input)) {
		case "y", "yes":
			return true
		case "n", "no":
			return false
		}
		f.logf("Invalid input (y/n).")
	}
}

func shuffleFeeds(feeds []*feed) []*feed {
	out := slices.Clone(feeds)
	rand.Shuffle(len(out), func(i, j int) {
		out[i], out[j] = out[j], out[i]
	})
	return out
}

func disabledFeedError(url string, attempts int, cause error) error {
	if cause != nil {
		return fmt.Errorf("fetching feed %q failed after %d previous attempts: %v; feed was disabled, to reenable it run 'tgfeed reenable %q'", url, attempts, cause, url)
	}
	return fmt.Errorf("fetching feed %q failed after %d previous attempts: feed was disabled, to reenable it run 'tgfeed reenable %q'", url, attempts, url)
}

func newFeedHTTPClient() *http.Client {
	dialer := &net.Dialer{
		Timeout:   30 * time.Second,
		KeepAlive: 30 * time.Second,
		Control:   rejectPrivateIP,
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	// Validate the address of the feed itself, not the address of a proxy.
	transport.Proxy = nil
	transport.DialContext = dialer.DialContext
	return &http.Client{
		Timeout:   60 * time.Second,
		Transport: transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return errors.New("stopped after 10 redirects")
			}
			if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
				return fmt.Errorf("redirect to unsupported scheme %q", req.URL.Scheme)
			}
			return nil
		},
	}
}

func rejectPrivateIP(_, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return err
	}
	addr = addr.Unmap()
	if addr.IsLoopback() || addr.IsPrivate() || addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() || addr.IsMulticast() || addr.IsUnspecified() {
		return fmt.Errorf("refusing connection to non-public address %s", addr)
	}
	return nil
}

func (f *fetcher) doInit(ctx context.Context) {
	env := cli.GetEnv(ctx)
	if f.logf == nil {
		f.logf = log.New(env.Stderr, "", 0).Printf
	}

	if f.httpc == nil {
		f.httpc = &http.Client{Timeout: 60 * time.Second}
	}
	if f.feedHTTPClient == nil {
		f.feedHTTPClient = newFeedHTTPClient()
	}
	f.fp = gofeed.NewParser()

	l := logger.Get(ctx)
	f.slogLevel = l.Level
	f.slog = l.Logger

	if f.sender == nil {
		f.sender = tgbot.New(tgbot.Config{
			Token:      f.tgToken,
			HTTPClient: f.httpc,
			Attempts:   5,
			UserAgent:  version.UserAgent(),
			Logger:     f.slog,
		})
	}

	if f.store == nil {
		storeHTTPClient := f.httpc
		if f.remoteURL != "" {
			storeHTTPClient = &http.Client{Timeout: 30 * time.Second}
		}
		f.store = state.NewStore(state.Options{
			StateDir:             f.stateDir,
			RemoteURL:            f.remoteURL,
			HTTPClient:           storeHTTPClient,
			DefaultErrorTemplate: defaultErrorTemplate,
		})
	}
}

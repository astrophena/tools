// © 2024 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"go.astrophena.name/base/cli"
	"go.astrophena.name/base/logger"
	"go.astrophena.name/base/request"
	"go.astrophena.name/base/syncx"
	"go.astrophena.name/base/version"
	"go.astrophena.name/base/web/service"
	"go.astrophena.name/tools/cmd/starlet/internal/bot"
	"go.astrophena.name/tools/internal/api/gist"
	"go.astrophena.name/tools/internal/api/llm"
	"go.astrophena.name/tools/internal/cache"
	"go.astrophena.name/tools/internal/starlark/kvcache"
)

const tgAPI = "https://api.telegram.org"

var errNoHost = errors.New("HOST environment variable is not set")

func main() { service.Run(new(server)) }

type server struct {
	init     syncx.Lazy[error]
	inFlight atomic.Int64

	bot      *bot.Bot
	gistc    *gist.Client
	mux      *http.ServeMux
	adminMux *http.ServeMux
	scrubber *strings.Replacer
	store    cache.Store

	// Configuration, read-only after initialization.
	databasePath string
	llmAPIKey    string
	llmAPIURL    string
	llmUsagePath string
	ghToken      string
	gistID       string
	host         string
	httpc        *http.Client
	tgOwner      int64
	tgSecret     string
	tgToken      string
}

func (s *server) PublicEndpoint(ctx context.Context) (*service.EndpointConfig, error) {
	return s.endpointConfig(ctx, false)
}

func (s *server) AdminEndpoint(ctx context.Context) (*service.EndpointConfig, error) {
	return s.endpointConfig(ctx, true)
}

func (s *server) IsActive() bool { return s.inFlight.Load() > 0 }

func (s *server) endpointConfig(ctx context.Context, admin bool) (*service.EndpointConfig, error) {
	if err := s.init.Get(func() error {
		return s.doInit(ctx)
	}); err != nil {
		return nil, err
	}
	mux := s.mux
	if admin {
		mux = s.adminMux
	}
	return &service.EndpointConfig{
		Mux:        mux,
		StaticFS:   staticFS,
		Debuggable: admin,
	}, nil
}

func (s *server) Shutdown(context.Context) error {
	if s.store == nil {
		return nil
	}
	return s.store.Close()
}

func (s *server) doInit(ctx context.Context) (retErr error) {
	env := cli.GetEnv(ctx)

	s.databasePath = cmp.Or(s.databasePath, env.Getenv("DATABASE_PATH"))
	s.llmAPIKey = cmp.Or(s.llmAPIKey, env.Getenv("LLM_API_KEY"))
	s.llmAPIURL = cmp.Or(s.llmAPIURL, env.Getenv("LLM_API_URL"))
	s.llmUsagePath = cmp.Or(s.llmUsagePath, env.Getenv("LLM_USAGE_PATH"), "llm-usage.json")
	s.ghToken = cmp.Or(s.ghToken, env.Getenv("GH_TOKEN"))
	s.gistID = cmp.Or(s.gistID, env.Getenv("GIST_ID"))
	s.host = cmp.Or(s.host, env.Getenv("HOST"))
	s.tgSecret = cmp.Or(s.tgSecret, env.Getenv("TG_SECRET"))
	s.tgToken = cmp.Or(s.tgToken, env.Getenv("TG_TOKEN"))

	if s.tgOwner == 0 {
		if raw := env.Getenv("TG_OWNER"); raw != "" {
			owner, err := strconv.ParseInt(raw, 10, 64)
			if err != nil {
				return fmt.Errorf("invalid TG_OWNER %q: %w", raw, err)
			}
			s.tgOwner = owner
		}
	}
	if s.tgToken == "" {
		return errors.New("TG_TOKEN environment variable is not set")
	}
	if s.tgSecret == "" {
		return errors.New("TG_SECRET environment variable is not set")
	}
	if s.gistID == "" {
		return errors.New("GIST_ID environment variable is not set")
	}
	if s.host == "" {
		return errNoHost
	}

	if s.httpc == nil {
		// Allow time for LLM API responses.
		s.httpc = &http.Client{Timeout: 60 * time.Second}
	}

	secrets := [...]string{s.ghToken, s.gistID, s.tgSecret, s.tgToken, s.llmAPIKey}
	scrubPairs := make([]string, 0, 2*len(secrets))
	for _, val := range secrets {
		if val != "" {
			scrubPairs = append(scrubPairs, val, "[EXPUNGED]")
		}
	}
	if len(scrubPairs) > 0 {
		s.scrubber = strings.NewReplacer(scrubPairs...)
	}

	s.gistc = &gist.Client{
		Token:      s.ghToken,
		HTTPClient: s.httpc,
		Scrubber:   s.scrubber,
	}

	const kvCacheTTL = 24 * time.Hour
	if s.databasePath != "" {
		store, err := cache.NewJSONFile(ctx, s.databasePath, kvCacheTTL)
		if err != nil {
			return err
		}
		s.store = store
	} else {
		s.store = cache.NewMem(ctx, kvCacheTTL)
	}
	defer func() {
		if retErr != nil && s.store != nil {
			_ = s.store.Close()
			s.store = nil
		}
	}()

	opts := bot.Opts{
		Token:        s.tgToken,
		Secret:       s.tgSecret,
		Owner:        s.tgOwner,
		HTTPClient:   s.httpc,
		KVCache:      kvcache.Module(s.store),
		Scrubber:     s.scrubber,
		Logger:       logger.Get(ctx).Logger.WithGroup("bot"),
		LLMUsagePath: s.llmUsagePath,
	}

	if s.llmAPIKey != "" && s.llmAPIURL != "" {
		opts.LLMClient = &llm.Client{
			APIKey:     s.llmAPIKey,
			APIURL:     s.llmAPIURL,
			HTTPClient: s.httpc,
			Scrubber:   s.scrubber,
		}
	}

	me, err := s.getMe(ctx)
	if err != nil {
		return err
	}
	opts.BotID = me.Result.ID
	opts.BotUsername = me.Result.Username

	s.bot = bot.New(opts)

	if err := s.loadFromGist(ctx); err != nil {
		return err
	}
	if err := s.setWebhook(ctx); err != nil {
		return err
	}

	s.initRoutes()
	return nil
}

func (s *server) telegramParams(httpMethod, apiMethod string, body any) request.Params {
	return request.Params{
		Method:     httpMethod,
		URL:        tgAPI + "/bot" + s.tgToken + "/" + apiMethod,
		Body:       body,
		Headers:    map[string]string{"User-Agent": version.UserAgent()},
		HTTPClient: s.httpc,
		Scrubber:   s.scrubber,
	}
}

func (s *server) getMe(ctx context.Context) (getMeResponse, error) {
	return request.Make[getMeResponse](ctx, s.telegramParams(http.MethodGet, "getMe", nil))
}

func (s *server) setWebhook(ctx context.Context) error {
	if s.host == "" {
		return errNoHost
	}
	u := &url.URL{
		Scheme: "https",
		Host:   s.host,
		Path:   "/telegram",
	}
	_, err := request.Make[request.IgnoreResponse](ctx, s.telegramParams(http.MethodPost, "setWebhook", map[string]string{
		"url":          u.String(),
		"secret_token": s.tgSecret,
	}))
	return err
}

type getMeResponse struct {
	Result struct {
		ID       int64  `json:"id"`
		Username string `json:"username"`
	} `json:"result"`
}

func (s *server) loadFromGist(ctx context.Context) error {
	g, err := s.gistc.Get(ctx, s.gistID)
	if err != nil {
		return err
	}
	files := make(map[string]string, len(g.Files))
	for name, file := range g.Files {
		if file.Truncated {
			return fmt.Errorf("gist file %q is truncated", name)
		}
		files[name] = file.Content
	}
	return s.bot.Load(ctx, files)
}

// © 2025 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

// Package bot runs Starlet bots written in Starlark.
package bot

import (
	"cmp"
	"context"
	"crypto/subtle"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"go.astrophena.name/base/request"
	"go.astrophena.name/base/tgmarkup"
	"go.astrophena.name/base/version"
	"go.astrophena.name/base/web"
	"go.astrophena.name/tools/internal/api/llm"
	"go.astrophena.name/tools/internal/starlark/go2star"
	"go.astrophena.name/tools/internal/starlark/interpreter"
	starllm "go.astrophena.name/tools/internal/starlark/llm"

	"go.starlark.net/starlark"
	"go.starlark.net/starlarkstruct"
)

const (
	mainFile             = "bot.star"
	errorTemplateFile    = "error.tmpl"
	maxWebhookBytes      = 1 << 20
	maxExecutionSteps    = 10_000_000
	starlarkCallTimeout  = 55 * time.Second
	errorReportTimeout   = 10 * time.Second
	maxTelegramTextRunes = 4096
)

var (
	errNoHandleFunc = errors.New("handle function not found in bot code")
	errNoMainFile   = errors.New(mainFile + " should contain bot code")
)

var (
	//go:embed error.tmpl
	defaultErrorTemplate string
	//go:embed lib/*.star
	libRawFS embed.FS
	libFS    fs.FS
)

func init() {
	var err error
	libFS, err = fs.Sub(libRawFS, "lib")
	if err != nil {
		panic(err)
	}
}

// Bot serves Telegram updates using the currently loaded Starlark code.
type Bot struct {
	opts     Opts
	llm      func() *starlarkstruct.Module
	loadMu   sync.Mutex
	instance atomic.Pointer[instance]
}

// instance holds the state that can be hot-reloaded.
type instance struct {
	errorTemplate string
	intr          *interpreter.Interpreter
	handle        starlark.Callable
}

// Opts configures a Bot.
type Opts struct {
	// Token is the Telegram Bot API token.
	Token string
	// Secret is the Telegram Bot API secret token.
	Secret string
	// Owner is the Telegram ID of the bot owner.
	Owner int64
	// BotID is the Telegram ID of the bot.
	BotID int64
	// BotUsername is the username of the bot.
	BotUsername string
	// HTTPClient is the HTTP client to use for making requests.
	HTTPClient *http.Client
	// LLMClient is the client for interacting with an OpenAI-compatible LLM API.
	LLMClient *llm.Client
	// LLMUsagePath stores the llm module's token counts.
	LLMUsagePath string
	// KVCache is the key-value cache for Starlark.
	KVCache *starlarkstruct.Module
	// Scrubber is used to scrub sensitive information from logs.
	Scrubber *strings.Replacer
	// Logger defaults to slog.Default.
	Logger *slog.Logger
}

// New creates a bot. Call Load before serving updates.
func New(opts Opts) *Bot {
	opts.Logger = cmp.Or(opts.Logger, slog.Default())
	return &Bot{
		opts: opts,
		llm: sync.OnceValue(func() *starlarkstruct.Module {
			return starllm.Module(opts.LLMClient, opts.LLMUsagePath)
		}),
	}
}

// Documentation returns Markdown help for the Starlark environment.
func (b *Bot) Documentation() string { return b.environment(nil, nil).markdown() }

// Visited returns a list of modules visited by the interpreter.
func (b *Bot) Visited() []interpreter.ModuleKey {
	if inst := b.instance.Load(); inst != nil {
		return inst.intr.Visited()
	}
	return nil
}

// Load loads the bot's Starlark code and assets from the provided files map.
func (b *Bot) Load(ctx context.Context, files map[string]string) error {
	if _, ok := files[mainFile]; !ok {
		return errNoMainFile
	}

	b.loadMu.Lock()
	defer b.loadMu.Unlock()

	files = maps.Clone(files)
	starlarkLogger := b.opts.Logger.WithGroup("starlark")

	intr := &interpreter.Interpreter{
		Predeclared: b.environment(files, b.llm()).stringDict(),
		Logger: func(file string, line int, message string) {
			if b.opts.Scrubber != nil {
				message = b.opts.Scrubber.Replace(message)
			}
			starlarkLogger.Info(message, "file", file, "line", line)
		},
		MaxExecutionSteps: maxExecutionSteps,
		Packages: map[string]interpreter.Loader{
			interpreter.MainPkg: interpreter.MemoryLoader(files),
			"starlet":           interpreter.FSLoader(libFS),
		},
	}

	loadCtx, cancel := context.WithTimeout(ctx, starlarkCallTimeout)
	defer cancel()

	if err := intr.Init(loadCtx); err != nil {
		return err
	}

	mod, err := intr.LoadModule(loadCtx, interpreter.MainPkg, mainFile)
	if err != nil {
		return err
	}

	var handle starlark.Callable
	if h, ok := mod["handle"]; ok {
		callable, ok := h.(starlark.Callable)
		if !ok {
			return fmt.Errorf("handle must be callable, got %s", h.Type())
		}
		handle = callable
	}

	if hookVal, ok := mod["on_load"]; ok {
		hook, ok := hookVal.(starlark.Callable)
		if !ok {
			return fmt.Errorf("on_load must be callable, got %s", hookVal.Type())
		}
		if _, err := intr.Call(loadCtx, hook, nil, nil); err != nil {
			return err
		}
	}

	b.instance.Store(&instance{
		intr:          intr,
		handle:        handle,
		errorTemplate: cmp.Or(files[errorTemplateFile], defaultErrorTemplate),
	})

	return nil
}

// HandleTelegramWebhook handles a Telegram webhook request.
func (b *Bot) HandleTelegramWebhook(w http.ResponseWriter, r *http.Request) {
	if b.opts.Secret == "" || subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Telegram-Bot-Api-Secret-Token")), []byte(b.opts.Secret)) != 1 {
		web.RespondJSONError(w, r, web.ErrNotFound)
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxWebhookBytes)

	var rawUpdate map[string]any
	if err := json.NewDecoder(r.Body).Decode(&rawUpdate); err != nil {
		if _, tooLarge := errors.AsType[*http.MaxBytesError](err); tooLarge {
			web.RespondJSONError(w, r, web.StatusErr(http.StatusRequestEntityTooLarge))
			return
		}
		web.RespondJSONError(w, r, fmt.Errorf("%w: invalid update JSON", web.ErrBadRequest))
		return
	}
	update, err := go2star.To(rawUpdate)
	if err != nil {
		web.RespondJSONError(w, r, fmt.Errorf("%w: unsupported update value", web.ErrBadRequest))
		return
	}

	inst := b.instance.Load()
	if inst == nil {
		web.RespondJSONError(w, r, web.ErrInternalServerError)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), starlarkCallTimeout)
	defer cancel()

	chatID := b.errorChatID(rawUpdate)
	if inst.handle == nil {
		b.reportError(ctx, inst.errorTemplate, chatID, w, errNoHandleFunc)
		return
	}
	if _, err := inst.intr.Call(ctx, inst.handle, starlark.Tuple{update}, nil); err != nil {
		b.reportError(ctx, inst.errorTemplate, chatID, w, err)
		return
	}

	web.RespondJSON(w, statusResponse{Status: "ok"})
}

type statusResponse struct {
	Status string `json:"status"`
}

func (b *Bot) errorChatID(update map[string]any) int64 {
	if b.opts.Owner != 0 {
		return b.opts.Owner
	}
	msg, ok := update["message"].(map[string]any)
	if !ok {
		return 0
	}
	chat, ok := msg["chat"].(map[string]any)
	if !ok {
		return 0
	}
	if fid, ok := chat["id"].(float64); ok {
		return int64(fid)
	}
	return 0
}

type linkPreviewOptions struct {
	IsDisabled bool `json:"is_disabled"`
}

type message struct {
	tgmarkup.Message
	ChatID             int64              `json:"chat_id"`
	LinkPreviewOptions linkPreviewOptions `json:"link_preview_options"`
}

func (b *Bot) reportError(ctx context.Context, tmpl string, chatID int64, w http.ResponseWriter, err error) {
	errMsg := err.Error()
	if evalErr, ok := errors.AsType[*starlark.EvalError](err); ok {
		errMsg = evalErr.Backtrace()
	}
	if b.opts.Scrubber != nil {
		errMsg = b.opts.Scrubber.Replace(errMsg)
	}
	b.opts.Logger.Error("handling telegram update failed",
		slog.String("err", errMsg),
		slog.Int64("chat_id", chatID),
	)

	if chatID != 0 {
		msg := message{
			ChatID: chatID,
			LinkPreviewOptions: linkPreviewOptions{
				IsDisabled: true,
			},
			Message: tgmarkup.FromMarkdown(formatErrorMarkdown(tmpl, errMsg)),
		}

		notifyCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), errorReportTimeout)
		defer cancel()

		_, sendErr := request.Make[request.IgnoreResponse](notifyCtx, request.Params{
			Method:     http.MethodPost,
			URL:        "https://api.telegram.org/bot" + b.opts.Token + "/sendMessage",
			Body:       msg,
			HTTPClient: b.opts.HTTPClient,
			Headers: map[string]string{
				"User-Agent": version.UserAgent(),
			},
			Scrubber: b.opts.Scrubber,
		})
		if sendErr != nil {
			b.opts.Logger.Error("reporting an error failed",
				slog.String("err", errMsg),
				slog.Int64("chat_id", chatID),
				slog.Any("send_err", sendErr),
			)
		}
	}

	web.RespondJSON(w, statusResponse{Status: "ok"})
}

func formatErrorMarkdown(tmpl, errMsg string) string {
	// Keep the formatted message within Telegram's 4096-character limit and
	// avoid breaking out of a triple-backtick code fence.
	if strings.Contains(errMsg, "```") {
		errMsg = strings.ReplaceAll(errMsg, "```", "``\u200b`")
	}
	const maxErrRunes = maxTelegramTextRunes - 256
	if runes := []rune(errMsg); len(runes) > maxErrRunes {
		errMsg = string(runes[:maxErrRunes]) + "\n..."
	}
	if strings.Contains(tmpl, "%v") {
		return strings.Replace(tmpl, "%v", errMsg, 1)
	}
	if strings.Contains(tmpl, "%s") {
		return strings.Replace(tmpl, "%s", errMsg, 1)
	}
	return tmpl + "\n\n" + errMsg
}

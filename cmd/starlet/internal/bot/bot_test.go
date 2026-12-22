// © 2025 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package bot_test

import (
	"encoding/json"
	"flag"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"go.astrophena.name/base/request"
	"go.astrophena.name/base/testutil"
	"go.astrophena.name/base/txtar"
	"go.astrophena.name/base/web"
	"go.astrophena.name/tools/cmd/starlet/internal/bot"
	"go.astrophena.name/tools/internal/cache"
	"go.astrophena.name/tools/internal/starlark/kvcache"
)

// Typical Telegram Bot API token, copied from docs.
const tgToken = "123456:ABC-DEF1234ghIkl-zyx57W2v1u123ew11"

var update = flag.Bool("update", false, "update golden files in testdata")

func TestHandleTelegramWebhook(t *testing.T) {
	t.Parallel()

	testutil.RunGolden(t, "testdata/*.txtar", func(t *testing.T, match string) []byte {
		t.Parallel()

		ar, err := txtar.ParseFile(match)
		if err != nil {
			t.Fatal(err)
		}
		if len(ar.Files) == 0 || ar.Files[0].Name != "bot.star" {
			t.Fatalf("%s txtar should contain at least one file: bot.star", match)
		}

		comment := strings.TrimSuffix(string(ar.Comment), "\n")
		file, ok := strings.CutPrefix(comment, "update: ")
		if !ok {
			t.Fatalf("%s txtar should have a comment containing the \"update: \" string", match)
		}
		updateBody, err := os.ReadFile(filepath.Join("testdata", "updates", file+".json"))
		if err != nil {
			t.Fatal(err)
		}

		files := make(map[string]string, len(ar.Files))
		for _, f := range ar.Files {
			files[f.Name] = string(f.Data)
		}

		tm := testMux(t)
		b := testBot(t, tm, files)

		mux := http.NewServeMux()
		mux.HandleFunc("/telegram", b.HandleTelegramWebhook)

		_, err = request.Make[request.IgnoreResponse](t.Context(), request.Params{
			Method: http.MethodPost,
			URL:    "/telegram",
			Body:   json.RawMessage(updateBody),
			Headers: map[string]string{
				"X-Telegram-Bot-Api-Secret-Token": "test",
			},
			HTTPClient: testutil.MockHTTPClient(mux),
		})
		if err != nil {
			t.Fatal(err)
		}

		calls, err := json.MarshalIndent(tm.telegramCalls, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		return calls
	}, *update)
}

func TestLoadReadsItsOwnAssets(t *testing.T) {
	t.Parallel()
	const script = `
def on_load():
    if files.read("asset") != "current":
        fail("wrong asset")
`
	b := testBot(t, testMux(t), map[string]string{
		"bot.star": script,
		"asset":    "current",
	})
	if err := b.Load(t.Context(), map[string]string{
		"bot.star": strings.Replace(script, "current", "updated", 1),
		"asset":    "updated",
	}); err != nil {
		t.Fatal(err)
	}
}

func TestWebhookSecurityAndRouting(t *testing.T) {
	t.Parallel()

	t.Run("empty_secret_fails_closed", func(t *testing.T) {
		tm := testMux(t)
		b := bot.New(bot.Opts{
			Token:      tgToken,
			HTTPClient: testutil.MockHTTPClient(tm.mux),
			KVCache:    kvcache.Module(cache.NewMem(t.Context(), time.Minute)),
			Logger:     slog.New(slog.NewTextHandler(t.Output(), nil)),
		})
		if err := b.Load(t.Context(), map[string]string{"bot.star": "def handle(u):\n    pass\n"}); err != nil {
			t.Fatal(err)
		}
		mux := http.NewServeMux()
		mux.HandleFunc("/telegram", b.HandleTelegramWebhook)
		_, err := request.Make[request.IgnoreResponse](t.Context(), request.Params{
			Method:         http.MethodPost,
			URL:            "/telegram",
			Body:           json.RawMessage(`{}`),
			WantStatusCode: http.StatusNotFound,
			HTTPClient:     testutil.MockHTTPClient(mux),
		})
		if err != nil {
			t.Fatal(err)
		}
	})

	t.Run("unauthorized_blocked_without_forward", func(t *testing.T) {
		tm := testMux(t)
		b := testBot(t, tm, map[string]string{
			"bot.star": `
load("@starlet//tg.star", "tg")
load("@starlet//tgbot.star", "tgbot")

bot = tgbot.new(allowed_chats=[123456789])

def secret(message, args):
    tg.reply(message, "secret")

bot.command("/secret", "Restricted.", secret)

def handle(update):
    bot.handle(update, fallback=lambda m: tg.reply(m, "fallback"))
`,
		})
		mux := http.NewServeMux()
		mux.HandleFunc("/telegram", b.HandleTelegramWebhook)
		_, err := request.Make[request.IgnoreResponse](t.Context(), request.Params{
			Method: http.MethodPost,
			URL:    "/telegram",
			Body: json.RawMessage(`{
				"message": {
					"message_id": 1,
					"chat": {"id": 999999, "type": "private"},
					"text": "/secret",
					"entities": [{"type": "bot_command", "offset": 0, "length": 7}]
				}
			}`),
			Headers:    map[string]string{"X-Telegram-Bot-Api-Secret-Token": "test"},
			HTTPClient: testutil.MockHTTPClient(mux),
		})
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range tm.telegramCalls {
			if c.Method == "sendMessage" {
				t.Fatalf("unauthorized user triggered sendMessage: %+v", c)
			}
		}
	})

	t.Run("unicode_before_group_mention", func(t *testing.T) {
		tm := testMux(t)
		b := testBot(t, tm, map[string]string{
			"bot.star": `
load("@starlet//tg.star", "tg")
load("@starlet//tgbot.star", "tgbot")

bot = tgbot.new(allowed_chats=[-100123], group_mode="addressed_only")

def handle(update):
    bot.handle(update, fallback=lambda m: tg.reply(m, m["text"]))
`,
		})
		mux := http.NewServeMux()
		mux.HandleFunc("/telegram", b.HandleTelegramWebhook)
		_, err := request.Make[request.IgnoreResponse](t.Context(), request.Params{
			Method:     http.MethodPost,
			URL:        "/telegram",
			Body:       json.RawMessage(`{"message":{"message_id":2,"chat":{"id":-100123,"type":"supergroup"},"text":"K @TestBot @TESTBOT"}}`),
			Headers:    map[string]string{"X-Telegram-Bot-Api-Secret-Token": "test"},
			HTTPClient: testutil.MockHTTPClient(mux),
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(tm.telegramCalls) != 1 || tm.telegramCalls[0].Method != "sendMessage" || strings.TrimRight(tm.telegramCalls[0].Args["text"].(string), "\n") != "K" {
			t.Fatalf("telegramCalls = %+v, want reply with both mentions removed", tm.telegramCalls)
		}
	})

	t.Run("group_command_with_mention_and_args", func(t *testing.T) {
		tm := testMux(t)
		b := testBot(t, tm, map[string]string{
			"bot.star": `
load("@starlet//tg.star", "tg")
load("@starlet//tgbot.star", "tgbot")

bot = tgbot.new(allowed_chats=[-100123])

def echo(message, args):
    tg.reply(message, "echo: " + args)

bot.command("/echo", "Echo.", echo)

def handle(update):
    bot.handle(update)
`,
		})
		mux := http.NewServeMux()
		mux.HandleFunc("/telegram", b.HandleTelegramWebhook)
		_, err := request.Make[request.IgnoreResponse](t.Context(), request.Params{
			Method: http.MethodPost,
			URL:    "/telegram",
			Body: json.RawMessage(`{
				"message": {
					"message_id": 2,
					"chat": {"id": -100123, "type": "supergroup"},
					"text": "/echo@TestBot hello world",
					"entities": [{"type": "bot_command", "offset": 0, "length": 13}]
				}
			}`),
			Headers:    map[string]string{"X-Telegram-Bot-Api-Secret-Token": "test"},
			HTTPClient: testutil.MockHTTPClient(mux),
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(tm.telegramCalls) != 1 || !strings.Contains(tm.telegramCalls[0].Args["text"].(string), "echo: hello world") {
			t.Fatalf("telegramCalls = %+v, want echo reply", tm.telegramCalls)
		}
	})
}

func testBot(t *testing.T, m *mux, files map[string]string) *bot.Bot {
	t.Helper()
	b := bot.New(bot.Opts{
		Token:       tgToken,
		Secret:      "test",
		Owner:       123456789,
		BotID:       987654321,
		BotUsername: "testbot",
		HTTPClient:  testutil.MockHTTPClient(m.mux),
		KVCache:     kvcache.Module(cache.NewMem(t.Context(), time.Minute)),
		Logger:      slog.New(slog.NewTextHandler(t.Output(), nil)),
	})
	if err := b.Load(t.Context(), files); err != nil {
		t.Fatal(err)
	}
	return b
}

type mux struct {
	mux           *http.ServeMux
	mu            sync.Mutex
	telegramCalls []call
}

type call struct {
	Method string         `json:"method"`
	Args   map[string]any `json:"args"`
}

func testMux(t *testing.T) *mux {
	t.Helper()
	m := &mux{
		mux: http.NewServeMux(),
	}
	m.mux.HandleFunc("POST api.telegram.org/{token}/{method}", func(w http.ResponseWriter, r *http.Request) {
		testutil.AssertEqual(t, tgToken, strings.TrimPrefix(r.PathValue("token"), "bot"))
		b, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatal(err)
		}
		m.mu.Lock()
		m.telegramCalls = append(m.telegramCalls, call{
			Method: r.PathValue("method"),
			Args:   testutil.UnmarshalJSON[map[string]any](t, b),
		})
		m.mu.Unlock()
		web.RespondJSON(w, struct {
			Status string `json:"status"`
		}{Status: "success"})
	})
	return m
}

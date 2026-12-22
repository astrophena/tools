// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package llm

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"strings"
	"time"

	"go.astrophena.name/tools/internal/api/llm"
	"go.astrophena.name/tools/internal/starlark/interpreter"

	"go.starlark.net/starlark"
	"go.starlark.net/starlarkstruct"
)

const maxImageBytes = 20 << 20

// Module returns the llm Starlark module.
// Usage tracking is disabled if usagePath is empty or the usage file cannot be opened.
func Module(client *llm.Client, usagePath string) *starlarkstruct.Module {
	store, _ := newUsageStore(usagePath)
	m := &module{
		client: client,
		store:  store,
	}
	return &starlarkstruct.Module{
		Name: "llm",
		Members: starlark.StringDict{
			"generate": starlark.NewBuiltin("llm.generate", m.generate),
			"usage":    starlark.NewBuiltin("llm.usage", m.usage),
		},
	}
}

type module struct {
	client *llm.Client
	store  *usageStore
}

func (m *module) generate(thread *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	if m.client == nil {
		return nil, fmt.Errorf("%s: LLM API is not available", b.Name())
	}

	var (
		model        string
		contentsList *starlark.List
		instructions string
		usageKey     string
		image        starlark.Bytes
	)
	if err := starlark.UnpackArgs(
		b.Name(), args, kwargs,
		"model", &model,
		"contents", &contentsList,
		"usage_key", &usageKey,
		"image?", &image,
		"instructions?", &instructions,
	); err != nil {
		return nil, err
	}

	messages := make([]llm.Message, 0, contentsList.Len()+1)
	for i := range contentsList.Len() {
		item, ok := contentsList.Index(i).(starlark.Tuple)
		if !ok {
			return nil, fmt.Errorf("%s: contents[%d] is not a tuple", b.Name(), i)
		}
		if len(item) != 2 {
			return nil, fmt.Errorf("%s: contents[%d] must have exactly two elements: role and content", b.Name(), i)
		}
		role, ok := item[0].(starlark.String)
		if !ok {
			return nil, fmt.Errorf("%s: in contents[%d] role must be a string", b.Name(), i)
		}
		content, ok := item[1].(starlark.String)
		if !ok {
			return nil, fmt.Errorf("%s: in contents[%d] content must be a string", b.Name(), i)
		}
		normalizedRole := normalizeRole(string(role))
		messages = append(messages, llm.Message{
			Role: normalizedRole,
			Content: []llm.ContentPart{
				{
					Type: contentPartType(normalizedRole),
					Text: string(content),
				},
			},
		})
	}
	if image.Len() > 0 {
		if image.Len() > maxImageBytes {
			return nil, fmt.Errorf("%s: image exceeds %d bytes", b.Name(), maxImageBytes)
		}
		data := []byte(image)
		mimeType := http.DetectContentType(data)
		if !strings.HasPrefix(mimeType, "image/") {
			return nil, fmt.Errorf("%s: image has unsupported content type %q", b.Name(), mimeType)
		}
		imageURL := "data:" + mimeType + ";base64," + base64.StdEncoding.EncodeToString(data)
		messages = append(messages, llm.Message{
			Role: "user",
			Content: []llm.ContentPart{
				{
					Type:     "input_image",
					ImageURL: imageURL,
				},
			},
		})
	}

	resp, err := m.client.CreateResponse(interpreter.Context(thread), llm.ResponseParams{
		Model:        model,
		Input:        messages,
		Instructions: instructions,
	})
	if err != nil {
		return nil, fmt.Errorf("%s: failed to generate text: %w", b.Name(), err)
	}
	if m.store != nil {
		if err := m.store.add(usageKey, time.Now(), resp.Usage.InputTokens, resp.Usage.OutputTokens); err != nil {
			return nil, fmt.Errorf("%s: failed to persist usage: %w", b.Name(), err)
		}
	}

	return starlark.String(resp.OutputText), nil
}

func normalizeRole(role string) string {
	if role == "model" {
		return "assistant"
	}
	return role
}

func contentPartType(role string) string {
	if role == "assistant" {
		return "output_text"
	}
	return "input_text"
}

func (m *module) usage(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var (
		key  string
		date string
	)
	if err := starlark.UnpackArgs(b.Name(), args, kwargs, "key", &key, "date?", &date); err != nil {
		return nil, err
	}
	var u usageStats
	if m.store != nil {
		u = m.store.get(key, date)
	}
	return starlarkstruct.FromStringDict(starlark.String("usage"), starlark.StringDict{
		"input_tokens":  starlark.MakeInt64(u.InputTokens),
		"output_tokens": starlark.MakeInt64(u.OutputTokens),
		"total_tokens":  starlark.MakeInt64(u.InputTokens + u.OutputTokens),
	}), nil
}

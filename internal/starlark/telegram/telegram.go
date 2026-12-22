// © 2024 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package telegram

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"strings"

	"go.astrophena.name/base/request"
	"go.astrophena.name/base/version"
	"go.astrophena.name/tools/internal/starlark/interpreter"

	starlarkjson "go.starlark.net/lib/json"
	"go.starlark.net/starlark"
	"go.starlark.net/starlarkstruct"
)

const (
	botURL          = "https://api.telegram.org/bot"
	fileURL         = "https://api.telegram.org/file/bot"
	maxAPIResponse  = 10 << 20
	maxFileDownload = 20 << 20
)

// Module returns the telegram Starlark module.
func Module(token string, client *http.Client) *starlarkstruct.Module {
	m := &module{
		httpc: client,
		token: token,
	}
	if token != "" {
		m.scrubber = strings.NewReplacer(token, "[EXPUNGED]")
	}
	return &starlarkstruct.Module{
		Name: "telegram",
		Members: starlark.StringDict{
			"call":     starlark.NewBuiltin("telegram.call", m.call),
			"get_file": starlark.NewBuiltin("telegram.get_file", m.getFile),
		},
	}
}

type module struct {
	httpc    *http.Client
	token    string
	scrubber *strings.Replacer
}

func (m *module) call(thread *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	if len(args) > 0 {
		return nil, fmt.Errorf("%s: unexpected positional arguments", b.Name())
	}
	if m.token == "" {
		return nil, fmt.Errorf("%s: bot token is empty", b.Name())
	}
	var (
		method string
		params *starlark.Dict
	)
	if err := starlark.UnpackArgs(b.Name(), args, kwargs, "method", &method, "args", &params); err != nil {
		return nil, err
	}
	if !validMethod(method) {
		return nil, fmt.Errorf("%s: invalid method %q", b.Name(), method)
	}

	encoded, err := starlark.Call(thread, starlarkjson.Module.Members["encode"], starlark.Tuple{params}, nil)
	if err != nil {
		return nil, fmt.Errorf("%s: failed to encode received args to JSON: %w", b.Name(), err)
	}
	body := json.RawMessage(encoded.(starlark.String))

	resp, err := request.Make[json.RawMessage](interpreter.Context(thread),
		m.requestParams(http.MethodPost, botURL+m.token+"/"+method, body, maxAPIResponse))
	if err != nil {
		return nil, fmt.Errorf("%s: failed to make request: %s", b.Name(), m.scrub(err))
	}

	return starlark.Call(thread, starlarkjson.Module.Members["decode"], starlark.Tuple{starlark.String(resp)}, nil)
}

func (m *module) getFile(thread *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	if m.token == "" {
		return nil, fmt.Errorf("%s: bot token is empty", b.Name())
	}
	var fileID string
	if err := starlark.UnpackArgs(b.Name(), args, kwargs, "file_id", &fileID); err != nil {
		return nil, err
	}

	ctx := interpreter.Context(thread)

	type fileInfo struct {
		Ok     bool `json:"ok"`
		Result struct {
			FilePath string `json:"file_path"`
		} `json:"result"`
	}
	fi, err := request.Make[fileInfo](ctx, m.requestParams(http.MethodPost,
		botURL+m.token+"/getFile", map[string]string{"file_id": fileID}, maxAPIResponse))
	if err != nil {
		return nil, fmt.Errorf("%s: failed to call getFile on file %q: %s", b.Name(), fileID, m.scrub(err))
	}
	if !fi.Ok || !validFilePath(fi.Result.FilePath) {
		return nil, fmt.Errorf("%s: getFile for %q returned invalid file_path %q", b.Name(), fileID, fi.Result.FilePath)
	}

	buf, err := request.Make[request.Bytes](ctx, m.requestParams(http.MethodGet,
		fileURL+m.token+"/"+escapePath(fi.Result.FilePath), nil, maxFileDownload))
	if err != nil {
		return nil, fmt.Errorf("%s: failed to download file %q: %s", b.Name(), fileID, m.scrub(err))
	}

	return starlark.Bytes(buf), nil
}

func (m *module) requestParams(method, endpoint string, body any, maxBytes int64) request.Params {
	return request.Params{
		Method:           method,
		URL:              endpoint,
		Headers:          map[string]string{"User-Agent": version.UserAgent()},
		Body:             body,
		HTTPClient:       m.httpc,
		Scrubber:         m.scrubber,
		MaxResponseBytes: maxBytes,
	}
}

func (m *module) scrub(err error) string {
	s := err.Error()
	if m.scrubber != nil {
		return m.scrubber.Replace(s)
	}
	return s
}

func validMethod(method string) bool {
	if method == "" {
		return false
	}
	for i := range len(method) {
		c := method[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_') {
			return false
		}
	}
	return true
}

func validFilePath(p string) bool {
	return p != "" && fs.ValidPath(p) && !strings.ContainsAny(p, "?#\\")
}

func escapePath(p string) string {
	parts := strings.Split(p, "/")
	for i, part := range parts {
		parts[i] = url.PathEscape(part)
	}
	return strings.Join(parts, "/")
}

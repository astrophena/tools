// © 2024 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

// Package gist provides a GitHub Gist client.
package gist

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"go.astrophena.name/base/request"
	"go.astrophena.name/base/version"
)

const (
	apiURL           = "https://api.github.com/gists/"
	maxResponseBytes = 10 << 20
)

// Client retrieves and updates GitHub Gists.
type Client struct {
	// Token is the GitHub access token.
	Token string
	// HTTPClient defaults to [request.DefaultClient].
	HTTPClient *http.Client
	// Scrubber redacts sensitive text from request errors.
	// When nil and Token is set, Token is redacted automatically.
	Scrubber *strings.Replacer
}

func (c *Client) makeRequest(ctx context.Context, method, id string, body any) (*Gist, error) {
	if !validGistID(id) {
		return nil, fmt.Errorf("invalid gist ID %q", id)
	}

	scrubber := c.Scrubber
	if scrubber == nil && c.Token != "" {
		scrubber = strings.NewReplacer(c.Token, "[EXPUNGED]")
	}

	rp := request.Params{
		Method: method,
		URL:    apiURL + url.PathEscape(id),
		Headers: map[string]string{
			"Accept":               "application/vnd.github+json",
			"X-GitHub-Api-Version": "2022-11-28",
			"User-Agent":           version.UserAgent(),
		},
		Body:             body,
		HTTPClient:       c.HTTPClient,
		Scrubber:         scrubber,
		MaxResponseBytes: maxResponseBytes,
	}
	if c.Token != "" {
		rp.Headers["Authorization"] = "Bearer " + c.Token
	}

	g, err := request.Make[*Gist](ctx, rp)
	if err != nil {
		return nil, err
	}
	if g == nil {
		return nil, errors.New("empty gist response")
	}
	return g, nil
}

func validGistID(id string) bool {
	if id == "" {
		return false
	}
	for i := range len(id) {
		c := id[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

// Get retrieves a [Gist].
func (c *Client) Get(ctx context.Context, id string) (*Gist, error) {
	return c.makeRequest(ctx, http.MethodGet, id, nil)
}

// Update modifies an existing [Gist].
func (c *Client) Update(ctx context.Context, id string, gist *Gist) (*Gist, error) {
	if gist == nil {
		return nil, errors.New("gist shouldn't be nil")
	}
	type fileContent struct {
		Content string `json:"content"`
	}
	body := struct {
		Files map[string]fileContent `json:"files"`
	}{
		Files: make(map[string]fileContent, len(gist.Files)),
	}
	for name, f := range gist.Files {
		if f.Truncated {
			return nil, fmt.Errorf("refusing to update truncated file %q", name)
		}
		body.Files[name] = fileContent{Content: f.Content}
	}
	return c.makeRequest(ctx, http.MethodPatch, id, body)
}

// Gist represents a GitHub Gist.
type Gist struct {
	Files map[string]File `json:"files"`
}

// File represents a file within a [Gist].
type File struct {
	Content   string `json:"content"`
	Truncated bool   `json:"truncated,omitempty"`
	RawURL    string `json:"raw_url,omitempty"`
}

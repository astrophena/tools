// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package state

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/coder/websocket"
	"go.astrophena.name/base/version"
	"go.astrophena.name/plug"
	"go.astrophena.name/plug/plugupgrade"
	"go.astrophena.name/tools/cmd/tgfeed/internal/admin/tgfeed"
)

const remoteTimeout = 30 * time.Second

// ErrFeedNotFound is returned by [Remote.ReenableFeed] when the feed is absent.
var ErrFeedNotFound = errors.New("feed not found")

// Remote is a session with the tgfeed admin RPC service.
type Remote struct {
	client *tgfeed.Client
}

// DialRemote opens a WebSocket to the admin RPC service.
// The caller must close the session.
func DialRemote(ctx context.Context, address string) (*Remote, error) {
	return dialRemote(ctx, address, nil)
}

func dialRemote(ctx context.Context, address string, tlsConfig *tls.Config) (*Remote, error) {
	ctx, cancel := context.WithTimeout(ctx, remoteTimeout)
	defer cancel()

	raw, err := plug.DialFunc(ctx, func(ctx context.Context) (net.Conn, error) {
		return dialAdminWebSocket(ctx, address, tlsConfig)
	}, &tgfeed.Schema, plug.ClientOptions{
		Limits: plug.Limits{MaxFrameSize: 4 << 20},
	})
	if err != nil {
		return nil, fmt.Errorf("connect to remote admin RPC: %w", err)
	}
	return &Remote{client: tgfeed.NewClient(raw)}, nil
}

func dialAdminWebSocket(ctx context.Context, address string, tlsConfig *tls.Config) (net.Conn, error) {
	req := http.Request{Header: http.Header{"User-Agent": {version.UserAgent()}}}
	if strings.HasPrefix(address, "/") {
		return dialUnixWebSocket(ctx, address, req.Header)
	}
	u, err := url.Parse(address)
	if err != nil {
		return nil, errors.New("invalid remote admin URL")
	}
	switch u.Scheme {
	case "http", "https":
		// HTTP(S) addresses are admin base URLs, not raw Plug upgrade endpoints.
		u.Scheme = "ws" + strings.TrimPrefix(u.Scheme, "http")
		u = u.JoinPath("plug")
	case "ws", "wss":
		if u.Path == "" || u.Path == "/" {
			u.Path = "/plug"
		}
	}
	if u.User != nil {
		password, _ := u.User.Password()
		req.SetBasicAuth(u.User.Username(), password)
		u.User = nil
	}
	dialer := plugupgrade.Dialer{Header: req.Header, TLSConfig: tlsConfig}
	return dialer.DialContext(ctx, u.String())
}

// plugupgrade.Dialer only dials TCP; systemd also serves /plug on a Unix socket.
func dialUnixWebSocket(ctx context.Context, path string, headers http.Header) (net.Conn, error) {
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", path)
		},
	}
	defer tr.CloseIdleConnections()
	ws, _, err := websocket.Dial(ctx, "ws://unix/plug", &websocket.DialOptions{
		HTTPClient: &http.Client{
			Transport: tr,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		HTTPHeader: headers,
	})
	if err != nil {
		return nil, err
	}
	return websocket.NetConn(context.WithoutCancel(ctx), ws, websocket.MessageBinary), nil
}

// Close releases the remote connection.
func (r *Remote) Close() error { return r.client.Close() }

// LoadSnapshot reads configuration, feed state, and the template on this session.
// Each RPC has its own timeout.
func (r *Remote) LoadSnapshot(ctx context.Context) (*Snapshot, error) {
	callCtx, cancel := context.WithTimeout(ctx, remoteTimeout)
	config, err := r.client.GetConfig(callCtx)
	cancel()
	if err != nil {
		return nil, fmt.Errorf("failed to fetch config from remote: %w", err)
	}

	callCtx, cancel = context.WithTimeout(ctx, remoteTimeout)
	feeds, err := r.client.GetState(callCtx)
	cancel()
	if err != nil {
		return nil, fmt.Errorf("failed to fetch state from remote: %w", err)
	}

	callCtx, cancel = context.WithTimeout(ctx, remoteTimeout)
	tmpl, err := r.client.GetErrorTemplate(callCtx)
	cancel()
	if err != nil {
		return nil, fmt.Errorf("failed to fetch error template from remote: %w", err)
	}
	return &Snapshot{Config: config, State: FromRPCState(feeds), ErrorTemplate: tmpl}, nil
}

// SaveConfig validates and writes config.star on the remote.
func (r *Remote) SaveConfig(ctx context.Context, config string) error {
	ctx, cancel := context.WithTimeout(ctx, remoteTimeout)
	defer cancel()
	if err := r.client.SetConfig(ctx, tgfeed.SetConfigRequest{Content: config}); err != nil {
		return fmt.Errorf("failed to save config to remote: %w", formatRemoteError(err))
	}
	return nil
}

// ReenableFeed re-enables the remote feed or returns [ErrFeedNotFound].
func (r *Remote) ReenableFeed(ctx context.Context, url string) error {
	ctx, cancel := context.WithTimeout(ctx, remoteTimeout)
	defer cancel()
	err := r.client.ReenableFeed(ctx, tgfeed.ReenableFeedRequest{URL: url})
	if err == nil {
		return nil
	}
	if _, ok := errors.AsType[*tgfeed.NotFound](err); ok {
		return ErrFeedNotFound
	}
	return fmt.Errorf("failed to reenable feed on remote: %w", formatRemoteError(err))
}

func formatRemoteError(err error) error {
	if e, ok := errors.AsType[*tgfeed.Conflict](err); ok && e.Message != "" {
		return errors.New(e.Message)
	}
	if e, ok := errors.AsType[*tgfeed.InvalidInput](err); ok && e.Message != "" {
		return errors.New(e.Message)
	}
	if e, ok := errors.AsType[*tgfeed.NotFound](err); ok && e.Message != "" {
		return errors.New(e.Message)
	}
	return err
}

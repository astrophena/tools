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

// DialRemote opens the native admin RPC service on a WebSocket. The caller must close the store.
func DialRemote(ctx context.Context, address string) (*Store, error) {
	return dialRemote(ctx, address, nil)
}

func dialRemote(ctx context.Context, address string, tlsConfig *tls.Config) (*Store, error) {
	ctx, cancel := context.WithTimeout(ctx, remoteTimeout)
	defer cancel()

	dialer := plugupgrade.Dialer{
		Header:    http.Header{"User-Agent": {version.UserAgent()}},
		TLSConfig: tlsConfig,
	}
	dial := func(ctx context.Context) (net.Conn, error) {
		if strings.HasPrefix(address, "/") {
			return dialUnixWebSocket(ctx, address, dialer.Header)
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
			(&http.Request{Header: dialer.Header}).SetBasicAuth(u.User.Username(), password)
			u.User = nil
		}
		return dialer.DialContext(ctx, u.String())
	}
	raw, err := plug.DialFunc(ctx, dial, &tgfeed.Schema, plug.ClientOptions{
		Limits: plug.Limits{MaxFrameSize: 4 << 20},
	})
	if err != nil {
		return nil, fmt.Errorf("connect to remote admin RPC: %w", err)
	}
	return &Store{client: tgfeed.NewClient(raw)}, nil
}

// plugupgrade.Dialer only dials TCP; systemd also serves /plug on a Unix socket.
func dialUnixWebSocket(ctx context.Context, path string, headers http.Header) (net.Conn, error) {
	tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", path)
	}}
	defer tr.CloseIdleConnections()
	ws, _, err := websocket.Dial(ctx, "ws://unix/plug", &websocket.DialOptions{
		HTTPClient: &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}},
		HTTPHeader: headers,
	})
	if err != nil {
		return nil, err
	}
	return websocket.NetConn(context.WithoutCancel(ctx), ws, websocket.MessageBinary), nil
}

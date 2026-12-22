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

	// RFC 6455 needs an HTTP/1.1 upgrade, including on hosts that advertise HTTP/2.
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	transport := &http.Transport{
		Proxy: http.ProxyFromEnvironment, Protocols: protocols, TLSClientConfig: tlsConfig,
	}
	defer transport.CloseIdleConnections()

	headers := make(http.Header)
	headers.Set("User-Agent", version.UserAgent())
	endpoint := "ws://unix/plug"
	if strings.HasPrefix(address, "/") {
		transport.Proxy = nil
		transport.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", address)
		}
	} else {
		u, err := url.Parse(address)
		if err != nil || u.Hostname() == "" || u.Fragment != "" {
			return nil, errors.New("invalid remote admin URL")
		}
		switch u.Scheme {
		case "http", "https":
			u = u.JoinPath("plug")
		case "ws", "wss":
			if u.Path == "" || u.Path == "/" {
				u.Path = "/plug"
			}
		default:
			return nil, fmt.Errorf("unsupported remote admin URL scheme %q", u.Scheme)
		}
		if u.User != nil {
			password, _ := u.User.Password()
			(&http.Request{Header: headers}).SetBasicAuth(u.User.Username(), password)
			u.User = nil
		}
		endpoint = u.String()
	}

	ws, _, err := websocket.Dial(ctx, endpoint, &websocket.DialOptions{
		HTTPClient: &http.Client{
			Transport: transport,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		HTTPHeader: headers,
	})
	if err != nil {
		return nil, fmt.Errorf("connect to remote admin WebSocket: %w", err)
	}
	// The handshake timeout must not become the lifetime of the upgraded connection.
	conn := websocket.NetConn(context.WithoutCancel(ctx), ws, websocket.MessageBinary)
	raw, err := plug.NewClient(ctx, conn, &tgfeed.Schema, plug.ClientOptions{
		Limits: plug.Limits{MaxFrameSize: 4 << 20},
	})
	if err != nil {
		return nil, fmt.Errorf("connect to remote admin RPC: %w", err)
	}
	return &Store{client: tgfeed.NewClient(raw)}, nil
}

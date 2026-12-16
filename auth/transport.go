// Copyright (c) Qualcomm Technologies, Inc. and/or its subsidiaries.
// SPDX-License-Identifier: BSD-3-Clause-Clear

package auth

import (
	"crypto/tls"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"

	"github.com/labstack/echo/v4"

	"github.com/foundriesio/update-server/context"
)

// selfBaseUrl is only a placeholder: the in-process transport ignores the
// scheme and host. The reserved .invalid TLD makes a call that bypasses the
// transport fail instead of reaching the network.
const selfBaseUrl = "http://self.invalid"

// forwardedHeaders are the headers Echo consults for the scheme and client IP.
var forwardedHeaders = []string{
	"X-Forwarded-For", "X-Forwarded-Proto", "X-Forwarded-Protocol", "X-Forwarded-Ssl", "X-Real-Ip", "X-Url-Scheme",
}

// newSessionClient returns a client that calls the REST API through the Echo
// router of this process, authenticating with the session cookie if given.
func newSessionClient(c echo.Context, cookie *http.Cookie) *http.Client {
	req := c.Request()
	peer := peer{host: req.Host, remoteAddr: req.RemoteAddr, tls: req.TLS, ctx: apiContext(c), forwarded: http.Header{}}
	for _, name := range forwardedHeaders {
		if v := req.Header.Values(name); len(v) > 0 {
			peer.forwarded[name] = v
		}
	}

	var rt http.RoundTripper = apiTransport{handler: c.Echo(), peer: peer}
	if cookie != nil {
		rt = &cookieRoundTripper{base: rt, cookie: cookie}
	}
	return &http.Client{Transport: rt}
}

type cookieRoundTripper struct {
	base   http.RoundTripper
	cookie *http.Cookie
}

func (t cookieRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	reqBodyClosed := false
	if req.Body != nil {
		defer func() {
			if !reqBodyClosed {
				if err := req.Body.Close(); err != nil {
					slog.Error("failed to close request body", "error", err)
				}
			}
		}()
	}

	req2 := req.Clone(req.Context())
	req2.AddCookie(t.cookie)

	// req.Body is assumed to be closed by the base RoundTripper.
	reqBodyClosed = true
	return t.base.RoundTrip(req2)
}

// apiContext is the context of the calls made for a browser request. It is a fresh one, as the server makes for a
// new connection, so nothing the browser's request put in its own reaches the API handlers. Only the connection
// id is kept, to log the calls under the browser's connection.
func apiContext(c echo.Context) context.Context {
	ctx := c.Echo().Server.BaseContext(nil)
	return context.CtxWithConnId(ctx, context.CtxGetConnId(c.Request().Context()))
}

// peer is the browser connection a call is made on behalf of.
type peer struct {
	host       string
	remoteAddr string
	tls        *tls.ConnectionState
	ctx        context.Context
	forwarded  http.Header
}

// apiTransport serves requests from the handler in this process. The UI then
// does not depend on the public URL, the proxy in front of the server, or the
// scheme that proxy reports. Handlers see the browser's peer, so they derive
// the same host, scheme and client IP as for the browser's own request.
type apiTransport struct {
	handler http.Handler
	peer    peer
}

func (t apiTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Body != nil {
		defer req.Body.Close() //nolint:errcheck
	}

	r := req.Clone(t.peer.ctx)
	// Handlers see the browser's request: self.invalid is replaced by the real host.
	r.RequestURI = req.URL.RequestURI()
	r.URL = &url.URL{Path: req.URL.Path, RawPath: req.URL.RawPath, RawQuery: req.URL.RawQuery}
	r.Host = t.peer.host
	r.RemoteAddr = t.peer.remoteAddr
	r.TLS = t.peer.tls
	for name, values := range t.peer.forwarded {
		r.Header[name] = values
	}
	if r.Body == nil {
		r.Body = http.NoBody
	}

	rec := httptest.NewRecorder()
	t.handler.ServeHTTP(rec, r)
	resp := rec.Result()
	resp.Request = req
	// Unlike a server, the recorder leaves the length at -1 when the handler sent no Content-Length.
	if resp.ContentLength < 0 {
		resp.ContentLength = int64(rec.Body.Len())
	}
	return resp, nil
}

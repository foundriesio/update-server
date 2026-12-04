// Copyright (c) Qualcomm Technologies, Inc. and/or its subsidiaries.
// SPDX-License-Identifier: BSD-3-Clause-Clear

package auth

import (
	"bytes"
	"crypto/tls"
	"fmt"
	"io"
	"log/slog"
	"net/http"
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
	peer := peer{host: req.Host, remoteAddr: req.RemoteAddr, tls: req.TLS, log: context.CtxGetConnLog(req.Context()), forwarded: http.Header{}}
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

// peer is the browser connection a call is made on behalf of.
type peer struct {
	host       string
	remoteAddr string
	tls        *tls.ConnectionState
	log        *slog.Logger // of the browser connection, for the request logging middleware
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
		defer func() { _ = req.Body.Close() }()
	}

	ctx := req.Context()
	if t.peer.log != nil {
		ctx = context.CtxWithLog(ctx, t.peer.log)
	}
	r := req.Clone(ctx)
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

	w := &responseBuffer{header: http.Header{}}
	t.handler.ServeHTTP(w, r)
	return w.response(req), nil
}

// responseBuffer is an http.ResponseWriter that keeps the response in memory.
type responseBuffer struct {
	header http.Header
	sent   http.Header // headers as of WriteHeader, later changes are ignored as on the wire
	status int
	body   bytes.Buffer
}

func (w *responseBuffer) Header() http.Header {
	return w.header
}

func (w *responseBuffer) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
		w.sent = w.header.Clone()
	}
}

func (w *responseBuffer) Write(b []byte) (int, error) {
	w.WriteHeader(http.StatusOK)
	return w.body.Write(b)
}

// Flush is a no-op, as the response is only handed over once it is complete.
func (w *responseBuffer) Flush() {}

func (w *responseBuffer) response(req *http.Request) *http.Response {
	w.WriteHeader(http.StatusOK)
	return &http.Response{
		Status:        fmt.Sprintf("%d %s", w.status, http.StatusText(w.status)),
		StatusCode:    w.status,
		Proto:         "HTTP/1.1",
		ProtoMajor:    1,
		ProtoMinor:    1,
		Header:        w.sent,
		Body:          io.NopCloser(&w.body),
		ContentLength: int64(w.body.Len()),
		Request:       req,
	}
}

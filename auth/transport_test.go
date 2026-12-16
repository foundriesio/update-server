// Copyright (c) Qualcomm Technologies, Inc. and/or its subsidiaries.
// SPDX-License-Identifier: BSD-3-Clause-Clear

package auth

import (
	"bytes"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/foundriesio/update-server/context"
	"github.com/foundriesio/update-server/server"
)

// seen is what the handler under test observed about a request.
type seen struct {
	Method      string
	RequestURI  string
	Path        string
	Query       string
	Host        string
	RemoteAddr  string
	RealIP      string
	Scheme      string
	Cookie      string
	ContentType string
	Body        string
}

func newSeenEcho() *echo.Echo {
	e := echo.New()
	e.Any("/v1/seen", func(c echo.Context) error {
		req := c.Request()
		body, err := io.ReadAll(req.Body)
		if err != nil {
			return err
		}
		cookie := ""
		if ck, err := c.Cookie(AuthCookieName); err == nil {
			cookie = ck.Value
		}
		return c.JSON(http.StatusOK, seen{
			Method:      req.Method,
			RequestURI:  req.RequestURI,
			Path:        req.URL.Path,
			Query:       req.URL.RawQuery,
			Host:        req.Host,
			RemoteAddr:  req.RemoteAddr,
			RealIP:      c.RealIP(),
			Scheme:      c.Scheme(),
			Cookie:      cookie,
			ContentType: req.Header.Get(echo.HeaderContentType),
			Body:        string(body),
		})
	})
	return e
}

// newBrowserContext is a browser request that reached the server through a
// proxy on a public address, as with a cloud load balancer.
func newBrowserContext(t *testing.T, e *echo.Echo, withTls bool) echo.Context {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/devices", nil)
	req.Host = "update.example.com"
	req.RemoteAddr = "35.191.19.245:51234"
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("X-Forwarded-For", "198.51.100.9")
	if withTls {
		req.TLS = &tls.ConnectionState{}
	}
	return e.NewContext(req.WithContext(connContext(e)), httptest.NewRecorder())
}

// connContext gives e the server of a real deployment, and returns the context of a request on a new connection.
func connContext(e *echo.Echo) context.Context {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	server.NewServer(context.CtxWithLog(context.Background(), log), e, "rest-api", "", nil)
	return e.Server.ConnContext(e.Server.BaseContext(nil), nil)
}

func callSeen(t *testing.T, client *http.Client, method, query string, body io.Reader) seen {
	t.Helper()
	req, err := http.NewRequest(method, selfBaseUrl+"/v1/seen"+query, body)
	require.NoError(t, err)
	if body != nil {
		req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	}
	resp, err := client.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close() //nolint:errcheck
	require.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Contains(t, resp.Header.Get(echo.HeaderContentType), echo.MIMEApplicationJSON)

	var got seen
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&got))
	return got
}

func TestSessionClientCallsHandlerAsTheBrowserPeer(t *testing.T) {
	for name, withTls := range map[string]bool{"behind a proxy": false, "direct tls": true} {
		t.Run(name, func(t *testing.T) {
			e := newSeenEcho()
			c := newBrowserContext(t, e, withTls)
			client := newSessionClient(c, &http.Cookie{Name: AuthCookieName, Value: "session-id"})

			// A write keeps its method and body, which a redirect would drop.
			got := callSeen(t, client, http.MethodPost, "?limit=5&order-by=created-at-desc", strings.NewReader(`{"a":1}`))
			assert.Equal(t, http.MethodPost, got.Method)
			assert.Equal(t, `{"a":1}`, got.Body)
			assert.Equal(t, echo.MIMEApplicationJSON, got.ContentType)
			assert.Equal(t, "/v1/seen", got.Path)
			assert.Equal(t, "limit=5&order-by=created-at-desc", got.Query)
			assert.Equal(t, "/v1/seen?limit=5&order-by=created-at-desc", got.RequestURI)
			assert.Equal(t, "session-id", got.Cookie)

			// The handler derives the same host, client IP and scheme as for the browser.
			assert.Equal(t, "update.example.com", got.Host)
			assert.Equal(t, "35.191.19.245:51234", got.RemoteAddr)
			assert.Equal(t, c.RealIP(), got.RealIP)
			assert.Equal(t, c.Scheme(), got.Scheme)
		})
	}
}

func TestSessionClientGetWithoutBodyOrCookie(t *testing.T) {
	e := newSeenEcho()
	client := newSessionClient(newBrowserContext(t, e, false), nil)

	got := callSeen(t, client, http.MethodGet, "", nil)
	assert.Equal(t, http.MethodGet, got.Method)
	assert.Empty(t, got.Body)
	assert.Empty(t, got.Cookie)
}

func TestSessionClientNeverUsesTheNetwork(t *testing.T) {
	orig := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = orig })
	http.DefaultTransport = roundTripFunc(func(*http.Request) (*http.Response, error) {
		t.Error("request went to the network")
		return nil, errors.New("network is off limits")
	})

	e := newSeenEcho()
	client := newSessionClient(newBrowserContext(t, e, false), &http.Cookie{Name: AuthCookieName, Value: "x"})
	callSeen(t, client, http.MethodGet, "", nil)
}

func TestSessionClientResponse(t *testing.T) {
	e := echo.New()
	e.GET("/v1/empty", func(c echo.Context) error { return c.NoContent(http.StatusNoContent) })
	e.GET("/v1/denied", func(c echo.Context) error { return echo.NewHTTPError(http.StatusForbidden, "no scope") })
	e.GET("/v1/implicit", func(c echo.Context) error {
		_, err := c.Response().Write([]byte("hello"))
		return err
	})
	e.GET("/v1/late-header", func(c echo.Context) error {
		c.Response().Header().Set("X-Before", "1")
		c.Response().WriteHeader(http.StatusAccepted)
		c.Response().Header().Set("X-After", "1")
		return nil
	})
	client := newSessionClient(newBrowserContext(t, e, false), nil)

	type result struct {
		status int
		header http.Header
		length int64
		body   string
	}
	get := func(path string) result {
		t.Helper()
		resp, err := client.Get(selfBaseUrl + path)
		require.NoError(t, err)
		defer resp.Body.Close() //nolint:errcheck
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		return result{resp.StatusCode, resp.Header, resp.ContentLength, string(body)}
	}

	res := get("/v1/empty")
	assert.Equal(t, http.StatusNoContent, res.status)
	assert.Empty(t, res.body)

	res = get("/v1/denied")
	assert.Equal(t, http.StatusForbidden, res.status)
	assert.Contains(t, res.body, "no scope")

	res = get("/v1/implicit")
	assert.Equal(t, http.StatusOK, res.status)
	assert.Equal(t, "hello", res.body)
	assert.Equal(t, int64(len("hello")), res.length)

	res = get("/v1/late-header")
	assert.Equal(t, http.StatusAccepted, res.status)
	assert.Equal(t, "1", res.header.Get("X-Before"))
	assert.Empty(t, res.header.Get("X-After"))

	res = get("/v1/nonexistent")
	assert.Equal(t, http.StatusNotFound, res.status)
}

// The request logging middleware needs a logger in the request context. Calls log under the
// browser's connection, with their own request attributes and without repeating the browser's.
// Nothing else the browser's request carries in its context reaches the handler.
func TestSessionClientLogsUnderTheBrowserConnection(t *testing.T) {
	var logs bytes.Buffer
	e := server.NewEchoServer()
	var handlerCtx context.Context
	e.GET("/v1/ok", func(c echo.Context) error {
		handlerCtx = c.Request().Context()
		return c.NoContent(http.StatusNoContent)
	})
	server.NewServer(context.CtxWithLog(context.Background(), slog.New(slog.NewJSONHandler(&logs, nil))), e, "rest-api", "", nil)

	type browserKey struct{}
	ctx := e.Server.ConnContext(e.Server.BaseContext(nil), nil)
	cid := context.CtxGetConnId(ctx)
	require.NotEmpty(t, cid)
	ctx = context.WithValue(ctx, browserKey{}, "browser")
	ctx = context.CtxWithLog(ctx, context.CtxGetLog(ctx).With("req_id", "browser", "uri", "/devices"))
	req := httptest.NewRequest(http.MethodGet, "/devices", nil).WithContext(ctx)
	client := newSessionClient(e.NewContext(req, httptest.NewRecorder()), nil)

	resp, err := client.Get(selfBaseUrl + "/v1/ok")
	require.NoError(t, err)
	defer resp.Body.Close() //nolint:errcheck
	require.Equal(t, http.StatusNoContent, resp.StatusCode)

	line := logs.String()
	assert.Contains(t, line, `"conn_id":"`+cid+`"`)
	assert.Contains(t, line, `"server":"rest-api"`)
	assert.Contains(t, line, `"uri":"/v1/ok"`)
	assert.Equal(t, 1, strings.Count(line, `"req_id"`), "the browser's req_id must not be repeated: %s", line)
	assert.Equal(t, cid, context.CtxGetConnId(handlerCtx))
	assert.Nil(t, handlerCtx.Value(browserKey{}))
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

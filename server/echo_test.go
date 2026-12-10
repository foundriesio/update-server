// Copyright (c) Qualcomm Technologies, Inc. and/or its subsidiaries.
// SPDX-License-Identifier: BSD-3-Clause-Clear

package server

import (
	"net"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTrustProxies(t *testing.T) {
	_, lbRange, err := net.ParseCIDR("35.191.0.0/16")
	require.NoError(t, err)

	scheme := func(e *echo.Echo, peer string) string {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.RemoteAddr = peer + ":4000"
		req.Header.Set("X-Forwarded-Proto", "https")
		return e.NewContext(req, httptest.NewRecorder()).Scheme()
	}

	t.Run("no ranges", func(t *testing.T) {
		e := echo.New()
		TrustProxies(e, nil)
		assert.Equal(t, "http", scheme(e, "35.191.19.245"))
		assert.Equal(t, "https", scheme(e, "10.0.0.2"))
		assert.Equal(t, "https", scheme(e, "127.0.0.1"))
	})

	t.Run("range", func(t *testing.T) {
		e := echo.New()
		TrustProxies(e, []*net.IPNet{lbRange})
		assert.Equal(t, "https", scheme(e, "35.191.19.245"))
		assert.Equal(t, "https", scheme(e, "10.0.0.2"))
		assert.Equal(t, "http", scheme(e, "203.0.113.7"))
	})
}

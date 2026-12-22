// Copyright (c) Qualcomm Technologies, Inc. and/or its subsidiaries.
// SPDX-License-Identifier: BSD-3-Clause

package gateway

import (
	"time"

	cache "github.com/go-pkgz/expirable-cache/v3"
	"github.com/labstack/echo/v4"
	"github.com/labstack/echo/v4/middleware"

	"github.com/foundriesio/update-server/server"
	storage "github.com/foundriesio/update-server/storage/gateway"
)

type handlers struct {
	url     string
	storage *storage.Storage

	tokenCache cache.Cache[string, string]
}

var (
	EchoError     = server.EchoError
	ReadBody      = server.ReadBody
	ReadJsonBody  = server.ReadJsonBody
	ParseJsonBody = server.ParseJsonBody
)

func RegisterHandlers(e *echo.Echo, storage *storage.Storage, url string) {
	cache := cache.NewCache[string, string]().WithMaxKeys(10000).WithTTL(time.Hour).WithLRU()
	h := handlers{storage: storage, url: url, tokenCache: cache}

	e.GET("/healthz", func(c echo.Context) error { return c.String(200, "ok") })

	mtls := e.Group("/")
	mtls.Use(
		h.authDevice,
		middleware.BodyLimitWithConfig(middleware.BodyLimitConfig{ // After TLS authentication but before we read headers.
			Skipper: func(c echo.Context) bool {
				return c.Path() == "/tests/:testid/:path" // testArtifact can take large uploads
			},
			Limit: "100K",
		}),
		h.checkinDevice,
	)

	mtls.POST("apps-states", h.appsStatesInfo)
	mtls.POST("app-proxy-url", h.appsProxyUrl)
	mtls.GET("config", h.configGet)
	mtls.PATCH("config", h.configPatch)
	mtls.GET("device", h.deviceGet)
	mtls.POST("events", h.eventsUpload)
	mtls.POST("ostree/download-urls", h.ostreeUrls)
	mtls.GET("repo/timestamp.json", h.metaTimestamp)
	mtls.GET("repo/snapshot.json", h.metaSnapshot)
	mtls.GET("repo/targets.json", h.metaTargets)
	mtls.GET("repo/:root", h.metaRoot)
	mtls.PUT("system_info", h.hardwareInfo)
	mtls.PUT("system_info/config", h.akTomlInfo)
	mtls.PUT("system_info/network", h.networkInfo)
	mtls.POST("tests", h.testCreate)
	mtls.PUT("tests/:testid", h.testComplete)
	mtls.PUT("tests/:testid/:path", h.testArtifact)

	// ostree object fetches accept either an mTLS client certificate (libostree
	// pull path) or a Bearer token issued by ostreeUrls (fiopull path).
	ostree := e.Group("/ostree")
	ostree.Use(h.authDeviceOrBearer)
	ostree.GET("/*", h.ostreeFileStream)

	registry := e.Group("registry/v2")
	registry.Use(h.authToken)
	registry.HEAD("/*", h.blobHead)
	registry.GET("/*", h.blobGet)
}

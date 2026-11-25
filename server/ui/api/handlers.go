// Copyright (c) Qualcomm Technologies, Inc. and/or its subsidiaries.
// SPDX-License-Identifier: BSD-3-Clause-Clear

package api

import (
	"github.com/labstack/echo/v4"
	"github.com/labstack/echo/v4/middleware"
	"golang.org/x/time/rate"

	"github.com/foundriesio/update-server/auth"
	"github.com/foundriesio/update-server/server"
	storage "github.com/foundriesio/update-server/storage/api"
	"github.com/foundriesio/update-server/storage/users"
)

type handlers struct {
	ca      *DeviceCa
	storage *storage.Storage
	users   *users.Storage
}

var EchoError = server.EchoError

func RegisterHandlers(e *echo.Echo, ca *DeviceCa, apiStorage *storage.Storage, userStorage *users.Storage, a auth.Provider) {
	h := handlers{
		ca:      ca,
		storage: apiStorage,
		users:   userStorage,
	}

	// OAuth2 endpoints (no authentication required)
	oauth2 := oauth2Handlers{users: userStorage}
	e.POST("/oauth2/authorization/device/", oauth2.oauth2DeviceCode, a.GetRateLimiterMiddleware())
	e.POST("/oauth2/token/", oauth2.oauth2DeviceToken, a.GetRateLimiterMiddleware())

	g := e.Group("/v1")
	g.Use(authUser(a))

	g.GET("/oauth2/device/:user_code", h.oauth2DeviceGet, a.GetRateLimiterMiddleware())
	g.POST("/oauth2/device/approve", h.oauth2DeviceApprove, a.GetRateLimiterMiddleware())
	g.POST("/oauth2/device/deny", h.oauth2DeviceDeny, a.GetRateLimiterMiddleware())

	g.PUT("/configs", h.configsUpload, requireScope(users.ScopeDevicesRU|users.ScopeUpdatesRU),
		gzipContentTypeAsContentEncoding, middleware.Decompress())
	g.GET("/configs/factory", h.factoryConfigsGet, requireScope(users.ScopeDevicesR))
	g.PUT("/configs/factory", h.factoryConfigsPut, requireScope(users.ScopeDevicesRU|users.ScopeUpdatesRU))
	g.GET("/configs/factory/history", h.factoryConfigsHistory, requireScope(users.ScopeDevicesR))
	g.GET("/configs/group/:name", h.groupConfigsGet, requireScope(users.ScopeDevicesR))
	g.PUT("/configs/group/:name", h.groupConfigsPut, requireScope(users.ScopeDevicesRU|users.ScopeUpdatesRU))
	g.GET("/configs/group/:name/history", h.groupConfigsHistory, requireScope(users.ScopeDevicesR))
	g.GET("/configs/device/:uuid", h.deviceConfigsGet, requireScope(users.ScopeDevicesR))
	g.PUT("/configs/device/:uuid", h.deviceConfigsPut, requireScope(users.ScopeDevicesRU|users.ScopeUpdatesRU))
	g.GET("/configs/device/:uuid/applied", h.deviceAppliedConfigsGet, requireScope(users.ScopeDevicesR))
	g.GET("/configs/device/:uuid/history", h.deviceConfigsHistory, requireScope(users.ScopeDevicesR))
	g.GET("/devices", h.deviceList, requireScope(users.ScopeDevicesR))
	if ca != nil {
		// Limit this API to 2 devices per-second
		rl := middleware.RateLimiter(middleware.NewRateLimiterMemoryStore(rate.Limit(2)))
		g.POST("/devices", h.deviceCreate, requireScope(users.ScopeDevicesC), rl)
	}
	g.GET("/devices/:uuid", h.deviceGet, requireScope(users.ScopeDevicesR))
	g.DELETE("/devices/:uuid", h.deviceDelete, requireScope(users.ScopeDevicesD))
	g.GET("/denied-devices", h.deniedDevicesList, requireScope(users.ScopeDevicesR))
	g.DELETE("/denied-devices/:uuid", h.undenyDevice, requireScope(users.ScopeDevicesD))
	g.GET("/devices/:uuid/apps-states", h.deviceAppsStatesGet, requireScope(users.ScopeDevicesR))
	g.GET("/devices/:uuid/tests", h.deviceTestsList, requireScope(users.ScopeDevicesR))
	g.GET("/devices/:uuid/remote-actions", h.deviceRemoteActions, requireScope(users.ScopeDevicesR))
	g.POST("/devices/:uuid/remote-actions", h.deviceRemoteActionTrigger, requireScope(users.ScopeDevicesRU|users.ScopeUpdatesRU))
	g.GET("/devices/:uuid/tests/:testid", h.deviceTestGet, requireScope(users.ScopeDevicesR))
	g.GET("/devices/:uuid/tests/:testid/:artifact", h.deviceTestArtifact, requireScope(users.ScopeDevicesR))
	g.GET("/devices/:uuid/updates", h.deviceUpdatesList, requireScope(users.ScopeDevicesR))
	g.GET("/devices/:uuid/updates/:id", h.deviceUpdatesGet, requireScope(users.ScopeDevicesR))
	g.PATCH("/devices/:uuid/labels", h.deviceLabelsPatch, requireScope(users.ScopeDevicesRU))
	g.PUT("/devices/:uuid/labels", h.deviceLabelsPut, requireScope(users.ScopeDevicesRU))
	g.GET("/known-labels/devices", h.deviceKnownLabelsGet, requireScope(users.ScopeDevicesR))
	g.GET("/known-labels/device-groups", h.deviceKnownGroupsGet, requireScope(users.ScopeDevicesR))
	upd := g.Group("/updates")
	upd.Use(validateUpdateParams)
	upd.GET("", h.updateList, requireScope(users.ScopeUpdatesR))
	upd.POST("/:tag/:update", h.updateCreate, requireScope(users.ScopeUpdatesRU),
		gzipContentTypeAsContentEncoding, middleware.DecompressWithConfig(middleware.DecompressConfig{
			MaxDecompressedSize: storage.MaxUpdateTarballTotalDiskSize,
		}))
	upd.DELETE("/:update", h.updateDelete, requireScope(users.ScopeUpdatesD))
	upd.GET("/:update/summary", h.updateSummary, requireScope(users.ScopeUpdatesR))
	upd.GET("/:update/query", h.updateQuery, requireScope(users.ScopeUpdatesR))
	upd.GET("/:update/tuf", h.updateGetTuf, requireScope(users.ScopeUpdatesR))
	upd.GET("/:update/tuf/:file", h.updateGetTufFile, requireScope(users.ScopeUpdatesR))
	upd.GET("/:update/rollouts", h.rolloutList, requireScope(users.ScopeUpdatesR))
	upd.GET("/:update/rollouts/:rollout", h.rolloutGet, requireScope(users.ScopeUpdatesR))
	upd.PUT("/:update/rollouts/:rollout", h.rolloutPut, requireScope(users.ScopeUpdatesRU))
	upd.GET("/:update/rollouts/:rollout/summary", h.updateRolloutSummary, requireScope(users.ScopeUpdatesR))
	upd.GET("/:update/rollouts/:rollout/query", h.updateRolloutQuery, requireScope(users.ScopeUpdatesR))
	upd.GET("/:update/rollouts/:rollout/tail", h.rolloutTail, requireScope(users.ScopeUpdatesR))
	upd.GET("/:update/tail", h.updateTail, requireScope(users.ScopeUpdatesR))

	// TUF root metadata. The static "root.json" route returns the latest
	// version; "<n>.root.json" returns a specific version.
	g.GET("/tuf/root.json", h.tufRootLatest, requireScope(users.ScopeUpdatesR))
	g.GET("/tuf/:version", h.tufRootVersion, requireScope(users.ScopeUpdatesR))

	g.GET("/pki/cert", h.pkiCert)
}

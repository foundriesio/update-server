// Copyright (c) Qualcomm Technologies, Inc. and/or its subsidiaries.
// SPDX-License-Identifier: BSD-3-Clause-Clear

package web

import (
	"bytes"
	"fmt"
	"hash/crc64"
	"html/template"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"

	"github.com/labstack/echo/v4"
	"github.com/labstack/echo/v4/middleware"

	"github.com/foundriesio/update-server/auth"
	"github.com/foundriesio/update-server/server"
	"github.com/foundriesio/update-server/server/ui/pagectx"
	"github.com/foundriesio/update-server/server/ui/web/templates"
	"github.com/foundriesio/update-server/storage/users"
)

type handlers struct {
	users       *users.Storage
	provider    auth.Provider
	templates   *template.Template
	styleEtag   string
	branding    Branding
	brandingDir string
	pages       PageBuilder
}

var EchoError = server.EchoError

func RegisterHandlers(e *echo.Echo, storage *users.Storage, authProvider auth.Provider, branding Branding, brandingDir string, pages PageBuilder) {
	h := handlers{
		users:       storage,
		provider:    authProvider,
		templates:   templates.Templates,
		branding:    branding,
		brandingDir: brandingDir,
		pages:       pages,
	}
	var rendered bytes.Buffer
	if err := h.templates.ExecuteTemplate(&rendered, "style.css", branding); err != nil {
		slog.Error("failed to render style.css for etag", "error", err)
	}
	h.styleEtag = fmt.Sprintf("%x", crc64.Checksum(rendered.Bytes(), crc64.MakeTable(crc64.ISO)))

	e.Renderer = h

	e.GET("/", h.index, h.requireSession)

	e.GET("/healthz", func(c echo.Context) error { return c.String(200, "ok") })

	rateLimiter := authProvider.GetRateLimiterMiddleware()
	e.GET("/auth/activate", h.authDevice, h.requireSession)
	e.GET("/auth/confirm-activation", h.authDeviceConfirm, h.requireSession, rateLimiter)
	e.POST("/auth/authorize-activation", h.authDeviceAuthorize, h.requireSession, rateLimiter)
	e.POST("/auth/deny-activation", h.authDeviceDeny, h.requireSession, rateLimiter)

	e.GET("/css/:filename", h.css, middleware.Gzip())
	e.FileFS("/js/aes-ctr.js", "vendor/aes-ctr.js", templates.Assets, middleware.Gzip())
	e.GET("/branding/:filename", h.brandingAsset)
	e.GET("/favicon", h.favicon)

	e.GET(auth.AuthLogoutPath, h.authLogout, h.requireSession)
	e.GET("/configs", h.configsList, h.requireSession, h.requireScope(users.ScopeDevicesR))

	e.GET("/configs/device/:uuid", func(c echo.Context) error {
		return c.Redirect(http.StatusMovedPermanently, "/devices/"+c.Param("uuid")+"/configs")
	})
	e.GET("/configs/device/:uuid/applied", func(c echo.Context) error {
		return c.Redirect(http.StatusMovedPermanently, "/devices/"+c.Param("uuid")+"/applied-configs")
	})
	e.GET("/configs/device/:uuid/apps", func(c echo.Context) error {
		return c.Redirect(http.StatusMovedPermanently, "/devices/"+c.Param("uuid")+"/configs/apps")
	})
	e.GET("/configs/device/:uuid/history", func(c echo.Context) error {
		return c.Redirect(http.StatusMovedPermanently, "/devices/"+c.Param("uuid")+"/configs/history")
	})
	e.PATCH("/configs/global", h.configsGlobalPatch, h.requireSession,
		h.requireScope(users.ScopeDevicesRU|users.ScopeUpdatesRU), auth.CsrfCheck)
	e.DELETE("/configs/global", h.configsGlobalDelete, h.requireSession,
		h.requireScope(users.ScopeDevicesRU|users.ScopeUpdatesRU), auth.CsrfCheck)
	e.GET("/configs/global/history", h.configsGlobalHistory, h.requireSession, h.requireScope(users.ScopeDevicesR))
	e.GET("/configs/group/:name", h.configsGroupItem, h.requireSession, h.requireScope(users.ScopeDevicesR))
	e.PATCH("/configs/group/:name", h.configsGroupItemPatch, h.requireSession,
		h.requireScope(users.ScopeDevicesRU|users.ScopeUpdatesRU), auth.CsrfCheck)
	e.DELETE("/configs/group/:name", h.configsGroupItemDelete, h.requireSession,
		h.requireScope(users.ScopeDevicesRU|users.ScopeUpdatesRU), auth.CsrfCheck)
	e.GET("/devices", h.devicesList, h.requireSession, h.requireScope(users.ScopeDevicesR))
	e.GET("/devices/:uuid", h.devicesGet, h.requireSession, h.requireScope(users.ScopeDevicesR))
	e.GET("/devices/:uuid/apps-states", h.devicesAppsStates, h.requireSession, h.requireScope(users.ScopeDevicesR))
	e.GET("/devices/:uuid/labels", h.devicesLabelsGet, h.requireSession, h.requireScope(users.ScopeDevicesR))
	e.GET("/devices/:uuid/tests", h.devicesTests, h.requireSession, h.requireScope(users.ScopeDevicesR))
	e.POST("/devices/:uuid/remote-actions", h.devicesRemoteActionTrigger, h.requireSession,
		h.requireScope(users.ScopeDevicesRU|users.ScopeUpdatesRU), auth.CsrfCheck)
	e.GET("/devices/:uuid/tests/:testid", h.devicesTestGet, h.requireSession, h.requireScope(users.ScopeDevicesR))
	e.GET("/devices/:uuid/updates", h.devicesUpdatesGet, h.requireSession, h.requireScope(users.ScopeDevicesR))
	e.GET("/devices/:uuid/updates/:update", h.devicesUpdateGet, h.requireSession, h.requireScope(users.ScopeDevicesR))
	e.GET("/pki", h.pki, h.requireSession)
	e.GET("/devices/:uuid/configs", h.configsDeviceItem, h.requireSession, h.requireScope(users.ScopeDevicesR))
	e.PATCH("/devices/:uuid/configs", h.configsDeviceItemPatch, h.requireSession,
		h.requireScope(users.ScopeDevicesRU|users.ScopeUpdatesRU), auth.CsrfCheck)
	e.DELETE("/devices/:uuid/configs", h.configsDeviceItemDelete, h.requireSession,
		h.requireScope(users.ScopeDevicesRU|users.ScopeUpdatesRU), auth.CsrfCheck)
	e.GET("/devices/:uuid/applied-configs", h.configsDeviceItemApplied, h.requireSession, h.requireScope(users.ScopeDevicesR))
	e.GET("/devices/:uuid/configs/apps", h.configsDeviceItemApps, h.requireSession, h.requireScope(users.ScopeDevicesR))
	e.GET("/devices/:uuid/configs/history", h.configsDeviceItemHistory, h.requireSession, h.requireScope(users.ScopeDevicesR))
	e.GET("/settings", h.settings, h.requireSession)
	e.GET("/updates", h.updatesList, h.requireSession, h.requireScope(users.ScopeUpdatesR))
	e.GET("/updates/:name", h.updatesGet, h.requireSession, h.requireScope(users.ScopeUpdatesR))
	e.GET("/updates/:name/tail", h.updatesTail, h.requireSession, h.requireScope(users.ScopeUpdatesR))
	e.GET("/updates/:name/rollouts/:rollout", h.updatesRollout, h.requireSession, h.requireScope(users.ScopeUpdatesR))
	e.GET("/updates/:name/rollouts/:rollout/tail", h.updatesRolloutTail, h.requireSession, h.requireScope(users.ScopeUpdatesR))
	e.GET("/users", h.usersList, h.requireSession, h.requireScope(users.ScopeUsersR))
	e.DELETE("/users/:username", h.userDelete, h.requireSession, h.requireScope(users.ScopeUsersD))
	e.GET("/users/:username/audit-log", h.usersAuditLog, h.requireSession, h.requireScope(users.ScopeUsersR))
	e.POST("/users/:username/tokens", h.userTokenCreate, h.requireSession)
	e.PUT("/users/:username/scopes", h.userScopesUpdate, h.requireSession)
	e.PATCH("/users/:username/tokens/:tokenID", h.settingsTokenUpdate, h.requireSession)
	e.DELETE("/users/:username/tokens/:tokenID", h.userTokenDelete, h.requireSession)
}

type baseCtx = pagectx.Base

func (h handlers) baseCtx(c echo.Context, title, selected string) baseCtx {
	return h.pages.Base(c, title, selected)
}

func (h handlers) Render(w io.Writer, name string, data interface{}, c echo.Context) error {
	return h.templates.ExecuteTemplate(w, name, data)
}

func (h handlers) css(c echo.Context) error {
	if eTag := c.Request().Header.Get("If-None-Match"); eTag == h.styleEtag {
		return c.NoContent(http.StatusNotModified)
	}
	c.Response().Header().Set("ETag", h.styleEtag)
	c.Response().Header().Set("Cache-Control", "public, max-age=3600") // 1 hour in seconds
	c.Response().Header().Set("Content-Type", "text/css")
	return h.Render(c.Response(), c.Param("filename"), h.branding, c)
}

func (h handlers) index(c echo.Context) error {
	return c.Redirect(http.StatusTemporaryRedirect, "/devices")
}

func (h handlers) brandingAsset(c echo.Context) error {
	logo := h.branding.Logo
	if logo == "" || c.Param("filename") != logo || filepath.Base(logo) != logo {
		return echo.ErrNotFound
	}
	return c.File(filepath.Join(h.brandingDir, logo))
}

func (h handlers) favicon(c echo.Context) error {
	// Operator override from disk. Extension + Base already validated at load
	// time; Base re-checked here as defense-in-depth (matches brandingAsset).
	if f := h.branding.Favicon; f != "" && filepath.Base(f) == f {
		p := filepath.Join(h.brandingDir, f)
		if _, err := os.Stat(p); err == nil {
			return c.File(p) // Content-Type by extension + Last-Modified from disk
		}
		// configured file missing → fall through to embedded default
	}
	// Add .ico/legacy links only if a real client needs them — modern browsers
	// all honor the SVG.
	b, err := templates.Assets.ReadFile("favicon.svg")
	if err != nil {
		return echo.ErrNotFound
	}
	c.Response().Header().Set("Cache-Control", "public, max-age=3600")
	return c.Blob(http.StatusOK, "image/svg+xml", b)
}

type navItem = pagectx.NavItem

func (h *handlers) authLogout(c echo.Context) error {
	h.provider.DropSession(c, CtxGetSession(c.Request().Context()))
	return c.Redirect(http.StatusTemporaryRedirect, "/")
}

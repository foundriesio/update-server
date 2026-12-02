// Copyright (c) Qualcomm Technologies, Inc. and/or its subsidiaries.
// SPDX-License-Identifier: BSD-3-Clause-Clear

package web

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"

	"github.com/foundriesio/update-server/auth"
	"github.com/foundriesio/update-server/server/ui/pagectx"
	"github.com/foundriesio/update-server/storage/users"
)

func TestBaseAccountNavItems(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/settings", nil)
	session := &auth.Session{User: &users.User{Username: "operator"}}
	req = req.WithContext(CtxWithSession(req.Context(), session))
	c := echo.New().NewContext(req, httptest.NewRecorder())

	base := NewPageBuilder(Branding{}).Base(c, "Settings", "settings")

	assert.Equal(t, []navItem{
		{Title: "Settings", Href: "/settings", Selected: true},
		{Title: "Log out", Href: auth.AuthLogoutPath},
	}, base.AccountNavItems)
}

func TestBaseAccountNavItemsWithoutSession(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/login", nil)
	c := echo.New().NewContext(req, httptest.NewRecorder())

	base := NewPageBuilder(Branding{}).Base(c, "Login", "")

	assert.Empty(t, base.AccountNavItems)
}

func TestShellLinksBadgeToSettingsAndListsAccountNav(t *testing.T) {
	html := renderSettingsHTML(t, settingsTemplateCtx{
		baseCtx: baseCtx{
			Title:    "Settings",
			User:     &users.User{Username: "operator", Email: "operator@example.test"},
			NavItems: []pagectx.NavItem{{Title: "Devices", Href: "/devices"}},
			AccountNavItems: []pagectx.NavItem{
				{Title: "Settings", Href: "/settings", Selected: true},
				{Title: "Log out", Href: auth.AuthLogoutPath},
			},
		},
	})

	assert.Contains(t, html, `<a href="/settings" class="user-badge" aria-label="Settings" aria-describedby="user-card">O</a>`)
	assert.Contains(t, html, `<div class="user-card" id="user-card" role="tooltip">`)
	assert.Contains(t, html, `<strong class="user-card__name">operator</strong>`)
	assert.Contains(t, html, `<span class="user-card__email">operator@example.test</span>`)
	assert.NotContains(t, html, `title="Logged in as`)
	assert.NotContains(t, html, `details class="dropdown"`)
	assert.Contains(t, html, `<nav class="sidenav-account" aria-label="Account">`)
	assert.Contains(t, html, `<li><a href="/settings" class="active" aria-current="page">Settings</a></li>`)
	assert.Contains(t, html, `<li><a href="/auth/logout" >Log out</a></li>`)
}

func TestShellListsIdentityInSidenav(t *testing.T) {
	html := renderSettingsHTML(t, settingsTemplateCtx{
		baseCtx: baseCtx{
			Title:    "Settings",
			User:     &users.User{Username: "operator", Email: "operator@example.test"},
			NavItems: []pagectx.NavItem{{Title: "Devices", Href: "/devices"}},
		},
	})

	assert.Contains(t, html, `<div class="sidenav-identity">`)
	assert.Contains(t, html, `<strong class="sidenav-identity__name">operator</strong>`)
	assert.Contains(t, html, `<span class="sidenav-identity__email">operator@example.test</span>`)
}

func TestShellMovesGlobalActionsIntoDrawer(t *testing.T) {
	html := renderSettingsHTML(t, settingsTemplateCtx{
		baseCtx: baseCtx{
			Title:    "Settings",
			User:     &users.User{Username: "operator"},
			NavItems: []pagectx.NavItem{{Title: "Devices", Href: "/devices"}},
		},
	})

	assert.Contains(t, html, `<header id="topbar" class="has-drawer">`)
	assert.Contains(t, html, `<nav class="sidenav-global" aria-label="Global actions">`)
	assert.Contains(t, html, `<button type="button" class="sidenav-theme" role="switch" aria-checked="false" data-theme-toggle>Dark mode`)
	assert.Contains(t, html, `target="_blank" rel="noopener">Docs<span class="sr-only"> (opens in new tab)</span>`)
	assert.Contains(t, html, `toggles = document.querySelectorAll('[data-theme-toggle]')`)
}

func TestShellKeepsGlobalActionsInTopbarWithoutDrawer(t *testing.T) {
	html := renderSettingsHTML(t, settingsTemplateCtx{
		baseCtx: baseCtx{Title: "Settings", User: &users.User{Username: "operator"}},
	})

	assert.Contains(t, html, `<header id="topbar">`)
	assert.Contains(t, html, `<nav class="topbar-right" aria-label="Global actions">`)
	assert.NotContains(t, html, `sidenav-global`)
}

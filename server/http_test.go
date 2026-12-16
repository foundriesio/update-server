// Copyright (c) Qualcomm Technologies, Inc. and/or its subsidiaries.
// SPDX-License-Identifier: BSD-3-Clause-Clear

package server

import (
	"bytes"
	"log/slog"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"

	"github.com/foundriesio/update-server/context"
)

// Calls that run in this process take their context from the server of Echo, so it must be the one that serves.
func TestNewServerGivesEchoItsServer(t *testing.T) {
	var logs bytes.Buffer
	e := echo.New()
	NewServer(context.CtxWithLog(context.Background(), slog.New(slog.NewJSONHandler(&logs, nil))), e, "rest-api", "", nil)

	ctx := e.Server.ConnContext(e.Server.BaseContext(nil), nil)
	cid := context.CtxGetConnId(ctx)
	assert.NotEmpty(t, cid)

	context.CtxGetLog(ctx).Info("probe")
	assert.Contains(t, logs.String(), `"server":"rest-api"`)
	assert.Contains(t, logs.String(), `"conn_id":"`+cid+`"`)
}

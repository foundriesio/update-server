// Copyright (c) Qualcomm Technologies, Inc. and/or its subsidiaries.
// SPDX-License-Identifier: BSD-3-Clause-Clear

package context

import (
	"context"
	"log/slog"
)

type (
	Context = context.Context
	ctxKey  int
)

var (
	Background  = context.Background
	WithCancel  = context.WithCancel
	WithTimeout = context.WithTimeout
	WithValue   = context.WithValue
)

const (
	ctxKeyLogger ctxKey = iota
	ctxKeyConnId
)

func CtxGetLog(ctx context.Context) *slog.Logger {
	return ctx.Value(ctxKeyLogger).(*slog.Logger)
}

func CtxWithLog(ctx Context, log *slog.Logger) Context {
	return WithValue(ctx, ctxKeyLogger, log)
}

// CtxWithConnId labels the logger with the id of a client connection and keeps the id, so that a call made on behalf
// of the connection can log under the same id.
func CtxWithConnId(ctx Context, cid string) Context {
	log := CtxGetLog(ctx).With("conn_id", cid)
	return WithValue(CtxWithLog(ctx, log), ctxKeyConnId, cid)
}

// CtxGetConnId returns the id of the client connection, or "" if ctx does not come from one.
func CtxGetConnId(ctx Context) string {
	cid, _ := ctx.Value(ctxKeyConnId).(string)
	return cid
}

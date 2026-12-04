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
	ctxKeyConnLogger
)

func CtxGetLog(ctx context.Context) *slog.Logger {
	return ctx.Value(ctxKeyLogger).(*slog.Logger)
}

func CtxWithLog(ctx Context, log *slog.Logger) Context {
	return WithValue(ctx, ctxKeyLogger, log)
}

// CtxWithConnLog keeps the logger of a client connection as it was before any request attributes were added.
func CtxWithConnLog(ctx Context, log *slog.Logger) Context {
	return WithValue(ctx, ctxKeyConnLogger, log)
}

// CtxGetConnLog returns the logger of the client connection, or nil if ctx does not come from one.
func CtxGetConnLog(ctx Context) *slog.Logger {
	log, _ := ctx.Value(ctxKeyConnLogger).(*slog.Logger)
	return log
}

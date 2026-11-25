// Copyright (c) Qualcomm Technologies, Inc. and/or its subsidiaries.
// SPDX-License-Identifier: BSD-3-Clause-Clear

package api

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"

	"github.com/foundriesio/update-server/storage/users"
)

func TestApiUpdateCreateLargeGzip(t *testing.T) {
	var compressed bytes.Buffer
	gz := gzip.NewWriter(&compressed)
	tw := tar.NewWriter(gz)
	const size = 101 * 1024 * 1024
	require.NoError(t, tw.WriteHeader(&tar.Header{Name: "apps/layer", Mode: 0600, Size: size}))
	block := make([]byte, 1024*1024)
	for i := 0; i < 101; i++ {
		_, err := tw.Write(block)
		require.NoError(t, err)
	}
	targets := `{"signed":{"targets":{"foo":{"custom":{"tags":["main"]}}}}}`
	require.NoError(t, tw.WriteHeader(&tar.Header{Name: "tuf/targets.json", Mode: 0600, Size: int64(len(targets))}))
	_, err := io.WriteString(tw, targets)
	require.NoError(t, err)
	require.NoError(t, tw.Close())
	require.NoError(t, gz.Close())

	for _, encoding := range []string{"content-type", "content-encoding"} {
		t.Run(encoding, func(t *testing.T) {
			tc := NewTestClient(t)
			tc.u.AllowedScopes = users.ScopeUpdatesRU
			headers := []string{"Content-Type", "application/gzip"}
			if encoding == "content-encoding" {
				headers = []string{"Content-Type", "application/x-tar", "Content-Encoding", "gzip"}
			}
			tc.POST("/updates/main/large", http.StatusCreated, bytes.NewReader(compressed.Bytes()), headers...)
			info, err := os.Stat(filepath.Join(tc.fs.Config.UpdatesDir(), "large", "apps", "layer"))
			require.NoError(t, err)
			require.EqualValues(t, size, info.Size())
		})
	}
}

type uploadErrorReader struct{ err error }

func (r uploadErrorReader) Read([]byte) (int, error) { return 0, r.err }

func TestApiUpdateCreateReadError(t *testing.T) {
	for _, tt := range []struct {
		name   string
		err    error
		status int
	}{
		{"size-limit", echo.ErrStatusRequestEntityTooLarge, http.StatusRequestEntityTooLarge},
		{"io-failure", errors.New("disk read failed"), http.StatusInternalServerError},
	} {
		t.Run(tt.name, func(t *testing.T) {
			tc := NewTestClient(t)
			tc.u.AllowedScopes = users.ScopeUpdatesRU
			body := tc.POST("/updates/main/failed", tt.status, uploadErrorReader{tt.err}, "Content-Type", "application/x-tar")
			require.Contains(t, string(body), "failed to save tarball")
			require.Contains(t, string(body), tt.err.Error())
			update, err := tc.api.GetUpdate("failed")
			require.NoError(t, err)
			require.Nil(t, update)
		})
	}
}

func TestApiUpdateCreateOversizedTarEntry(t *testing.T) {
	tc := NewTestClient(t)
	tc.u.AllowedScopes = users.ScopeUpdatesRU
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	// A declared size over the per-file limit must fail before reading its contents.
	require.NoError(t, tw.WriteHeader(&tar.Header{Name: "apps/layer", Mode: 0600, Size: 1<<31 + 1}))
	body := tc.POST("/updates/main/oversized", http.StatusRequestEntityTooLarge, &buf, "Content-Type", "application/x-tar")
	require.Contains(t, string(body), "single decompressed file size")
	update, err := tc.api.GetUpdate("oversized")
	require.NoError(t, err)
	require.Nil(t, update)
}

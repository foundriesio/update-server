// Copyright (c) Qualcomm Technologies, Inc. and/or its subsidiaries.
// SPDX-License-Identifier: BSD-3-Clause-Clear

package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSaveConfigCreatesDirectory(t *testing.T) {
	// A fresh home has no ~/.config yet
	path := filepath.Join(t.TempDir(), ".config", "fiocli.yaml")
	cfg := &Config{
		ActiveContext: "local",
		Contexts:      map[string]Context{"local": {URL: "http://localhost:8080", Token: "secret"}},
	}
	require.NoError(t, SaveConfig(path, cfg))

	info, err := os.Stat(path)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0600), info.Mode().Perm())
	loaded, err := LoadConfig(path)
	require.NoError(t, err)
	require.Equal(t, cfg, loaded)
}

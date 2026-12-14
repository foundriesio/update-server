// Copyright (c) Qualcomm Technologies, Inc. and/or its subsidiaries.
// SPDX-License-Identifier: BSD-3-Clause-Clear

package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSaveConfigCreatesDefaultDirectory(t *testing.T) {
	// A fresh home has no ~/.config yet
	home := t.TempDir()
	t.Setenv("HOME", home)
	cfg := &Config{
		ActiveContext: "local",
		Contexts:      map[string]Context{"local": {URL: "http://localhost:8080", Token: "secret"}},
	}
	require.NoError(t, SaveConfig("", cfg))

	path := filepath.Join(home, ".config", "fiocli.yaml")
	info, err := os.Stat(path)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0600), info.Mode().Perm())
	loaded, err := LoadConfig(path)
	require.NoError(t, err)
	require.Equal(t, cfg, loaded)
}

func TestSaveConfigKeepsGivenDirectory(t *testing.T) {
	// A path given by the user is not created, so a typo fails
	path := filepath.Join(t.TempDir(), "typo", "fiocli.yaml")
	require.Error(t, SaveConfig(path, &Config{}))
	_, err := os.Stat(filepath.Dir(path))
	require.True(t, os.IsNotExist(err))
}

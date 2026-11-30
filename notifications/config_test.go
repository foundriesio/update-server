// Copyright (c) Qualcomm Technologies, Inc. and/or its subsidiaries.
// SPDX-License-Identifier: BSD-3-Clause-Clear

package notifications

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestConfig(t *testing.T) {
	load := func(t *testing.T, input string) (Config, error) {
		t.Helper()
		path := filepath.Join(t.TempDir(), "notifications.json")
		require.NoError(t, os.WriteFile(path, []byte(input), 0600))
		return Load(path)
	}
	c, err := Load(filepath.Join(t.TempDir(), "missing.json"))
	require.NoError(t, err)
	require.Empty(t, c.Endpoints)
	require.Equal(t, 3, c.BatchIntervalSeconds)
	c, err = load(t, `{"Endpoints":[{"Name":"dashboard","URL":"https://example.com/events"}]}`)
	require.NoError(t, err)
	require.Len(t, c.Endpoints, 1)
	require.Equal(t, 3, c.BatchIntervalSeconds)
	require.Equal(t, "5s", c.Endpoints[0].Timeout)
	require.Equal(t, 1000, c.Endpoints[0].QueueDepth)
	require.Equal(t, 5, c.Endpoints[0].Threshold)
	require.Equal(t, "1s", c.Endpoints[0].Backoff)
	encoded, err := json.Marshal(c)
	require.NoError(t, err)
	require.JSONEq(t, `{"BatchIntervalSeconds":3, "Endpoints":[{
  "Name":"dashboard", "URL":"https://example.com/events", "Headers":null,
  "Timeout":"5s", "Threshold":5, "Backoff":"1s", "QueueDepth":1000,
  "Disabled":false
 }]}`, string(encoded))
	c, err = load(t, `{"BatchIntervalSeconds":2}`)
	require.NoError(t, err)
	require.Equal(t, 2, c.BatchIntervalSeconds)
	for _, input := range []string{`null`, `{}`, `{"unknown":1}`} {
		t.Run(input, func(t *testing.T) {
			c, err := load(t, input)
			require.NoError(t, err)
			require.Empty(t, c.Endpoints)
		})
	}
	for _, input := range []string{
		``, `{`, `{} {}`,
		`{"BatchIntervalSeconds":0}`, `{"BatchIntervalSeconds":-1}`,
		`{"BatchIntervalSeconds":"invalid"}`, `{"BatchIntervalSeconds":""}`, `{"BatchIntervalSeconds":1.5}`, `{"BatchIntervalSeconds":9223372037}`,
		`{"Endpoints":[{"Name":"a","URL":"ftp://example.com"}]}`,
		`{"Endpoints":[{"Name":"a","URL":"https://example.com","QueueDepth":0}]}`,
		`{"Endpoints":[{"Name":"a","URL":"https://example.com","Timeout":"-1s"}]}`,
		`{"Endpoints":[{"Name":"a","URL":"https://example.com","Backoff":"bad"}]}`,
		`{"Endpoints":[{"Name":"a","URL":"https://example.com","Headers":{"Authorization":["bad\nvalue"]}}]}`,
		`{"Endpoints":[{"Name":"a","URL":"https://example.com","Headers":{"Content-Type":["text/plain"]}}]}`,
		`{"Endpoints":[{"Name":"a","URL":"https://example.com","extra":true}]}`,
		`{"Endpoints":[{"Name":"a","URL":"https://example.com"},{"Name":"a","URL":"https://example.com"}]}`,
	} {
		t.Run(input, func(t *testing.T) { _, err := load(t, input); require.Error(t, err) })
	}
}

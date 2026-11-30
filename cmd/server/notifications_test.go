// Copyright (c) Qualcomm Technologies, Inc. and/or its subsidiaries.
// SPDX-License-Identifier: BSD-3-Clause-Clear

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/foundriesio/update-server/auth"
	"github.com/foundriesio/update-server/context"
	"github.com/foundriesio/update-server/notifications"
	"github.com/foundriesio/update-server/storage"
	"github.com/foundriesio/update-server/storage/users"
	"github.com/stretchr/testify/require"
)

func TestServeRejectsInvalidNotifications(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, "notifications.json"), []byte(`{"Endpoints":[{"Name":"bad"}]}`), 0600))
	err := (&ServeCmd{}).Run(CommonArgs{DataDir: root})
	require.ErrorContains(t, err, "failed to load notifications")
}

func TestServeNotifications(t *testing.T) {
	received := make(chan notifications.Envelope, 1)
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var envelope notifications.Envelope
		if err := json.NewDecoder(r.Body).Decode(&envelope); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		received <- envelope
		w.WriteHeader(http.StatusNoContent)
	}))
	defer listener.Close()
	log, err := context.InitLogger("error")
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.CtxWithLog(context.Background(), log))
	defer cancel()
	common := CommonArgs{DataDir: t.TempDir(), ctx: ctx}
	require.NoError(t, (&DevServerInitCmd{DnsName: "localhost", AdminPassword: "password"}).Run(common))
	fs, err := storage.NewFs(common.DataDir)
	require.NoError(t, err)
	require.NoError(t, fs.Auth.SaveAuthConfig(storage.AuthConfig{Type: "noauth", NewUserDefaultScopes: users.ScopesAvailable()}))
	require.NoError(t, os.WriteFile(filepath.Join(common.DataDir, "notifications.json"), []byte(fmt.Sprintf(`{"BatchIntervalSeconds":1,"Endpoints":[{"Name":"test","URL":%q}]}`, listener.URL)), 0600))
	ready := make(chan string, 1)
	done := make(chan error, 1)
	server := ServeCmd{UiAddr: "127.0.0.1:0", GatewayAddr: "127.0.0.1:0", startedCb: func(apiAddr, gwAddr string) { ready <- apiAddr }}
	go func() { done <- server.Run(common) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			require.NoError(t, err)
		case <-time.After(10 * time.Second):
			t.Error("server failed to stop")
		}
	})
	var addr string
	select {
	case addr = <-ready:
	case err := <-done:
		done <- err
		t.Fatalf("server failed to start: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("server failed to start")
	}
	req, err := http.NewRequest(http.MethodPut, "http://"+addr+"/v1/configs/factory", strings.NewReader(`{"Reason":"test","Files":{"example":{"Value":"private contents"}}}`))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(&http.Cookie{Name: auth.CsrfCookieName, Value: "test-csrf"})
	req.Header.Set(auth.CsrfHeaderName, "test-csrf")
	client := &http.Client{Timeout: time.Second}
	response, err := client.Do(req)
	require.NoError(t, err)
	require.NoError(t, response.Body.Close())
	require.Equal(t, http.StatusNoContent, response.StatusCode)
	select {
	case envelope := <-received:
		require.Equal(t, 1, envelope.Version)
		require.Len(t, envelope.Events, 1)
		require.Equal(t, "config.updated", envelope.Events[0].Type)
		bytes, err := json.Marshal(envelope)
		require.NoError(t, err)
		require.NotContains(t, string(bytes), "private contents")
	case <-time.After(3 * time.Second):
		t.Fatal("notification not delivered")
	}
}

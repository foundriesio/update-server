// Copyright (c) Qualcomm Technologies, Inc. and/or its subsidiaries.
// SPDX-License-Identifier: BSD-3-Clause-Clear

package api

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/foundriesio/update-server/notifications"
	"github.com/foundriesio/update-server/storage"
	"github.com/foundriesio/update-server/storage/gateway"
	storageTesting "github.com/foundriesio/update-server/storage/testing"
	"github.com/stretchr/testify/require"
)

type eventRecorder struct{ events []notifications.Event }

func (r *eventRecorder) Publish(e notifications.Event) {
	b, err := json.Marshal(e)
	if err != nil {
		panic(err)
	}
	var snapshot notifications.Event
	if err = json.Unmarshal(b, &snapshot); err != nil {
		panic(err)
	}
	r.events = append(r.events, snapshot)
}

func TestAdminNotifications(t *testing.T) {
	root := t.TempDir()
	db, err := storage.NewDb(filepath.Join(root, "db.sqlite"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	fs, err := storage.NewFs(root)
	require.NoError(t, err)
	rec := &eventRecorder{}
	fs.Notifications = rec
	s, err := NewStorage(db, fs)
	require.NoError(t, err)
	gw, err := gateway.NewStorage(db, fs)
	require.NoError(t, err)
	for _, id := range []string{"one", "two", "other"} {
		require.NoError(t, s.DeviceCreate(id, "cert", Labels{"name": id, "group": "fleet"}))
		require.Equal(t, "device.registered", rec.events[len(rec.events)-1].Type)
		d, err := gw.DeviceGet(id)
		require.NoError(t, err)
		tag := "main"
		if id == "other" {
			tag = "other"
		}
		require.NoError(t, d.CheckIn("target", tag, "hash", ""))
	}
	require.Error(t, s.DeviceCreate("one", "cert", nil))
	rec.events = nil
	name := "changed"
	require.NoError(t, s.PatchDeviceLabels(map[string]*string{"name": &name, "group": nil}, []string{"one", "missing"}))
	require.Len(t, rec.events, 1)
	require.Equal(t, "device.labels_updated", rec.events[0].Type)
	require.Equal(t, "one", rec.events[0].Subject.UUID)
	require.Equal(t, map[string]any{"name": "changed"}, rec.events[0].Data.(map[string]any)["labels"])
	// A uniqueness violation must not report any part of the rejected update.
	require.Error(t, s.PatchDeviceLabels(map[string]*string{"name": &name}, []string{"two"}))
	require.Len(t, rec.events, 1)
	rec.events = nil
	assigned, err := s.SetUpdateName("main", "update", []string{"one", "missing"}, []string{"fleet"})
	require.NoError(t, err)
	require.ElementsMatch(t, []string{"one", "two"}, assigned)
	require.Len(t, rec.events, 2)
	for _, e := range rec.events {
		require.Equal(t, "device.update_assigned", e.Type)
		require.Equal(t, "update", e.Data.(map[string]any)["update_name"])
	}
	rec.events = nil
	require.NoError(t, s.CommitRollout("main", "update", "rollout", Rollout{Uuids: []string{"one"}}))
	require.Len(t, rec.events, 1)
	require.Equal(t, "device.update_assigned", rec.events[0].Type)
	rec.events = nil
	d, err := s.DeviceGet("one")
	require.NoError(t, err)
	require.NoError(t, d.Delete())
	require.NoError(t, d.Delete())
	require.Len(t, rec.events, 1)
	require.Equal(t, "device.deleted", rec.events[0].Type)
	changed, err := s.UndenyDevice("one")
	require.NoError(t, err)
	require.True(t, changed)
	changed, err = s.UndenyDevice("one")
	require.NoError(t, err)
	require.False(t, changed)
	require.Len(t, rec.events, 2)
	require.Equal(t, "device.allowed", rec.events[1].Type)
	// A committed denial still matters when filesystem cleanup fails.
	fs.Devices.Close()
	require.Error(t, d.Delete())
	require.Len(t, rec.events, 3)
	require.Equal(t, "device.deleted", rec.events[2].Type)
	require.NoError(t, db.Close())
	require.Error(t, s.DeviceCreate("failed", "cert", nil))
	require.Error(t, s.PatchDeviceLabels(nil, []string{"two"}))
	_, err = s.SetUpdateName("main", "failed", []string{"two"}, nil)
	require.Error(t, err)
	require.Len(t, rec.events, 3)
}

func TestConfigurationNotifications(t *testing.T) {
	root := t.TempDir()
	db, err := storage.NewDb(filepath.Join(root, "db.sqlite"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	fs, err := storage.NewFs(root)
	require.NoError(t, err)
	rec := &eventRecorder{}
	fs.Notifications = rec
	s, err := NewStorage(db, fs)
	require.NoError(t, err)
	const content = `{"secret":{"Value":"password"}}`
	require.NoError(t, s.SaveFactoryConfig(content, "admin", "reason"))
	require.NoError(t, s.SaveGroupConfig("fleet", content, "admin", "reason"))
	require.NoError(t, s.SaveDeviceConfig("one", content, "admin", "reason"))
	gw, err := gateway.NewStorage(db, fs)
	require.NoError(t, err)
	d, err := gw.DeviceCreate("one", "cert")
	require.NoError(t, err)
	require.NoError(t, d.SaveDeviceConfig("reason", content))
	require.Len(t, rec.events, 5)
	for i, scope := range []string{"factory", "group", "device"} {
		require.Equal(t, "config.updated", rec.events[i].Type)
		require.Equal(t, scope, rec.events[i].Data.(map[string]any)["scope"])
	}
	require.Equal(t, "fleet", rec.events[1].Subject.Name)
	require.Equal(t, "one", rec.events[2].Subject.UUID)
	require.Equal(t, "device", rec.events[4].Data.(map[string]any)["created_by"])
	b, err := json.Marshal(rec.events)
	require.NoError(t, err)
	require.NotContains(t, string(b), "password")
	require.NotContains(t, string(b), "secret")
	rec.events = nil
	require.NoError(t, s.UploadConfigs(storageTesting.CreateTarBuffer(t, map[string]string{"factory/.journal": ""})))
	require.Len(t, rec.events, 1)
	require.Equal(t, "config.replaced", rec.events[0].Type)
	require.Error(t, s.UploadConfigs(strings.NewReader("bad archive")))
	require.Len(t, rec.events, 1)
	require.NoError(t, os.WriteFile(filepath.Join(root, "configs", "group"), []byte("block directory"), 0600))
	require.Error(t, s.SaveGroupConfig("fleet", content, "admin", "reason"))
	require.Len(t, rec.events, 1)
}

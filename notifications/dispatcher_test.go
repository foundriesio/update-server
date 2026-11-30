// Copyright (c) Qualcomm Technologies, Inc. and/or its subsidiaries.
// SPDX-License-Identifier: BSD-3-Clause-Clear

package notifications

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func testConfig(t *testing.T, urls ...string) Config {
	t.Helper()
	var endpoints []string
	for i, url := range urls {
		endpoints = append(endpoints, fmt.Sprintf(`{"Name":"e%d","URL":%q,"Timeout":"100ms","Threshold":1,"Backoff":"10ms"}`, i, url))
	}
	cfg := Config{BatchIntervalSeconds: 3600}
	err := json.Unmarshal([]byte(`{"Endpoints":[`+strings.Join(endpoints, ",")+`]}`), &cfg)
	require.NoError(t, err)
	return cfg
}

func stop(t *testing.T, d *Dispatcher) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	d.Shutdown(ctx)
}

func TestDeliveryRetryAndIsolation(t *testing.T) {
	var attempts atomic.Int32
	var mu sync.Mutex
	var bodies [][]byte
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, b)
		mu.Unlock()
		if attempts.Add(1) == 1 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer slow.Close()
	received := make(chan Envelope, 1)
	fast := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer token" || r.Header.Get("Content-Type") != "application/json" || r.Method != http.MethodPost {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var env Envelope
		if json.NewDecoder(r.Body).Decode(&env) != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		received <- env
		w.WriteHeader(http.StatusAccepted)
	}))
	defer fast.Close()
	cfg := testConfig(t, slow.URL, fast.URL)
	cfg.Endpoints[1].Headers = http.Header{"Authorization": []string{"Bearer token"}}
	d, err := New(cfg)
	require.NoError(t, err)
	defer stop(t, d)
	data := map[string]string{"value": "original"}
	event := NewEvent("device.checkin", Subject{Kind: "device", UUID: "abc"}, data)
	d.Publish(event)
	data["value"] = "changed"
	second := NewEvent("device.checkin", Subject{Kind: "device", UUID: "def"}, nil)
	d.Publish(second)
	d.flush()
	select {
	case env := <-received:
		require.Equal(t, 1, env.Version)
		require.Len(t, env.Events, 2)
		require.Equal(t, second.ID, env.Events[1].ID)
		require.Equal(t, event.ID, env.Events[0].ID)
		require.Equal(t, "original", env.Events[0].Data.(map[string]any)["value"])
	case <-time.After(time.Second):
		t.Fatal("healthy endpoint received nothing")
	}
	require.Eventually(t, func() bool { return d.Stats()["e0"].Delivered == 2 }, time.Second, time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	require.Len(t, bodies, 2)
	require.Equal(t, bodies[0], bodies[1])
	require.Equal(t, uint64(1), d.Stats()["e0"].Failures)
}

func TestQueueEviction(t *testing.T) {
	e := &endpoint{config: Endpoint{QueueDepth: 3}, wake: make(chan struct{}, 1)}
	for _, value := range []string{"a", "bb", "ccc", "dddd"} {
		e.enqueue([]byte(value))
	}
	require.Equal(t, [][]byte{[]byte("bb"), []byte("ccc"), []byte("dddd")}, e.queue)
	require.Equal(t, uint64(1), e.stats.Dropped)
	// The worker removes its event from the queue but retains its pending count.
	e.queue = e.queue[1:]
	e.enqueue([]byte("eeeee"))
	require.Equal(t, [][]byte{[]byte("dddd"), []byte("eeeee")}, e.queue)
	require.Equal(t, 3, e.stats.Pending)
	require.Equal(t, uint64(2), e.stats.Dropped)
	single := &endpoint{config: Endpoint{QueueDepth: 1}, stats: Stats{Pending: 1}, wake: make(chan struct{}, 1)}
	single.enqueue([]byte("new"))
	require.Empty(t, single.queue)
	require.Equal(t, 1, single.stats.Pending)
	require.Equal(t, uint64(1), single.stats.Dropped)
}

func TestRedirectTimeoutAndShutdown(t *testing.T) {
	var redirected atomic.Int32
	dest := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { redirected.Add(1) }))
	defer dest.Close()
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, dest.URL, http.StatusFound) }))
	defer redirect.Close()
	hanging := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.Copy(io.Discard, r.Body); <-r.Context().Done() }))
	defer hanging.Close()
	d, err := New(testConfig(t, redirect.URL, hanging.URL))
	require.NoError(t, err)
	d.Publish(NewEvent("test", Subject{}, nil))
	d.flush()
	require.Eventually(t, func() bool { s := d.Stats(); return s["e0"].Failures > 0 && s["e1"].Failures > 0 }, time.Second, time.Millisecond)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	d.Shutdown(ctx)
	require.Zero(t, redirected.Load())
	for _, s := range d.Stats() {
		require.Zero(t, s.Pending)
		require.Equal(t, uint64(1), s.Dropped)
	}
}

func TestConcurrentPublishAndShutdown(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	defer srv.Close()
	cfg := testConfig(t, srv.URL)
	cfg.Endpoints[0].QueueDepth = 2
	d, err := New(cfg)
	require.NoError(t, err)
	var wg sync.WaitGroup
	for range 10 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 100 {
				d.Publish(NewEvent("test", Subject{}, nil))
			}
		}()
	}
	stop(t, d)
	wg.Wait()
	s := d.Stats()["e0"]
	require.Equal(t, uint64(1000), s.Delivered+s.Dropped)
	require.Zero(t, s.Pending)
}

func TestDisabled(t *testing.T) {
	cfg := testConfig(t, "http://localhost:1")
	cfg.Endpoints[0].Disabled = true
	d, err := New(cfg)
	require.NoError(t, err)
	defer stop(t, d)
	d.Publish(NewEvent("test", Subject{}, make(chan int)))
	require.Empty(t, d.Stats())
}

func TestStalledEndpointDoesNotBlockOthers(t *testing.T) {
	started := make(chan struct{}, 1)
	stalled := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		select {
		case started <- struct{}{}:
		default:
		}
		<-r.Context().Done()
	}))
	defer stalled.Close()
	healthy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	defer healthy.Close()
	cfg := testConfig(t, stalled.URL, healthy.URL)
	cfg.Endpoints[0].Timeout = "5s"
	cfg.Endpoints[0].QueueDepth = 2
	d, err := New(cfg)
	require.NoError(t, err)
	defer func() { ctx, cancel := context.WithCancel(context.Background()); cancel(); d.Shutdown(ctx) }()
	d.Publish(NewEvent("first", Subject{}, nil))
	d.flush()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("stalled request never started")
	}
	for range 10 {
		d.Publish(NewEvent("later", Subject{}, nil))
	}
	d.flush()
	require.Eventually(t, func() bool { return d.Stats()["e1"].Delivered == 11 }, time.Second, time.Millisecond)
	require.Equal(t, uint64(9), d.Stats()["e0"].Dropped)
	require.Equal(t, 2, d.Stats()["e0"].Pending)
}

func TestBatchInterval(t *testing.T) {
	requests := make(chan Envelope, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var envelope Envelope
		if err := json.NewDecoder(r.Body).Decode(&envelope); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		requests <- envelope
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	cfg := testConfig(t, srv.URL)
	cfg.BatchIntervalSeconds = 1
	started := time.Now()
	d, err := New(cfg)
	require.NoError(t, err)
	defer stop(t, d)
	d.Publish(NewEvent("test", Subject{}, nil))
	select {
	case batch := <-requests:
		require.GreaterOrEqual(t, time.Since(started), time.Second)
		require.Len(t, batch.Events, 1)
	case <-time.After(3 * time.Second):
		t.Fatal("interval did not flush pending events")
	}
	select {
	case <-requests:
		t.Fatal("empty queue generated a request")
	case <-time.After(1100 * time.Millisecond):
	}
	cfg.BatchIntervalSeconds = -1
	_, err = New(cfg)
	require.Error(t, err)
}

func TestBatchOverflowAndShutdownFlush(t *testing.T) {
	requests := make(chan Envelope, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var envelope Envelope
		if err := json.NewDecoder(r.Body).Decode(&envelope); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		requests <- envelope
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	cfg := testConfig(t, srv.URL)
	cfg.Endpoints[0].QueueDepth = 3
	d, err := New(cfg)
	require.NoError(t, err)
	defer stop(t, d)
	var ids []string
	for range 5 {
		e := NewEvent("test", Subject{}, nil)
		ids = append(ids, e.ID)
		d.Publish(e)
	}
	require.Equal(t, uint64(2), d.Stats()["e0"].Dropped)
	select {
	case <-requests:
		t.Fatal("events sent before interval or shutdown")
	default:
	}
	stop(t, d)
	select {
	case batch := <-requests:
		require.Len(t, batch.Events, 3)
		for i, e := range batch.Events {
			require.Equal(t, ids[i+2], e.ID)
		}
	case <-time.After(time.Second):
		t.Fatal("shutdown did not flush queued batch")
	}
	require.Equal(t, uint64(3), d.Stats()["e0"].Delivered)
	require.Zero(t, d.Stats()["e0"].Pending)
}

func TestInFlightBatchRemainsIntact(t *testing.T) {
	attempts := make(chan []byte, 4)
	release := make(chan struct{})
	var count atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		attempts <- body
		if count.Add(1) == 1 {
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	cfg := testConfig(t, srv.URL)
	cfg.Endpoints[0].Timeout = "5s"
	cfg.Endpoints[0].QueueDepth = 4
	d, err := New(cfg)
	require.NoError(t, err)
	defer func() { ctx, cancel := context.WithCancel(context.Background()); cancel(); d.Shutdown(ctx) }()
	for range 3 {
		d.Publish(NewEvent("first", Subject{}, nil))
	}
	d.flush()
	var first []byte
	select {
	case first = <-attempts:
	case <-time.After(time.Second):
		t.Fatal("first batch missing")
	}
	for range 3 {
		d.Publish(NewEvent("later", Subject{}, nil))
	}
	require.Equal(t, 4, d.Stats()["e0"].Pending)
	require.Equal(t, uint64(2), d.Stats()["e0"].Dropped)
	close(release)
	select {
	case retry := <-attempts:
		require.Equal(t, first, retry)
	case <-time.After(time.Second):
		t.Fatal("batch was not retried")
	}
	require.Eventually(t, func() bool { return d.Stats()["e0"].Delivered == 3 }, time.Second, time.Millisecond)
	require.Equal(t, 1, d.Stats()["e0"].Pending)
	select {
	case <-attempts:
		t.Fatal("new events sent without another flush")
	default:
	}
	d.flush()
	select {
	case body := <-attempts:
		var batch Envelope
		require.NoError(t, json.Unmarshal(body, &batch))
		require.Len(t, batch.Events, 1)
		require.Equal(t, "later", batch.Events[0].Type)
	case <-time.After(time.Second):
		t.Fatal("next batch missing")
	}
}

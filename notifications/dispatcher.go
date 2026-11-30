// Copyright (c) Qualcomm Technologies, Inc. and/or its subsidiaries.
// SPDX-License-Identifier: BSD-3-Clause-Clear

package notifications

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"sync"
	"time"
)

type Stats struct {
	Pending   int
	Delivered uint64
	Failures  uint64
	Dropped   uint64
}

type endpoint struct {
	config  Endpoint
	client  *http.Client
	backoff time.Duration
	mu      sync.Mutex
	queue   [][]byte
	closing bool
	stats   Stats
	wake    chan struct{}
}

type Dispatcher struct {
	endpoints   []*endpoint
	ctx         context.Context
	cancel      context.CancelFunc
	done        chan struct{}
	monitorDone chan struct{}
}

func New(cfg Config) (*Dispatcher, error) {
	if cfg.BatchIntervalSeconds == 0 {
		cfg.BatchIntervalSeconds = defaultBatchIntervalSeconds
	}
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	d := &Dispatcher{ctx: ctx, cancel: cancel, done: make(chan struct{}), monitorDone: make(chan struct{})}
	var wg sync.WaitGroup
	for _, conf := range cfg.Endpoints {
		if conf.Disabled {
			continue
		}
		conf.Headers = conf.Headers.Clone()
		timeout, _ := time.ParseDuration(conf.Timeout)
		backoff, _ := time.ParseDuration(conf.Backoff)
		e := &endpoint{config: conf, backoff: backoff, wake: make(chan struct{}, 1), client: &http.Client{
			Timeout:       timeout,
			Transport:     http.DefaultTransport.(*http.Transport).Clone(),
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}}
		d.endpoints = append(d.endpoints, e)
		wg.Add(1)
		go func() { defer wg.Done(); e.run(ctx) }()
	}
	go func() { wg.Wait(); close(d.done) }()
	go d.monitor(time.Duration(cfg.BatchIntervalSeconds) * time.Second)
	return d, nil
}

func (d *Dispatcher) Publish(event Event) {
	if len(d.endpoints) == 0 {
		return
	}
	payload, err := json.Marshal(event)
	if err != nil {
		slog.Error("Unable to encode notification", "type", event.Type)
		return
	}
	for _, e := range d.endpoints {
		e.enqueue(payload)
	}
}

func (e *endpoint) notify() {
	select {
	case e.wake <- struct{}{}:
	default:
	}
}

func (e *endpoint) enqueue(payload []byte) {
	e.mu.Lock()
	defer e.mu.Unlock()
	drop := func() { e.stats.Dropped++ }
	if e.closing {
		drop()
		return
	}
	for len(e.queue) > 0 && e.stats.Pending >= e.config.QueueDepth {
		e.queue[0] = nil
		e.queue = e.queue[1:]
		e.stats.Pending--
		drop()
	}
	if e.stats.Pending >= e.config.QueueDepth {
		drop()
		return
	}
	e.queue = append(e.queue, payload)
	e.stats.Pending++
}

func (e *endpoint) run(ctx context.Context) {
	defer e.client.CloseIdleConnections()
	for {
		select {
		case <-ctx.Done():
			return
		case <-e.wake:
		}
		e.mu.Lock()
		batch := e.queue
		e.queue = nil
		closing := e.closing
		e.mu.Unlock()
		if len(batch) > 0 {
			if !e.deliver(ctx, encodeBatch(batch)) {
				return
			}
			e.mu.Lock()
			e.stats.Pending -= len(batch)
			e.stats.Delivered += uint64(len(batch))
			e.mu.Unlock()
		}
		if closing {
			return
		}
	}
}

func encodeBatch(events [][]byte) []byte {
	// Events are already serialized snapshots; preserve their bytes across retries.
	payload := []byte(`{"version":1,"events":[`)
	for i, event := range events {
		if i > 0 {
			payload = append(payload, ',')
		}
		payload = append(payload, event...)
	}
	return append(payload, ']', '}')
}

func (d *Dispatcher) flush() {
	for _, e := range d.endpoints {
		e.notify()
	}
}

func (e *endpoint) deliver(ctx context.Context, payload []byte) bool {
	failures := 0
	for {
		if ctx.Err() != nil {
			return false
		}
		status, ok := e.send(ctx, payload)
		if ctx.Err() != nil {
			return false
		}
		if ok {
			if failures > 0 {
				slog.Info("Notification endpoint recovered", "endpoint", e.config.Name)
			}
			return true
		}
		e.mu.Lock()
		e.stats.Failures++
		e.mu.Unlock()
		failures++
		if failures == 1 || failures == e.config.Threshold {
			slog.Warn("Notification delivery failed", "endpoint", e.config.Name, "status", status, "attempts", failures)
		}
		if failures >= e.config.Threshold {
			timer := time.NewTimer(e.backoff)
			select {
			case <-ctx.Done():
				timer.Stop()
				return false
			case <-timer.C:
			}
		}
	}
}

func (e *endpoint) send(ctx context.Context, payload []byte) (int, bool) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, e.config.URL, bytes.NewReader(payload))
	if err != nil {
		return 0, false
	}
	req.Header = e.config.Headers.Clone()
	if req.Header == nil {
		req.Header = make(http.Header)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := e.client.Do(req)
	if err != nil {
		return 0, false
	}
	// Bound work on response bodies; only the status acknowledges delivery.
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()
	return resp.StatusCode, resp.StatusCode >= 200 && resp.StatusCode < 300
}

func (d *Dispatcher) Stats() map[string]Stats {
	result := make(map[string]Stats, len(d.endpoints))
	for _, e := range d.endpoints {
		e.mu.Lock()
		result[e.config.Name] = e.stats
		e.mu.Unlock()
	}
	return result
}

func (d *Dispatcher) monitor(interval time.Duration) {
	batches := time.NewTicker(interval)
	defer batches.Stop()
	defer close(d.monitorDone)
	timer := time.NewTicker(time.Minute)
	defer timer.Stop()
	for {
		select {
		case <-d.ctx.Done():
			return
		case <-timer.C:
			d.report()
		case <-batches.C:
			d.flush()
		}
	}
}

func (d *Dispatcher) report() {
	for name, stats := range d.Stats() {
		slog.Info("Notification endpoint summary", "endpoint", name, "pending", stats.Pending, "delivered", stats.Delivered, "failures", stats.Failures, "dropped", stats.Dropped)
	}
}

// Shutdown drains until ctx expires, then cancels deliveries and counts losses.
func (d *Dispatcher) Shutdown(ctx context.Context) {
	for _, e := range d.endpoints {
		e.mu.Lock()
		e.closing = true
		e.mu.Unlock()
		e.notify()
	}
	select {
	case <-d.done:
	case <-ctx.Done():
	}
	d.cancel()
	<-d.done
	<-d.monitorDone
	for _, e := range d.endpoints {
		e.mu.Lock()
		if e.stats.Pending > 0 {
			e.stats.Dropped += uint64(e.stats.Pending)
		}
		e.stats.Pending = 0
		e.queue = nil
		e.mu.Unlock()
	}
	d.report()
}

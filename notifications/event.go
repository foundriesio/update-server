// Copyright (c) Qualcomm Technologies, Inc. and/or its subsidiaries.
// SPDX-License-Identifier: BSD-3-Clause-Clear

package notifications

import (
	"crypto/rand"
	"time"
)

type Subject struct {
	Kind string `json:"kind"`
	UUID string `json:"uuid,omitempty"`
	Name string `json:"name,omitempty"`
}

type Event struct {
	ID        string    `json:"id"`
	Timestamp time.Time `json:"timestamp"`
	Type      string    `json:"type"`
	Subject   Subject   `json:"subject"`
	Data      any       `json:"data"`
}

type Envelope struct {
	Version int     `json:"version"`
	Events  []Event `json:"events"`
}

// Publish must snapshot mutable data before returning to the caller.
type Publisher interface{ Publish(Event) }

func NewEvent(kind string, subject Subject, data any) Event {
	return Event{ID: rand.Text(), Timestamp: time.Now().UTC(), Type: kind, Subject: subject, Data: data}
}

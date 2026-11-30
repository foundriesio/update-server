// Copyright (c) Qualcomm Technologies, Inc. and/or its subsidiaries.
// SPDX-License-Identifier: BSD-3-Clause-Clear

package notifications

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"golang.org/x/net/http/httpguts"
)

const defaultBatchIntervalSeconds = 3

type Config struct {
	BatchIntervalSeconds int
	Endpoints            []Endpoint
}

type Endpoint struct {
	Name       string
	URL        string
	Headers    http.Header
	Timeout    string
	Threshold  int
	Backoff    string
	QueueDepth int
	Disabled   bool
}

func (e *Endpoint) UnmarshalJSON(data []byte) error {
	type plain Endpoint
	p := plain{Timeout: "5s", Threshold: 5, Backoff: "1s", QueueDepth: 1000}
	dec := json.NewDecoder(strings.NewReader(string(data)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return err
	}
	*e = Endpoint(p)
	return nil
}

func Load(path string) (Config, error) {
	parsed := Config{BatchIntervalSeconds: defaultBatchIntervalSeconds}
	data, err := os.ReadFile(path) // #nosec G304 -- The operator selects this configuration file through --datadir.
	if errors.Is(err, os.ErrNotExist) {
		return parsed, nil
	}
	if err != nil {
		return Config{}, err
	}

	if err := json.Unmarshal(data, &parsed); err != nil {
		return Config{}, err
	}
	return parsed, parsed.validate()
}

func (c Config) validate() error {
	if c.BatchIntervalSeconds <= 0 || int64(c.BatchIntervalSeconds) > math.MaxInt64/int64(time.Second) {
		return fmt.Errorf("invalid BatchIntervalSeconds %d", c.BatchIntervalSeconds)
	}
	names := make(map[string]bool)
	for _, e := range c.Endpoints {
		if strings.TrimSpace(e.Name) == "" || names[e.Name] {
			return fmt.Errorf("endpoint name must be nonempty and unique: %q", e.Name)
		}
		names[e.Name] = true
		u, err := url.Parse(e.URL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
			return fmt.Errorf("endpoint %q: invalid HTTP(S) URL", e.Name)
		}
		for _, value := range []string{e.Timeout, e.Backoff} {
			d, err := time.ParseDuration(value)
			if err != nil || d <= 0 {
				return fmt.Errorf("endpoint %q: invalid positive duration %q", e.Name, value)
			}
		}
		if e.Threshold <= 0 || e.QueueDepth <= 0 {
			return fmt.Errorf("endpoint %q: limits must be positive", e.Name)
		}
		for k, vs := range e.Headers {
			if !httpguts.ValidHeaderFieldName(k) {
				return fmt.Errorf("endpoint %q: invalid header name", e.Name)
			}
			switch strings.ToLower(k) {
			case "content-type", "content-length", "transfer-encoding", "host":
				return fmt.Errorf("endpoint %q: reserved header %q", e.Name, k)
			}
			for _, v := range vs {
				if !httpguts.ValidHeaderFieldValue(v) {
					return fmt.Errorf("endpoint %q: invalid header value", e.Name)
				}
			}
		}
	}
	return nil
}

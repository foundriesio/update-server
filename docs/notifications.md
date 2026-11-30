# Webhook Notifications

The update server can send device reports and administrative changes to
HTTP endpoints. These events can be used to help build out things like
custom monitoring or fleet dashboards in a way that doesn't require
constant polling of the update server's REST APIs. Notifications are 
optional and run inside the server process.

## Configuration

Create `notifications.json` in the directory selected by `--datadir`, then
restart `fioserver serve`:

```json
{
  "BatchIntervalSeconds": 3,
  "Endpoints": [
    {
      "Name": "dashboard",
      "URL": "http://127.0.0.1:9000/events",
      "Headers": {
        "Authorization": ["Bearer local-demo"]
      },
      "Timeout": "5s",
      "Threshold": 5,
      "Backoff": "1s",
      "QueueDepth": 1000,
      "Disabled": false
    }
  ]
}
```

`BatchIntervalSeconds` sets the shared batching interval in whole seconds for
all endpoints and defaults to `3`. `Name` and `URL` are required for each
endpoint. Names must be unique and URLs must use HTTP or HTTPS. The other
settings default to the values above, except that `Headers` defaults to empty.
Timeout and backoff use Go duration syntax, such as `500ms` or `5s`. Batch
interval, timeout, backoff, threshold, and queue depth must be positive.

Each endpoint receives every event, with its own queue and
retry worker. `Disabled` skips an endpoint without removing its configuration.
Missing configuration or an empty endpoint list disables notifications. Invalid
configuration prevents startup, including invalid settings on disabled
endpoints. Configuration changes take effect after restarting the server.

Header values are arrays of strings. `Content-Type`, `Content-Length`,
`Transfer-Encoding`, and `Host` are reserved. HTTPS uses the system trust store;
there is no notification-specific TLS or client-certificate configuration.

## Event Format

Each request has `Content-Type: application/json` and a versioned envelope:

```json
{
  "version": 1,
  "events": [
    {
      "id": "unique-event-id",
      "timestamp": "2026-11-30T18:00:00Z",
      "type": "device.checkin",
      "subject": {"kind": "device", "uuid": "device-uuid"},
      "data": {
        "last_seen": 1796061600,
        "target_name": "target",
        "tag": "production",
        "ostree_hash": "hash",
        "docker_apps": "app"
      }
    }
  ]
}
```

Each request contains one or more events. Receivers should process the entire
array and ignore unfamiliar fields and event types. `timestamp` is the server's
UTC RFC3339 timestamp, with fractional seconds when available. Device timestamps
remain in report data. Individual event IDs and data stay unchanged across
retries and endpoints; batch grouping can differ between endpoints.

| Type | Subject | Data and Trigger |
| --- | --- | --- |
| `device.registered` | Device UUID | Successful creation; `source` is `api` or `gateway`. API creation includes `labels`. |
| `device.checkin` | Device UUID | Persisted `last_seen`, `target_name`, `tag`, `ostree_hash`, and `docker_apps`. Unchanged check-ins within 60 seconds are suppressed. |
| `device.ota_event` | Device UUID | The stored update report: `id`, `deviceTime`, `event`, and `eventType`. Includes download/install progress and server-generated certificate-rotation reports. |
| `device.apps_state` | Device UUID | The stored app report: `deviceTime`, `ostree`, and `apps`, including service details. |
| `device.config_served` | Device UUID | `applied_at` and `audit_trail` from the saved served-config record. This is not a device acknowledgment. |
| `device.certificate_rotated` | Device UUID | `old_fingerprint` and `new_fingerprint`, lowercase hexadecimal SHA-256 hashes of DER certificates. |
| `device.deleted` | Device UUID | Empty data; the device entered the denied state. Filesystem cleanup may still fail separately. |
| `device.allowed` | Device UUID | Empty data; the device left the denied state. |
| `device.labels_updated` | Device UUID | Resulting `labels`, including name/group where present. One event per affected device. |
| `device.update_assigned` | Device UUID | `tag` and `update_name`, including assignments made through rollouts. One event per affected device. |
| `config.updated` | Configuration scope | `scope` (`factory`, `group`, or `device`), `created_by`, and `reason`. |
| `config.replaced` | All configuration | `scope: "all"`, with empty `created_by` and `reason`; a successful bulk upload replaced the configuration tree. |

Device subjects use `kind: "device"` and `uuid`. Configuration subjects use
`kind: "config"`, plus `name` for a group or `uuid` for a device. Factory and
bulk configuration events omit both identifiers. A factory/group config change
produces one scoped event, rather than an event for each affected device.

Configuration contents, certificate PEM, and authentication credentials are not
added to notifications. OTA details and app-state reports retain their supplied
contents, including service logs. A successful label or assignment operation can
produce an event even when the submitted values match the stored values.

## Delivery and Recovery

Every `BatchIntervalSeconds` seconds, the server signals each endpoint to send
its waiting events as one batch. Empty queues generate no requests. Endpoints
deliver independently and serially. While an endpoint is busy, timer signals
coalesce; after its current batch succeeds, a pending signal allows it to send
the next batch.

A 2xx response acknowledges the entire batch. Redirects are not followed. Other
statuses and transport failures retry the exact same envelope. After `Threshold`
consecutive failures, the worker waits `Backoff` between attempts until delivery
succeeds. There is no retry-attempt limit. One endpoint's failure does not delay
another endpoint or a device/API request. Receivers should deduplicate
individual event IDs if they processed part of a batch before failing.

`QueueDepth` limits pending events per endpoint, including every event in the
in-flight batch. It defaults to 1000 and counts events, not batches. When a
queue fills, the oldest waiting event is discarded to admit a recent event. In-
flight events cannot be evicted. If the in-flight batch occupies every slot, new
events are discarded until that batch is acknowledged. Payload sizes do not
affect queue admission.

Shutdown flushes waiting events immediately, without waiting for the next batch
interval, and allows up to five seconds for delivery.

> [!IMPORTANT]
> Delivery is best effort. Pending events are lost on restart, queue overflow,
> or shutdown after its five-second drain period. Retries may duplicate events,
> and concurrent operations have no guaranteed global ordering. There is no
> replay API or durable event history for subscribers.

Deduplicate deliveries by event ID. Build initial state through the REST API and
reconcile after server or subscriber outages. Use REST to resolve stale or
ambiguous changes, or to fetch configuration contents. A notification means its
underlying state was saved; later cleanup steps can still fail. The event stream
is not a transaction log or an offline-device detector.

The server logs delivery failures and recovery by endpoint name. Every minute,
and at shutdown, it logs pending events, delivered events, failed HTTP attempts,
and cumulative drops. These summaries exclude URLs, headers, and payloads.
Monitor pending counts and drops to detect a stalled subscriber.

## Local Receiver Example

Run this receiver on the same host as the server, using the configuration above.
It acknowledges after printing event identities. It is a local delivery test; a
dashboard should persist its processing result before acknowledging.

```python
from http.server import BaseHTTPRequestHandler, HTTPServer
import json


class Receiver(BaseHTTPRequestHandler):
    def do_POST(self):
        if self.headers.get("Authorization") != "Bearer local-demo":
            self.send_error(401)
            return
        envelope = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        for event in envelope["events"]:
            evt = json.dumps(event, indent=2)
            print(evt, flush=True)
        self.send_response(204)
        self.end_headers()


HTTPServer(("127.0.0.1", 9000), Receiver).serve_forever()
```

Save the snippet as `receiver.py`, run `python3 receiver.py`, and restart the
update server with `notifications.json` present. Change a device label or a
configuration through the REST API or UI to observe an event.

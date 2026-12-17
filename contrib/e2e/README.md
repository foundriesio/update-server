# End-to-end tests

This directory contains an end-to-end (e2e) test suite that exercises a real
`update-server` together with a real device client (`fioup`). Unlike the unit
tests, these tests stand up the actual server binary, register a real device,
and drive genuine update, config, and remote-action flows through both the
`fiocli` CLI and the web UI.

## What gets run

Each test session wires together three moving parts:

- **update-server** — the `fioserver` binary, built from this repo, started with
  a freshly generated PKI and a temporary data directory. It listens on
  `:8080` (web UI + user API) and `:8443` (device API).
- **fioup device** — a privileged `docker:dind` container (see
  `Dockerfile.fioup`) with the [`fioup`](https://github.com/foundriesio/fioup)
  client pre-installed. It plays the role of a real device: it checks in,
  applies configs, runs remote actions, and installs compose-app updates.
  The image builds the fioup release that `FIOUP_REF` in `Dockerfile.fioup`
  names; to test another one, pass it to make, as in
  `make clean run FIOUP_REF=main`.
- **fiocli / Playwright** — the `fiocli` CLI (built from this repo) and a
  headless Chromium browser drive the server the way an operator would.

The container runs in its own network namespace with
`--add-host=update-server:host-gateway`, so the `update-server` DNS name inside
the container resolves back to the server running on the host.

## Requirements

The following tools must be available on the host:

- `docker` (with permission to run privileged containers)
- `openssl`
- `python3` with `venv`
- `make`, `git`, `curl`, `dpkg-deb`, and a Go toolchain (to build `fioserver` / `fiocli`)

`make build` provisions everything else — the `fioup-e2e` image, the server and
CLI binaries, `composectl`, a Python virtualenv, and Playwright's Chromium.

## Running the tests

From this directory:

```
make run
```

This builds any missing dependencies and then runs each test module in turn.
Build artifacts are cached under `.cache/` (which is git-ignored), so
subsequent runs only rebuild what changed.

To build the dependencies without running the tests:

```
make build
```

To run an individual test module against an already-built environment, use the
virtualenv's pytest directly:

```
.cache/venv/bin/pytest -s -v test_e2e_update_flow.py
```

To start fresh (remove all cached binaries, the venv, and the update artifact):

```
make clean
```

## aktualizr-lite tests

`test_e2e_aklite_update_flow.py` drives a real `aktualizr-lite` client (instead
of `fioup`) through the same update flow, exercising both the built-in libostree
pull and the `fiopull` helper. These are kept out of the default `make build` /
`make run` because they require a local
[`aktualizr-lite`](https://github.com/foundriesio/aktualizr-lite) checkout and
build the client (and `fiopull`) from source in a container.

Point `AKLITE_REPO` at your checkout (it defaults to a sibling `aktualizr-lite`
directory) and run:

```
make aklite-run
```

or build the image without running the tests:

```
make aklite-build
```

## The tests

| Module | What it covers |
| --- | --- |
| `test_connection.py` | Sanity: a device checks in and appears in the server; `fio-device-register`-style registration, with an API token and with the OAuth device flow approved by `fiocli devices approve`. |
| `test_fiocli.py` | `fiocli devices list/show`; pushing a config and confirming `fioup` applies it on the device. |
| `test_remote_actions.py` | `fioup run-and-report`; verifying the result via CLI and the web UI, plus artifact download. The remote actions fioup reports, and running one triggered with `fiocli devices triggers run`. |
| `test_updates.py` | Uploading an OTA update artifact and finding it in `updates list`. |
| `test_pki.py` | `fiocli pki show` and the `/pki` web page report the same root CA, device CA, and TLS certs. |
| `test_webui.py` | Web UI smoke tests and device-table rendering. |
| `test_login.py` | Local username/password login: page render, invalid-credential error, and successful-login redirect/cookie. |
| `test_webui_settings.py` | Creating an API token via the settings dialog and checking the audit log. |
| `test_oauth2_login.py` | OAuth2 device-flow login against a dedicated local-auth server: authorize, deny, and scope-mismatch paths (fiocli login and mimic fio-device-register). |
| `test_e2e_update_flow.py` | Full flow: upload an update, create a rollout, install on the device, and verify events plus the running container. |

## How the fixtures fit together

The shared fixtures live in `conftest.py` and are session-scoped, so the server
and device are set up once per run:

- `update_server` — generates PKI (`add_device.sh` signs a device cert against
  the generated device CA), initializes TUF and test-mode auth, and starts
  `fioserver serve`, yielding its data directory.
- `update_server_local_auth` — a separate `fioserver` instance (own PKI/TUF,
  no device registration) initialized with local username/password auth and
  a seeded `admin`/`admin` user, for `test_login.py`'s login-flow coverage.
- `fioup_device` / `docker` — launch the `fioup` container and wait for its
  inner `dockerd` to be ready.
- `registered_device` — copies the generated device credentials plus a
  `sota.toml` into the container and runs `fioup check` so the device shows up
  on the server.
- `fiocli` / `fiocli_tail` — a logged-in `fiocli` caller, and a variant that
  tails a command in the background.
- `sample_update` — pulls a sample compose-app (`shellhttpd`) with `composectl`
  to use as the update payload; cached across runs.

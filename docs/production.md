# Production Guide

A production deployment needs three things beyond running the binary: TLS in
front of the UI, a copy of the server's secrets that survives losing the host,
and backups of its data. The Terraform recipes set up all three. This page
explains what they do, so the same can be done on any other platform.

## Deploying With Terraform

Terraform is our tested and recommended way to deploy to production.

[contrib/terraform/aws](../contrib/terraform/aws) and
[contrib/terraform/gcp](../contrib/terraform/gcp) have Packer and Terraform
recipes that automate a single-instance deployment: an image holding the
release binary, a persistent data volume with daily snapshots, and the
irreplaceable secrets escrowed in the cloud's secret manager so a replacement
instance keeps the same identity.

The AWS recipe offers the choice to use AWS for load balancing or expose the
VM directly to internet facing traffic.

## Deploying Manually

### Enabling TLS

The "UI port", default 8080, serves unencrypted HTTP communications.
When exposing this service to the internet, you will need to secure it
with TLS. The recommended way for doing this is with a reverse proxy
handling the TLS termination. Any reverse proxy or load balancer that
terminates TLS works; the Caddy section below is one example.

### Example: Caddy Reverse Proxy

The [Caddy](https://caddyserver.com) project provides an easy-to-use
reverse proxy with built-in [Let's Encrypt](https://letsencrypt.org/)
support.

A simple Caddyfile can function as a TLS terminated reverse proxy with:

```
# ./caddy/Caddyfile
dg.example.com {
    reverse_proxy update-server:8080
}
```

A Docker Compose deployment could be done with:

```
# docker-compose.yml
services:
  webserver:
    image: caddy:alpine
    volumes:
      - ./caddy/Caddyfile:/etc/caddy/Caddyfile
      - ./caddy/data:/data
      - ./caddy/config:/config
    ports:
      - 80:80
      - 443:443
    depends_on:
      - dg
  dg:
    image: <your update server container>
    command:
      - --datadir=/data
      - serve
    volumes:
      - ./data:/data
```

### Trusting a Proxy on a Public Address

The UI builds the URLs it displays from the scheme of the request: the API
URLs on the Settings page and the verification URI of the OAuth2 device
flow. Behind a TLS-terminating proxy the scheme comes from
`X-Forwarded-Proto`, but only when the proxy connects from a loopback,
link-local or private address. A proxy on a public address, such as a Google
Cloud external HTTPS load balancer, is not trusted by default, so the UI
displays `http://` URLs.

To fix that, pass the ranges the proxy connects from to `serve`. The ranges
below belong to the Google Cloud external HTTPS load balancer, so on GCP you
can run this as it is:

```
fioserver --datadir /data serve --trusted-proxies 35.191.0.0/16 130.211.0.0/22
```

On any other platform, do not copy these values. Use the ranges your own proxy
connects from instead. If it connects from a private address, as an AWS
Application Load Balancer does, you need no flag at all.

`FIOSERVER_TRUSTED_PROXIES` takes the same ranges as a comma-separated list.
The flag takes precedence.

> [!WARNING]
> List only ranges that belong to your proxy, and only when the proxy sets
> `X-Forwarded-Proto` itself instead of passing on the client's value. A
> client that can reach the UI from a listed range can choose the scheme of
> the URLs it is shown.

## Secrets

The server has an identity that cannot be regenerated: the device PKI, the TUF
keys, and the HMAC secret that encrypts those keys at rest. Enrolled devices
trust that identity, so a server that starts with new keys orphans every
device. These make up the identity:

- `<datadir>/auth/hmac.secret`
- `<datadir>/certs/`: `root.key`, `root.crt`, `device-ca.key`,
  `device-ca.crt`, `cas.pem`, `tls.key` and `tls.pem`
- `<datadir>/tuf/`: the four role keys in `keys/`, the `<version>.root.json`
  files, and `default/`

> [!IMPORTANT]
> Keep a copy of the whole of `certs/` and `tuf/`, not only the root keys.
> Devices authenticate against `certs/cas.pem` and `certs/device-ca.crt`, the
> TUF metadata chain must match the keys, and `pki-init` refuses to run when
> any certificate file already exists, so a partial `certs/` cannot be
> rebuilt. If any file is lost it CANNOT be recovered, and you will
> permanently lose the ability to manage your devices.

### How the Terraform Recipes Store Them

`scripts/init-secrets.sh` creates the identity on your machine, before the
instance exists. It runs `auth-init`, `pki-init` and `tuf-init` with a
`fioserver` binary matching the deployed version in a temporary directory,
then escrows the result in the cloud's secret manager and removes the
directory. Four secrets are written:

- `hmac-secret` — `auth/hmac.secret`
- `certs-archive` — a gzipped tar of `certs/`
- `tuf-archive` — a gzipped tar of `tuf/`
- `auth-config` — `auth/auth-config.json`, the file passed with
  `--auth-config-json`

Terraform never creates or writes these secrets. It only looks them up, so
`terraform apply` fails at once if the script has not run, and no key material
enters the Terraform state. The instance's IAM role (AWS) or service account
(GCP) can read exactly these four secrets and write none of them.

On every boot the instance runs `fioserver-bootstrap`. If the data volume
already holds `tuf/keys/root.key` and `auth/hmac.secret`, it changes nothing.
If the volume is empty, it restores the four secrets from the escrow
byte-for-byte. It never generates keys itself: with neither a provisioned
volume nor an escrow, it fails.

Without Terraform, keep an off-server copy of the same files. On a replacement
server, restore them into the empty datadir instead of running `pki-init` and
`tuf-init` again, which would create a new identity.

## Backups

The escrow preserves the server's identity, not its data. The data is the rest
of the datadir: `db.sqlite`, which holds devices, users, updates and sessions,
and the `audit`, `configs`, `devices` and `updates` directories.

The Terraform recipes keep the datadir on its own volume, separate from the
boot disk, so replacing the instance keeps it. The volume is snapshotted every
24 hours, and snapshots older than `snapshot_retention_days` (60 by default)
are deleted. On AWS a Data Lifecycle Manager policy selects the volume by its
`fioserver-backup` tag. On GCP a snapshot schedule is attached to the disk,
and its snapshots are kept if the disk is deleted.

`terraform destroy` deletes the data volume, deliberately: `prevent_destroy`
would make `destroy` fail and strand the volume. The snapshots and the escrow
are the recovery path. Both READMEs have the step-by-step restore runbooks.

> [!NOTE]
> Snapshots are crash-consistent, not application-consistent. SQLite in WAL
> mode recovers from them in practice, but running `sqlite3 .backup` before
> the snapshot, or replicating with [Litestream](https://litestream.io/) as
> described below, is safer.

Without Terraform, back up the whole datadir on a schedule, and keep the
identity files from the previous section in a separate, off-server copy.

## HA Failover

The server has a single SQLite database file, `<datadir>/db.sqlite`.
You can use the [Litestream](https://litestream.io/) project to stream
updates to an S3 compatible bucket or NFS share.

One way to handle failover would be:

* Create an NFS mount on your primary server, `/data-nfs`.
* Move all subdirectories of `/data` to `/data-nfs`:
  * `audit`
  * `auth`
  * `certs`
  * `configs`
  * `devices`
  * `tuf`
  * `updates`
  * `branding`, if you use it
* Create symlinks from those directories on `/data-nfs` to `/data`.
* Use litestream to replicate `/data/db.sqlite` to `/data-nfs`

When the failover VM comes up, it:

* mounts `/data-nfs`,
* copies `/data-nfs/db.sqlite` to `/data`.
* ensures `/data` has symlinks to all the subdirectories of `/data-nfs`.

> [!NOTE]
> It is not recommended to put a SQLite database directly on an NFS share.

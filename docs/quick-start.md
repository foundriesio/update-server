# Quick Start

## Install
Download the latest update server from:

 <https://github.com/foundriesio/update-server/releases>

Save as `fioserver`.
For Linux and Mac, make sure to `chmod +x fioserver`.

## Configure server for development mode

Run the command:
```
  ./fioserver --datadir=./datadir devserver-init
```

This populates `datadir` with:
 * TUF metadata
 * PKI root of trust for mTLS
 * A default `admin:admin` user

Devices reach the server's device gateway by the host name in its TLS
certificate, the system host name unless `--dnsname` sets another. When
devices can't resolve that name, add `--ip <server-LAN-address>`: the
certificate then also carries the address, and enrolled devices connect to
it directly, with no DNS or `/etc/hosts` entry.

## Run the Server

`./fioserver --datadir=./datadir serve`

You can browse the UI at <http://localhost:8080/>

Devices can now be enrolled.

## Enroll a Device

Devices authenticate with the server using Mutual TLS. Enrollment uses
[fio-device-register](https://github.com/foundriesio/lmp-device-register), which
is part of a Yocto Project build with the
[meta-foundries](https://github.com/foundriesio/meta-foundries) components
enabled (see [How to build an Update](./build-an-update.md)). Alternatively,
[fioup](https://github.com/foundriesio/fioup/releases) can enroll a device. To
enroll, run this on the device, where `REGISTER` is `fio-device-register` or
`fioup register`:

```
  sudo ${REGISTER} \
    --device-api=http://<HOSTNAME>:8080/v1/devices \
    --oauth-api=http://<HOSTNAME>:8080/oauth2 \
    --name <device-name> \
    --tag <tag>
```

fioup also needs `--factory <factory>`.

The command prints a user code. Approve it in the web UI, or with
`fiocli devices approve`. Approving needs the `devices:create` scope, which
`fiocli login` does not request by default:

```
  fiocli login --scopes devices:read-update,updates:read-update,devices:create \
    <context-name> http://<HOSTNAME>:8080
  fiocli devices approve <user-code>
```

To enroll a device without either tool, see
[Device Registration](./advanced.md#device-registration).

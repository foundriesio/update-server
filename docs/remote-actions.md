# Remote Actions

A remote action runs a command that the device defines, once, and reports its
output back to the server as a device test. Each device lists the actions it
offers, and an operator picks one to run.

## Device Side

Each time the device checks in, fioconfig reports the executables in
`/usr/share/fioconfig/actions` as its actions. fioconfig is built into fioup,
whose package installs the `apt-update` and `reboot` actions. To offer another
action, install an executable there, for example
`/usr/share/fioconfig/actions/disk-usage`:

```
#!/bin/sh -e
df -h /
```

The device runs a triggered action on its next check-in: at the next daemon
interval, or right away with `fioup config-check`.

## Run an Action

In the web UI, open the device's **Tests** tab and select **Run remote action**.
With fiocli, list the device's actions and trigger one:

```
  fiocli devices triggers list-configured <uuid>
  fiocli devices triggers run <uuid> disk-usage --reason "check free space"
```

Triggering needs the `devices:read-update` and `updates:read-update` scopes,
which `fiocli login` requests by default. `triggers run` prints a command ID.
Once the device has run the action, its result is the device test with that
ID:

```
  fiocli devices tests <uuid> <command-id>
  fiocli devices tests <uuid> <command-id> console.log
```

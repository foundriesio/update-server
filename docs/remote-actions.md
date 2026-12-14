# Remote Actions

A remote action runs a command that the device defines and reports its
output back to the server as a device test. The command runs as the user that
runs the fioup daemon, `root` by default. Each device lists the actions it
offers, and an operator picks one to run.

## Device Side

Each executable in `/usr/share/fioconfig/actions` is an action. fioconfig is
built into fioup, whose package installs the `apt-update` and `reboot`
actions. To offer another action, install an executable there, for example
`/usr/share/fioconfig/actions/disk-usage`:

```
#!/bin/sh -e
df -h /
```

fioup reports the list of actions to the server only when it changes. It
checks the list at its first check-in after it starts, so restart the daemon
after adding or removing an action:

```
  sudo systemctl restart fioup
```

The device runs a triggered action on its next check-in, at the next daemon
interval. Without the daemon, run `fioup config-check` to check in right away.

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

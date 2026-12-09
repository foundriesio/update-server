# Copyright (c) Qualcomm Technologies, Inc. and/or its subsidiaries.
# SPDX-License-Identifier: BSD-3-Clause-Clear

"""E2E test: Sanity check that a device can connect to the update-server."""

import re
import time


def test_connection(registered_device, fiocli):
    print("[test_connection] registered_device:", registered_device["uuid"])
    out = fiocli("devices", "list")
    print("[fiocli]", out)

    last_seen = registered_device.get("last-seen", 0)
    assert (
        last_seen > 0
    ), f"Device registered but last-seen is zero: {registered_device}"


def test_device_register(fioup_device, fiocli):
    uuid = "11111111-1111-1111-1111-111111111111"
    fioup_device.run("rm -rf /var/sota/*")
    fioup_device.run(f"DEVICE_API=http://update-server:8080/v1/devices fioup --verbose register --apps ' ' --uuid={uuid} --factory=e2e-factory --name=e2e-test-device --tag=main --api-token doesnotmatter")

    out = fiocli("devices", "show", uuid)
    print("[fiocli]", out)
    assert "name: e2e-test-device" in out

def test_device_register_oauth(fioup_device, fiocli):
    """Register as a user would: fioup's OAuth device flow, approved with fiocli."""
    uuid = "22222222-2222-2222-2222-222222222222"
    # Not in /tmp: docker:dind mounts a tmpfs over it once its dockerd starts
    log = "/root/register-oauth.log"
    fioup_device.run(f"rm -rf /var/sota/* && touch {log}")
    fioup_device.run(
        "DEVICE_API=http://update-server:8080/v1/devices OAUTH_BASE=http://update-server:8080/oauth2 "
        f"setsid fioup register --apps ' ' --uuid={uuid} --factory=e2e-factory --name=e2e-oauth-device "
        f"--tag=main > {log} 2>&1 < /dev/null &"
    )

    def await_log(pattern: str) -> re.Match:
        deadline = time.time() + 30
        while time.time() < deadline:
            out, _ = fioup_device.run(f"cat {log}")
            if m := re.search(pattern, out):
                return m
            time.sleep(1)
        raise TimeoutError(f"{pattern!r} not in fioup register output:\n{out}")

    code = await_log(r"User code: (\S+)").group(1)
    print("[fiocli]", fiocli("devices", "approve", code))
    await_log("Device e2e-oauth-device is now registered")

    out = fiocli("devices", "show", uuid)
    print("[fiocli]", out)
    assert "name: e2e-oauth-device" in out

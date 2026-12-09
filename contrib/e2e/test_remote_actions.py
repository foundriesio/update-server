# Copyright (c) Qualcomm Technologies, Inc. and/or its subsidiaries.
# SPDX-License-Identifier: BSD-3-Clause-Clear

"""E2E test: remote actions — run a command on a device, verify via CLI and web UI."""

SERVER_URL = "http://localhost:8080"


def test_remote_actions(page, fiocli, registered_device, fioup_device):
    uuid = registered_device["uuid"]

    # Run a command on the device and report results back to the server
    fioup_device.run("fioup run-and-report --name e2etest /bin/dmesg")

    # Verify the test appears in the CLI listing
    out = fiocli("devices", "tests", uuid)
    assert "e2etest" in out, f"Test 'e2etest' not found in devices tests output:\n{out}"

    # Parse the test ID from the first data row (header is line 0)
    lines = [l for l in out.splitlines() if l.strip()]
    name, status, test_id, _, _ = lines[1].split()
    assert name == "e2etest", f"Expected test name 'e2etest' from {out}"
    assert status == "PASSED", f"Expected test status 'PASSED' from {out}"

    # Fetch the test detail to confirm it populated
    detail = fiocli("devices", "tests", uuid, test_id)
    assert "e2etest" in detail, f"Test detail does not contain 'e2etest':\n{detail}"

    # Web UI: tests list page for the device
    page.goto(f"{SERVER_URL}/devices/{uuid}/tests")
    page.wait_for_load_state("networkidle")
    assert "e2etest" in page.content(), "Tests list page does not show test name"

    # Web UI: test detail page
    page.goto(f"{SERVER_URL}/devices/{uuid}/tests/{test_id}")
    page.wait_for_load_state("networkidle")
    assert "e2etest" in page.content(), "Test detail page does not show test name"
    assert test_id in page.content(), "Test detail page does not show test ID"

    # Test artifact download
    out = fiocli("devices", "tests", uuid, test_id, "console.log")
    assert ("eth0: renamed from" in out), f"Expected console log not found:\n{out}"


def test_remote_action_trigger(fiocli, registered_device, fioup_device):
    uuid = registered_device["uuid"]

    # A config check-in reports the actions found in /usr/share/fioconfig/actions to the server
    fioup_device.run("fioup config-check")
    out = fiocli("devices", "triggers", "list-configured", uuid)
    for action in ("apt-update", "e2e-echo", "reboot"):
        assert f"* {action}" in out, f"Action {action!r} not reported by the device:\n{out}"

    # Trigger an action: the server adds a fioconfig-oneshot config entry for it
    out = fiocli("devices", "triggers", "run", uuid, "e2e-echo")
    marker = "Command ID is:"
    assert marker in out, f"No command ID in 'devices triggers run' output:\n{out}"
    command_id = out.split(marker, 1)[1].split()[0]

    # The next check-in runs the action through the fioconfig-oneshot handler,
    # which reports its output with `fioup run-and-report`
    fioup_device.run("fioup config-check")

    detail = fiocli("devices", "tests", uuid, command_id)
    assert "e2e-echo" in detail, f"Test detail does not name the action:\n{detail}"
    assert "PASSED" in detail, f"Triggered action did not pass:\n{detail}"

    out = fiocli("devices", "tests", uuid, command_id, "console.log")
    assert "fioup e2e remote action ran" in out, f"Action output not found:\n{out}"

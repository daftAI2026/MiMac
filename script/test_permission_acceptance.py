"""Regression tests for the native permission acceptance reader."""

# [INPUT] Synthetic and saved AX snapshots for ordinary and first-use flows.
# [OUTPUT] Checks for status-only rows, shared management routing, and guide state.
# [POS] Unit tests for permission_acceptance.py; no live UI is driven.
# [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md

import json
from datetime import datetime, timezone
from pathlib import Path
from tempfile import TemporaryDirectory
import time
import unittest
from unittest.mock import patch

from permission_acceptance import (
    Acceptance,
    CONTROL_PAGES,
    CONTROL_ROW_TITLES,
    INPUT_PAGES,
    BLUETOOTH_ROW_TITLES,
    GENERAL_PERMISSION_MANAGE,
    INPUT_ROW_TITLE,
    MICROPHONE_ROW_TITLE,
    ONBOARDING_KEYBOARD_CHECKBOX,
    ONBOARDING_REMOTE_CHECKBOX,
    checkbox_state,
    existing_input_target,
    first_use_input_target,
    first_use_existing_input_target,
    first_use_progress_summary,
    first_use_bluetooth_ready,
    first_use_microphone_ready,
    microphone_completed_first_use_counts,
    existing_input_segment_granted,
    ordinary_existing_input_target,
    ordinary_general_nodes,
    ordinary_general_surface_ready,
    ordinary_permission_surfaces,
    ordinary_permission_counts,
    first_use_permission_counts,
    bluetooth_permission_target,
    bluetooth_completed_first_use_target,
    bluetooth_allow_actor_for_args,
    bluetooth_prompt_matches,
    bluetooth_request_evidence_matches,
    bluetooth_deny_action_matches,
    bluetooth_denial_trace_evidence,
    permission_guide_trace_event,
    permission_drop_trace_evidence,
    first_use_denial_presentation_contract,
    cancel_reentry_permission_counts,
    permission_rows_unchanged,
    non_target_permission_rows_unchanged,
    verified_cancel_result,
    ordinary_permission_guide_complete,
    ordinary_permission_guide_card_present,
    cold_settings_reattach_preflight_ready,
    ordinary_three_grants_ready,
    cold_settings_reattach_settings_ready,
    cold_settings_attachment_ready,
    general_permission_rows,
    general_input_action_target,
    ordinary_general_startup_ready,
    ordinary_settings_permission_tab,
    is_transient_ax_windows_error,
    drag_regressions_snapshot_ready,
    complete_permission_view,
    draggable_window_geometry_ready,
    drag_page_probe_ready,
    focus_check_preflight_ready,
    focus_recovery_candidate,
    settings_focus_readback_ready,
    settings_page_opened,
    settings_page_window_ready,
    resume_input_drop_args,
    finish_args,
    finish_postgrant_relaunch_preflight,
    restart_prompt_focus_ready,
    restart_prompt_focus_recovery_candidate,
    restart_prompt_focus_action_matches,
    restart_prompt_owner_matches,
    orphan_restart_action_matches,
    resumed_settings_focus_ready,
)


def node(role, title=None, value=None, description=None, bounds=None, enabled=True):
    return {
        "role": role,
        "title": title,
        "description": description,
        "value": value,
        "enabled": enabled,
        "bounds": bounds,
    }


def ax_bounds(x, y, width=180, height=20):
    return {"x": x, "y": y, "width": width, "height": height}


def ordinary_permission_nodes(*, input_pending=False, control_pending=False,
                              bluetooth=False, bluetooth_pending=False,
                              microphone=False, microphone_pending=False):
    name = "MiMac Dev"
    nodes = [
        node("AXWindow", name, bounds=ax_bounds(0, 0, 1000, 700)),
        node("AXButton", "通用", bounds=ax_bounds(20, 100)),
        node("AXStaticText", "输入监控", bounds=ax_bounds(120, 210)),
        node("AXStaticText", "设备控制和数据访问", bounds=ax_bounds(120, 270)),
        node("AXButton", description=GENERAL_PERMISSION_MANAGE, bounds=ax_bounds(780, 330, 180, 28)),
        node("AXWindow", name + " 系统权限", bounds=ax_bounds(1016, 0, 500, 430)),
        node("AXButton", description=INPUT_ROW_TITLE, bounds=ax_bounds(1040, 160, 220, 22)),
        node("AXButton", description=CONTROL_ROW_TITLES[0], bounds=ax_bounds(1040, 220, 220, 22)),
    ]
    nodes.append(node("AXStaticText", value="未授权" if input_pending else "已授权",
                      bounds=ax_bounds(440, 210, 100, 20)))
    nodes.append(node("AXStaticText", value="未授权" if control_pending else "已授权",
                      bounds=ax_bounds(440, 270, 100, 20)))
    if input_pending:
        nodes.append(node("AXButton", "授权…", bounds=ax_bounds(1350, 160, 110, 22)))
    else:
        nodes.append(node("AXStaticText", value="已授权", bounds=ax_bounds(1260, 160, 90, 22)))
    if control_pending:
        nodes.append(node("AXButton", "授权…", bounds=ax_bounds(1350, 220, 110, 22)))
    else:
        nodes.append(node("AXStaticText", value="已授权", bounds=ax_bounds(1260, 220, 90, 22)))
    if bluetooth:
        nodes.extend([
            node("AXStaticText", "蓝牙", bounds=ax_bounds(120, 330)),
            node("AXButton", description=BLUETOOTH_ROW_TITLES[0], bounds=ax_bounds(1040, 280, 220, 22)),
        ])
        if bluetooth_pending:
            nodes.extend([
                node("AXStaticText", value="未授权", bounds=ax_bounds(1260, 280, 90, 22)),
                node("AXStaticText", value="未授权", bounds=ax_bounds(440, 330, 100, 20)),
                node("AXButton", "授权…", bounds=ax_bounds(1350, 280, 110, 22)),
            ])
        else:
            nodes.extend([
                node("AXStaticText", value="已授权", bounds=ax_bounds(1260, 280, 90, 22)),
                node("AXStaticText", value="已授权", bounds=ax_bounds(440, 330, 100, 20)),
            ])
    if microphone:
        nodes.extend([
            node("AXStaticText", "麦克风", bounds=ax_bounds(120, 390)),
            node("AXButton", description="在系统设置中管理麦克风", bounds=ax_bounds(1040, 340, 220, 22)),
            node("AXStaticText", value="未授权" if microphone_pending else "已授权",
                 bounds=ax_bounds(440, 390, 100, 20)),
            node("AXButton", "授权…", bounds=ax_bounds(1350, 340, 110, 22)) if microphone_pending
            else node("AXStaticText", value="已授权", bounds=ax_bounds(1260, 340, 90, 22)),
        ])
    return nodes


def first_use_permission_nodes(*, input_pending=False, control_pending=True, bluetooth=False,
                               bluetooth_pending=False, bluetooth_denied=False,
                               microphone=False, microphone_pending=False, summary=None):
    name = "MiMac Dev"
    rows = [
        (INPUT_ROW_TITLE, 120, "pending" if input_pending else "granted"),
        (CONTROL_ROW_TITLES[0], 180, "pending" if control_pending else "granted"),
    ]
    if bluetooth:
        rows.append((BLUETOOTH_ROW_TITLES[0], 240, "denied" if bluetooth_denied else
                     "pending" if bluetooth_pending else "granted"))
    if microphone:
        rows.append((MICROPHONE_ROW_TITLE, 300, "pending" if microphone_pending else "granted"))
    granted_count = sum(state == "granted" for _, _, state in rows)
    total = len(rows)
    summary = summary or (f"待授权 {total} 项" if granted_count == 0 else f"已授权 {granted_count}/{total}")
    nodes = [
        node("AXWindow", name + " 首次设置", bounds=ax_bounds(0, 0, 480, 340)),
        node("AXWindow", name + " 系统权限", bounds=ax_bounds(500, 0, 500, 340)),
        node("AXButton", "继续", bounds=ax_bounds(100, 20)),
        node("AXStaticText", value=summary, bounds=ax_bounds(100, 70, 140, 20)),
    ]
    for title, y, state in rows:
        nodes.append(node("AXButton", description=title, bounds=ax_bounds(520, y, 240, 22)))
        if state == "granted":
            nodes.append(node("AXStaticText", value="已授权", bounds=ax_bounds(780, y, 90, 22)))
        elif state == "denied":
            nodes.extend([
                node("AXStaticText", value="已拒绝", bounds=ax_bounds(780, y, 90, 22)),
                node("AXButton", "授权…", bounds=ax_bounds(880, y, 100, 22)),
            ])
        else:
            nodes.append(node("AXButton", "授权…", bounds=ax_bounds(880, y, 100, 22)))
    return nodes


class ExistingInputTargetTests(unittest.TestCase):
    def setUp(self):
        self.name = "MiMac Dev"
        self.control = CONTROL_ROW_TITLES[0]
        self.nodes = first_use_permission_nodes(bluetooth=True)

    def test_selects_only_pending_device_control_segment(self):
        self.assertEqual(existing_input_target(self.nodes, self.name), self.control)

    def test_rejects_another_permission_count(self):
        wrong_denominator = [dict(item) for item in self.nodes]
        next(item for item in wrong_denominator if item.get("value") == "已授权 2/3")["value"] = "已授权 2/2"
        wrong_numerator = [dict(item) for item in self.nodes]
        next(item for item in wrong_numerator if item.get("value") == "已授权 2/3")["value"] = "已授权 1/3"
        self.assertIsNone(existing_input_target(wrong_denominator, self.name))
        self.assertIsNone(existing_input_target(wrong_numerator, self.name))

    def test_first_use_accepts_actual_two_row_legacy_contract(self):
        nodes = first_use_permission_nodes()
        self.assertEqual(first_use_existing_input_target(nodes, self.name), self.control)

    def test_first_use_three_row_contract_requires_bluetooth_to_be_granted(self):
        nodes = first_use_permission_nodes(bluetooth=True)
        self.assertEqual(existing_input_target(nodes, self.name), self.control)
        self.assertEqual(first_use_existing_input_target(nodes, self.name), self.control)
        bluetooth_pending = first_use_permission_nodes(bluetooth=True, bluetooth_pending=True)
        self.assertIsNone(existing_input_target(bluetooth_pending, self.name))
        self.assertIsNone(first_use_existing_input_target(bluetooth_pending, self.name))

    def test_full_first_use_preflight_accepts_two_or_three_actual_rows(self):
        self.assertEqual(first_use_input_target(
            first_use_permission_nodes(input_pending=True), self.name
        ), INPUT_ROW_TITLE)
        three_rows = first_use_permission_nodes(input_pending=True, bluetooth=True)
        self.assertEqual(first_use_input_target(three_rows, self.name), INPUT_ROW_TITLE)
        self.assertEqual(first_use_progress_summary(three_rows, 3), (1, 3, "已授权 1/3"))
        bluetooth_pending = first_use_permission_nodes(
            input_pending=True, bluetooth=True, bluetooth_pending=True
        )
        self.assertIsNone(first_use_input_target(bluetooth_pending, self.name))

    def test_rejects_missing_input_row_or_permission_panel(self):
        self.assertIsNone(existing_input_target(self.nodes[2:], self.name))
        nodes = [item for item in self.nodes
                 if INPUT_ROW_TITLE not in (item.get("title"), item.get("description"))]
        self.assertIsNone(existing_input_target(nodes, self.name))

    def test_existing_input_wait_predicate_requires_the_actual_permission_panel(self):
        acceptance = object.__new__(Acceptance)
        acceptance.name = self.name
        acceptance.view = lambda _pid: self.nodes[:1]
        self.assertIsNone(acceptance.existing_input_panel(101))
        acceptance.view = lambda _pid: self.nodes
        self.assertEqual(acceptance.existing_input_panel(101), self.nodes)


class OrdinaryGeneralPermissionViewTests(unittest.TestCase):
    def setUp(self):
        self.name = "MiMac Dev"

    def test_general_dynamic_rows(self):
        for bt, mic in [(False, False), (True, False), (False, True), (True, True)]:
            options = dict(bluetooth=bt, microphone=mic, bluetooth_pending=bt, microphone_pending=mic)
            cold = ordinary_permission_nodes(input_pending=True, control_pending=True, **options)
            self.assertEqual(ordinary_permission_counts(cold, self.name)["row_count"], 2 + bt + mic)
            self.assertEqual(general_input_action_target(cold, self.name, allow_bluetooth_pending=True), INPUT_ROW_TITLE)
            reopened = ordinary_permission_nodes(control_pending=True, **options)
            self.assertEqual(ordinary_existing_input_target(reopened, self.name, allow_bluetooth_pending=True),
                             CONTROL_ROW_TITLES[0])
            waiting = ordinary_permission_nodes(**options)
            self.assertTrue(ordinary_permission_guide_complete(waiting, self.name, allow_bluetooth_pending=True))
            self.assertEqual(ordinary_permission_guide_complete(waiting, self.name), not (bt or mic))
            complete = ordinary_permission_nodes(bluetooth=bt, microphone=mic)
            self.assertTrue(ordinary_permission_guide_complete(complete, self.name))

    def test_general_rejects_lost_row_and_missing_status(self):
        full = ordinary_permission_nodes(bluetooth=True, microphone=True)
        self.assertIsNone(ordinary_permission_counts(full[:-3], self.name))
        self.assertFalse(ordinary_permission_guide_complete(full[:-1], self.name))
        runner = object.__new__(Acceptance)
        runner.name = self.name
        runner.general_row_keys = set(ordinary_permission_counts(full, self.name)["rows"])
        with self.assertRaisesRegex(RuntimeError, "scope changed"):
            runner.record_general_permissions_pass({"app": 101}, ordinary_permission_nodes(bluetooth=True), scope="test")

    def test_remote_without_bluetooth_stops_before_the_first_drop(self):
        runner = object.__new__(Acceptance)
        runner.name, runner.remote_only = self.name, True
        initial = ordinary_permission_nodes(input_pending=True, control_pending=True)
        state = {"app": 101, "settings": 0}
        with patch.object(runner, "preflight_no_existing_sheet", return_value=state), \
             patch.object(runner, "open_ordinary_general_permission_card", return_value=(state, 101, initial)), \
             patch.object(runner, "press_permission_row") as press:
            with self.assertRaisesRegex(RuntimeError, "Bluetooth row"):
                runner.run_general_permissions()
            press.assert_not_called()

    def test_remote_permissions_chain_stops_after_bluetooth_and_cleans_up(self):
        for pending in (True, False):
            with self.subTest(bluetooth_pending=pending):
                runner = object.__new__(Acceptance)
                runner.name, runner.remote_only = self.name, True
                runner.general_settings = (202, "Device Control and Data Access")
                stages = []
                runner.record = lambda stage, values: stages.append((stage, values))
                runner.ensure_general_microphone = lambda *_: self.fail("remote does not use the system microphone")
                initial = ordinary_permission_nodes(bluetooth=True, bluetooth_pending=pending,
                                                    microphone=True, microphone_pending=True)
                granted = ordinary_permission_nodes(bluetooth=True, microphone=True, microphone_pending=True)
                final = bluetooth_permission_target(granted, self.name, "ordinary-general-full")
                with patch.object(runner, "ensure_bluetooth_permission", return_value=final) as bt, \
                     patch.object(runner, "close_general_permissions") as cleanup:
                    runner.complete_general_list_permissions({"app": 101, "settings": 202}, initial, "test")
                self.assertEqual(bt.call_count, int(pending))
                cleanup.assert_called_once_with(101)
                self.assertEqual(stages[-1][0], "GENERAL_REMOTE_PASS")
                self.assertEqual(stages[-1][1]["verified_permission_scope"], ["input", "device_control", "bluetooth"])
                self.assertEqual(stages[-1][1]["permission_rows"]["rows"]["microphone"], "pending")

    def test_remote_requires_bluetooth_and_rechecks_both_list_grants(self):
        runner = object.__new__(Acceptance)
        runner.name, runner.remote_only = self.name, True
        runner.record = lambda *args: None
        with self.assertRaisesRegex(RuntimeError, "Bluetooth"):
            runner.record_general_permissions_pass({"app": 101, "settings": 202},
                                                    ordinary_permission_nodes(), scope="test")
        nodes = ordinary_permission_nodes(bluetooth=True, bluetooth_pending=True)
        final = bluetooth_permission_target(ordinary_permission_nodes(bluetooth=True), self.name, "ordinary-general-full")
        final["counts"]["rows"]["input"] = "pending"
        with patch.object(runner, "ensure_bluetooth_permission", return_value=final), \
             self.assertRaisesRegex(RuntimeError, "granted"):
            runner.record_general_permissions_pass({"app": 101, "settings": 202}, nodes, scope="test")

    def test_manual_microphone_same_app_only(self):
        runner = object.__new__(Acceptance)
        runner.name, runner.auth_timeout = self.name, 1
        runner.probe = lambda: {"app": 101}
        runner.bluetooth_allow_actor = "user"
        events, presses = [], []
        runner.record = lambda stage, values: events.append(stage)
        runner.press_permission_row = lambda pid, title: presses.append((pid, title))
        initial = ordinary_permission_nodes(microphone=True, microphone_pending=True, bluetooth=True)
        final = ordinary_permission_nodes(microphone=True, bluetooth=True)
        runner.view = lambda pid: final if presses else initial
        runner.record_general_permissions_pass({"app": 101, "settings": 202}, initial, scope="test")
        self.assertEqual(presses, [(101, "在系统设置中管理麦克风")])
        self.assertEqual(events, ["microphone_permission_request", "microphone_permission_readback",
                                  "GENERAL_PERMISSIONS_PASS"])
        runner.probe = lambda: {"app": 102}
        with self.assertRaisesRegex(RuntimeError, "process changed"):
            runner.record_general_permissions_pass({"app": 101}, initial, scope="test")

    def test_runner_microphone_requires_exact_request(self):
        runner = object.__new__(Acceptance)
        runner.name, runner.auth_timeout = self.name, 1
        runner.bundle, runner.identifier = Path("/tmp/MiMac Dev.app"), "dev.mimac.app.dev"
        runner.driver = "permission-driver"
        runner.probe = lambda: {"app": 101}
        initial = ordinary_permission_nodes(microphone=True, microphone_pending=True, bluetooth=True)
        final = ordinary_permission_nodes(microphone=True, bluetooth=True)
        events = []
        runner.record = lambda stage, values: events.append(stage)
        runner.view = lambda pid: final if "microphone_system_allow_action" in events else initial
        target = dict(target_app_pid=101, target_bundle_path=str(runner.bundle),
                      target_bundle_id=runner.identifier, requested_app=self.name)
        prompt = dict(target, status="ready", system_process_trusted=True, system_process_pid=201,
                      requested_app_name_matched=True,
                      system_bundle_id="com.apple.UserNotificationCenter",
                      system_bundle_path="/System/Library/CoreServices/UserNotificationCenter.app",
                      frontmost_bundle_id="com.apple.UserNotificationCenter",
                      matched_prompt_line="Allow “MiMac Dev” to access your microphone?",
                      exact_prompt_line_matched=True, allow_button_count=1, allow_button_label="Allow")
        for changed in [dict(target_app_pid=102), dict(system_process_trusted=False), dict(allow_button_count=2),
                        dict(target_bundle_path="/tmp/Other.app"), dict(target_bundle_id="other"),
                        dict(requested_app="Other"), dict(frontmost_bundle_id="other"),
                        dict(system_bundle_id="other"), dict(system_bundle_path="/tmp/Other.app"),
                        dict(allow_button_label="Other"), dict(system_process_pid=0),
                        dict(matched_prompt_line="Allow “MiMac Dev” to use Bluetooth?")]:
            with patch("permission_acceptance.capture", return_value={**prompt, **changed}) as probe:
                with self.assertRaises(RuntimeError):
                    runner.record_general_permissions_pass({"app": 101}, initial, scope="test")
                self.assertEqual(probe.call_count, 1)
        runner.press_permission_row = lambda pid, label: events.append("press")
        absent = dict(target, status="absent")
        with patch("permission_acceptance.capture", side_effect=[
            absent, absent, prompt, dict(prompt, performed="AXPress Allow", button_label="Allow",
                                         authorization_actor="acceptance_runner")
        ]) as native, patch("permission_acceptance.time.sleep") as sleep:
            runner.record_general_permissions_pass({"app": 101, "settings": 202}, initial, scope="test")
        sleep.assert_called_once_with(0.05)
        self.assertEqual(native.call_args.args[1], "allow-microphone")
        self.assertEqual(events[-2:], ["microphone_permission_readback", "GENERAL_PERMISSIONS_PASS"])

    def test_general_startup_waits_for_real_main_window_and_visible_navigation_button(self):
        self.assertFalse(ordinary_general_startup_ready(10892, [], self.name))
        no_window = [node("AXButton", "通用", bounds=ax_bounds(20, 100))]
        self.assertFalse(ordinary_general_startup_ready(10892, no_window, self.name))
        no_button = [node("AXWindow", self.name, bounds=ax_bounds(0, 0, 1000, 700))]
        self.assertFalse(ordinary_general_startup_ready(10892, no_button, self.name))
        outside_window = [
            node("AXWindow", self.name, bounds=ax_bounds(0, 0, 1000, 700)),
            node("AXButton", "通用", bounds=ax_bounds(1200, 100)),
        ]
        self.assertFalse(ordinary_general_startup_ready(10892, outside_window, self.name))

    def test_startup_readiness_does_not_require_launch_pid_to_be_frontmost(self):
        nodes = [
            node("AXWindow", self.name, bounds=ax_bounds(0, 0, 1000, 700)),
            node("AXButton", "通用", bounds=ax_bounds(20, 100)),
        ]
        # The launch probe may report a stale or transitional foreground PID;
        # the ordinary-only path waits for these real AX targets instead.
        observed = {"app": 10892, "front": 1239}
        self.assertNotEqual(observed["app"], observed["front"])
        self.assertTrue(ordinary_general_startup_ready(observed["app"], nodes, self.name))

    def test_unified_settings_entry_and_standalone_permission_rows(self):
        main = [
            node("AXWindow", self.name, bounds=ax_bounds(0, 0, 900, 680)),
            node("AXButton", "打开设置", bounds=ax_bounds(20, 620, 140, 30)),
        ]
        self.assertTrue(ordinary_general_startup_ready(10892, main, self.name))
        single_window_tab = [
            node("AXWindow", self.name, bounds=ax_bounds(0, 0, 900, 680)),
            node("AXRadioButton", "通用", bounds=ax_bounds(20, 220, 140, 30)),
        ]
        self.assertTrue(ordinary_general_startup_ready(10892, single_window_tab, self.name))
        settings = ordinary_permission_nodes(input_pending=False, control_pending=True)
        settings[0]["title"] += " 设置"
        settings[1]["role"] = "AXRadioButton"
        self.assertTrue(ordinary_general_startup_ready(10892, settings, self.name))
        self.assertTrue(ordinary_general_surface_ready(settings, self.name))
        self.assertEqual(existing_input_target(settings, self.name), CONTROL_ROW_TITLES[0])

    def test_unified_settings_prefers_the_dedicated_permission_tab(self):
        settings = [
            node("AXWindow", self.name + " 设置", bounds=ax_bounds(0, 0, 740, 625)),
            node("AXRadioButton", "通用", bounds=ax_bounds(20, 100)),
        ]
        self.assertEqual(ordinary_settings_permission_tab(settings, self.name), "通用")
        permission = node("AXRadioButton", "权限", bounds=ax_bounds(20, 180))
        self.assertEqual(ordinary_settings_permission_tab(settings + [permission], self.name), "权限")
        self.assertIsNone(ordinary_settings_permission_tab(settings + [permission, permission], self.name))
        unified = [dict(settings[0], title=self.name), settings[1]]
        self.assertEqual(ordinary_settings_permission_tab(unified, self.name), "通用")
        self.assertIsNone(ordinary_settings_permission_tab(unified + [settings[1]], self.name))

    def test_existing_input_target_uses_the_two_real_ordinary_surfaces(self):
        nodes = ordinary_permission_nodes(input_pending=False, control_pending=True)
        self.assertEqual(ordinary_existing_input_target(nodes, self.name), CONTROL_ROW_TITLES[0])
        self.assertEqual(existing_input_target(nodes, self.name), CONTROL_ROW_TITLES[0])
        self.assertFalse(any("2/2" in str(value) for item in nodes for value in item.values()))
        self.assertEqual(sum(1 for item in nodes if "已授权" in (item["title"], item["value"], item["description"])), 2)


    def test_existing_input_target_requires_status_rows_and_one_shared_manage_action(self):
        nodes = ordinary_permission_nodes(input_pending=False, control_pending=True)
        missing_card = [item for item in nodes if item["title"] != self.name + " 系统权限"]
        missing_settings = [item for item in nodes if item["title"] != self.name]
        missing_manage = [item for item in nodes if item.get("description") != GENERAL_PERMISSION_MANAGE]
        self.assertIsNone(existing_input_target(missing_card, self.name))
        self.assertIsNone(existing_input_target(missing_settings, self.name))
        self.assertIsNone(existing_input_target(missing_manage, self.name))

        duplicate_manage = [dict(item) for item in nodes] + [
            node("AXButton", description=GENERAL_PERMISSION_MANAGE, bounds=ax_bounds(780, 360, 180, 28))
        ]
        per_row_action = [dict(item) for item in nodes] + [
            node("AXButton", description="管理输入监控", bounds=ax_bounds(780, 210, 100, 24))
        ]
        missing_status_row = [dict(item) for item in nodes if item.get("title") != "输入监控"]
        self.assertIsNone(existing_input_target(duplicate_manage, self.name))
        self.assertIsNone(existing_input_target(per_row_action, self.name))
        self.assertIsNone(existing_input_target(missing_status_row, self.name))

    def test_existing_input_target_rejects_wrong_row_unmapped_or_duplicated_authorization(self):
        nodes = ordinary_permission_nodes(input_pending=False, control_pending=True)
        wrong_row = [dict(item) for item in nodes]
        action = next(item for item in wrong_row if item.get("title") == "授权…" and item["bounds"]["y"] == 220)
        action["bounds"] = ax_bounds(1350, 160, 110, 22)
        extra_action = [dict(item) for item in nodes] + [
            node("AXButton", "授权…", bounds=ax_bounds(1350, 330, 110, 22))
        ]
        duplicate_row_status = [dict(item) for item in nodes] + [
            node("AXStaticText", value="已授权", bounds=ax_bounds(500, 210, 100, 20))
        ]
        self.assertIsNone(existing_input_target(wrong_row, self.name))
        self.assertIsNone(existing_input_target(extra_action, self.name))
        self.assertIsNone(existing_input_target(duplicate_row_status, self.name))

    def test_ordinary_general_permission_status_rows_keep_denied_state(self):
        nodes = ordinary_permission_nodes(input_pending=True, control_pending=False)
        # The ordinary row collapses all non-granted states to 未授权; the
        # guide card retains 已拒绝 so acceptance can distinguish denial.
        self.assertTrue(any(item.get("value") == "未授权" and item["bounds"]["y"] == 210 for item in nodes))
        nodes.append(node("AXStaticText", value="已拒绝", bounds=ax_bounds(1260, 160, 90, 22)))
        self.assertEqual(ordinary_permission_counts(nodes, self.name), {
            "row_count": 2,
            "granted_row_count": 1,
            "rows": {"device_control": "granted", "input": "denied"},
        })

    def test_saved_after_reopen_ax_targets_the_pending_device_control_row(self):
        fixture = Path(__file__).parent / "fixtures" / "ordinary-general-after-reopen-ax.json"
        nodes = json.loads(fixture.read_text(encoding="utf-8"))
        windows = {item.get("title"): item for item in nodes if item.get("role") == "AXWindow"}
        self.assertIn(self.name + " 权限拖放引导", windows)
        general_bounds = windows[self.name]["bounds"]
        card_bounds = windows[self.name + " 系统权限"]["bounds"]
        card_input_grant = next(
            item for item in nodes if item.get("role") == "AXStaticText" and item.get("value") == "已授权"
            and item["bounds"]["x"] < card_bounds["x"] + card_bounds["width"]
        )
        grant_bounds = card_input_grant["bounds"]
        center_x = grant_bounds["x"] + grant_bounds["width"] / 2
        center_y = grant_bounds["y"] + grant_bounds["height"] / 2
        self.assertTrue(general_bounds["x"] <= center_x <= general_bounds["x"] + general_bounds["width"])
        self.assertTrue(general_bounds["y"] <= center_y <= general_bounds["y"] + general_bounds["height"])
        self.assertIsNotNone(ordinary_general_nodes(nodes, self.name))
        self.assertIsNotNone(ordinary_permission_surfaces(nodes, self.name))
        self.assertEqual(existing_input_target(nodes, self.name), CONTROL_ROW_TITLES[0])


class ColdSettingsReattachTests(unittest.TestCase):
    def setUp(self):
        self.name = "MiMac Dev"
        self.app_pid = 101
        self.settings_pid = 202
        self.front_pid = 901
        self.bundle_id = "dev.mimac.verification.cold-attach"
        self.bundle_path = "/Users/test/Library/Caches/MiMac/MiMac Verify.app"
        self.front_bundle_id = "com.example.browser"
        self.rows = ordinary_permission_counts(
            ordinary_permission_nodes(
                input_pending=False, control_pending=False, bluetooth=True,
            ),
            self.name,
        )
        self.cold_probe = {
            "app": 0, "settings": 0, "settings_process_count": 0, "page": "",
            "front": self.front_pid, "frontmost_bundle_id": self.front_bundle_id,
            "password": False, "system_sheet": False, "restart": False,
            "extra_access_warning": False,
        }
        self.app_probe = {
            "app": self.app_pid, "settings": 0, "settings_process_count": 0, "page": "",
            "front": self.app_pid, "frontmost_bundle_id": self.bundle_id,
            "bundle_id": self.bundle_id, "bundle_path": self.bundle_path,
            "password": False, "system_sheet": False, "restart": False,
            "extra_access_warning": False,
            "permission_card_visible": True, "permission_card_window_count": 1,
        }
        self.settings_probe = {
            **self.app_probe, "settings": self.settings_pid, "front": self.settings_pid,
            "page": CONTROL_PAGES[0], "settings_bundle_id": "com.apple.systempreferences",
            "settings_bundle_path": "/System/Applications/System Settings.app",
            "settings_process_count": 1, "settings_page_count": 1,
        }

    def test_preflight_requires_closed_qa_and_system_settings_and_a_known_foreground(self):
        self.assertTrue(cold_settings_reattach_preflight_ready(self.cold_probe))
        for invalid in (
            dict(self.cold_probe, app=self.app_pid),
            dict(self.cold_probe, settings=self.settings_pid, settings_process_count=1),
            dict(self.cold_probe, front=0),
            dict(self.cold_probe, frontmost_bundle_id=""),
            dict(self.cold_probe, password=True),
            dict(self.cold_probe, system_sheet=True),
            dict(self.cold_probe, restart=True),
            dict(self.cold_probe, extra_access_warning=True),
        ):
            with self.subTest(invalid=invalid):
                self.assertFalse(cold_settings_reattach_preflight_ready(invalid))

    def test_scope_requires_exactly_three_granted_ordinary_rows(self):
        self.assertTrue(ordinary_three_grants_ready(self.rows))
        self.assertFalse(ordinary_three_grants_ready(dict(self.rows, granted_row_count=2)))
        self.assertFalse(ordinary_three_grants_ready(dict(
            self.rows, rows={**self.rows["rows"], "bluetooth": "pending"},
        )))
        self.assertFalse(ordinary_three_grants_ready(dict(self.rows, row_count=2)))

    def test_settings_readback_requires_exact_frontmost_system_page_and_no_modal(self):
        self.assertTrue(cold_settings_reattach_settings_ready(
            self.settings_probe, self.app_pid, CONTROL_PAGES,
        ))
        self.assertFalse(cold_settings_reattach_settings_ready(
            dict(self.settings_probe, front=self.app_pid), self.app_pid, CONTROL_PAGES,
        ))
        self.assertFalse(cold_settings_reattach_settings_ready(
            dict(self.settings_probe, settings_bundle_path="/tmp/Settings.app"),
            self.app_pid, CONTROL_PAGES,
        ))
        self.assertFalse(cold_settings_reattach_settings_ready(
            dict(self.settings_probe, system_sheet=True), self.app_pid, CONTROL_PAGES,
        ))

    def test_attachment_readback_requires_the_exact_pair_front_and_attached_geometry(self):
        observation = {
            "sample_completed_at": 12.0,
            "state": {
                "dev_pids": [self.app_pid], "settings_pid": self.settings_pid,
                "frontmost_pid": self.settings_pid,
                "settings_page_title_matches": [{"title": CONTROL_PAGES[0]}],
                "visible_windows": [
                    {"owner": "dev", "pid": self.app_pid, "title": self.name + " 系统权限"},
                    {"owner": "settings", "pid": self.settings_pid, "title": CONTROL_PAGES[0]},
                ],
                "attachment": {
                    "known": True, "attached": True, "horizontal_gap": 16.0, "top_delta": 0.0,
                    "permission_card_bounds": [1000.0, 100.0, 500.0, 400.0],
                    "settings_bounds": [260.0, 100.0, 724.0, 800.0],
                },
            },
        }
        kwargs = {
            "app_pid": self.app_pid, "app_name": self.name,
            "settings_pid": self.settings_pid, "page": CONTROL_PAGES[0],
        }
        self.assertTrue(cold_settings_attachment_ready(observation, **kwargs))
        for state_change in (
            {"dev_pids": [303]},
            {"settings_pid": 404},
            {"frontmost_pid": self.app_pid},
            {"attachment": {"known": True, "attached": False}},
        ):
            changed = {**observation, "state": {**observation["state"], **state_change}}
            self.assertFalse(cold_settings_attachment_ready(changed, **kwargs))

    def test_cold_title_visit_records_geometry_and_never_calls_permission_actions(self):
        instance = object.__new__(Acceptance)
        instance.name = self.name
        instance.identifier = self.bundle_id
        instance.bundle = Path(self.bundle_path)
        instance.output = Path("/Users/test/Library/Caches/MiMac/cold-attach-output")
        instance.driver = Path("/tmp/permission-driver")
        instance.records = []
        instance.cold_settings_reattach = True
        nodes = ordinary_permission_nodes(
            input_pending=False, control_pending=False, bluetooth=True,
        )
        instance.preflight_no_existing_sheet = lambda _scope: dict(self.cold_probe)
        instance.open_ordinary_general_permission_card = lambda **_kwargs: (
            dict(self.app_probe), self.app_pid, nodes,
        )
        probes = iter((dict(self.app_probe), dict(self.settings_probe), dict(self.settings_probe)))
        instance.probe = lambda: next(probes)
        pressed = []
        instance.press = lambda pid, label: pressed.append((pid, label)) or {
            "ax_press_started_at": 10.0, "ax_press_completed_at": 10.1,
            "ax_press_duration_ms": 100.0,
        }
        instance.view = lambda _pid: nodes
        card_window = {
            "owner": "dev", "pid": self.app_pid, "title": self.name + " 系统权限",
        }
        settings_window = {
            "owner": "settings", "pid": self.settings_pid, "title": CONTROL_PAGES[0],
        }
        before = {
            "sample_completed_at": 9.0,
            "state": {"dev_pids": [self.app_pid], "settings_pid": 0,
                      "visible_windows": [card_window],
                      "attachment": {"known": False, "attached": False}},
        }
        attached = {
            "sample_completed_at": 10.2,
            "state": {
                "dev_pids": [self.app_pid], "settings_pid": self.settings_pid,
                "frontmost_pid": self.settings_pid,
                "settings_page_title_matches": [{"title": CONTROL_PAGES[0]}],
                "visible_windows": [settings_window, card_window],
                "attachment": {
                    "known": True, "attached": True, "horizontal_gap": 16.0, "top_delta": 0.0,
                    "permission_card_bounds": [1000.0, 100.0, 500.0, 400.0],
                    "settings_bounds": [260.0, 100.0, 724.0, 800.0],
                },
            },
        }
        final = {
            "sample_completed_at": 13.0,
            "state": {"dev_pids": [], "settings_pid": 0, "frontmost_pid": self.front_pid,
                      "visible_windows": [], "attachment": {"known": False, "attached": False}},
        }
        observations = iter((before, attached, final))
        instance.latest_window_observation = lambda: next(observations)
        instance.window_observations = lambda: [before, attached]
        instance.record = lambda stage, values: instance.records.append((stage, values))
        cleanup = {
            "app_closed": True, "settings_closed": True, "foreground_restored": True,
        }
        with patch("permission_acceptance.capture", return_value=cleanup) as native:
            result = instance.run_cold_settings_reattach()

        self.assertEqual(result, cleanup)
        self.assertEqual(pressed, [(self.app_pid, CONTROL_ROW_TITLES[0])])
        self.assertEqual(native.call_args.args[1], "close-cold-attach")
        stages = [stage for stage, _ in instance.records]
        self.assertIn("cold_settings_reattach_observed", stages)
        self.assertIn("COLD_SETTINGS_REATTACH_PASS", stages)
        self.assertNotIn("native_drop", stages)
        observed = next(values for stage, values in instance.records if stage == "cold_settings_reattach_observed")
        self.assertEqual(observed["attachment_direction"], "right")
        self.assertEqual(observed["horizontal_gap"], 16.0)
        self.assertEqual(observed["top_delta"], 0.0)
        self.assertEqual(observed["permission_rows_before"], observed["permission_rows_after"])

    def test_unverified_settings_page_is_preserved_and_cleanup_is_qa_only(self):
        instance = object.__new__(Acceptance)
        instance.name = self.name
        instance.identifier = self.bundle_id
        instance.bundle = Path(self.bundle_path)
        instance.output = Path("/Users/test/Library/Caches/MiMac/cold-attach-output")
        instance.driver = Path("/tmp/permission-driver")
        instance.records = []
        instance.cold_settings_reattach = True
        nodes = ordinary_permission_nodes(
            input_pending=False, control_pending=False, bluetooth=True,
        )
        unexpected_settings = {
            **self.app_probe, "settings": self.settings_pid, "front": self.settings_pid,
            "page": INPUT_PAGES[0], "settings_bundle_id": "com.apple.systempreferences",
            "settings_bundle_path": "/System/Applications/System Settings.app",
            "settings_process_count": 1, "settings_page_count": 1,
        }
        instance.preflight_no_existing_sheet = lambda _scope: dict(self.cold_probe)
        instance.open_ordinary_general_permission_card = lambda **_kwargs: (
            dict(self.app_probe), self.app_pid, nodes,
        )
        probes = iter((dict(unexpected_settings), dict(unexpected_settings)))
        instance.probe = lambda: next(probes)
        pressed = []
        instance.press = lambda *args: pressed.append(args)
        instance.record = lambda stage, values: instance.records.append((stage, values))
        cleanup = {
            "app_closed": True, "settings_closed": False,
            "settings_preserved": True, "foreground_restored": False,
        }
        with patch("permission_acceptance.capture", return_value=cleanup) as native:
            with self.assertRaisesRegex(RuntimeError, "Settings still cold"):
                instance.run_cold_settings_reattach()

        self.assertEqual(pressed, [])
        self.assertEqual(native.call_count, 1)
        args = native.call_args.args
        self.assertEqual(args[1], "close-cold-attach")
        self.assertEqual(args[3], str(self.app_pid))
        self.assertEqual(args[4:6], ("0", ""))
        stages = [stage for stage, _ in instance.records]
        self.assertIn("cold_settings_reattach_flow_failed", stages)
        cleanup_record = next(
            values for stage, values in instance.records
            if stage == "cold_settings_reattach_cleanup"
        )
        self.assertTrue(cleanup_record["settings_preserved"])
        self.assertFalse(cleanup_record["foreground_restored"])

    def test_cold_title_scope_stops_before_press_if_any_row_is_not_granted(self):
        instance = object.__new__(Acceptance)
        instance.name = self.name
        instance.identifier = self.bundle_id
        instance.bundle = Path(self.bundle_path)
        instance.output = Path("/Users/test/Library/Caches/MiMac/cold-attach-output")
        instance.driver = Path("/tmp/permission-driver")
        instance.records = []
        instance.cold_settings_reattach = True
        pending_nodes = ordinary_permission_nodes(
            input_pending=False, control_pending=True, bluetooth=True,
        )
        instance.preflight_no_existing_sheet = lambda _scope: dict(self.cold_probe)
        instance.open_ordinary_general_permission_card = lambda **_kwargs: (
            dict(self.app_probe), self.app_pid, pending_nodes,
        )
        instance.probe = lambda: dict(self.app_probe)
        pressed = []
        instance.press = lambda *args: pressed.append(args)
        instance.record = lambda stage, values: instance.records.append((stage, values))
        with patch("permission_acceptance.capture", return_value={
            "app_closed": True, "settings_closed": True, "foreground_restored": True,
        }):
            with self.assertRaisesRegex(RuntimeError, "requires Input Monitoring, Device Control, and Bluetooth"):
                instance.run_cold_settings_reattach()
        self.assertEqual(pressed, [])
        self.assertIn("COLD_SETTINGS_REATTACH_BLOCKED", [stage for stage, _ in instance.records])

    def test_three_row_overlapping_ax_statuses_use_root_window_ownership(self):
        fixture = Path(__file__).parent / "fixtures" / "ordinary-general-three-row-overlap-ax.json"
        nodes = json.loads(fixture.read_text(encoding="utf-8"))
        surfaces = ordinary_permission_surfaces(nodes, self.name)
        self.assertIsNotNone(surfaces)
        general, _ = ordinary_general_nodes(nodes, self.name)
        self.assertTrue(all(item.get("root_window_index") == 1 for item in general))
        self.assertFalse(any(item.get("root_window_index") == 0 for item in general))
        self.assertEqual(general_input_action_target(nodes, self.name), INPUT_ROW_TITLE)
        self.assertEqual(ordinary_permission_counts(nodes, self.name), {
            "row_count": 3,
            "granted_row_count": 1,
            "rows": {"bluetooth": "granted", "device_control": "pending", "input": "pending"},
        })

        legacy_nodes = [
            {key: value for key, value in item.items()
             if key not in ("root_window_index", "root_window_title")}
            for item in nodes
        ]
        self.assertIsNotNone(ordinary_permission_surfaces(legacy_nodes, self.name))
        self.assertIsNone(ordinary_permission_counts(legacy_nodes, self.name))

    def test_overlapping_panel_status_does_not_count_as_a_general_row_status(self):
        nodes = ordinary_permission_nodes(input_pending=False, control_pending=True)
        # This label is in the General window's bounding box but not aligned to
        # either General permission row, as with the overlapping permission card.
        nodes.append(node("AXStaticText", value="已授权", bounds=ax_bounds(700, 380, 36, 14)))
        self.assertEqual(ordinary_existing_input_target(nodes, self.name), CONTROL_ROW_TITLES[0])

    def test_cold_general_flow_accepts_input_pending_with_control_pending_or_granted(self):
        both_pending = ordinary_permission_nodes(input_pending=True, control_pending=True)
        control_granted = ordinary_permission_nodes(input_pending=True, control_pending=False)
        self.assertEqual(general_input_action_target(both_pending, self.name), INPUT_ROW_TITLE)
        self.assertEqual(general_input_action_target(control_granted, self.name), INPUT_ROW_TITLE)
        overlapping_control_status = control_granted + [
            node("AXStaticText", value="已授权", bounds=ax_bounds(700, 380, 36, 14))
        ]
        self.assertEqual(general_input_action_target(overlapping_control_status, self.name), INPUT_ROW_TITLE)
        self.assertIsNone(general_input_action_target(
            ordinary_permission_nodes(input_pending=False, control_pending=True), self.name
        ))
        self.assertIsNone(general_input_action_target(
            ordinary_permission_nodes(input_pending=True, control_pending=True) + [
                node("AXWindow", self.name + " 首次设置", bounds=ax_bounds(10, 10, 400, 300))
            ], self.name
        ))

    def test_cold_general_flow_accepts_three_rows_when_bluetooth_is_already_granted(self):
        both_pending = ordinary_permission_nodes(
            input_pending=True, control_pending=True, bluetooth=True
        )
        self.assertEqual(general_input_action_target(both_pending, self.name), INPUT_ROW_TITLE)
        self.assertEqual(ordinary_permission_counts(both_pending, self.name), {
            "row_count": 3,
            "granted_row_count": 1,
            "rows": {"bluetooth": "granted", "device_control": "pending", "input": "pending"},
        })
        control_already_granted = ordinary_permission_nodes(
            input_pending=True, control_pending=False, bluetooth=True
        )
        self.assertEqual(general_input_action_target(control_already_granted, self.name), INPUT_ROW_TITLE)

        input_granted = ordinary_permission_nodes(
            input_pending=False, control_pending=True, bluetooth=True
        )
        self.assertEqual(ordinary_existing_input_target(input_granted, self.name), CONTROL_ROW_TITLES[0])
        self.assertEqual(existing_input_target(input_granted, self.name), CONTROL_ROW_TITLES[0])
        self.assertEqual(ordinary_permission_counts(input_granted, self.name)["granted_row_count"], 2)

    def test_preflight_log_reads_device_control_pending_state_independently_of_input(self):
        scenarios = (
            (ordinary_permission_nodes(input_pending=True, control_pending=True), True, "pending"),
            (ordinary_permission_nodes(input_pending=True, control_pending=False), False, "granted"),
            (ordinary_permission_nodes(input_pending=True, control_pending=True, bluetooth=True), True, "pending"),
        )
        for nodes, expected_pending, expected_state in scenarios:
            instance = object.__new__(Acceptance)
            instance.name = self.name
            instance.records = []
            instance.preflight_no_existing_sheet = lambda _scope: {
                "app": 101, "settings": 0, "front": 101,
            }
            instance.view = lambda _pid, current=nodes: current
            instance.record = lambda stage, values: instance.records.append((stage, values))
            instance.press_permission_row = lambda *_args, **_kwargs: (_ for _ in ()).throw(
                RuntimeError("stop after preflight")
            )
            with self.assertRaisesRegex(RuntimeError, "stop after preflight"):
                instance.run_general_permissions()
            preflight = next(values for stage, values in instance.records
                             if stage == "general_permissions_preflight")
            self.assertEqual(preflight["device_control_pending"], expected_pending)
            self.assertEqual(preflight["permission_rows"]["rows"]["device_control"], expected_state)

    def test_general_cleanup_verifies_both_windows_and_preserves_unowned_settings(self):
        runner = object.__new__(Acceptance)
        runner.name, runner.driver, runner.bundle = self.name, "driver", "/tmp/MiMac Dev.app"
        page = "Device Control and Data Access"
        runner.general_settings = (202, page)
        before = dict(app=101, settings=202, page=page, settings_process_count=1,
                      password=False, system_sheet=False, restart=False,
                      permission_card_window_count=1, permission_card_visible=True)
        closed = dict(before, permission_card_window_count=0, permission_card_visible=False)
        done = dict(closed, settings=0, settings_process_count=0)
        receipt = dict(app=101, settings=202, page=page, settings_closed=True)
        events = []
        runner.record = lambda stage, values: events.append(stage)
        runner.preflight_no_existing_sheet = lambda scope: before
        with self.assertRaisesRegex(RuntimeError, "already running"):
            runner.run_general_permissions()
        for change in [dict(app=102), dict(settings=203), dict(page="Other"), dict(password=True),
                       dict(system_sheet=True), dict(permission_card_window_count=2)]:
            runner.probe = lambda: dict(before, **change)
            with self.assertRaisesRegex(RuntimeError, "ownership"):
                runner.close_general_permissions(101)
        for final in (closed, before, done):
            probes = iter([before, closed, final])
            runner.probe = lambda: next(probes)
            with patch.object(runner, "press") as press, patch(
                "permission_acceptance.capture", return_value=receipt,
            ) as native:
                if final is done:
                    runner.close_general_permissions(101)
                else:
                    with self.assertRaisesRegex(RuntimeError, "still open"):
                        runner.close_general_permissions(101)
                    self.assertEqual(events, [])
                press.assert_called_once_with(101, "关闭系统权限面板")
                native.assert_called_once_with("driver", "close-general-settings", runner.bundle, "101", "202", page)
        self.assertEqual(events, ["GENERAL_PERMISSIONS_CLEANUP_PASS"])
        runner.general_settings = None
        probes = iter([dict(done, permission_card_window_count=1), done])
        with patch.object(runner, "press"), patch("permission_acceptance.capture") as native:
            runner.close_general_permissions(101)
            native.assert_not_called()

    def test_full_run_targets_each_list_row_while_bluetooth_is_pending(self):
        initial = first_use_permission_nodes(input_pending=True, bluetooth=True, bluetooth_pending=True)
        after_input = first_use_permission_nodes(bluetooth=True, bluetooth_pending=True)
        self.assertEqual(first_use_input_target(initial, self.name, allow_bluetooth_pending=True), INPUT_ROW_TITLE)
        self.assertEqual(first_use_existing_input_target(
            after_input, self.name, allow_bluetooth_pending=True,
        ), CONTROL_ROW_TITLES[0])
        self.assertIsNone(first_use_existing_input_target(initial, self.name, allow_bluetooth_pending=True))

    def test_full_general_resumes_at_bluetooth_and_checks_the_same_card(self):
        instance = object.__new__(Acceptance)
        instance.name = self.name
        initial = ordinary_permission_nodes(bluetooth=True, bluetooth_pending=True)
        complete = ordinary_permission_nodes(bluetooth=True)
        state = {"app": 101, "settings": 0, "front": 101}
        events = []
        instance.preflight_no_existing_sheet = lambda scope: state
        instance.view_if_windows_available = lambda pid: initial
        instance.view = lambda pid: initial
        instance.record = lambda stage, values: events.append(stage)
        def authorize(pid, *, scope):
            self.assertEqual((pid, scope), (101, "ordinary-general-full"))
            events.append("authorize_bluetooth")
            return bluetooth_permission_target(complete, self.name, scope)
        instance.ensure_bluetooth_permission = authorize
        with patch.object(instance, "close_general_permissions") as cleanup:
            self.assertIs(instance.run_general_permissions(), state)
        cleanup.assert_called_once_with(101)
        self.assertEqual(events, [
            "list_permissions_ready_for_bluetooth", "authorize_bluetooth", "GENERAL_PERMISSIONS_PASS",
        ])

    def test_last_first_use_grant_requires_prior_two_grants_and_closed_card(self):
        initial = bluetooth_permission_target(
            ordinary_permission_nodes(bluetooth=True, bluetooth_pending=True), self.name, "ordinary-general-full"
        )
        completed = [node("AXWindow", self.name + " 首次设置"), node("AXButton", "继续"),
                     node("AXStaticText", value="全部已授权")]
        self.assertEqual(bluetooth_completed_first_use_target(initial, completed, self.name)["counts"]["granted_row_count"], 3)
        self.assertIsNone(bluetooth_completed_first_use_target(initial, completed[:-1], self.name))
        initial["counts"]["rows"]["input"] = "pending"
        self.assertIsNone(bluetooth_completed_first_use_target(initial, completed, self.name))

    def test_ungranted_extra_bluetooth_row_blocks_both_ordinary_targets(self):
        bluetooth_pending = ordinary_permission_nodes(
            input_pending=True, control_pending=True, bluetooth=True, bluetooth_pending=True
        )
        self.assertIsNone(general_input_action_target(bluetooth_pending, self.name))
        input_already_granted = ordinary_permission_nodes(
            input_pending=False, control_pending=True, bluetooth=True, bluetooth_pending=True
        )
        self.assertIsNone(ordinary_existing_input_target(input_already_granted, self.name))
        self.assertIsNone(existing_input_target(input_already_granted, self.name))

    def test_explicit_two_list_scope_accepts_bluetooth_pending_and_keeps_strict_default(self):
        initial = ordinary_permission_nodes(
            input_pending=True, control_pending=True, bluetooth=True, bluetooth_pending=True
        )
        after_input = ordinary_permission_nodes(
            input_pending=False, control_pending=True, bluetooth=True, bluetooth_pending=True
        )
        completed = ordinary_permission_nodes(
            input_pending=False, control_pending=False, bluetooth=True, bluetooth_pending=True
        )
        self.assertIsNone(general_input_action_target(initial, self.name))
        self.assertEqual(general_input_action_target(
            initial, self.name, allow_bluetooth_pending=True,
        ), INPUT_ROW_TITLE)
        self.assertIsNone(ordinary_existing_input_target(after_input, self.name))
        self.assertEqual(ordinary_existing_input_target(
            after_input, self.name, allow_bluetooth_pending=True,
        ), CONTROL_ROW_TITLES[0])
        self.assertFalse(ordinary_permission_guide_complete(completed, self.name))
        self.assertTrue(ordinary_permission_guide_complete(
            completed, self.name, allow_bluetooth_pending=True,
        ))
        self.assertEqual(ordinary_permission_counts(completed, self.name), {
            "row_count": 3, "granted_row_count": 2,
            "rows": {"bluetooth": "pending", "device_control": "granted", "input": "granted"},
        })

    def test_same_runner_chains_list_grants_to_bluetooth_only_in_full_mode(self):
        instance = object.__new__(Acceptance)
        instance.name = self.name
        instance.two_list_permissions_only = True
        instance.records = []
        initial = ordinary_permission_nodes(
            input_pending=True, control_pending=True, bluetooth=True, bluetooth_pending=True
        )
        after_input = ordinary_permission_nodes(
            input_pending=False, control_pending=True, bluetooth=True, bluetooth_pending=True
        )
        completed = ordinary_permission_nodes(
            input_pending=False, control_pending=False, bluetooth=True, bluetooth_pending=True
        )
        view_sequence = iter((initial, after_input, completed))
        native_drops = []
        control_scope = []
        final_state = {"app": 101, "settings": 202, "front": 202}
        instance.preflight_no_existing_sheet = lambda _scope: dict(final_state, settings=0, front=101)
        instance.view_if_windows_available = lambda _pid: initial
        instance.view = lambda _pid: next(view_sequence)
        instance.press_permission_row = lambda _pid, _row: {
            "ax_press_started_at": 1.0, "ax_press_completed_at": 1.1,
        }
        instance.wait_auth_or = lambda _description, _predicate: dict(final_state, page="Input Monitoring")
        instance.record_window_latencies = lambda *_args: None
        instance.prepare_settings_for_drag = lambda state, **_kwargs: (state, {
            "focus_recovery_attempted": False,
        })
        instance.drag = lambda operation, **_kwargs: native_drops.append(operation) or {
            "performed": operation,
        }
        instance.run_existing_input = lambda **kwargs: (
            control_scope.append(kwargs["allow_bluetooth_pending"]) or dict(final_state)
        )
        instance.record = lambda stage, values: instance.records.append((stage, values))

        result = instance.run_general_permissions()

        self.assertEqual(result, final_state)
        self.assertEqual(native_drops, ["drag-input"])
        self.assertEqual(control_scope, [True])
        stages = [stage for stage, _ in instance.records]
        self.assertIn("GENERAL_TWO_LIST_PASS", stages)
        self.assertNotIn("GENERAL_PERMISSIONS_PASS", stages)
        passed = next(values for stage, values in instance.records if stage == "GENERAL_TWO_LIST_PASS")
        self.assertEqual(passed["verified_permission_scope"], ["input", "device_control"])
        self.assertEqual(passed["bluetooth_status"], "pending")
        self.assertEqual(passed["permission_rows"]["granted_row_count"], 2)
        self.assertEqual(passed["permission_rows"]["row_count"], 3)

        instance.records.clear()
        instance.two_list_permissions_only = False
        view_sequence = iter((initial, after_input, completed))
        def grant_bluetooth(pid, *, scope):
            self.assertEqual((pid, scope), (101, "ordinary-general-full"))
            instance.record("test_bluetooth_allow", {})
            return bluetooth_permission_target(ordinary_permission_nodes(bluetooth=True), self.name, scope)
        instance.ensure_bluetooth_permission = grant_bluetooth
        with patch.object(instance, "close_general_permissions") as cleanup:
            self.assertEqual(instance.run_general_permissions(), final_state)
        cleanup.assert_called_once_with(101)
        stages = [stage for stage, _ in instance.records]
        self.assertEqual(stages[-3:], [
            "list_permissions_ready_for_bluetooth", "test_bluetooth_allow", "GENERAL_PERMISSIONS_PASS",
        ])
        self.assertNotIn("GENERAL_TWO_LIST_PASS", stages)

    def test_three_row_surfaces_must_match_and_unknown_route_rows_are_rejected(self):
        nodes = ordinary_permission_nodes(
            input_pending=True, control_pending=True, bluetooth=True
        )
        missing_general_row = [item for item in nodes if item.get("title") != "蓝牙"]
        missing_card_row = [item for item in nodes if item.get("description") != BLUETOOTH_ROW_TITLES[0]]
        unknown_route = nodes + [
            node("AXButton", description="在系统设置中管理未知权限", bounds=ax_bounds(1040, 340, 220, 22))
        ]
        self.assertIsNone(ordinary_permission_surfaces(missing_general_row, self.name))
        self.assertIsNone(ordinary_permission_surfaces(missing_card_row, self.name))
        self.assertIsNone(ordinary_permission_surfaces(unknown_route, self.name))

    def test_ordinary_complete_view_requires_every_actual_row_on_both_surfaces(self):
        nodes = ordinary_permission_nodes(input_pending=False, control_pending=False)
        self.assertTrue(ordinary_permission_guide_complete(nodes, self.name))
        overlapping_card_status = nodes + [
            node("AXStaticText", value="已授权", bounds=ax_bounds(700, 380, 36, 14))
        ]
        self.assertTrue(ordinary_permission_guide_complete(overlapping_card_status, self.name))
        duplicate_row_status = nodes + [
            node("AXStaticText", value="已授权", bounds=ax_bounds(500, 210, 100, 20))
        ]
        self.assertFalse(ordinary_permission_guide_complete(duplicate_row_status, self.name))
        self.assertFalse(ordinary_permission_guide_complete(nodes + [
            node("AXWindow", self.name + " 首次设置", bounds=ax_bounds(10, 500, 400, 200))
        ], self.name))
        self.assertFalse(ordinary_permission_guide_complete(
            [item for item in nodes if not (item["role"] == "AXStaticText" and item["bounds"]["x"] == 1260 and item["bounds"]["y"] == 220)],
            self.name,
        ))

    def test_ordinary_completion_counts_and_verifies_all_three_authorized_rows(self):
        nodes = ordinary_permission_nodes(
            input_pending=False, control_pending=False, bluetooth=True
        )
        self.assertTrue(ordinary_permission_guide_complete(nodes, self.name))
        self.assertEqual(ordinary_permission_counts(nodes, self.name), {
            "row_count": 3,
            "granted_row_count": 3,
            "rows": {"bluetooth": "granted", "device_control": "granted", "input": "granted"},
        })
        bluetooth_pending = ordinary_permission_nodes(
            input_pending=False, control_pending=False, bluetooth=True, bluetooth_pending=True
        )
        self.assertFalse(ordinary_permission_guide_complete(bluetooth_pending, self.name))

    def test_ordinary_final_contract_keeps_settings_frontmost_or_exited_guards(self):
        nodes = ordinary_permission_nodes(input_pending=False, control_pending=False)
        state = {"app": 101, "settings": 202, "front": 202, "page": CONTROL_PAGES[0], "restart": False}
        self.assertTrue(existing_input_segment_granted(state, 101, 202, False, True, True, nodes, self.name))
        self.assertFalse(existing_input_segment_granted(
            {**state, "front": 101}, 101, 202, False, True, True, nodes, self.name
        ))
        self.assertFalse(existing_input_segment_granted(
            {"app": 101, "settings": 0, "front": 101, "restart": False},
            101, 202, False, True, False,
            ordinary_permission_nodes(input_pending=False, control_pending=True), self.name,
        ))


class StartupAXWindowRetryTests(unittest.TestCase):
    @staticmethod
    def ax_windows_error(pid, code=-25204):
        return RuntimeError({
            "ax_error_code": code,
            "error": "could not read root AXWindows",
            "stage": "ax_windows",
            "status": "error",
            "target_pid": pid,
        })

    def test_retries_only_current_live_pid_startup_axcannotcomplete(self):
        instance = object.__new__(Acceptance)
        calls = []
        nodes = [node("AXWindow", "MiMac Dev")]

        def view(pid):
            calls.append(pid)
            if len(calls) == 1:
                raise self.ax_windows_error(pid)
            return nodes

        instance.view = view
        with patch("permission_acceptance.pid_exists", return_value=True), \
             patch("permission_acceptance.time.sleep"):
            self.assertIs(instance.view_waiting_for_windows(23389, "Dev window tree"), nodes)
        self.assertEqual(calls, [23389, 23389])
        self.assertTrue(is_transient_ax_windows_error(self.ax_windows_error(23389), 23389))

    def test_wrong_pid_other_ax_error_or_dead_process_fails_without_retry(self):
        for error, alive in (
            (self.ax_windows_error(999), True),
            (self.ax_windows_error(23389, code=-25202), True),
            (RuntimeError({"stage": "ax_trust", "error": "Accessibility is not trusted"}), True),
            (self.ax_windows_error(23389), False),
        ):
            instance = object.__new__(Acceptance)
            calls = []
            instance.view = lambda _pid, error=error: calls.append(_pid) or (_ for _ in ()).throw(error)
            with patch("permission_acceptance.pid_exists", return_value=alive), \
                 self.assertRaises(RuntimeError):
                instance.view_waiting_for_windows(23389, "Dev window tree")
            self.assertEqual(calls, [23389])


class ExistingInputGrantTests(unittest.TestCase):
    def setUp(self):
        self.name = "MiMac Dev"
        self.nodes = ordinary_permission_nodes(input_pending=False, control_pending=False)
        self.pending_nodes = ordinary_permission_nodes(input_pending=False, control_pending=True)
        self.first_use_nodes = [
            node("AXWindow", self.name + " 首次设置"),
            node("AXButton", "继续"),
            node("AXStaticText", value="全部已授权"),
        ]

    def test_original_process_grant_passes_after_settings_exits(self):
        state = {"app": 101, "settings": 0, "front": 101, "restart": False}
        self.assertTrue(existing_input_segment_granted(
            state, 101, 202, False, True, False, self.nodes, self.name
        ))

    def test_ordinary_settings_grant_keeps_settings_open_and_frontmost(self):
        state = {
            "app": 101, "settings": 202, "front": 202, "page": CONTROL_PAGES[0],
            "restart": False,
        }
        self.assertTrue(existing_input_segment_granted(
            state, 101, 202, False, True, True, self.nodes, self.name,
        ))
        self.assertFalse(existing_input_segment_granted(
            {**state, "front": 101}, 101, 202, False, True, True, self.nodes, self.name,
        ))

    def test_two_list_scope_runs_control_drop_and_preserves_pending_bluetooth_status(self):
        instance = object.__new__(Acceptance)
        instance.name = self.name
        instance.records = []
        initial = ordinary_permission_nodes(
            input_pending=False, control_pending=True, bluetooth=True, bluetooth_pending=True
        )
        completed = ordinary_permission_nodes(
            input_pending=False, control_pending=False, bluetooth=True, bluetooth_pending=True
        )
        view_sequence = iter((initial, completed, completed))
        native_drops = []
        instance.preflight_no_existing_sheet = lambda _scope: {
            "app": 101, "settings": 0, "front": 101, "page": "",
        }
        instance.view = lambda _pid: next(view_sequence)
        instance.press_permission_row = lambda _pid, _row: {
            "ax_press_started_at": 1.0, "ax_press_completed_at": 1.1,
        }
        ready = {
            "app": 101, "settings": 202, "front": 202,
            "page": CONTROL_PAGES[0], "restart": False,
        }
        granted = {"app": 101, "settings": 0, "front": 101, "restart": False}
        waits = iter((ready, granted))

        def wait_auth_or(_description, predicate):
            result = next(waits)
            if result is granted:
                self.assertIs(predicate(result), result)
            return result

        instance.wait_auth_or = wait_auth_or
        instance.record_window_latencies = lambda *_args: None
        instance.prepare_settings_for_drag = lambda state, **_kwargs: (state, {
            "focus_recovery_attempted": False,
        })
        instance.drag = lambda operation, **_kwargs: native_drops.append(operation) or {
            "performed": operation,
        }
        instance.record = lambda stage, values: instance.records.append((stage, values))

        with patch("permission_acceptance.pid_exists", side_effect=lambda pid: pid == 101):
            result = instance.run_existing_input(allow_bluetooth_pending=True)

        self.assertEqual(result, granted)
        self.assertEqual(native_drops, ["drag-control"])
        segment = next(values for stage, values in instance.records if stage == "SEGMENT_PASS")
        self.assertEqual(segment["bluetooth_status"], "pending")
        self.assertEqual(segment["verified_permission_scope"], ["input", "device_control"])
        self.assertEqual(segment["permission_rows"]["granted_row_count"], 2)

    def test_restart_path_requires_scoped_restart_and_old_process_exit(self):
        state = {"app": 303, "settings": 0, "front": 303, "restart": False}
        self.assertTrue(existing_input_segment_granted(
            state, 101, 202, True, False, False, self.nodes, self.name
        ))
        self.assertFalse(existing_input_segment_granted(
            state, 101, 202, False, False, False, self.nodes, self.name
        ))
        self.assertFalse(existing_input_segment_granted(
            state, 101, 202, True, True, False, self.nodes, self.name
        ))

    def test_both_paths_require_settings_exit_frontmost_dev_and_authorized_panel(self):
        direct = {"app": 101, "settings": 0, "front": 101, "restart": False}
        self.assertFalse(existing_input_segment_granted(
            {**direct, "settings": 202}, 101, 202, False, True, True, self.nodes, self.name
        ))
        self.assertFalse(existing_input_segment_granted(
            {**direct, "front": 202}, 101, 202, False, True, False, self.nodes, self.name
        ))
        self.assertFalse(existing_input_segment_granted(
            direct, 101, 202, False, True, False, self.nodes[:1], self.name
        ))

    def test_first_use_control_drop_accepts_continue_with_all_authorized(self):
        state = {"app": 101, "settings": 0, "front": 101, "restart": False}
        self.assertTrue(existing_input_segment_granted(
            state, 101, 202, False, True, False, self.first_use_nodes, self.name,
            full_first_use=True,
        ))

    def test_first_use_handoff_keeps_identity_focus_and_settings_exit_guards(self):
        state = {"app": 101, "settings": 0, "front": 101, "restart": False}
        self.assertFalse(existing_input_segment_granted(
            {**state, "front": 303}, 101, 202, False, True, False,
            self.first_use_nodes, self.name, full_first_use=True,
        ))
        self.assertFalse(existing_input_segment_granted(
            {**state, "settings": 202}, 101, 202, False, True, True,
            self.first_use_nodes, self.name, full_first_use=True,
        ))
        self.assertFalse(existing_input_segment_granted(
            {**state, "app": 303}, 101, 202, False, True, False,
            self.first_use_nodes, self.name, full_first_use=True,
        ))

    def test_first_use_path_does_not_accept_the_ordinary_settings_card(self):
        state = {"app": 101, "settings": 0, "front": 101, "restart": False}
        self.assertFalse(existing_input_segment_granted(
            state, 101, 202, False, True, False, self.nodes, self.name,
            full_first_use=True,
        ))


class FullFirstUsePermissionViewTests(unittest.TestCase):
    def setUp(self):
        self.name = "MiMac Dev"
        self.nodes = [
            node("AXWindow", self.name + " 首次设置"),
            node("AXButton", "继续"),
            node("AXStaticText", value="全部已授权"),
        ]

    def test_first_use_requires_explicit_all_authorized_summary(self):
        self.assertTrue(complete_permission_view(self.nodes, self.name))
        for summary in ("已授权", "已授权 1/2"):
            partial = [dict(item) for item in self.nodes]
            partial[-1]["value"] = summary
            self.assertFalse(complete_permission_view(partial, self.name))

    def test_first_use_wait_also_requires_expected_pid_focus_and_settings_exit(self):
        acceptance = object.__new__(Acceptance)
        acceptance.name = self.name
        acceptance.view = lambda _pid: self.nodes
        state = {"app": 303, "settings": 0, "front": 303, "restart": False}
        with patch("permission_acceptance.pid_exists", return_value=False):
            self.assertIs(acceptance.granted_after_restart(state, 101, 202, 303), state)
            self.assertIsNone(acceptance.granted_after_restart(
                {**state, "front": 202}, 101, 202, 303
            ))
            self.assertIsNone(acceptance.granted_after_restart(
                {**state, "app": 304, "front": 304}, 101, 202, 303
            ))
            self.assertIsNone(acceptance.granted_after_restart(
                {**state, "settings": 202}, 101, 202, 303
            ))
        for live_pid in (101, 202):
            with patch("permission_acceptance.pid_exists", side_effect=lambda pid: pid == live_pid):
                self.assertIsNone(acceptance.granted_after_restart(state, 101, 202, 303))


class DraggableGeometryTests(unittest.TestCase):
    def setUp(self):
        self.app_pid = 101
        self.settings_pid = 202
        self.page = "Device Control and Data Access"
        self.sample = {
            "dev_pids": [self.app_pid],
            "settings_pid": self.settings_pid,
            # NSWorkspace's observer value may be stale; drag readiness uses the fresh AX probe.
            "frontmost_pid": 1239,
            "permission_card_visible": True,
            "permission_card_title_match": True,
            "settings_page_title_matches": [{
                "title": self.page,
                "bounds": [780, 144, 740, 625],
            }],
            "attachment": {
                "known": True, "attached": True, "horizontal_gap": 16,
                "top_delta": 0,
                "permission_card_bounds": [264, 144, 500, 359],
                "settings_bounds": [780, 144, 740, 625],
            },
        }

    def test_geometry_gate_uses_same_windows_and_attached_rectangles_not_stale_frontmost(self):
        self.assertTrue(draggable_window_geometry_ready(
            self.sample, self.app_pid, self.settings_pid
        ))
        variants = []
        wrong_app = dict(self.sample, dev_pids=[303])
        variants.append(wrong_app)
        wrong_settings = dict(self.sample, settings_pid=303)
        variants.append(wrong_settings)
        no_card = dict(self.sample, permission_card_visible=False)
        variants.append(no_card)
        for key, value in (("known", False), ("attached", False)):
            changed = dict(self.sample)
            changed["attachment"] = dict(self.sample["attachment"], **{key: value})
            variants.append(changed)
        for sample in variants:
            self.assertFalse(draggable_window_geometry_ready(
                sample, self.app_pid, self.settings_pid
            ))


    def test_window_observer_page_label_does_not_replace_fresh_page_probe(self):
        stale_page = dict(self.sample, settings_page_title_matches=[{"title": "Input Monitoring"}])
        self.assertTrue(draggable_window_geometry_ready(
            stale_page, self.app_pid, self.settings_pid
        ))
        ready_probe = {
            "app": self.app_pid, "settings": self.settings_pid, "front": self.settings_pid,
            "page": self.page, "password": False, "system_sheet": False, "restart": False,
            "permission_card_visible": True,
        }
        self.assertTrue(drag_page_probe_ready(
            ready_probe, self.app_pid, self.settings_pid, (self.page,)
        ))

    def test_native_drag_waits_for_attached_geometry_then_fresh_settings_probe(self):
        instance = object.__new__(Acceptance)
        instance.calls = []
        instance.records = []
        instance.latest_window_observation = lambda: {
            "sample_completed_at": 123.0, "state": self.sample,
        }
        fresh = {
            "app": self.app_pid, "settings": self.settings_pid, "front": self.settings_pid,
            "page": self.page, "password": False, "system_sheet": False, "restart": False,
            "permission_card_visible": True,
        }

        def probe(operation="probe"):
            instance.calls.append(operation)
            if operation == "probe":
                return fresh
            return {"performed": operation, "source_kind": "panel-center"}

        instance.probe = probe
        instance.record = lambda stage, values: instance.records.append((stage, values))
        result = instance.drag(
            "drag-control", permission="device-control", app_pid=self.app_pid,
            settings_pid=self.settings_pid, pages=(self.page,),
        )
        self.assertEqual(instance.calls, ["probe", "drag-control"])
        self.assertEqual(result["performed"], "drag-control")
        self.assertEqual([stage for stage, _ in instance.records], ["drag_geometry_ready"])
        event = instance.records[0][1]
        self.assertEqual(event["window_sample_completed_at"], 123.0)
        self.assertEqual(event["fresh_probe"]["front"], self.settings_pid)
        self.assertLessEqual(event["fresh_probe_started_at"], event["fresh_probe_completed_at"])

    def test_unattached_geometry_blocks_before_native_driver_call(self):
        instance = object.__new__(Acceptance)
        instance.calls = []
        instance.records = []
        instance.latest_window_observation = lambda: None
        instance.probe = lambda operation="probe": instance.calls.append(operation)
        instance.record = lambda stage, values: instance.records.append((stage, values))
        with patch("permission_acceptance.DRAG_GEOMETRY_TIMEOUT", 0):
            with self.assertRaisesRegex(RuntimeError, "timed out waiting for the attached permission card"):
                instance.drag(
                    "drag-control", permission="device-control", app_pid=self.app_pid,
                    settings_pid=self.settings_pid, pages=(self.page,),
                )
        self.assertEqual(instance.calls, ["probe"])
        self.assertEqual(instance.records[0][0], "drag_geometry_blocked")

    def test_fresh_pre_gesture_probe_must_confirm_same_app_and_settings_frontmost(self):
        ready = {
            "app": self.app_pid, "settings": self.settings_pid, "front": self.settings_pid,
            "page": self.page, "password": False, "system_sheet": False, "restart": False,
            "permission_card_visible": True,
        }
        self.assertTrue(drag_page_probe_ready(
            ready, self.app_pid, self.settings_pid, (self.page,)
        ))
        self.assertFalse(drag_page_probe_ready(
            dict(ready, front=1239), self.app_pid, self.settings_pid, (self.page,)
        ))
        self.assertFalse(drag_page_probe_ready(
            dict(ready, app=303), self.app_pid, self.settings_pid, (self.page,)
        ))
        self.assertFalse(drag_page_probe_ready(
            dict(ready, page="Input Monitoring"), self.app_pid, self.settings_pid, (self.page,)
        ))


class SettingsFocusRecoveryTests(unittest.TestCase):
    def setUp(self):
        self.app_pid = 101
        self.settings_pid = 202
        self.page = CONTROL_PAGES[0]
        self.bundle_id = "dev.mimac.app.dev"
        self.bundle_path = "/Users/test/.mygo/dev/darwin-arm64/MiMac Dev.app"
        self.state = {
            "app": self.app_pid,
            "bundle_id": self.bundle_id,
            "bundle_path": self.bundle_path,
            "settings": self.settings_pid,
            "settings_bundle_id": "com.apple.systempreferences",
            "settings_bundle_path": "/System/Applications/System Settings.app",
            "settings_process_count": 1,
            "settings_page_count": 1,
            "front": 303,
            "frontmost_bundle_id": "com.example.concurrent-app",
            "page": self.page,
            "permission_card_visible": True,
            "permission_card_window_count": 1,
            "password": False,
            "system_sheet": False,
            "restart": False,
            "extra_access_warning": False,
        }

    def test_background_exact_page_is_a_recovery_candidate_and_not_native_focus_evidence(self):
        self.assertTrue(settings_page_opened(self.state, self.app_pid, CONTROL_PAGES))
        self.assertTrue(focus_recovery_candidate(
            self.state, self.app_pid, self.settings_pid, self.page,
            self.bundle_id, self.bundle_path,
        ))
        self.assertTrue(focus_check_preflight_ready(
            self.state, self.bundle_id, self.bundle_path, INPUT_PAGES + CONTROL_PAGES,
        ))
        self.assertFalse(settings_focus_readback_ready(
            self.state, self.app_pid, self.settings_pid, self.page,
            self.bundle_id, self.bundle_path,
        ))
        self.assertFalse(settings_page_opened(
            dict(self.state, front=0), self.app_pid, CONTROL_PAGES,
        ))

    def test_recovery_rejects_changed_identity_page_or_modal_state(self):
        variants = [
            dict(self.state, app=404),
            dict(self.state, bundle_id="dev.mimac.app"),
            dict(self.state, bundle_path="/Applications/MiMac.app"),
            dict(self.state, settings=404),
            dict(self.state, settings_bundle_id="com.example.settings"),
            dict(self.state, settings_process_count=2),
            dict(self.state, settings_page_count=2),
            dict(self.state, page=INPUT_PAGES[0]),
            dict(self.state, permission_card_visible=False),
            dict(self.state, permission_card_window_count=2),
            dict(self.state, password=True),
            dict(self.state, system_sheet=True),
            dict(self.state, restart=True),
            dict(self.state, extra_access_warning=True),
        ]
        for state in variants:
            with self.subTest(state=state):
                self.assertFalse(focus_recovery_candidate(
                    state, self.app_pid, self.settings_pid, self.page,
                    self.bundle_id, self.bundle_path,
                ))

    def test_readback_requires_same_settings_process_and_exact_page(self):
        frontmost = dict(self.state, front=self.settings_pid)
        self.assertTrue(settings_focus_readback_ready(
            frontmost, self.app_pid, self.settings_pid, self.page,
            self.bundle_id, self.bundle_path,
        ))
        self.assertFalse(settings_focus_readback_ready(
            dict(frontmost, front=303), self.app_pid, self.settings_pid, self.page,
            self.bundle_id, self.bundle_path,
        ))
        self.assertTrue(settings_page_window_ready({
            "settings_pid": self.settings_pid,
            "settings_page_title_matches": [{"title": self.page}],
        }, self.settings_pid, self.page))
        self.assertFalse(settings_page_window_ready({
            "settings_pid": 404,
            "settings_page_title_matches": [{"title": self.page}],
        }, self.settings_pid, self.page))

    def test_passive_readback_retries_transient_blank_page_then_accepts_exact_page(self):
        instance = object.__new__(Acceptance)
        instance.identifier = self.bundle_id
        instance.bundle = Path(self.bundle_path)
        instance.records = []
        blank = dict(self.state, page="", settings_page_count=0)
        ready = dict(self.state, front=self.settings_pid)
        instance.probe = lambda: ready
        instance.record = lambda stage, values: instance.records.append((stage, values))

        with patch("permission_acceptance.time.sleep") as sleep:
            result, samples = instance.wait_for_settings_focus_readback(
                blank, app_pid=self.app_pid, settings_pid=self.settings_pid,
                page=self.page, original_state=self.state, flow_stage="focus-check",
            )

        self.assertIs(result, ready)
        self.assertEqual(samples, 2)
        sleep.assert_called_once()
        self.assertEqual(instance.records, [])

    def test_focus_check_uses_passive_readback_without_attached_geometry_gate(self):
        instance = object.__new__(Acceptance)
        instance.identifier = self.bundle_id
        instance.bundle = Path(self.bundle_path)
        instance.records = []
        blank = dict(self.state, page="", settings_page_count=0, front=self.settings_pid)
        ready = dict(self.state, front=self.settings_pid)
        probes = iter((blank, ready))
        instance.preflight_no_existing_sheet = lambda _scope: self.state
        instance.latest_window_observation = lambda: None
        instance.restore_settings_focus_once = lambda state, **_kwargs: (
            ready, {"attempted": True, "helper_called": True},
        )
        instance.probe = lambda: next(probes)
        instance.record = lambda stage, values: instance.records.append((stage, values))

        with patch("permission_acceptance.time.sleep"):
            instance.run_focus_check()

        passed = next(values for stage, values in instance.records if stage == "FOCUS_CHECK_PASS")
        self.assertEqual(passed["readback_samples"], 2)
        self.assertIsNone(passed["window_readback"])

    def test_passive_readback_fails_closed_on_other_page_identity_or_modal(self):
        instance = object.__new__(Acceptance)
        instance.identifier = self.bundle_id
        instance.bundle = Path(self.bundle_path)
        instance.records = []
        instance.probe = lambda: self.state
        instance.record = lambda stage, values: instance.records.append((stage, values))
        unsafe = (
            dict(self.state, page="Privacy & Security"),
            dict(self.state, page="", settings_page_count=0, app=404),
            dict(self.state, page="", settings_page_count=0, system_sheet=True),
            dict(self.state, page="", settings_page_count=0, password=True),
            dict(self.state, page="", settings_page_count=0, restart=True),
        )
        for state in unsafe:
            with self.subTest(state=state):
                instance.records.clear()
                with self.assertRaisesRegex(RuntimeError, "identity or entered a blocked state"):
                    instance.wait_for_settings_focus_readback(
                        state, app_pid=self.app_pid, settings_pid=self.settings_pid,
                        page=self.page, original_state=self.state, flow_stage="focus-check",
                    )
                self.assertEqual(instance.records[-1][0], "settings_focus_readback_failed")

    def test_passive_readback_has_a_bounded_timeout_without_reactivation(self):
        instance = object.__new__(Acceptance)
        instance.identifier = self.bundle_id
        instance.bundle = Path(self.bundle_path)
        instance.records = []
        instance.probe = lambda: self.state
        instance.record = lambda stage, values: instance.records.append((stage, values))
        blank = dict(self.state, page="", settings_page_count=0)
        with patch("permission_acceptance.FOCUS_READBACK_TIMEOUT", 0):
            with self.assertRaisesRegex(RuntimeError, "timed out waiting"):
                instance.wait_for_settings_focus_readback(
                    blank, app_pid=self.app_pid, settings_pid=self.settings_pid,
                    page=self.page, original_state=self.state, flow_stage="focus-check",
                )
        self.assertEqual(instance.records[-1][1]["reason"], "timed_out_waiting_for_exact_page_and_focus")

    def test_native_activation_is_attempted_once_and_read_back_independently(self):
        instance = object.__new__(Acceptance)
        instance.identifier = self.bundle_id
        instance.bundle = Path(self.bundle_path)
        instance.driver = Path("/tmp/permission-driver")
        instance.focus_recovery_attempts = set()
        instance.records = []
        readback = dict(self.state, front=self.settings_pid)
        instance.probe = lambda: readback
        instance.record = lambda stage, values: instance.records.append((stage, values))

        with patch("permission_acceptance.capture", return_value={
            "performed": "recover-settings-focus", "settings_frontmost_after": False,
            "frontmost_after_pid": 303, "activation_accepted": True,
            "activation_performed": True, "settings": self.settings_pid,
            "page_after": self.page,
        }) as native_call:
            result, recovery = instance.restore_settings_focus_once(
                self.state, app_pid=self.app_pid, settings_pid=self.settings_pid,
                page=self.page, stage="focus-check", visit_id="input-visit-1",
            )
            self.assertIs(result, readback)
            self.assertTrue(recovery["attempted"])
            self.assertEqual(native_call.call_count, 1)
            with self.assertRaisesRegex(RuntimeError, "already attempted once"):
                instance.restore_settings_focus_once(
                    self.state, app_pid=self.app_pid, settings_pid=self.settings_pid,
                    page=self.page, stage="focus-check-retry", visit_id="input-visit-1",
                )
            self.assertEqual(native_call.call_count, 1)
            instance.restore_settings_focus_once(
                self.state, app_pid=self.app_pid, settings_pid=self.settings_pid,
                page=self.page, stage="focus-check-reentry", visit_id="input-visit-2",
            )
            self.assertEqual(native_call.call_count, 2)

        stages = [stage for stage, _ in instance.records]
        self.assertIn("settings_focus_recovery_requested", stages)
        self.assertIn("settings_focus_recovery_native", stages)
        self.assertIn("settings_focus_recovery_readback", stages)
        self.assertEqual(instance.records[0][1]["initial_frontmost_bundle_id"],
                         "com.example.concurrent-app")
        self.assertFalse(instance.records[-2][1]["permission_change_requested"])
        self.assertFalse(instance.records[-2][1]["native_drag_performed"])

    def test_page_reentry_gets_a_fresh_visit_scope_for_one_recovery(self):
        instance = object.__new__(Acceptance)
        instance.focus_visit_sequence = 0
        instance.records = []
        visit_ids = []

        def restore(state, **kwargs):
            visit_ids.append(kwargs["visit_id"])
            return state, {"attempted": True, "action": {"activation_performed": True}}

        instance.restore_settings_focus_once = restore
        instance.record = lambda stage, values: instance.records.append((stage, values))
        for _ in range(2):
            instance.prepare_settings_for_drag(
                self.state, app_pid=self.app_pid, pages=CONTROL_PAGES,
                stage="cancel-reentry-control",
            )
        self.assertEqual(visit_ids, ["cancel-reentry-control:1", "cancel-reentry-control:2"])


class GuideCloseTraceTests(unittest.TestCase):
    def test_source_matches_close_event_and_legacy_rows_still_parse(self):
        base = ("permission_guide time=2026-12-15T12:39:43Z pid=42 event=close_button "
                "service=ListenEvent result=submitted status=unknown previous=unknown")
        self.assertNotIn("source", permission_guide_trace_event(base))
        for source in ("button", "shortcut", "menu"):
            line = base.replace("close_button", "close_" + source) + " source=" + source
            self.assertEqual(permission_guide_trace_event(line)["source"], source)
        self.assertIsNone(permission_guide_trace_event(base + " source=menu"))
        self.assertIsNone(permission_guide_trace_event(base + " source=unknown"))


class NativeDragRegressionTests(unittest.TestCase):
    def test_native_drop_receipt_binds_anonymous_operation_and_error_to_mouse_up(self):
        base = ("permission_guide time=2026-12-15T12:39:43Z pid=42 event=native_drop "
                "service=ListenEvent result=canceled status=denied previous=unknown")
        released = datetime.fromisoformat("2026-12-15T12:39:42+00:00").timestamp()
        details = " operation=none native_error=none escaped=1"
        kwargs = dict(app_pid=42, permission="input-monitoring",
                      mouse_up_posted_at=released, checked_at_epoch=released + 2)
        receipt = permission_drop_trace_evidence([base + details], **kwargs)
        self.assertEqual(receipt["operation"], "none")
        self.assertEqual(receipt["native_error"], "none")
        self.assertTrue(receipt["escaped"])
        self.assertEqual(receipt["after_mouse_up_ms"], 1000)
        self.assertNotIn("operation", permission_drop_trace_evidence([base], **kwargs))
        self.assertIsNone(permission_drop_trace_evidence([base + details.replace("none escaped", "private escaped")], **kwargs))

    def test_drag_only_preflight_accepts_readable_partial_authorization_snapshot(self):
        self.assertFalse(drag_regressions_snapshot_ready({"permission_card_visible": False, "permission_summary": ["已授权 1/2"]}))
        self.assertFalse(drag_regressions_snapshot_ready({"permission_card_visible": True, "permission_summary": []}))
        self.assertTrue(drag_regressions_snapshot_ready({"permission_card_visible": True, "permission_summary": ["已授权 1/2"]}))
        self.assertTrue(drag_regressions_snapshot_ready({"permission_card_visible": True, "permission_summary": ["未授权 0/2"]}))
        self.assertTrue(drag_regressions_snapshot_ready({"permission_card_visible": True, "permission_summary": ["已授权 2/2"]}))
        self.assertTrue(drag_regressions_snapshot_ready({"permission_card_visible": True, "permission_summary": ["全部已授权"]}))

    def acceptance(self, outcomes):
        instance = object.__new__(Acceptance)
        instance.calls = []
        instance.records = []

        def drag(operation):
            instance.calls.append(operation)
            return outcomes[operation]

        instance.drag = drag
        instance.record = lambda stage, values: instance.records.append((stage, values))
        return instance

    @staticmethod
    def same_permission_snapshot():
        return {
            "permission_state_before": {"summary": ["已授权 1/2"], "dev_controls": [{"value": "0"}]},
            "permission_state_after": {"summary": ["已授权 1/2"], "dev_controls": [{"value": "0"}]},
        }

    def test_runs_escape_and_wrong_target_before_reporting_success(self):
        instance = self.acceptance({
            "drag-cancel-escape": {"permission_state_unchanged": True,
                                   **self.same_permission_snapshot(),
                                   "source_kind": "ax-labelled-icon", "icon_hit_test": True,
                                   "drag_started_overlay_observed": True, "drag_ended_overlay_removed": True,
                                   "permission_target_reached_while_overlay_visible": True},
            "drag-wrong-target": {"permission_state_unchanged": True,
                                  **self.same_permission_snapshot(),
                                  "source_kind": "validated-centered-image-fallback", "icon_hit_test": True,
                                  "drag_started_overlay_observed": True, "drag_ended_overlay_removed": True,
                                  "target_kind": "unpermissioned-settings-title", "target_role": "AXStaticText"},
        })
        instance.drag_regressions()
        self.assertEqual(instance.calls, ["drag-cancel-escape", "drag-wrong-target"])
        self.assertEqual([stage for stage, _ in instance.records], [
            "native_drag_regression", "native_drag_regression"
        ])

    def test_stops_when_a_noop_drag_does_not_prove_unchanged_permission_state(self):
        instance = self.acceptance({
            "drag-cancel-escape": {"permission_state_unchanged": True,
                                   **self.same_permission_snapshot(),
                                   "source_kind": "ax-labelled-icon", "icon_hit_test": True,
                                   "drag_started_overlay_observed": True, "drag_ended_overlay_removed": True,
                                   "permission_target_reached_while_overlay_visible": True},
            "drag-wrong-target": {"permission_state_unchanged": False,
                                  **self.same_permission_snapshot(),
                                  "source_kind": "ax-labelled-icon", "icon_hit_test": True,
                                  "drag_started_overlay_observed": True, "drag_ended_overlay_removed": True,
                                  "target_kind": "unpermissioned-settings-title", "target_role": "AXStaticText"},
        })
        with self.assertRaisesRegex(RuntimeError, "drag-wrong-target did not prove"):
            instance.drag_regressions()
        self.assertEqual(instance.calls, ["drag-cancel-escape", "drag-wrong-target"])
        self.assertEqual(instance.records[-1][0], "native_drag_regression_failed")

    def test_requires_equal_before_and_after_permission_snapshots(self):
        changed = self.same_permission_snapshot()
        changed["permission_state_after"] = {
            "summary": ["已授权 2/2"], "dev_controls": [{"value": "1"}],
        }
        instance = self.acceptance({
            "drag-cancel-escape": {
                **changed, "permission_state_unchanged": True,
                "source_kind": "ax-labelled-icon", "icon_hit_test": True,
                "drag_started_overlay_observed": True, "drag_ended_overlay_removed": True,
                "permission_target_reached_while_overlay_visible": True,
            },
            "drag-wrong-target": {},
        })
        with self.assertRaisesRegex(RuntimeError, "drag-cancel-escape did not prove"):
            instance.drag_regressions()
        self.assertEqual(instance.calls, ["drag-cancel-escape"])

    def test_records_driver_errors_and_stops_before_the_real_drop(self):
        instance = object.__new__(Acceptance)
        instance.records = []
        instance.drag = lambda operation: (_ for _ in ()).throw(RuntimeError({"error": "unsafe target"}))
        instance.record = lambda stage, values: instance.records.append((stage, values))
        with self.assertRaises(RuntimeError):
            instance.drag_regressions()
        self.assertEqual(instance.records[0][0], "native_drag_regression_failed")
        self.assertEqual(instance.records[0][1]["case"], "drag-cancel-escape")

    def test_successful_permission_drop_keeps_the_existing_center_origin(self):
        instance = object.__new__(Acceptance)
        instance.probe = lambda _operation: {
            "performed": "drag-control", "source_kind": "panel-center",
        }
        self.assertEqual(instance.drag("drag-control")["source_kind"], "panel-center")
        instance.probe = lambda _operation: {"performed": "drag-control"}
        self.assertEqual(instance.drag("drag-control"), {"performed": "drag-control"})


class ResumeInputDropTests(unittest.TestCase):
    def setUp(self):
        self.app_name = "MiMac Dev"
        self.identity = {
            "bundle": "/Users/test/Library/Caches/MiMac/MiMac Verify.app",
            "bundle_id": "dev.mimac.verification.test",
            "sha256": "a" * 64,
        }
        self.entries = [
            {"stage": "identity", **self.identity, "mode": "full-first-use"},
            {"stage": "app_button", "app": 101, "panel_title": "MiMac Dev 系统权限",
             "row_title": INPUT_ROW_TITLE, "action": "授权…", "scope": "permissions_panel_and_row",
             "ax_press_started_at": 10.0, "ax_press_completed_at": 10.1},
            {"stage": "permission_row_action", "app": 101, "permission": "input-monitoring",
             "source": "right-side 授权…", "press_started_at": 10.0, "press_completed_at": 10.1},
            {"stage": "input_ready", "app": 101, "settings": 202},
            {"stage": "native_drop", "performed": "drag-input", "app": 101, "settings": 202},
            {"stage": "NEEDS_PASSWORD", "permission": "input-monitoring"},
        ]

    def test_resumes_dev_from_the_recorded_drop_using_its_verified_display_name(self):
        self.assertEqual(resume_input_drop_args(
            self.entries, self.identity, app_name=self.app_name,
        ), (101, 202))

    def test_resumes_the_ordinary_drop_after_authentication_timeout(self):
        ordinary = [
            {**self.entries[0], "mode": "ordinary-general-permissions"},
            *self.entries[1:],
            {"stage": "AUTH_WAIT_TIMEOUT"},
        ]
        self.assertEqual(resume_input_drop_args(ordinary, self.identity, app_name=self.app_name), (101, 202))
        with self.assertRaisesRegex(RuntimeError, "progressed beyond"):
            resume_input_drop_args(
                ordinary + [{"stage": "system_restart"}], self.identity, app_name=self.app_name,
            )

    def test_accepts_legacy_row_action_when_exact_ax_press_pair_proves_pid_and_target(self):
        legacy = [dict(entry) for entry in self.entries]
        row_action = next(entry for entry in legacy if entry.get("stage") == "permission_row_action")
        row_action.pop("app")
        self.assertEqual(resume_input_drop_args(
            legacy, self.identity, app_name=self.app_name,
        ), (101, 202))

    def test_resumes_an_isolated_qa_display_name_without_falling_back_to_dev(self):
        qa_name = "MiMac Permission QA 1924"
        qa_entries = [dict(entry) for entry in self.entries]
        button = next(entry for entry in qa_entries if entry.get("stage") == "app_button")
        button["panel_title"] = qa_name + " 系统权限"
        self.assertEqual(resume_input_drop_args(
            qa_entries, self.identity, app_name=qa_name,
        ), (101, 202))
        with self.assertRaisesRegex(RuntimeError, "verified input-monitoring setup stages"):
            resume_input_drop_args(qa_entries, self.identity, app_name="MiMac Dev")

    def test_rejects_wrong_title_and_same_display_name_from_another_bundle(self):
        qa_name = "MiMac Permission QA 1924"
        qa_entries = [dict(entry) for entry in self.entries]
        button = next(entry for entry in qa_entries if entry.get("stage") == "app_button")
        button["panel_title"] = "MiMac Dev 系统权限"
        with self.assertRaisesRegex(RuntimeError, "verified input-monitoring setup stages"):
            resume_input_drop_args(qa_entries, self.identity, app_name=qa_name)

        same_name_other_bundle = {**self.identity, "bundle_id": "dev.mimac.verification.other"}
        with self.assertRaisesRegex(RuntimeError, "different frozen bundle"):
            resume_input_drop_args(self.entries, same_name_other_bundle, app_name=self.app_name)

    def test_rejects_missing_drop_or_mismatched_identity(self):
        self.assertRaises(RuntimeError, resume_input_drop_args, self.entries[:-2], self.identity,
                          app_name=self.app_name)
        wrong = {**self.identity, "sha256": "b" * 64}
        self.assertRaises(RuntimeError, resume_input_drop_args, self.entries, wrong,
                          app_name=self.app_name)

    def test_rejects_a_run_that_has_reached_device_control(self):
        progressed = self.entries + [{"stage": "permission_row_action", "permission": "device-control"}]
        self.assertRaises(RuntimeError, resume_input_drop_args, progressed, self.identity,
                          app_name=self.app_name)


class AuthWaitTests(unittest.TestCase):
    @staticmethod
    def acceptance(timeout, probes, sample_times=None):
        from permission_acceptance import Acceptance

        instance = object.__new__(Acceptance)
        instance.auth_timeout = timeout
        instance.events = []
        instance.clock = [0.0]
        iterator = iter(probes)
        times = iter(sample_times) if sample_times is not None else None

        def probe():
            if times is not None:
                instance.clock[0] = next(times)
            return next(iterator)

        instance.probe = probe
        instance.record = lambda stage, values: instance.events.append((stage, values))
        return instance

    def run_with_clock(self, instance, stage, ready):
        with patch("permission_acceptance.time.monotonic", side_effect=lambda: instance.clock[0]), \
             patch("permission_acceptance.time.sleep"):
            return instance.wait_auth_or(stage, ready)

    def test_zero_timeout_waits_until_auth_ui_closes_then_times_out_if_cancelled(self):
        states = [
            {"password": True, "system_sheet": False},
            {"password": True, "system_sheet": False},
            {"password": False, "system_sheet": False},
            {"password": False, "system_sheet": False},
            {"password": False, "system_sheet": False},
        ]
        instance = self.acceptance(0, states, [1.0, 13.0, 14.0, 25.0, 26.1])
        with self.assertRaisesRegex(RuntimeError, "expected system confirmation did not arrive"):
            self.run_with_clock(instance, "input-monitoring", lambda _: None)
        self.assertEqual([stage for stage, _ in instance.events], [
            "AUTH_STATE_CHANGED", "NEEDS_PASSWORD", "AUTH_STATE_CHANGED", "AUTH_WAIT_TIMEOUT",
        ])
        self.assertFalse(instance.events[-1][1]["last_state"]["password_prompt"])

    def test_finite_timeout_resets_for_each_reopened_password_prompt(self):
        states = [
            {"password": True, "system_sheet": False},
            {"password": False, "system_sheet": False},
            {"password": True, "system_sheet": False},
            {"password": False, "system_sheet": False},
            {"password": False, "system_sheet": False},
        ]
        instance = self.acceptance(10, states, [1.0, 4.0, 4.1, 12.0, 12.1])
        result = self.run_with_clock(instance, "input-monitoring", lambda state: "ready" if not state["password"] and instance.clock[0] > 12 else None)
        self.assertEqual(result, "ready")
        self.assertEqual([stage for stage, _ in instance.events].count("NEEDS_PASSWORD"), 2)

    def test_finite_timeout_resets_for_reentered_regular_settings_sheet(self):
        states = [
            {"password": False, "system_sheet": True},
            {"password": False, "system_sheet": False},
            {"password": False, "system_sheet": True},
            {"password": False, "system_sheet": False},
            {"password": False, "system_sheet": False},
        ]
        instance = self.acceptance(5, states, [1.0, 2.0, 13.0, 17.0, 17.1])
        result = self.run_with_clock(instance, "input-monitoring", lambda state: "ready" if not state["system_sheet"] and instance.clock[0] > 17 else None)
        self.assertEqual(result, "ready")
        self.assertEqual([stage for stage, _ in instance.events].count("SYSTEM_SHEET_WAIT"), 2)

    def test_finite_timeout_uses_existing_post_cancel_feedback_window(self):
        states = [
            {"password": True, "system_sheet": False},
            {"password": False, "system_sheet": False},
            {"password": False, "system_sheet": False},
            {"password": False, "system_sheet": False},
        ]
        instance = self.acceptance(120, states, [1.0, 2.0, 13.0, 14.1])
        with self.assertRaisesRegex(RuntimeError, "expected system confirmation did not arrive"):
            self.run_with_clock(instance, "input-monitoring", lambda _: None)
        self.assertEqual(instance.events[-1][0], "AUTH_WAIT_TIMEOUT")

    def test_system_sheet_blocks_ready_until_dismissed(self):
        states = [
            {"password": False, "system_sheet": True, "settings": 202,
             "page": "Input Monitoring", "system_sheet_titles": ["Allow access"]},
            {"password": False, "system_sheet": False},
        ]
        instance = self.acceptance(120, states, [1.0, 2.0])
        ready_states = []
        result = self.run_with_clock(
            instance, "input-monitoring", lambda state: ready_states.append(state) or "ready"
        )
        self.assertEqual(result, "ready")
        self.assertEqual(len(ready_states), 1)
        self.assertEqual([stage for stage, _ in instance.events], [
            "AUTH_STATE_CHANGED", "SYSTEM_SHEET_WAIT", "AUTH_STATE_CHANGED",
        ])
        self.assertNotIn("sheet_titles", instance.events[1][1])

    def test_app_scoped_restart_sheet_reaches_its_ready_handler(self):
        state = {"password": False, "system_sheet": True, "restart": True}
        instance = self.acceptance(0, [state], [1.0])
        result = self.run_with_clock(
            instance, "input-monitoring", lambda probe: probe if probe["restart"] else None
        )
        self.assertIs(result, state)
        self.assertEqual([stage for stage, _ in instance.events], ["AUTH_STATE_CHANGED"])

    def test_verified_system_settings_error_stops_before_auth_wait_timeout(self):
        state = {
            "app": 101, "settings": 202, "front": 202, "page": "Input Monitoring",
            "settings_bundle_id": "com.apple.systempreferences",
            "settings_bundle_path": "/System/Applications/System Settings.app",
            "settings_identity_verified": True, "settings_process_count": 1,
            "settings_error_window_count": 1,
            "privacy_security_extension_exit_count": 0,
            "privacy_security_extension_exit_pids": [],
            "password": False, "system_sheet": False, "restart": False,
        }
        instance = self.acceptance(120, [state, state, state], [0.0, 1.0, 13.0])
        with self.assertRaisesRegex(RuntimeError, "Settings Error"):
            self.run_with_clock(instance, "input-monitoring continuation", lambda _: None)
        self.assertEqual([stage for stage, _ in instance.events], ["SYSTEM_SETTINGS_ERROR"])

    def test_same_system_settings_error_with_explicit_exit_text_records_only_extension_pid(self):
        state = {
            "app": 101, "settings": 202, "front": 202, "page": "Input Monitoring",
            "settings_bundle_id": "com.apple.systempreferences",
            "settings_bundle_path": "/System/Applications/System Settings.app",
            "settings_identity_verified": True, "settings_process_count": 1,
            "settings_error_window_count": 1,
            "privacy_security_extension_exit_count": 1,
            "privacy_security_extension_exit_pids": [90480],
            "password": False, "system_sheet": False, "restart": False,
        }
        instance = self.acceptance(120, [state], [0.0, 1.0])
        with self.assertRaisesRegex(RuntimeError, "Privacy & Security extension exited"):
            self.run_with_clock(instance, "input-monitoring continuation", lambda _: None)
        self.assertEqual([stage for stage, _ in instance.events], ["SYSTEM_SETTINGS_EXTENSION_EXITED"])
        self.assertEqual(instance.events[0][1]["privacy_security_extension_exit_pids"], [90480])
        self.assertNotIn("error_text", instance.events[0][1])

    def test_extension_pid_change_alone_does_not_interrupt_a_normal_page_transition(self):
        state = {
            "app": 101, "settings": 202, "front": 202, "page": "Input Monitoring",
            "settings_bundle_id": "com.apple.systempreferences",
            "settings_bundle_path": "/System/Applications/System Settings.app",
            "settings_identity_verified": True, "settings_process_count": 1,
            "settings_error_window_count": 0,
            "privacy_security_extension_exit_count": 0,
            "privacy_security_extension_exit_pids": [],
            "password": False, "system_sheet": False, "restart": False,
        }
        instance = self.acceptance(120, [state], [0.0, 1.0])
        instance.expected_privacy_security_extension_pids = (90480,)
        self.assertIs(
            self.run_with_clock(instance, "input-monitoring continuation", lambda _: "ready"),
            "ready",
        )
        self.assertEqual([stage for stage, _ in instance.events], ["AUTH_STATE_CHANGED"])

    def test_posted_mouse_up_is_not_a_successful_drop(self):
        from datetime import timedelta
        with TemporaryDirectory() as tmp:
            instance = object.__new__(Acceptance)
            instance.config = Path(tmp)
            instance.identifier = "dev.mimac.verification.test"
            path = instance.config / f"permission-guide-{instance.identifier}.log"
            seen = []
            instance.record = lambda name, fields: seen.append((name, fields))
            released = datetime.now(timezone.utc) - timedelta(seconds=1)
            instance.pending_native_drop = ("input-monitoring", 101, released.timestamp())
            line = (f"permission_guide time={datetime.now(timezone.utc).isoformat()} pid=101 "
                    "event=native_drop service=ListenEvent result=canceled status=denied previous=unknown")
            path.write_text(line.replace("pid=101", "pid=303"))
            instance.check_pending_native_drop()
            self.assertEqual(seen, [])
            path.write_text(line)
            with self.assertRaisesRegex(RuntimeError, "native drop canceled"):
                instance.check_pending_native_drop()
            self.assertEqual(seen[0][1]["result"], "canceled")
            self.assertIsNone(instance.pending_native_drop)

    def test_timeout_records_only_changed_redacted_state_and_last_observation(self):
        state_before = {
            "app": 101, "settings": 202, "front": 202, "restart": False,
            "system_sheet": True, "system_sheet_titles": ["Private System Sheet"],
            "password": False, "page": "Private Settings Page",
        }
        state_after = {
            "app": 101, "settings": 0, "front": 101, "restart": False,
            "system_sheet": False, "system_sheet_titles": [],
            "password": False, "page": "Private Settings Page",
        }
        instance = self.acceptance(
            0, [state_before, dict(state_before), state_after, dict(state_after)],
            [1.0, 1.5, 2.0, 14.0],
        )
        with self.assertRaisesRegex(RuntimeError, "expected system confirmation did not arrive"):
            self.run_with_clock(instance, "device-control", lambda _: None)

        self.assertEqual([stage for stage, _ in instance.events], [
            "AUTH_STATE_CHANGED", "SYSTEM_SHEET_WAIT", "AUTH_STATE_CHANGED", "AUTH_WAIT_TIMEOUT",
        ])
        final_state = {
            "app_present": True, "settings_present": False, "front": "app",
            "restart_prompt": False, "security_popup": False, "password_prompt": False,
        }
        self.assertEqual(instance.events[-2][1]["state"], final_state)
        self.assertEqual(instance.events[-1][1]["last_state"], final_state)
        for _, values in instance.events:
            encoded = json.dumps(values)
            self.assertNotIn("101", encoded)
            self.assertNotIn("202", encoded)
            self.assertNotIn("Private", encoded)


class RestartFocusRecoveryTests(unittest.TestCase):
    @staticmethod
    def state(front, *, app=101, settings=202, restart=True, above=True, page=INPUT_PAGES[0]):
        return {
            "app": app, "settings": settings, "front": front, "page": page,
            "restart": restart, "system_sheet": False, "password": False,
            "settings_above_setup": above,
        }

    @staticmethod
    def acceptance(probes):
        instance = object.__new__(Acceptance)
        instance.records = []
        instance.output = Path("/tmp/permission-acceptance")
        iterator = iter(probes)
        instance.probe = lambda: next(iterator)
        instance.record = lambda stage, values: instance.records.append((stage, values))
        return instance

    def test_restart_prompt_focus_gate_requires_same_settings_frontmost(self):
        self.assertTrue(restart_prompt_focus_ready(self.state(202), 101, 202))
        self.assertFalse(restart_prompt_focus_ready(self.state(303), 101, 202))
        self.assertFalse(restart_prompt_focus_ready(self.state(202, app=303), 101, 202))
        self.assertFalse(restart_prompt_focus_ready(self.state(202, settings=404), 101, 202))

    def test_one_time_recovery_requires_exact_app_settings_restart_and_modal_free_front(self):
        bundle = "/Users/test/Library/Caches/MiMac/MiMac Permission QA.app"
        candidate = {
            **self.state(303), "bundle_id": "dev.mimac.verification.test", "bundle_path": bundle,
            "settings_bundle_id": "com.apple.systempreferences",
            "settings_bundle_path": "/System/Applications/System Settings.app",
            "settings_process_count": 1, "settings_page_count": 1,
            "frontmost_bundle_id": "com.google.Chrome",
            "extra_access_warning": False,
            "permission_card_visible": True, "permission_card_window_count": 1,
        }
        self.assertTrue(restart_prompt_focus_recovery_candidate(
            candidate, 101, 202, "dev.mimac.verification.test", bundle,
        ))
        for change in (
            {"app": 102}, {"bundle_id": "dev.mimac.verification.other"},
            {"bundle_path": "/tmp/Other.app"}, {"settings": 404},
            {"settings_bundle_path": "/tmp/System Settings.app"},
            {"settings_page_count": 2}, {"frontmost_bundle_id": "com.apple.SecurityAgent"},
            {"restart": False}, {"password": True}, {"system_sheet": True},
            {"extra_access_warning": True}, {"permission_card_window_count": 2},
        ):
            self.assertFalse(restart_prompt_focus_recovery_candidate(
                {**candidate, **change}, 101, 202, "dev.mimac.verification.test", bundle,
            ))

    def test_native_restart_focus_action_must_match_exact_before_and_after_evidence(self):
        bundle = "/Users/test/Library/Caches/MiMac/MiMac Permission QA.app"
        before = {
            "app": 101, "settings": 202, "front": 303,
            "frontmost_bundle_id": "com.google.Chrome", "page": INPUT_PAGES[0],
            "app_bundle_id": "dev.mimac.verification.test", "app_bundle_path": bundle,
            "settings_bundle_id": "com.apple.systempreferences",
            "settings_bundle_path": "/System/Applications/System Settings.app",
            "settings_process_count": 1, "settings_page_count": 1,
            "permission_card_visible": True, "permission_card_window_count": 1,
            "password": False, "system_sheet_count": 0,
            "restart_action_visible": True, "extra_access_warning": False,
        }
        action = {
            "performed": "recover-restart-prompt-focus", "app": 101, "settings": 202,
            "expected_page": INPUT_PAGES[0], "expected_front_pid": 303,
            "expected_front_bundle_id": "com.google.Chrome", "already_frontmost": False,
            "activation_performed": True, "activation_accepted": True,
            "settings_frontmost_after": True, "frontmost_after_pid": 202,
            "restart_action_count_before": 1, "restart_action_count_after": 1,
            "page_window_count_after": 1, "system_sheet_count_after": 0,
            "password_prompt_before": False, "extra_access_warning_before": False,
            "permission_change_requested": False, "native_drag_performed": False,
            "before": before,
        }
        kwargs = {
            "app_pid": 101, "settings_pid": 202, "page": INPUT_PAGES[0],
            "front_pid": 303, "front_bundle_id": "com.google.Chrome",
            "bundle_id": "dev.mimac.verification.test", "bundle_path": bundle,
        }
        self.assertTrue(restart_prompt_focus_action_matches(action, **kwargs))
        for change in (
            {"activation_accepted": False}, {"restart_action_count_after": 0},
            {"system_sheet_count_after": 1}, {"permission_change_requested": True},
            {"expected_front_pid": 404},
            {"before": {**before, "app_bundle_path": "/tmp/Other.app"}},
        ):
            self.assertFalse(restart_prompt_focus_action_matches({**action, **change}, **kwargs))

    def test_waits_for_two_settings_samples_without_activating_settings(self):
        chrome = self.state(303)
        settings = self.state(202)
        instance = self.acceptance([settings, settings])
        with patch("permission_acceptance.time.monotonic", side_effect=iter(range(100))), \
             patch("permission_acceptance.time.sleep"):
            result = instance.wait_for_restart_prompt_focus(chrome, 101, 202)
        self.assertIs(result, settings)
        self.assertEqual([stage for stage, _ in instance.records], [
            "restart_prompt_observed", "restart_prompt_focus_recovered",
        ])
        self.assertEqual(instance.records[1][1]["consecutive_settings_samples"], 2)
        self.assertFalse(instance.records[1][1]["restart_action_performed"])

    def test_persistent_external_focus_records_resumable_interruption(self):
        chrome = self.state(303)
        instance = self.acceptance([chrome] * 10)
        clock = iter(index * 0.5 for index in range(30))
        with patch("permission_acceptance.time.monotonic", side_effect=lambda: next(clock)), \
             patch("permission_acceptance.time.sleep"):
            with self.assertRaisesRegex(RuntimeError, "no restart action was sent"):
                instance.wait_for_restart_prompt_focus(chrome, 101, 202)
        stage, values = instance.records[-1]
        self.assertEqual(stage, "RESTART_FOCUS_INTERRUPTED")
        self.assertEqual(values["phase"], "restart_prompt_before_click")
        self.assertEqual(values["reason"], "settings_did_not_regain_frontmost_ownership")
        self.assertEqual(values["last_observation"]["frontmost_pid"], 303)
        self.assertFalse(values["restart_action_performed"])
        self.assertIn("--resume-input-drop", values["resume_scope"])

    def test_resumed_page_focus_wait_keeps_front_and_cover_order_assertions(self):
        chrome = self.state(303, restart=False, page=CONTROL_PAGES[0])
        settings = self.state(202, restart=False, page=CONTROL_PAGES[0])
        instance = self.acceptance([settings, settings])
        with patch("permission_acceptance.time.monotonic", side_effect=iter(range(100))), \
             patch("permission_acceptance.time.sleep"):
            result = instance.wait_for_resumed_settings_focus(chrome, 101, 202)
        self.assertIs(result, settings)
        self.assertTrue(resumed_settings_focus_ready(settings, 101, 202))
        self.assertFalse(resumed_settings_focus_ready(
            self.state(101, restart=False, page=CONTROL_PAGES[0]), 101, 202
        ))
        self.assertEqual(instance.records[0][0], "restart_resumed_focus_verified")


class AcceptanceRecordTests(unittest.TestCase):
    def test_record_keeps_event_stage_and_timestamp_as_protocol_fields(self):
        with TemporaryDirectory() as directory:
            instance = object.__new__(Acceptance)
            instance.output = Path(directory)
            instance.record("RESTART_FOCUS_INTERRUPTED", {
                "stage": "detail-collision", "phase": "restart_prompt_before_click",
            })
            event = json.loads((Path(directory) / "run.ndjson").read_text())
        self.assertEqual(event["stage"], "RESTART_FOCUS_INTERRUPTED")
        self.assertEqual(event["phase"], "restart_prompt_before_click")
        self.assertIsInstance(event["timestamp"], (int, float))


class OrphanRestartPromptTests(unittest.TestCase):
    def setUp(self):
        self.bundle_id = "dev.mimac.verification.permission-full-20261125-1924"
        self.bundle_path = "/Users/test/Library/Caches/MiMac/MiMac Permission QA 1924.app"
        self.app_name = "MiMac Permission QA 1924"
        self.settings_pid = 202
        self.previous_app_pid = 101
        self.front_pid = 303
        self.front_bundle = "com.netease.uuremote"
        self.state = {
            "app": 0, "bundle_id": self.bundle_id, "bundle_path": self.bundle_path,
            "settings": self.settings_pid, "settings_bundle_id": "com.apple.systempreferences",
            "settings_bundle_path": "/System/Applications/System Settings.app",
            "settings_process_count": 1, "settings_page_count": 1,
            "page": INPUT_PAGES[0], "restart": True, "front": self.front_pid,
            "frontmost_bundle_id": self.front_bundle, "password": False,
            "system_sheet": False, "extra_access_warning": False,
            "restart_prompt_inspection": {
                "app_display_name": self.app_name, "app_display_name_title_count": 1,
                "restart_action_count": 1, "restart_sheet_count": 1,
                "app_name_in_restart_sheet": True, "restart_prompt_owned_by_target": True,
                "restart_sheet_name_match_count": 2,
                "matched_text_templates": ["You can quit ‘<TARGET_APP>’ now."],
            },
        }

    def owner_matches(self, state=None):
        return restart_prompt_owner_matches(
            self.state if state is None else state,
            previous_app_pid=self.previous_app_pid, settings_pid=self.settings_pid,
            app_name=self.app_name, bundle_id=self.bundle_id, bundle_path=self.bundle_path,
        )

    def test_owned_exact_sheet_allows_only_the_verified_orphan_resume(self):
        self.assertTrue(self.owner_matches())

    def test_sheet_must_name_verified_app_and_have_one_action(self):
        for change in (
            {"app_display_name": "MiMac Permission QA 1924 Other"},
            {"restart_action_count": 2}, {"restart_sheet_count": 2},
            {"app_name_in_restart_sheet": False}, {"restart_prompt_owned_by_target": False},
        ):
            with self.subTest(change=change):
                altered = {**self.state, "restart_prompt_inspection": {
                    **self.state["restart_prompt_inspection"], **change,
                }}
                self.assertFalse(self.owner_matches(altered))

    def test_orphan_restart_action_requires_exact_identity_and_timing(self):
        action = {
            "performed": "restart-owned-orphan", "app": 0,
            "previous_app_pid": self.previous_app_pid, "settings": self.settings_pid,
            "bundle_id": self.bundle_id, "bundle_path": self.bundle_path,
            "app_display_name": self.app_name,
            "expected_front_pid": self.front_pid, "expected_front_bundle_id": self.front_bundle,
            "settings_frontmost_before_action": True, "activation_performed": True,
            "activation_accepted": True, "restart_prompt_owned_by_target": True,
            "restart_action_count": 1, "restart_sheet_count": 1,
            "app_name_in_restart_sheet": True, "password_prompt_before": False,
            "password_prompt_after_activation": False,
            "permission_change_requested": False, "native_drag_performed": False,
            "activation_completed_at": 10.1, "restart_press_started_at": 10.2,
            "restart_press_completed_at": 10.3,
        }
        kwargs = {
            "previous_app_pid": self.previous_app_pid, "settings_pid": self.settings_pid,
            "front_pid": self.front_pid, "front_bundle_id": self.front_bundle,
            "bundle_id": self.bundle_id, "bundle_path": self.bundle_path,
        }
        self.assertTrue(orphan_restart_action_matches(action, **kwargs))
        self.assertFalse(orphan_restart_action_matches({**action, "bundle_path": "/Other.app"}, **kwargs))
        self.assertFalse(orphan_restart_action_matches({**action, "restart_press_completed_at": 10.0}, **kwargs))

class CancelReentryTests(unittest.TestCase):
    def setUp(self):
        self.name = "MiMac Dev"
        self.bundle = Path("/Users/test/.mygo/dev/darwin-arm64/MiMac Dev.app")

    def test_baseline_requires_input_pending_and_all_actual_rows_readable(self):
        two_pending = ordinary_permission_nodes(input_pending=True, control_pending=True)
        self.assertEqual(cancel_reentry_permission_counts(two_pending, self.name), {
            "row_count": 2,
            "granted_row_count": 0,
            "rows": {"device_control": "pending", "input": "pending"},
        })
        three_rows = ordinary_permission_nodes(
            input_pending=True, control_pending=False, bluetooth=True, bluetooth_pending=True
        )
        self.assertEqual(cancel_reentry_permission_counts(three_rows, self.name), {
            "row_count": 3,
            "granted_row_count": 1,
            "rows": {"bluetooth": "pending", "device_control": "granted", "input": "pending"},
        })
        self.assertIsNone(cancel_reentry_permission_counts(
            ordinary_permission_nodes(input_pending=False, control_pending=True), self.name
        ))

        unreadable = two_pending + [
            node("AXStaticText", value="已授权", bounds=ax_bounds(1260, 160, 90, 22))
        ]
        self.assertIsNone(cancel_reentry_permission_counts(unreadable, self.name))

    def test_startup_and_row_predicates_treat_missing_ax_snapshot_as_not_ready(self):
        self.assertFalse(ordinary_general_startup_ready(101, None, self.name))
        self.assertFalse(ordinary_general_surface_ready(None, self.name))
        self.assertIsNone(ordinary_general_nodes(None, self.name))
        self.assertIsNone(ordinary_permission_surfaces(None, self.name))
        self.assertFalse(ordinary_permission_guide_card_present(None, self.name))
        self.assertIsNone(general_input_action_target(None, self.name))
        self.assertIsNone(ordinary_existing_input_target(None, self.name))
        self.assertIsNone(existing_input_target(None, self.name))
        self.assertIsNone(ordinary_permission_counts(None, self.name))
        self.assertIsNone(cancel_reentry_permission_counts(None, self.name))
        self.assertFalse(ordinary_permission_guide_complete(None, self.name))
        self.assertFalse(complete_permission_view(None, self.name))

    def test_cancel_and_reentry_compare_input_and_each_non_target_row(self):
        before = ordinary_permission_counts(ordinary_permission_nodes(
            input_pending=True, control_pending=True, bluetooth=True
        ), self.name)
        unchanged = dict(before)
        unchanged["rows"] = dict(before["rows"])
        self.assertTrue(permission_rows_unchanged(before, unchanged))
        self.assertTrue(non_target_permission_rows_unchanged(before, unchanged))

        input_granted = {**before, "rows": {**before["rows"], "input": "granted"}}
        input_granted["granted_row_count"] = before["granted_row_count"] + 1
        self.assertFalse(permission_rows_unchanged(before, input_granted))
        self.assertTrue(non_target_permission_rows_unchanged(before, input_granted))

        for kind, new_state in (("device_control", "granted"), ("bluetooth", "pending")):
            changed = {**before, "rows": {**before["rows"], kind: new_state}}
            self.assertFalse(permission_rows_unchanged(before, changed))
            self.assertFalse(non_target_permission_rows_unchanged(before, changed))

        missing_row = {**unchanged, "rows": {"input": "pending", "device_control": "pending"}}
        self.assertFalse(permission_rows_unchanged(before, missing_row))
        self.assertFalse(non_target_permission_rows_unchanged(before, missing_row))

    def cancel_result(self):
        return {
            "status": "CANCELLED", "action": "AXPress Cancel",
            "app": 101, "settings": 202,
            "bundle_id": "dev.mimac.app.dev", "bundle_path": str(self.bundle.resolve()),
            "authentication_bundle": "com.apple.SecurityAgent",
            "frontmost_bundle_id": "com.apple.SecurityAgent",
            "settings_page": INPUT_PAGES[0], "authentication_sheet_count": 1,
            "target_page_sheet_count": 1, "target_sheet_role": "AXSheet",
            "target_sheet_source": "verified-page-subtree", "other_window_sheet_count": 0,
            "secure_field_count": 1, "cancel_button_count": 1,
            "cancel_label": "Cancel", "text_entered": False,
        }

    def test_cancel_action_requires_exact_dev_settings_sheet_and_unique_cancel(self):
        result = self.cancel_result()
        self.assertTrue(verified_cancel_result(result, 101, 202, self.bundle))
        failures = (
            {**result, "app": 303},
            {**result, "settings": 404},
            {**result, "bundle_id": "dev.mimac.app"},
            {**result, "bundle_path": "/tmp/other.app"},
            {**result, "settings_page": CONTROL_PAGES[0]},
            {**result, "frontmost_bundle_id": "com.google.Chrome"},
            {**result, "authentication_sheet_count": 2},
            {**result, "authentication_sheet_count": True},
            {**result, "target_sheet_source": "frontmost-window"},
            {**result, "other_window_sheet_count": 1},
            {**result, "target_sheet_role": "AXWindow"},
            {**result, "secure_field_count": 2},
            {**result, "cancel_button_count": 2},
            {**result, "cancel_label": "Allow"},
            {**result, "text_entered": True},
        )
        for invalid in failures:
            with self.subTest(invalid=invalid):
                self.assertFalse(verified_cancel_result(invalid, 101, 202, self.bundle))

    def test_expected_cancel_is_reported_separately_from_permission_grant_success(self):
        nodes = ordinary_permission_nodes(
            input_pending=True, control_pending=True, bluetooth=True
        )
        general_only = nodes[:4]
        instance = object.__new__(Acceptance)
        instance.bundle = self.bundle
        instance.driver = Path("/tmp/permission-driver")
        instance.name = self.name
        instance.auth_timeout = 5
        instance.records = []
        instance.preflight_no_existing_sheet = lambda _scope: {
            "app": 101, "settings": 202, "front": 202,
        }
        initial_views = iter((None, nodes))
        instance.view_if_windows_available = lambda _pid: next(initial_views, nodes)
        views = iter((nodes, general_only, nodes))
        instance.view_waiting_for_windows = lambda *_args: next(views)
        probes = iter((
            {"app": 101, "settings": 202, "front": 202, "page": INPUT_PAGES[0],
             "restart": False, "password": True, "system_sheet": True},
            {"app": 101, "settings": 202, "front": 202, "page": INPUT_PAGES[0],
             "restart": False, "password": False, "system_sheet": False},
        ))
        instance.probe = lambda: next(probes)
        instance.press_permission_row = lambda *_args: {
            "ax_press_started_at": 1.0, "ax_press_completed_at": 1.1,
        }
        instance.wait_auth_or = lambda _stage, _ready: {
            "app": 101, "settings": 202, "front": 202, "page": INPUT_PAGES[0],
        }
        instance.record_window_latencies = lambda *_args: None
        instance.prepare_settings_for_drag = lambda state, **_kwargs: (state, {
            "native_initial_focus_verified": True,
            "focus_recovery_attempted": False,
            "focus_recovery": None,
        })
        instance.drag = lambda operation, **_kwargs: {"performed": operation}
        instance.press = lambda *_args: {"status": "pressed"}
        instance.record = lambda stage, values: instance.records.append((stage, values))

        def bounded_retry(test, *_args):
            for _ in range(4):
                if result := test():
                    return result
            raise AssertionError("acceptance wait predicate never became ready")

        with patch("permission_acceptance.wait_for", side_effect=bounded_retry), \
             patch("permission_acceptance.capture", return_value=self.cancel_result()):
            instance.run_cancel_reentry()

        stages = [stage for stage, _ in instance.records]
        self.assertIn("system_auth_cancelled", stages)
        self.assertIn("cancel_permission_readback", stages)
        self.assertIn("cancel_permission_card_closed", stages)
        self.assertIn("cancel_permission_card_reentered", stages)
        self.assertIn("CANCEL_REENTRY_PASS", stages)
        self.assertNotIn("GENERAL_PERMISSIONS_PASS", stages)
        passed = next(values for stage, values in instance.records if stage == "CANCEL_REENTRY_PASS")
        self.assertFalse(passed["input_monitoring_granted"])
        self.assertFalse(passed["business_grant_verified"])
        self.assertEqual(passed["permission_rows_before"], passed["permission_rows_after_cancel"])
        self.assertEqual(passed["permission_rows_before"], passed["permission_rows_after_reentry"])


class BluetoothPermissionAcceptanceTests(unittest.TestCase):
    def setUp(self):
        self.name = "MiMac Dev"

    def test_target_reads_only_a_consistent_bluetooth_row_on_both_full_surfaces(self):
        first_use = first_use_permission_nodes(
            input_pending=True, bluetooth=True, bluetooth_pending=True,
        )
        self.assertEqual(bluetooth_permission_target(first_use, self.name, "full-first-use")["state"], "pending")
        self.assertEqual(first_use_permission_counts(first_use, self.name)["rows"]["bluetooth"], "pending")

        ordinary = ordinary_permission_nodes(
            input_pending=True, control_pending=True, bluetooth=True, bluetooth_pending=True,
        )
        self.assertEqual(bluetooth_permission_target(ordinary, self.name, "ordinary-general-full")["state"], "pending")
        self.assertIsNone(bluetooth_permission_target(ordinary, self.name, "two-list-permissions-only"))

        granted = ordinary_permission_nodes(bluetooth=True)
        self.assertEqual(bluetooth_permission_target(granted, self.name, "ordinary-general-full")["state"], "granted")
        self.assertEqual(bluetooth_permission_target(
            ordinary_permission_nodes(), self.name, "ordinary-general-full",
        )["state"], "not_present")

    def test_first_use_bluetooth_denial_is_read_back_only_as_an_exact_denied_state(self):
        denied = first_use_permission_nodes(
            control_pending=False, bluetooth=True, bluetooth_denied=True,
            summary="已授权 2/3",
        )
        target = bluetooth_permission_target(denied, self.name, "full-first-use")
        self.assertEqual(target["state"], "denied")
        self.assertEqual(target["counts"]["rows"], {
            "input": "granted", "device_control": "granted", "bluetooth": "denied",
        })
        self.assertIsNone(first_use_permission_counts(denied, self.name))
        self.assertEqual(first_use_permission_counts(
            denied, self.name, allow_bluetooth_denied=True,
        )["granted_row_count"], 2)
        self.assertIsNone(bluetooth_permission_target(
            first_use_permission_nodes(input_pending=True, bluetooth=True, bluetooth_denied=True,
                                       summary="已授权 1/3"),
            self.name, "full-first-use",
        ))

    def test_first_use_denial_contract_keeps_action_available_and_counts_only_grants(self):
        nodes = first_use_permission_nodes(
            control_pending=False, bluetooth=True, bluetooth_pending=True,
            summary="已授权 2/3",
        )
        presentation = first_use_denial_presentation_contract(nodes, self.name)
        self.assertEqual(presentation["bluetooth_display"], "授权…")
        self.assertEqual(presentation["bluetooth_ax_presentation_state"], "pending_action_available")
        self.assertEqual(presentation["summary"], "已授权 2/3")
        self.assertEqual(presentation["permission_rows"]["rows"], {
            "input": "granted", "device_control": "granted", "bluetooth": "pending",
        })
        self.assertFalse(presentation["denied_status_label_expected_on_this_surface"])
        self.assertIsNone(first_use_denial_presentation_contract(
            first_use_permission_nodes(
                control_pending=False, bluetooth=True, bluetooth_pending=True,
                summary="已授权 3/3",
            ), self.name,
        ))

    def test_bluetooth_denial_trace_must_fall_inside_the_exact_native_press_interval(self):
        action = self.native_request_evidence("ready")
        action.update({
            "performed": "AXPress Don’t Allow", "authorization_actor": "acceptance_runner",
            "deny_button_count": 1, "deny_button_label": "Don’t Allow",
            "ax_press_started_at": 1795608801.010153,
            "ax_press_completed_at": 1795608801.071064,
        })
        trace = (
            "permission_guide time=2026-11-25T12:13:21.052523Z pid=101 "
            "event=permission_change service=Bluetooth result=changed status=denied previous=not_determined"
        )
        kwargs = {
            "action": action, "pid": 101, "app_name": self.name,
            "bundle_id": "dev.mimac.app.dev", "bundle_path": Path("/tmp/MiMac Dev.app"),
            "inspected_at_epoch": 1795608801.08,
            "verification_deadline_epoch": 1795608813.0,
        }
        evidence = bluetooth_denial_trace_evidence([trace], **kwargs)
        self.assertEqual(evidence["status"], "denied")
        self.assertEqual(evidence["readback_source"], "same_app_permission_guide_trace")
        self.assertAlmostEqual(evidence["event_before_press_return_ms"], 18.541, places=2)
        self.assertIsNone(bluetooth_denial_trace_evidence([
            trace.replace("pid=101", "pid=102"),
        ], **kwargs))
        after_press_return = trace.replace("12:13:21.052523", "12:13:21.080000")
        asynchronous_action = {**action, "ax_press_completed_at": 1795608801.071064}
        asynchronous = bluetooth_denial_trace_evidence(
            [after_press_return], **{**kwargs, "action": asynchronous_action},
        )
        self.assertGreater(asynchronous["event_after_press_return_ms"], 0)
        self.assertIsNone(bluetooth_denial_trace_evidence(
            [after_press_return], **{
                **kwargs, "action": asynchronous_action,
                "verification_deadline_epoch": 1795608801.072064,
            },
        ))
        later_change = (
            "permission_guide time=2026-11-25T12:13:22.000000Z pid=101 "
            "event=permission_change service=Bluetooth result=changed status=granted previous=denied"
        )
        self.assertIsNone(bluetooth_denial_trace_evidence(
            [after_press_return, later_change], **{
                **kwargs, "action": asynchronous_action,
                "inspected_at_epoch": 1795608802.0,
            },
        ))
        self.assertIsNone(bluetooth_denial_trace_evidence([trace, trace], **kwargs))

    def test_live_denial_wait_accepts_async_trace_after_press_return_without_ui_state_change(self):
        pending_nodes = first_use_permission_nodes(
            control_pending=False, bluetooth=True, bluetooth_pending=True,
            summary="已授权 2/3",
        )
        instance = self.acceptance("runner", pending_nodes)
        action = self.native_request_evidence("ready")
        action.update({
            "performed": "AXPress Don’t Allow", "authorization_actor": "acceptance_runner",
            "deny_button_count": 1, "deny_button_label": "Don’t Allow",
            "ax_press_started_at": time.time() - 0.30,
            "ax_press_completed_at": time.time() - 0.20,
        })
        event_epoch = time.time() - 0.05
        event_time = datetime.fromtimestamp(event_epoch, timezone.utc).isoformat(timespec="microseconds").replace("+00:00", "Z")
        trace = (
            f"permission_guide time={event_time} pid=101 "
            "event=permission_change service=Bluetooth result=changed status=denied previous=not_determined"
        )
        with TemporaryDirectory() as directory:
            instance.config = Path(directory)
            instance.identifier = "dev.mimac.app.dev"
            (instance.config / "permission-guide-dev.mimac.app.dev.log").write_text(trace + "\n")
            request = self.native_request_evidence("absent")
            with patch("permission_acceptance.capture", return_value=request) as native:
                result = instance.wait_for_bluetooth_state(
                    101, "full-first-use", timeout=1, request_expected=False,
                    initial=bluetooth_permission_target(pending_nodes, self.name, "full-first-use"),
                    deny_action=action,
                )
        self.assertEqual(result["kind"], "denied")
        self.assertEqual(result["target"]["state"], "pending")
        self.assertGreater(result["capability_trace"]["event_after_press_return_ms"], 0)
        self.assertEqual(native.call_count, 1)
        self.assertEqual(native.call_args.args[1], "inspect-bluetooth-request")

    def test_native_deny_action_requires_exact_trusted_request_and_one_explicit_deny_button(self):
        action = self.native_request_evidence("ready")
        action.update({
            "performed": "AXPress Don't Allow", "authorization_actor": "acceptance_runner",
            "deny_button_count": 1, "deny_button_label": "Don't Allow",
        })
        kwargs = {
            "pid": 101, "app_name": self.name,
            "bundle_id": "dev.mimac.app.dev", "bundle_path": Path("/tmp/MiMac Dev.app"),
        }
        self.assertTrue(bluetooth_deny_action_matches(action, **kwargs))
        for change in (
            {"target_app_pid": 102}, {"system_process_trusted": False},
            {"deny_button_count": 2}, {"deny_button_label": "Cancel"},
            {"performed": "AXPress Allow"}, {"authorization_actor": "user"},
        ):
            self.assertFalse(bluetooth_deny_action_matches({**action, **change}, **kwargs))

    def test_duplicate_bluetooth_row_is_rejected(self):
        nodes = ordinary_permission_nodes(bluetooth=True, bluetooth_pending=True)
        card_row = next(item for item in nodes if item.get("description") == BLUETOOTH_ROW_TITLES[0])
        nodes.append(dict(card_row))
        self.assertIsNone(bluetooth_permission_target(nodes, self.name, "ordinary-general-full"))

    def test_prompt_match_requires_the_complete_english_title_line_and_exact_app_name(self):
        exact = "Allow “MiMac Dev” to use Bluetooth?"
        self.assertTrue(bluetooth_prompt_matches([exact], self.name))
        self.assertFalse(bluetooth_prompt_matches(["Allow “MiMac Dev Test” to use Bluetooth?"], self.name))
        self.assertFalse(bluetooth_prompt_matches(["Allow “MiMac Developer” to use Bluetooth?"], self.name))
        self.assertFalse(bluetooth_prompt_matches(["Allow “MiMac Dev” to use Microphone?"], self.name))
        self.assertFalse(bluetooth_prompt_matches([
            "Allow “MiMac Dev” to use Microphone?",
            "Bluetooth access is used to connect to the remote.",
        ], self.name))
        self.assertFalse(bluetooth_prompt_matches(["Allow ‘MiMac Dev’ to use Bluetooth?"], self.name))
        self.assertFalse(bluetooth_prompt_matches(["Allow “MiMac Dev” to access Bluetooth"], self.name))
        self.assertFalse(bluetooth_prompt_matches(["允许“MiMac Dev”使用蓝牙？"], self.name))

    def test_default_bluetooth_authorization_actor_remains_runner_allow(self):
        self.assertEqual(bluetooth_allow_actor_for_args(object()), "runner")
        self.assertEqual(bluetooth_allow_actor_for_args(type("Args", (), {"bluetooth_allow_actor": "user"})()), "user")

    def test_native_request_evidence_requires_exact_target_and_one_trusted_allow(self):
        evidence = self.native_request_evidence("ready")
        self.assertTrue(bluetooth_request_evidence_matches(
            evidence, pid=101, app_name=self.name,
            bundle_id="dev.mimac.app.dev", bundle_path=Path("/tmp/MiMac Dev.app"),
        ))
        for change in (
            {"target_app_pid": 102}, {"target_bundle_path": "/tmp/Other.app"},
            {"system_process_trusted": False}, {"allow_button_count": 2},
            {"matched_prompt_line": "Allow “MiMac Dev” to use Microphone?"},
        ):
            self.assertFalse(bluetooth_request_evidence_matches(
                {**evidence, **change}, pid=101, app_name=self.name,
                bundle_id="dev.mimac.app.dev", bundle_path=Path("/tmp/MiMac Dev.app"),
            ))

    def test_bt_native_operations_are_dispatched_before_the_full_settings_scan(self):
        source = (Path(__file__).parent / "fixtures/PermissionAcceptance.swift").read_text()
        request_dispatch = source.index("if bluetoothRequestOperation {")
        app_enumeration = source.index("let apps = NSRunningApplication.runningApplications")
        settings_tree = source.index("let settingsWindows = windows(settingsPID)")
        self.assertLess(request_dispatch, app_enumeration)
        self.assertLess(request_dispatch, settings_tree)
        self.assertIn("SecStaticCodeCheckValidity", source[:request_dispatch])
        self.assertIn("allowButtons.count == 1", source[:request_dispatch])

    def test_request_wait_uses_only_the_scoped_inspector_and_reports_one_summary(self):
        nodes = ordinary_permission_nodes(
            input_pending=True, control_pending=True, bluetooth=True, bluetooth_pending=True,
        )
        instance = self.acceptance("runner", nodes)
        with patch("permission_acceptance.capture", return_value=self.native_request_evidence("ready")) as native:
            result = instance.wait_for_bluetooth_state(
                101, "ordinary-general-full", timeout=1, request_expected=True,
            )
        self.assertEqual(result["kind"], "request")
        self.assertEqual(native.call_count, 1)
        self.assertEqual(native.call_args.args[1], "inspect-bluetooth-request")
        stage, values = instance.records[-1]
        self.assertEqual(stage, "bluetooth_state_observation")
        self.assertEqual(values["poll_count"], 1)
        self.assertGreaterEqual(values["elapsed_ms"], 0)

    def test_external_grant_is_read_back_without_runner_allow(self):
        pending = ordinary_permission_nodes(
            input_pending=True, control_pending=True, bluetooth=True, bluetooth_pending=True,
        )
        granted = ordinary_permission_nodes(bluetooth=True)
        instance = self.acceptance("runner", pending)
        views = iter((pending, granted))
        instance.view = lambda _pid: next(views)
        absent = self.native_request_evidence("absent")
        with patch("permission_acceptance.capture", side_effect=(absent, absent)) as native, \
                patch("permission_acceptance.time.sleep") as sleep:
            result = instance.wait_for_bluetooth_state(
                101, "ordinary-general-full", timeout=1, request_expected=True,
            )
        sleep.assert_called_once_with(0.05)
        self.assertEqual(result["kind"], "granted")
        self.assertEqual(result["request"]["status"], "absent")
        self.assertEqual(native.call_count, 2)
        self.assertEqual(instance.records[-1][1]["poll_count"], 2)

    def test_finish_can_resume_same_post_grant_session_without_repeating_a_drop(self):
        identity = {"bundle": "/tmp/MiMac Permission QA.app", "bundle_id": "dev.mimac.verification.finish",
                    "sha256": "a" * 64}
        entries = [
            {**identity, "stage": "identity", "timestamp": 1.0},
            {"app": 100, "settings": 200, "stage": "system_restart", "timestamp": 2.0},
            {"app": 101, "settings": 200, "front": 200, "settings_above_setup": True,
             "stage": "resumed", "timestamp": 3.0},
            {"app": 101, "settings": 200, "performed": "drag-control", "stage": "native_drop", "timestamp": 4.0},
            {"app": 101, "status": "granted", "stage": "bluetooth_permission_readback", "timestamp": 5.0},
            {"state": {"app": 101, "settings": 0, "front": 101}, "stage": "both_granted", "timestamp": 6.0},
        ]
        self.assertEqual(finish_args(entries, identity), (100, 101, 200))
        duplicate_drop = entries + [
            {"app": 101, "settings": 200, "performed": "drag-control", "stage": "native_drop", "timestamp": 7.0},
        ]
        self.assertRaises(RuntimeError, finish_args, duplicate_drop, identity)
        wrong_state = list(entries)
        wrong_state[-1] = {**wrong_state[-1], "state": {"app": 999, "settings": 0, "front": 999}}
        self.assertRaises(RuntimeError, finish_args, wrong_state, identity)
        pending_readback = list(entries)
        pending_readback[4] = {**pending_readback[4], "status": "pending"}
        self.assertRaises(RuntimeError, finish_args, pending_readback, identity)

    def test_postgrant_relaunch_requires_exact_isolated_identity_and_incomplete_step_two(self):
        state = {
            "app": 0, "settings": 0,
            "bundle_id": "dev.mimac.verification.finish",
            "bundle_path": "/tmp/MiMac Permission QA.app",
            "password": False, "system_sheet": False, "restart": False,
            "extra_access_warning": False,
        }
        progress = {"started": True, "completed": False, "step": 2}
        checkpoint = {"stage": "both_granted"}
        kwargs = {
            "bundle_id": state["bundle_id"], "bundle_path": state["bundle_path"],
            "checkpoint": checkpoint,
        }
        self.assertTrue(finish_postgrant_relaunch_preflight(state, progress, **kwargs))
        for changed_state, changed_progress, changed_checkpoint in (
            ({**state, "settings": 200}, progress, checkpoint),
            ({**state, "password": True}, progress, checkpoint),
            ({**state, "bundle_path": "/tmp/Other.app"}, progress, checkpoint),
            (state, {**progress, "step": 1}, checkpoint),
            (state, {**progress, "completed": True}, checkpoint),
            (state, progress, {"stage": "native_drop"}),
        ):
            self.assertFalse(finish_postgrant_relaunch_preflight(
                changed_state, changed_progress, **{**kwargs, "checkpoint": changed_checkpoint},
            ))

    def test_external_grant_in_ensure_records_no_runner_action(self):
        pending = ordinary_permission_nodes(
            input_pending=True, control_pending=True, bluetooth=True, bluetooth_pending=True,
        )
        granted = ordinary_permission_nodes(bluetooth=True)
        instance = self.acceptance("runner", pending)
        views = iter((pending, pending, granted))
        instance.view = lambda _pid: next(views)
        instance.press_permission_row = lambda *_args: {
            "ax_press_started_at": 1.0, "ax_press_completed_at": 1.1,
        }
        absent = self.native_request_evidence("absent")
        with patch("permission_acceptance.capture", side_effect=(absent, absent, absent)) as native:
            result = instance.ensure_bluetooth_permission(101, scope="ordinary-general-full")
        self.assertEqual(result["state"], "granted")
        self.assertEqual(native.call_count, 3)
        self.assertTrue(all(call.args[1] == "inspect-bluetooth-request" for call in native.call_args_list))
        readback = next(values for stage, values in instance.records if stage == "bluetooth_permission_readback")
        self.assertEqual(readback["authorization_actor"], "external_before_runner")
        self.assertEqual(readback["action"], "no_runner_action")

    def test_last_first_use_bluetooth_grant_requires_completed_page_and_absent_request(self):
        pending = ordinary_permission_nodes(
            bluetooth=True, bluetooth_pending=True,
        )
        initial = bluetooth_permission_target(pending, self.name, "ordinary-general-full")
        completed = [
            node("AXWindow", self.name + " 首次设置"), node("AXButton", "继续"),
            node("AXStaticText", value="全部已授权"),
        ]
        instance = self.acceptance("runner", pending)
        views = iter((pending, completed))
        instance.view = lambda _pid: next(views)
        absent = self.native_request_evidence("absent")
        with patch("permission_acceptance.capture", side_effect=(absent, absent)):
            result = instance.wait_for_bluetooth_state(
                101, "ordinary-general-full", timeout=1, request_expected=False, initial=initial,
            )
        self.assertEqual(result["kind"], "granted")
        self.assertEqual(result["readback_source"], "completed_first_use_page_summary")
        self.assertEqual(result["target"]["counts"]["granted_row_count"], 3)

    def test_unrelated_system_window_fails_closed_and_never_reaches_allow(self):
        pending = ordinary_permission_nodes(
            input_pending=True, control_pending=True, bluetooth=True, bluetooth_pending=True,
        )
        instance = self.acceptance("runner", pending)
        unrelated = self.native_request_evidence("absent")
        unrelated["status"] = "unmatched"
        with patch("permission_acceptance.capture", return_value=unrelated) as native:
            with self.assertRaisesRegex(RuntimeError, "unrelated or ambiguous"):
                instance.wait_for_bluetooth_state(
                    101, "ordinary-general-full", timeout=1, request_expected=True,
                )
        self.assertEqual(native.call_count, 1)
        self.assertEqual(native.call_args.args[1], "inspect-bluetooth-request")

    def test_cancel_before_native_request_read_does_not_press_allow(self):
        pending = ordinary_permission_nodes(
            input_pending=True, control_pending=True, bluetooth=True, bluetooth_pending=True,
        )
        instance = self.acceptance("runner", pending)
        with patch("permission_acceptance.capture", side_effect=KeyboardInterrupt) as native:
            with self.assertRaises(KeyboardInterrupt):
                instance.ensure_bluetooth_permission(101, scope="ordinary-general-full")
        self.assertEqual(native.call_count, 1)
        self.assertEqual(native.call_args.args[1], "inspect-bluetooth-request")

    def test_two_list_scope_still_accepts_bluetooth_pending_without_handling_it(self):
        nodes = ordinary_permission_nodes(
            input_pending=True, control_pending=True, bluetooth=True, bluetooth_pending=True,
        )
        self.assertEqual(general_input_action_target(
            nodes, self.name, allow_bluetooth_pending=True,
        ), INPUT_ROW_TITLE)
        self.assertIsNone(general_input_action_target(nodes, self.name))

    def acceptance(self, actor, nodes):
        instance = object.__new__(Acceptance)
        instance.name = self.name
        instance.identifier = "dev.mimac.app.dev"
        instance.bundle = Path("/tmp/MiMac Dev.app")
        instance.driver = Path("/tmp/permission-driver")
        instance.auth_timeout = 5
        instance.bluetooth_allow_actor = actor
        instance.records = []
        instance.view = lambda _pid: nodes
        instance.probe = lambda: self.fail("Bluetooth polling must use the scoped native inspector")
        instance.record = lambda stage, values: instance.records.append((stage, values))
        return instance

    def native_request_evidence(self, status):
        evidence = {
            "status": status, "target_app_pid": 101,
            "target_bundle_id": "dev.mimac.app.dev", "target_bundle_path": "/tmp/MiMac Dev.app",
            "requested_app": self.name,
        }
        if status == "ready":
            evidence.update({
                "system_process_pid": 201, "system_process_trusted": True,
                "system_bundle_id": "com.apple.UserNotificationCenter",
                "system_bundle_path": "/System/Library/CoreServices/UserNotificationCenter.app",
                "exact_prompt_line_matched": True,
                "requested_app_name_matched": True,
                "allow_button_count": 1, "allow_button_label": "Allow",
                "matched_prompt_line": "Allow “MiMac Dev” to use Bluetooth?",
            })
        return evidence

    def test_already_granted_is_readback_only_and_records_declared_user_actor(self):
        instance = self.acceptance("user", ordinary_permission_nodes(bluetooth=True))
        instance.press_permission_row = lambda *_args: self.fail("granted Bluetooth must not be pressed")
        with patch("permission_acceptance.capture") as capture_native:
            instance.ensure_bluetooth_permission(101, scope="ordinary-general-full")
        capture_native.assert_not_called()
        readback = next(values for stage, values in instance.records if stage == "bluetooth_permission_readback")
        self.assertEqual(readback["authorization_actor"], "user")
        self.assertEqual(readback["actor_source"], "operator_declaration")
        self.assertEqual(readback["action"], "readback_only")

    def test_pending_request_allow_is_scoped_and_actor_is_recorded(self):
        nodes = ordinary_permission_nodes(
            input_pending=True, control_pending=True, bluetooth=True, bluetooth_pending=True,
        )
        target = bluetooth_permission_target(nodes, self.name, "ordinary-general-full")
        granted = ordinary_permission_nodes(bluetooth=True)
        final_target = bluetooth_permission_target(granted, self.name, "ordinary-general-full")
        request = self.native_request_evidence("ready")
        instance = self.acceptance("runner", nodes)
        row_presses = []
        instance.press_permission_row = lambda pid, title: (row_presses.append((pid, title)) or {
            "ax_press_started_at": 1.0, "ax_press_completed_at": 1.1,
        })
        outcomes = iter((
            {"kind": "request", "request": request, "target": target},
            {"kind": "granted", "target": final_target},
        ))
        instance.wait_for_bluetooth_state = lambda *_args, **_kwargs: next(outcomes)
        action = {
            "performed": "AXPress Allow", "authorization_actor": "acceptance_runner",
            "requested_app": self.name, "target_bundle_id": instance.identifier,
            "target_app_pid": 101, "button_label": "Allow",
            "target_bundle_path": str(instance.bundle), "system_process_trusted": True,
            "system_bundle_id": "com.apple.UserNotificationCenter",
            "system_bundle_path": "/System/Library/CoreServices/UserNotificationCenter.app",
            "system_process_pid": 201,
            "exact_prompt_line_matched": True, "requested_app_name_matched": True,
            "allow_button_count": 1,
            "matched_prompt_line": "Allow “MiMac Dev” to use Bluetooth?",
        }
        with patch("permission_acceptance.capture", side_effect=(self.native_request_evidence("absent"), action)) as native:
            instance.ensure_bluetooth_permission(101, scope="ordinary-general-full")
        self.assertEqual(row_presses, [(101, BLUETOOTH_ROW_TITLES[0])])
        self.assertEqual(native.call_count, 2)
        saved_action = next(values for stage, values in instance.records if stage == "bluetooth_system_allow_action")
        self.assertEqual(saved_action["authorization_actor"], "acceptance_runner")
        readback = next(values for stage, values in instance.records if stage == "bluetooth_permission_readback")
        self.assertEqual(readback["authorization_actor"], "acceptance_runner")
        self.assertEqual(readback["action"], "AXPress Allow")

    def test_full_first_use_denial_uses_only_the_verified_deny_operation_and_reads_back_state(self):
        pending_nodes = first_use_permission_nodes(
            control_pending=False, bluetooth=True, bluetooth_pending=True,
            summary="已授权 2/3",
        )
        denied_nodes = first_use_permission_nodes(
            control_pending=False, bluetooth=True, bluetooth_pending=True,
            summary="已授权 2/3",
        )
        pending = bluetooth_permission_target(pending_nodes, self.name, "full-first-use")
        denied = bluetooth_permission_target(denied_nodes, self.name, "full-first-use")
        instance = self.acceptance("runner", pending_nodes)
        instance.bluetooth_deny = True
        instance.press_permission_row = lambda *_args: {
            "ax_press_started_at": 1.0, "ax_press_completed_at": 1.1,
        }
        request = self.native_request_evidence("ready")
        action = dict(request)
        action.update({
            "performed": "AXPress Don't Allow", "authorization_actor": "acceptance_runner",
            "deny_button_count": 1, "deny_button_label": "Don't Allow",
        })
        outcomes = iter((
            {"kind": "request", "request": request, "target": pending},
            {"kind": "denied", "request": self.native_request_evidence("absent"), "target": denied,
             "permission_state_source": "same_app_permission_guide_trace",
             "capability_trace": {"status": "denied"}},
        ))
        instance.wait_for_bluetooth_state = lambda *_args, **_kwargs: next(outcomes)
        with patch("permission_acceptance.capture", side_effect=(self.native_request_evidence("absent"), action)) as native:
            final = instance.ensure_bluetooth_permission(101, scope="full-first-use")
        self.assertEqual(final["state"], "denied")
        self.assertEqual([call.args[1] for call in native.call_args_list], [
            "inspect-bluetooth-request", "deny-bluetooth",
        ])
        stages = [stage for stage, _ in instance.records]
        self.assertIn("bluetooth_system_deny_action", stages)
        self.assertIn("bluetooth_permission_readback", stages)
        self.assertNotIn("bluetooth_system_allow_action", stages)
        self.assertEqual(final["presentation_state"], "pending")
        self.assertEqual(final["capability_state"], "denied")
        readback = next(values for stage, values in instance.records if stage == "bluetooth_permission_readback")
        self.assertEqual(readback["status"], "denied")
        self.assertEqual(readback["permission_state_source"], "same_app_permission_guide_trace")
        self.assertEqual(readback["permission_rows"]["rows"]["bluetooth"], "pending")

    def test_finish_stops_after_denial_readback_without_completing_first_use(self):
        pending_nodes = first_use_permission_nodes(
            control_pending=False, bluetooth=True, bluetooth_pending=True,
            summary="已授权 2/3",
        )
        denied_nodes = first_use_permission_nodes(
            control_pending=False, bluetooth=True, bluetooth_pending=True,
            summary="已授权 2/3",
        )
        ui_target = bluetooth_permission_target(denied_nodes, self.name, "full-first-use")
        denied_target = {
            **ui_target, "state": "denied", "presentation_state": "pending",
            "capability_state": "denied", "capability_source": "same_app_permission_guide_trace",
        }
        instance = object.__new__(Acceptance)
        instance.name = self.name
        instance.identifier = "dev.mimac.verification.denial"
        instance.bundle = Path("/tmp/MiMac Permission Denial QA.app")
        instance.config = Path("/tmp/unused-qa-config")
        instance.sha = "a" * 64
        instance.fixed_dev = False
        instance.bluetooth_deny = True
        instance.view_if_windows_available = lambda _pid: pending_nodes
        instance.ensure_bluetooth_permission = lambda *_args, **_kwargs: denied_target
        records = []
        instance.record = lambda stage, values: records.append((stage, values))
        instance.close = lambda pid: records.append(("closed", {"app": pid}))
        state = {"app": 101, "settings": 0, "front": 101, "page": "", "restart": False}
        instance.wait_auth_or = lambda _stage, ready: ready(state)
        instance.granted_after_restart = lambda *_args: self.fail("denial must terminate before full first-use completion")
        instance.probe = lambda *_args: self.fail("denial completion must not continue the grant flow")
        with patch("permission_acceptance.pid_exists", return_value=False):
            instance.finish(100, 101, 0)
        stages = [stage for stage, _ in records]
        self.assertIn("BLUETOOTH_DENIAL_PASS", stages)
        self.assertIn("closed", stages)
        self.assertNotIn("both_granted", stages)
        self.assertNotIn("first_use_verified", stages)

    def test_user_actor_waits_for_same_row_without_automating_allow(self):
        nodes = ordinary_permission_nodes(
            input_pending=True, control_pending=True, bluetooth=True, bluetooth_pending=True,
        )
        target = bluetooth_permission_target(nodes, self.name, "ordinary-general-full")
        final_target = bluetooth_permission_target(
            ordinary_permission_nodes(bluetooth=True), self.name, "ordinary-general-full",
        )
        request = self.native_request_evidence("ready")
        instance = self.acceptance("user", nodes)
        instance.press_permission_row = lambda *_args: {"ax_press_started_at": 1.0, "ax_press_completed_at": 1.1}
        outcomes = iter((
            {"kind": "request", "request": request, "target": target},
            {"kind": "granted", "target": final_target},
        ))
        instance.wait_for_bluetooth_state = lambda *_args, **_kwargs: next(outcomes)
        with patch("permission_acceptance.capture", return_value=self.native_request_evidence("absent")) as native:
            instance.ensure_bluetooth_permission(101, scope="ordinary-general-full")
        self.assertEqual(native.call_count, 1)
        self.assertEqual(native.call_args.args[1], "inspect-bluetooth-request")
        readback = next(values for stage, values in instance.records if stage == "bluetooth_permission_readback")
        self.assertEqual(readback["authorization_actor"], "user")
        self.assertEqual(readback["action"], "manual_allow_observed")


class FirstUseFiveScreenAcceptanceTests(unittest.TestCase):
    def setUp(self):
        self.name = "MiMac Dev"

    def test_pending_count_summary_and_keyboard_or_dual_rows(self):
        keyboard_cold = first_use_permission_nodes(
            input_pending=True, control_pending=True, microphone=True, microphone_pending=True,
        )
        self.assertEqual(first_use_progress_summary(keyboard_cold), (0, 3, "待授权 3 项"))
        self.assertEqual(
            first_use_permission_counts(keyboard_cold, self.name),
            {"row_count": 3, "granted_row_count": 0,
             "rows": {"device_control": "pending", "input": "pending", "microphone": "pending"}},
        )
        self.assertEqual(first_use_input_target(keyboard_cold, self.name, allow_bluetooth_pending=True), INPUT_ROW_TITLE)
        self.assertIsNone(first_use_input_target(keyboard_cold, self.name, allow_bluetooth_pending=False))

        dual_cold = first_use_permission_nodes(
            input_pending=True, control_pending=True,
            bluetooth=True, bluetooth_pending=True,
            microphone=True, microphone_pending=True,
        )
        self.assertEqual(first_use_progress_summary(dual_cold), (0, 4, "待授权 4 项"))
        self.assertEqual(first_use_permission_counts(dual_cold, self.name)["row_count"], 4)
        self.assertEqual(first_use_input_target(dual_cold, self.name, allow_bluetooth_pending=True), INPUT_ROW_TITLE)

        # Legacy zero-grant badge remains readable when total is known.
        legacy_cold = first_use_permission_nodes(
            input_pending=True, control_pending=True, bluetooth=True, bluetooth_pending=True, summary="尚未授权",
        )
        self.assertEqual(first_use_progress_summary(legacy_cold, 3), (0, 3, "尚未授权"))
        self.assertEqual(first_use_permission_counts(legacy_cold, self.name)["row_count"], 3)

    def test_first_use_keyboard_microphone_completion_collapses_card(self):
        pending_mic = first_use_permission_nodes(
            control_pending=False, microphone=True, microphone_pending=True,
        )
        completed_page = [
            node("AXWindow", self.name + " 首次设置", bounds=ax_bounds(0, 0, 480, 340)),
            node("AXStaticText", value="全部已授权", bounds=ax_bounds(100, 70, 140, 20)),
            node("AXButton", "继续", bounds=ax_bounds(100, 120)),
        ]
        counts = first_use_permission_counts(pending_mic, self.name)
        self.assertTrue(first_use_microphone_ready(counts))
        self.assertEqual(
            microphone_completed_first_use_counts(counts, completed_page, self.name),
            {"row_count": 3, "granted_row_count": 3,
             "rows": {"device_control": "granted", "input": "granted", "microphone": "granted"}},
        )

        runner = object.__new__(Acceptance)
        runner.name, runner.auth_timeout = self.name, 1
        runner.bundle, runner.identifier = Path("/tmp/MiMac Dev.app"), "dev.mimac.app.dev"
        runner.driver = "permission-driver"
        runner.probe = lambda: {"app": 101}
        runner.bluetooth_allow_actor = "user"
        records, presses = [], []
        runner.record = lambda stage, values: records.append((stage, values))
        runner.press_permission_row = lambda pid, title: presses.append((pid, title))
        runner.view = lambda _pid: completed_page if presses else pending_mic
        final = runner.ensure_first_use_microphone(101)
        self.assertEqual(presses, [(101, MICROPHONE_ROW_TITLE)])
        self.assertEqual(final["granted_row_count"], 3)
        self.assertEqual([stage for stage, _ in records], [
            "microphone_permission_request", "microphone_permission_readback",
        ])
        self.assertEqual(records[-1][1]["source"], "completed_first_use_page_summary")

    def test_first_use_dual_devices_chain_bluetooth_then_microphone(self):
        after_list = first_use_permission_nodes(
            control_pending=False, bluetooth=True, bluetooth_pending=True,
            microphone=True, microphone_pending=True,
        )
        after_bt = first_use_permission_nodes(
            control_pending=False, bluetooth=True, bluetooth_pending=False,
            microphone=True, microphone_pending=True,
        )
        completed_page = [
            node("AXWindow", self.name + " 首次设置", bounds=ax_bounds(0, 0, 480, 340)),
            node("AXStaticText", value="全部已授权", bounds=ax_bounds(100, 70, 140, 20)),
            node("AXButton", "继续", bounds=ax_bounds(100, 120)),
        ]
        bt_target = bluetooth_permission_target(after_list, self.name, "full-first-use")
        self.assertTrue(first_use_bluetooth_ready(bt_target))
        self.assertFalse(first_use_microphone_ready(first_use_permission_counts(after_list, self.name)))
        self.assertTrue(first_use_microphone_ready(first_use_permission_counts(after_bt, self.name)))

        with TemporaryDirectory() as tmp:
            config = Path(tmp)
            progress = config / "onboarding.json"
            progress.write_text(json.dumps({"version": 1, "started": True, "completed": False, "step": 2}))
            phase = {"step": "after_list"}
            runner = object.__new__(Acceptance)
            runner.name = self.name
            runner.config = config
            runner.fixed_dev = False
            runner.records = []
            runner.record = lambda stage, values: runner.records.append((stage, values))
            runner.check_identity = lambda: None
            runner.close = lambda pid: runner.records.append(("closed", {"app": pid}))
            runner.probe = lambda: {"app": 101, "settings": 0, "front": 101, "page": "", "restart": False}

            def view(_pid):
                if phase["step"] == "after_list":
                    return after_list
                if phase["step"] == "after_bt":
                    return after_bt
                if phase["step"] == "complete_permissions":
                    return completed_page
                if phase["step"] == "completion":
                    return [
                        node("AXWindow", self.name + " 首次设置", bounds=ax_bounds(0, 0, 480, 340)),
                        node("AXButton", "开始使用 " + self.name, bounds=ax_bounds(100, 120)),
                    ]
                return [node("AXWindow", self.name, bounds=ax_bounds(0, 0, 900, 660))]

            runner.view = view
            runner.view_if_windows_available = view

            def do_bt(_pid, *, scope):
                self.assertEqual(scope, "full-first-use")
                phase["step"] = "after_bt"
                return {"state": "granted", "counts": first_use_permission_counts(after_bt, self.name)}

            def do_mic(_pid):
                phase["step"] = "complete_permissions"
                return microphone_completed_first_use_counts(
                    first_use_permission_counts(after_bt, self.name), completed_page, self.name,
                )

            def do_press(_pid, label, *, role="AXButton"):
                runner.records.append(("pressed", {"label": label, "role": role}))
                if label == "继续":
                    phase["step"] = "completion"
                elif label == "开始使用 " + self.name:
                    progress.write_text(json.dumps({"version": 1, "started": True, "completed": True, "step": 3}))
                    phase["step"] = "done"

            runner.ensure_bluetooth_permission = do_bt
            runner.ensure_first_use_microphone = do_mic
            runner.press = do_press
            runner.wait_auth_or = lambda _stage, ready: ready(runner.probe())
            with patch("permission_acceptance.pid_exists", return_value=False):
                runner.finish(100, 101, 0)
            stages = [stage for stage, _ in runner.records]
            self.assertEqual(stages[:4], [
                "list_permissions_ready_for_bluetooth",
                "list_permissions_ready_for_microphone",
                "both_granted",
                "pressed",
            ])
            self.assertIn("PASSED", stages)

    def test_configure_onboarding_devices_enables_new_before_disabling_old(self):
        state = {"kb": True, "remote": False}

        def nodes():
            return [
                node("AXWindow", self.name + " 首次设置", bounds=ax_bounds(0, 0, 900, 660)),
                node("AXCheckBox", ONBOARDING_KEYBOARD_CHECKBOX, value=1 if state["kb"] else 0),
                node("AXCheckBox", ONBOARDING_REMOTE_CHECKBOX, value=1 if state["remote"] else 0),
                node("AXButton", "继续"),
            ]

        self.assertIs(checkbox_state(nodes(), ONBOARDING_KEYBOARD_CHECKBOX), True)
        self.assertIs(checkbox_state(nodes(), ONBOARDING_REMOTE_CHECKBOX), False)

        runner = object.__new__(Acceptance)
        runner.onboarding_devices = "remote"
        runner.view = lambda _pid: nodes()
        pressed, records = [], []
        runner.record = lambda stage, values: records.append((stage, values))

        def press(_pid, label, *, role="AXButton"):
            self.assertEqual(role, "AXCheckBox")
            pressed.append(label)
            if label == ONBOARDING_KEYBOARD_CHECKBOX:
                state["kb"] = not state["kb"]
            elif label == ONBOARDING_REMOTE_CHECKBOX:
                state["remote"] = not state["remote"]
            self.assertTrue(state["kb"] or state["remote"], "draft must never become empty during switch")

        runner.press = press
        runner.configure_onboarding_devices(101)
        self.assertEqual(pressed, [ONBOARDING_REMOTE_CHECKBOX, ONBOARDING_KEYBOARD_CHECKBOX])
        self.assertEqual(records[-1], ("onboarding_devices_selected", {
            "app": 101, "requested": "remote", "keyboard": False, "remote": True,
        }))

        # Switching from remote -> dual enables keyboard without unchecking remote.
        pressed.clear()
        runner.onboarding_devices = "dual"
        runner.configure_onboarding_devices(101)
        self.assertEqual(pressed, [ONBOARDING_KEYBOARD_CHECKBOX])
        self.assertEqual(records[-1][1], {
            "app": 101, "requested": "dual", "keyboard": True, "remote": True,
        })

    def test_finish_args_accepts_dual_device_bluetooth_and_microphone_stages(self):
        identity = {"bundle": "/tmp/MiMac Dev.app", "bundle_id": "dev.mimac.app.dev", "sha256": "a" * 64}
        entries = [
            {"stage": "identity", **identity},
            {"stage": "system_restart", "app": 100, "settings": 200},
            {"stage": "resumed", "app": 101, "settings": 200, "front": 200, "settings_above_setup": True},
            {"stage": "native_drop", "performed": "drag-control", "app": 101, "settings": 200},
            {"stage": "list_permissions_ready_for_bluetooth", "app": 101, "scope": "full-first-use",
             "permission_rows": {"rows": {"input": "granted", "device_control": "granted",
                                          "bluetooth": "pending", "microphone": "pending"}}},
            {"stage": "app_button", "app": 101, "panel_title": self.name + " 系统权限",
             "row_title": BLUETOOTH_ROW_TITLES[0], "action": "授权…", "scope": "permissions_panel_and_row"},
            {"stage": "list_permissions_ready_for_microphone", "app": 101, "scope": "full-first-use",
             "permission_rows": {"rows": {"input": "granted", "device_control": "granted",
                                          "bluetooth": "granted", "microphone": "pending"}}},
            {"stage": "app_button", "app": 101, "panel_title": self.name + " 系统权限",
             "row_title": MICROPHONE_ROW_TITLE, "action": "授权…", "scope": "permissions_panel_and_row"},
            {"stage": "microphone_permission_request", "app": 101, "scope": "full-first-use"},
            {"stage": "microphone_permission_readback", "app": 101, "scope": "full-first-use", "status": "granted"},
            {"stage": "both_granted", "app": 101, "settings": 0, "front": 101},
        ]
        self.assertEqual(finish_args(entries, identity, app_name=self.name), (100, 101, 200))


if __name__ == "__main__":
    unittest.main()

import unittest
from copy import deepcopy

import prewarming as p


def trace():
    fields = dict(engine="guillotine", backend="evmc", fusion="1", revision=13, frames=1,
                  stack=p.replay.STACK, status="success", max_depth=0)
    events = []
    for n in p.COUNTS:
        for to in ["0x000F3df6D732807Ef1319fB7B8bB8522d0Beac02",
                   "0x0000F90827F1C53a10cb7A02335B175320002935",
                   *[p.TARGET] * n,
                   "0x00000961Ef480Eb55e80D19ad83579A64c007002",
                   "0x0000BBdDc7CE488642fb579F8B00f3a590007251"]:
            events.append(dict(fields, to=to, system=to != p.TARGET))
    return events


class PrewarmingTests(unittest.TestCase):
    def test_extra_work_is_only_allowed_in_default_mode(self):
        events = trace()
        self.assertEqual(p.verify_events(events, "guillotine", True), 0)
        events.append(events[2].copy())
        self.assertEqual(p.verify_events(events, "guillotine", False), 1)
        with self.assertRaises(ValueError):
            p.verify_events(events, "guillotine", True)

    def test_invalid_frames_in_both_modes(self):
        for key, value in dict(system=0, engine="stock", backend="evm2", fusion="0",
                               frames=True, stack=17, max_depth=1, revision=14,
                               status="revert", to="0x00").items():
            events = trace()
            events[2][key] = value
            for disabled in (True, False):
                with self.subTest(key=key, disabled=disabled), self.assertRaises(ValueError):
                    p.verify_events(events, "guillotine", disabled)

    def test_missing_frame_or_wrong_system_call(self):
        events = trace()
        duplicate = deepcopy(events)
        duplicate[1] = duplicate[0]
        for bad in (events[:-1], events[:2] + events[3:], duplicate):
            for disabled in (True, False):
                with self.assertRaises(ValueError):
                    p.verify_events(bad, "guillotine", disabled)

    def test_stack_above_minimum_in_both_modes(self):
        events = trace()
        for event in events:
            event["stack"] = p.replay.STACK + 1
        for disabled in (True, False):
            with self.subTest(disabled=disabled):
                self.assertEqual(p.verify_events(events, "guillotine", disabled), 0)

    def test_transaction_before_second_system_call_in_default_mode(self):
        events = trace()
        events[1], events[2] = events[2], events[1]
        self.assertEqual(p.verify_events(events, "guillotine", False), 0)
        with self.assertRaisesRegex(ValueError, "unexpected system call"):
            p.verify_events(events, "guillotine", True)

    def test_stock_backend_without_fusion_in_both_modes(self):
        for disabled in (True, False):
            with self.subTest(disabled=disabled):
                events = trace()
                for event in events:
                    event["engine"] = "stock"
                    event["backend"] = "evm2"
                    del event["fusion"]
                self.assertEqual(p.verify_events(events, "stock", disabled), 0)
                events[2]["backend"] = "evmc"
                with self.assertRaisesRegex(ValueError, "backend"):
                    p.verify_events(events, "stock", disabled)

    def test_wrong_block_boundary(self):
        events = trace()
        events[2], events[6] = events[6], events[2]
        with self.assertRaises(ValueError):
            p.verify_events(events, "guillotine", True)

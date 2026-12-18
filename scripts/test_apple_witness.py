import copy
import json
import runpy
import unittest
from collections import Counter
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
REPORT = runpy.run_path(str(ROOT / 'scripts/apple_witness.py'))
REPLAY = REPORT['REPLAY']


class AppleReplayTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.inputs = REPORT['references'](ROOT)
        # Use the independent Linux observations for record-level parity tests.
        cls.rows = {}
        path = ROOT / 'results/epyc-witness-20261217/sequence.jsonl'
        for raw in path.read_text().splitlines():
            row = json.loads(raw)
            if row['rep'] == 0:
                row.update(panel='sequence', free=5 * 2**30)
                row.setdefault('stderr', [])
                cls.rows[row['client'], row['arm']] = row

    def check(self, row):
        return REPORT['check_record'](row, self.inputs, 346)

    def test_order_balanced_with_fresh_warmup(self):
        order = list(REPLAY['schedule']())
        self.assertEqual(len(order), 268)
        self.assertTrue(all(rep == -1 for _, _, rep, _ in order[:28]))
        self.assertTrue(all(rep >= 0 for _, _, rep, _ in order[28:]))
        for p in REPLAY['PANELS']:
            self.assertEqual(REPLAY['heights'](p)[0], 26599886)
            for c, arms in REPLAY['LINUX']['ARMS'].items():
                observed = [a for q, client, i, a in order if p == q and c == client and i >= 0]
                for start in range(len(arms)):
                    self.assertEqual(Counter(observed[start::len(arms)]),
                                     Counter({a: 12 // len(arms) for a in arms}))

    def test_raw_inputs_and_witness_size(self):
        self.assertEqual(len(self.inputs['ref']), 11)
        self.assertEqual(sum(b['transactions'] for b in self.inputs['ref'].values()), 1612)
        for row in self.rows.values():
            self.assertEqual(len(self.check(row)), 4)
        bad = copy.deepcopy(self.inputs)
        bad['training']['prior']['overlap'] = 1
        with self.assertRaises(ValueError):
            REPORT['check_inputs'](ROOT, bad)
        bad = copy.deepcopy(self.inputs)
        bad['codes']['26608672'] += 1
        with self.assertRaises(ValueError):
            REPORT['check_inputs'](ROOT, bad)

    def test_both_clients_reject_mismatches(self):
        for c in ('geth', 'ethrex'):
            for changes in (dict(free=0), dict(load=[1, 201]), dict(arm='stock'),
                            dict(arm='verify'), dict(end=0), dict(panel='fresh')):
                with self.assertRaises(ValueError):
                    self.check(dict(self.rows[c, 'shared'], **changes))
        row = copy.deepcopy(self.rows['ethrex', 'shared'])
        row['blocks'][1] = row['blocks'][1].replace(self.inputs['ref']['26608672']['receiptsRoot'], '0x0')
        with self.assertRaises(ValueError):
            self.check(row)

    def test_failed_or_missing_frame(self):
        for key in ('failures', 'compile_failures', 'contention', 'unhashed', 'interpreted', 'native'):
            row = copy.deepcopy(self.rows['ethrex', 'shared'])
            stats = json.loads(row['stderr'][-1].split(' ', 1)[1])
            stats[key] += 1
            row['stderr'][-1] = 'GUILLOTINE_RUN ' + json.dumps(stats)
            with self.assertRaises(ValueError):
                self.check(row)

    def test_geth_control_and_timing(self):
        for arm, other in [('stock', 'stockhash'), ('stockhash', 'stock')]:
            with self.assertRaises(ValueError):
                self.check(dict(self.rows['geth', arm], arm=other))
        for fail in ['coverage', 'time', 'root', 'clocks', 'unexpected']:
            row = copy.deepcopy(self.rows['geth', 'shared'])
            if fail == 'coverage':
                row['coverage'][6] -= 1
            if fail == 'time':
                row['blocks'][1]['timing']['Whole'] = 1
            if fail == 'root':
                row['blocks'][1]['stateRoot'] = '0x0'
            if fail == 'clocks':
                row['blocks'][1]['timing']['Done'] = True
            if fail == 'unexpected':
                row['stderr'].append('ignored error')
            with self.assertRaises(ValueError):
                self.check(row)

    def test_split_checks_raw_bytes(self):
        with self.assertRaises(ValueError):
            REPORT['check_split']([b'x'], [b'y', b'y'], [])
        with self.assertRaises(ValueError):
            REPORT['check_split']([b'x'], [b'y'], [[b'x']])
        with self.assertRaises(ValueError):
            REPORT['check_split']([b'x'], [b'y'], [[b'y']])
        with self.assertRaises(ValueError):
            REPORT['check_split']([b'x'], [b'x'], [])
        REPORT['check_split']([b'x'], [b'y'], [[b'z']])

    def test_complete_record_and_clock_domains(self):
        directory = ROOT / REPORT['ARCHIVE']
        rows = (directory / 'samples.jsonl').read_bytes().splitlines()
        pins = json.loads((directory / 'native.json').read_bytes())
        results = REPORT['audit'](ROOT)
        self.assertEqual(set(results), set(REPLAY['PANELS']))
        for panel in results.values():
            self.assertEqual(len(panel), 60)
        for row in results['ten'].values():
            self.assertEqual(row['first'] + row['remaining'], row['scored'])
            self.assertEqual(row['warm'] + row['scored'], row['all'])
            self.assertGreater(row['remaining'], row['point'] + row['sequence'] + row['fresh'])
            self.assertAlmostEqual(row['point_share'], row['point'] * 100 / row['scored'])
        recover = REPORT['recover']
        for changed in (rows[:-1], rows[:28] + rows[29:30] + rows[28:29] + rows[30:]):
            with self.assertRaises(ValueError):
                recover(changed, self.inputs, pins)
        with self.assertRaises(ValueError):
            recover(rows, self.inputs, dict(pins, ten=pins['ten'] + 1))
        for i in [1, 27, 29, 267]:
            changed = rows.copy()
            changed[i] = json.dumps(dict(json.loads(rows[i]), t=0))
            with self.assertRaisesRegex(ValueError, 'overlapping clocks'):
                recover(changed, self.inputs, pins)

    def test_diagnostics_are_isolated(self):
        rows = (ROOT / REPORT['ARCHIVE'] / 'repeat.jsonl').read_bytes().splitlines()
        check = REPORT['repeat_check']
        self.assertEqual(len(check(rows, self.inputs)), 6)
        with self.assertRaises(ValueError):
            check(rows[:-1], self.inputs)
        for key in ('timed', 'height', 'clock', 'route'):
            bad = rows.copy()
            x = json.loads(bad[2])
            if key == 'timed':
                x['row']['rep'] = 0
            if key == 'height':
                x['heights'][-1] += 1
            if key == 'clock':
                x['row']['t'] = 0
            if key == 'route':
                x['row']['coverage'][0] += 1
            bad[2] = json.dumps(x)
            with self.assertRaises(ValueError):
                check(bad, self.inputs)

    def test_no_timing_credit_for_rejected_repeat(self):
        rows = (ROOT / REPORT['ARCHIVE'] / 'rechecks.jsonl').read_bytes().splitlines()
        check = REPORT['check_rejections']
        self.assertIsNone(check(rows, self.inputs))
        for failure in ('frames', 'hits', 'accepted', 'status'):
            bad = rows.copy()
            row = json.loads(bad[0])
            if failure == 'frames':
                row['coverage'][6] -= 1
            if failure == 'hits':
                row['blocks'][-1]['timing']['Checks'][2:4] = [1, 1]
            if failure == 'accepted':
                row = json.loads(bad[2])
            if failure == 'status':
                row['blocks'][-1]['stats']['failures'] += 1
            bad[0] = json.dumps(row)
            with self.assertRaises(ValueError):
                check(bad, self.inputs)

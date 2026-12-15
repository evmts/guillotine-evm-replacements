import json
from pathlib import Path
import runpy
import unittest

runner = runpy.run_path(str(Path(__file__).with_name("run-workloads.py")))


class WorkloadChecks(unittest.TestCase):
    def test_read_cache_difference_is_narrow(self):
        names = ["staticcall_violations", *map(str, range(26))]
        stock = [f"PARITY {name} gas=12 db=[other] tr=[data]" for name in names]
        entry = f"{0x99:040x}:{{b=0,n=0,ch={runner['EMPTY_HASH']},st=Unmodified,ex=false,s=[]}}"
        adapter = stock.copy()
        adapter[0] = stock[0].replace("other", entry + ";other")
        check = runner["checked_parity"]
        check(stock, adapter)
        for field, change in (("data", "lost"), ("gas=12", "gas=11"), ("ex=false", "ex=true"),
                              ("Unmodified", "Modified"), ("b=0", "b=1"), ("s=[]", "s=[1]")):
            with self.assertRaises(ValueError):
                check(stock, [adapter[0].replace(field, change), *adapter[1:]])
        with self.assertRaises(ValueError):
            check(stock, [stock[0], stock[1].replace("other", entry + ";other"), *stock[2:]])

    def test_engine_receipt(self):
        stats = dict(native=2, interpreted=33, frames=35, published=33, discarded=0,
                     compile_failures=0, failures=0, unhashed=0, contention=0)
        line = "GUILLOTINE_RUN " + json.dumps(stats)
        check = runner["checked_stats"]
        check(line, 1)
        for invalid in ("", line + "\n" + line, *( "GUILLOTINE_RUN " + json.dumps(
                dict(stats, **{k: v + 1})) for k, v in stats.items())):
            with self.assertRaises(ValueError):
                check(invalid, 1)

    def test_all_cases_required_once(self):
        lines = [f"BENCH {case} 45 10 0 0 33 " for case in runner["CASES"]]
        parse = runner["parse_bench"]
        self.assertEqual(len(parse(lines)), 7)
        for invalid in (lines[1:], lines + lines[:1], lines[:-1] + lines[:1]):
            with self.assertRaises(ValueError):
                parse(invalid)


if __name__ == "__main__":
    unittest.main()

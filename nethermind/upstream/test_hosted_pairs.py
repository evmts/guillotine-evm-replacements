import json
import unittest

from hosted_pairs import REFERENCE, sample, verify


def receipts():
    return "".join(
        f"Hosted frames native=100000 interpreted=1 compiled=1\n"
        f"Guillotine coverage {case}: 100001/100001 selected frames\n"
        f"Verified {case}: {json.dumps(entry['receipt'])}\n"
        for case, entry in REFERENCE.items()
    )


def fixture():
    params = "Chain=Arithmetic&Cancelable=False&Engine=Guillotine"
    report = dict(Parameters=params, Measurements=[
        dict(IterationMode="Workload", IterationStage="Actual", IterationIndex=i,
             Operations=3846, Nanoseconds=7692) for i in range(1, 9)
    ])
    text = f"[{params.replace('&', ', ')}]\n"
    text += "".join(f"WorkloadActual {i}: 3846 op, 7692.00 ns\n" for i in range(1, 9))
    text += ("// GC: 0 0 0 0 3846\n"
             "Hosted frames native=100009 interpreted=1 compiled=1\n"
             "Guillotine coverage Arithmetic: 100010/100010 selected frames\n")
    return text, report


class AuditTests(unittest.TestCase):
    def test_warmup(self):
        text = receipts()
        self.assertEqual(set(verify(text)), set(REFERENCE))
        for wrong in (text.replace('"gas": 11536', '"gas": 0'), text + text,
                      text.replace("100001/", "100000/"), text.replace("compiled=1", "compiled=0"),
                      text.replace("native=100000 interpreted=1", "native=0 interpreted=100001")):
            with self.assertRaises(ValueError):
                verify(wrong)

    def test_samples(self):
        text, report = fixture()
        warm = verify(receipts())["Arithmetic"]

        def read(log):
            return sample(log, report, "Arithmetic", "Guillotine", warm)

        self.assertEqual(read(text)["median_ns_per_opcode"], 2)
        for wrong in (text.replace("100010/", "100009/"), text.replace("7692.00", "1.00"),
                      text.replace("Guillotine", "Nethermind"), text.replace("0 3846", "0 7692"),
                      text.replace("native=100009 interpreted=1", "native=100008 interpreted=2"),
                      text.replace("WorkloadActual 1", "WorkloadWarmup 1")):
            with self.assertRaises(ValueError):
                read(wrong)
        report["Measurements"].pop()
        with self.assertRaises(ValueError):
            read(text)


if __name__ == "__main__":
    unittest.main()

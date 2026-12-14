"""Local ABI diagnostic. Report per-frame CPU and wall times, never a block score."""
from argparse import ArgumentParser
from hashlib import sha256
import json
import os
from pathlib import Path
from statistics import median
import subprocess


def run(tool, lib, *args):
    return subprocess.check_output([tool, lib, *map(str, args)], text=True)


def main():
    parser = ArgumentParser(description=__doc__)
    parser.add_argument('tools', type=Path)
    parser.add_argument('control', type=Path)
    parser.add_argument('reuse', type=Path)
    parser.add_argument('--pairs', type=int, default=6)
    args = parser.parse_args()
    if args.pairs < 2 or args.pairs % 2:
        parser.error('Choose a positive even number of pairs for balanced ordering')
    if 'GUILLOTINE_NO_KECCAK_CACHE' in os.environ:
        parser.error('Unset GUILLOTINE_NO_KECCAK_CACHE')
    libs = [p.resolve(strict=True) for p in (args.control, args.reuse)]
    hashes = [sha256(p.read_bytes()).hexdigest() for p in libs]
    if hashes[0] == hashes[1]:
        parser.error('Control and candidate must be distinct builds')
    emit = lambda **data: print(json.dumps(data), flush=True)
    for lib, digest in zip(libs, hashes):
        emit(library=digest, storage=run(args.tools / 'storage', lib).strip(),
             accounts=run(args.tools / 'accounts', lib, 'writeback').strip())
    # Each process starts with an empty cache. "unique" measures insertion cost.
    cases = {
        'short': (32, 20000, 1, 0), 'medium': (1024, 6000, 1, 0),
        'large': (8192, 2000, 1, 0), 'limit': (24576, 1000, 1, 0),
        'unique': (8192, 1000, 1000, 0), 'rotating': (8192, 2000, 128, 0),
        'storage': (8192, 1600, 1, 1),
    }
    for index, (case, params) in enumerate(cases.items()):
        results = []
        for i in range(args.pairs):
            order = [0, 1] if (i + index) % 2 == 0 else [1, 0]
            pair = {k: json.loads(run(args.tools / 'calls', libs[k], *params)) for k in order}
            stable = [{k: v for k, v in pair[a].items() if k not in ('wall_ns', 'cpu_ns')}
                      for a in (0, 1)]
            if stable[0] != stable[1]:
                raise RuntimeError(f'{case} pair {i} correctness or tier mismatch {pair}')
            emit(case=case, order=order, pair=pair)
            results.append(pair)
        for clock in ('wall_ns', 'cpu_ns'):
            emit(case=case, clock=clock,
                 control=median(p[0][clock] for p in results),
                 reuse=median(p[1][clock] for p in results),
                 speedup=median(p[0][clock] / p[1][clock] for p in results))


if __name__ == '__main__':
    main()

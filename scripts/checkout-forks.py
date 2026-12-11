#!/usr/bin/env python3
"""Check out the exact published integration commits with Jujutsu."""

import argparse
import json
import subprocess
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
FORKS = json.loads((ROOT / "forks.json").read_text())


def jj(*args, capture_output=False):
    return subprocess.run(["jj", *args], check=True, text=True, capture_output=capture_output)


def checkout(name):
    spec = FORKS[name]
    destination = ROOT / name / "upstream"
    if not destination.exists():
        jj("git", "clone", "--branch", spec["branch"], spec["repository"], str(destination))
        jj("-R", str(destination), "new", spec["commit"])
    if not (destination / ".jj").is_dir():
        raise SystemExit(f"{destination} already exists. Use a fresh directory for the jj checkout.")
    current = jj("-R", str(destination), "log", "-r", "@-", "--no-graph",
                 "-T", "commit_id", capture_output=True).stdout.strip()
    changes = jj("-R", str(destination), "diff", "--summary", capture_output=True).stdout.strip()
    if current != spec["commit"] or changes:
        raise SystemExit(f"{destination} must be a clean checkout of {spec['commit']}")
    print(f"{name} {current} at {destination}")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("clients", nargs="*", metavar="client",
                        help=f"available clients: {', '.join(FORKS)} (default: all)")
    args = parser.parse_args()
    for client in args.clients or FORKS:
        if client not in FORKS:
            parser.error(f"unknown client {client}")
        checkout(client)

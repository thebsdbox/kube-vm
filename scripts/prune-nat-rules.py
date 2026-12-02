#!/usr/bin/env python3
"""List (or delete) tagged kube-vm rules whose private NAT TAP is gone."""

import argparse
import re
import shlex
import shutil
import socket
import subprocess


def orphan_rules(binary, table):
    output = subprocess.check_output([binary, "-w", "5", "-t", table, "-S"], text=True)
    for line in output.splitlines():
        if "kube-vm:" not in line:
            continue
        args = shlex.split(line)
        if args[:1] != ["-A"] or "--comment" not in args:
            continue
        tag = args[args.index("--comment") + 1]
        match = re.fullmatch(r"kube-vm:(?:nat|egress):(kvn[0-9a-f]{12})", tag)
        if not match:
            continue
        tap = match[1]
        if not any(flag in ("-i", "-o") and value == tap for flag, value in zip(args, args[1:])):
            continue
        # Check after reading the rule, not before listing the table: a
        # concurrently starting VM already owns its fd when its rules appear.
        if tap not in {name for _, name in socket.if_nameindex()}:
            yield [binary, "-w", "5", "-t", table, "-D", *args[1:]]


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--apply", action="store_true", help="delete instead of previewing")
    options = parser.parse_args()
    tables = [("iptables", "filter"), ("iptables", "nat")]
    if shutil.which("ip6tables"):
        tables.append(("ip6tables", "filter"))
    for binary, table in tables:
        for cmd in orphan_rules(binary, table):
            print(shlex.join(cmd), flush=True)
            if options.apply:
                subprocess.run(cmd, check=True)


if __name__ == "__main__":
    main()

"""Medians of test/bench/run.sh's results.csv, as Markdown tables.

Usage: python3 -I test/bench/summary.py results.csv
"""

import csv
import statistics
import sys
from collections import defaultdict

SERVERS = ("openssh", "gosftpd")


def median(rows, field):
    values = [float(r[field]) for r in rows if r[field] != ""]
    return statistics.median(values) if values else None


def fmt(value, digits=1):
    return "" if value is None else f"{value:.{digits}f}"


def ratio(gosftpd, openssh):
    if gosftpd is None or not openssh:
        return ""
    return f"{gosftpd / openssh:.2f}"


def main(path):
    groups = defaultdict(list)
    with open(path, newline="") as f:
        for row in csv.DictReader(f):
            key = (row["workload"], row["cipher"], row["options"], row["direction"])
            groups[key + (row["server"],)].append(row)
    keys = sorted({k[:4] for k in groups}, key=lambda k: (k[0], k[1], k[2], k[3] != "up", k[3]))

    print("Medians; the ratios are gosftpd / OpenSSH. Memory is the peak PSS of")
    print("the server's processes, in MiB.")
    print()
    print("| Workload | Cipher | Client | Direction | Runs | MiB/s OpenSSH | MiB/s gosftpd | Ratio "
          "| Seconds OpenSSH | Seconds gosftpd | CPU s OpenSSH | CPU s gosftpd | Ratio "
          "| Memory OpenSSH | Memory gosftpd |")
    print("|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|")
    for key in keys:
        if key[0] == "idle":
            continue
        rows = {s: groups.get(key + (s,), []) for s in SERVERS}
        m = {s: {f: median(rows[s], f) for f in ("mib_per_s", "seconds", "server_cpu_s", "peak_pss_kib")}
             for s in SERVERS}
        cipher = key[1].split("@")[0]
        runs = "/".join(str(len(rows[s])) for s in SERVERS)
        print(f"| {key[0].upper()} | {cipher} | {key[2]} | {key[3]} | {runs} "
              f"| {fmt(m['openssh']['mib_per_s'])} | {fmt(m['gosftpd']['mib_per_s'])} "
              f"| {ratio(m['gosftpd']['mib_per_s'], m['openssh']['mib_per_s'])} "
              f"| {fmt(m['openssh']['seconds'], 2)} | {fmt(m['gosftpd']['seconds'], 2)} "
              f"| {fmt(m['openssh']['server_cpu_s'], 2)} | {fmt(m['gosftpd']['server_cpu_s'], 2)} "
              f"| {ratio(m['gosftpd']['server_cpu_s'], m['openssh']['server_cpu_s'])} "
              f"| {fmt(mib(m['openssh']['peak_pss_kib']))} | {fmt(mib(m['gosftpd']['peak_pss_kib']))} |")

    print()
    print("Memory with no connection, in MiB (RSS / PSS):")
    print()
    print("| When | OpenSSH | gosftpd |")
    print("|---|---|---|")
    for when in ("start", "end"):
        cells = []
        for s in SERVERS:
            rows = groups.get(("idle", "", "", when, s), [])
            if rows:
                cells.append(f"{fmt(mib(float(rows[0]['peak_rss_kib'])))} / {fmt(mib(float(rows[0]['peak_pss_kib'])))}")
            else:
                cells.append("")
        print(f"| {when} | {cells[0]} | {cells[1]} |")


def mib(kib):
    return None if kib is None else kib / 1024


if __name__ == "__main__":
    main(sys.argv[1])

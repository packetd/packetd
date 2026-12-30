"""Check pressure-test coverage and summarize live measurements on one runner."""
import re
import statistics
import sys
from collections import defaultdict
from pathlib import Path


def summarize(log, rounds):
    samples = defaultdict(list)
    traces = []
    for line in Path(log).read_text().splitlines():
        if " mode=" in line:
            traces.append(line.split(" mode=", 1)[1].split()[0])
        if " output=" not in line:
            continue
        mode, values = line.split(" output=", 1)[1].split(" ", 1)
        row = {k: float(v) for k, v in re.findall(r"(\w+)=([0-9.]+)", values)}
        target = row["calls"] + row["recovery_probe"] if mode != "off" else 0
        if (row["json_written"] + row["json_dropped"] != target or
                row["accepted"] + row["trace_dropped"] != target or
                row["kernel_drops"] or row["calls_per_second"] <= 0):
            raise ValueError(f"Inconsistent output counts: {line}")
        samples[mode].append(row)

    if sorted(traces) != ["block", "block_small", "disabled", "drop_newest", "healthy", "sampled_out"]:
        raise ValueError(f"Expected each trace scenario once, got {traces}")
    modes = ("off", "healthy", "slow_file", "slow_both")
    if rounds < 1 or set(samples) != set(modes) or any(len(rows) != rounds for rows in samples.values()):
        raise ValueError(f"Expected {rounds} runs of each output scenario")

    def median(mode, key):
        return statistics.median(row[key] for row in samples[mode])

    print(f"### Loopback capture and export isolation ({rounds} alternating rounds)\n")
    print("Medians include packet capture and a protocol metrics scrape. "
          "Visibility P99 uses cumulative groups of 16 calls. Counts include one recovery probe. "
          "Kernel drops were zero in every run.\n")
    print("| Outputs | Calls/s | Relative to off | Sender P99 (µs) | Visible P99 (ms) | "
          "JSON skipped | Spans skipped | Stop (ms) |")
    print("| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |")
    for mode in modes:
        rate = median(mode, "calls_per_second")
        ratio = rate / median("off", "calls_per_second")
        print(f"| {mode} | {rate:,.0f} | {ratio:.1%} | {median(mode, 'sender_p99_us'):.1f} | "
              f"{median(mode, 'visible_p99_ms'):.2f} | {median(mode, 'json_dropped'):g} | "
              f"{median(mode, 'trace_dropped'):g} | {median(mode, 'stop_ms'):.1f} |")
    print("\nThroughput is informational. The lossy modes protect metric updates by skipping output. "
          "They do not measure decoder speed.")


if __name__ == "__main__":
    summarize(sys.argv[1], int(sys.argv[2]))

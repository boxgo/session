#!/usr/bin/env python3
"""Turn Go benchmark output into a Markdown report."""

from __future__ import annotations

import argparse
import math
import re
import statistics
from collections import defaultdict
from pathlib import Path

BENCH_RE = re.compile(
    r"^(Benchmark\S+)\s+\d+\s+"
    r"([\d.]+)\s+ns/op"
    r"(?:\s+([\d.]+)\s+MB/s)?"
    r"(?:\s+([\d.]+)\s+B/op)?"
    r"(?:\s+([\d.]+)\s+allocs/op)?"
)
SKIP_RE = re.compile(r"^(Benchmark\S+)\s+.*\bSKIP\b")
META_RE = re.compile(r"^(goos|goarch|pkg|cpu):\s+(.*)$")


def parse_bench(path: Path) -> tuple[dict[str, dict[str, list[float]]], list[str], dict[str, str]]:
    series: dict[str, dict[str, list[float]]] = defaultdict(lambda: defaultdict(list))
    skipped: list[str] = []
    meta: dict[str, str] = {}
    for raw in path.read_text(encoding="utf-8", errors="replace").splitlines():
        line = raw.strip()
        meta_match = META_RE.match(line)
        if meta_match:
            meta[meta_match.group(1)] = meta_match.group(2)
            continue
        skip_match = SKIP_RE.match(line)
        if skip_match:
            skipped.append(skip_match.group(1))
            continue
        match = BENCH_RE.match(line)
        if not match:
            continue
        name = match.group(1)
        series[name]["ns"].append(float(match.group(2)))
        if match.group(4) is not None:
            series[name]["bytes"].append(float(match.group(4)))
        if match.group(5) is not None:
            series[name]["allocs"].append(float(match.group(5)))
    return series, skipped, meta


def median(values: list[float]) -> float | None:
    if not values:
        return None
    return float(statistics.median(values))


def fmt_ns(value: float | None) -> str:
    if value is None:
        return "—"
    if value >= 1_000_000:
        return f"{value / 1_000_000:.2f} ms"
    if value >= 1_000:
        return f"{value / 1_000:.2f} µs"
    return f"{value:.1f} ns"


def fmt_num(value: float | None, digits: int = 0) -> str:
    if value is None:
        return "—"
    if digits == 0:
        return f"{int(round(value)):,}"
    return f"{value:,.{digits}f}"


def ops_per_sec(ns: float | None) -> str:
    if not ns:
        return "—"
    return f"{1e9 / ns:,.0f}"


def table_rows(series: dict[str, dict[str, list[float]]]) -> list[str]:
    rows = [
        "| Benchmark | ns/op | 次/秒 | B/op | allocs/op | 样本 |",
        "| --- | ---: | ---: | ---: | ---: | ---: |",
    ]
    for name in sorted(series):
        ns = median(series[name]["ns"])
        rows.append(
            "| `{name}` | {ns} | {ops} | {bytes} | {allocs} | {n} |".format(
                name=name,
                ns=fmt_ns(ns),
                ops=ops_per_sec(ns),
                bytes=fmt_num(median(series[name]["bytes"])),
                allocs=fmt_num(median(series[name]["allocs"]), 1),
                n=len(series[name]["ns"]),
            )
        )
    return rows


def geomean_ratio(base: dict[str, dict[str, list[float]]], head: dict[str, dict[str, list[float]]]) -> str | None:
    ratios = []
    for name, head_series in head.items():
        if name not in base:
            continue
        old = median(base[name]["ns"])
        new = median(head_series["ns"])
        if old and new:
            ratios.append(new / old)
    if not ratios:
        return None
    geo = math.exp(sum(math.log(r) for r in ratios) / len(ratios))
    delta = (geo - 1.0) * 100
    return f"{delta:+.1f}%"


def build_report(args: argparse.Namespace) -> str:
    head, skipped, meta = parse_bench(Path(args.head))
    lines = [
        "# Benchmark report",
        "",
        f"- Commit: `{args.sha}`",
        f"- Go: `{args.go_version}`",
        f"- GOOS/GOARCH: `{meta.get('goos', 'unknown')}/{meta.get('goarch', 'unknown')}`",
        f"- Count / benchtime: `{args.count}` / `{args.benchtime}`",
        f"- Redis: `{args.redis}`",
        "",
        "数字取各样本的中位数。GitHub 托管 runner 有噪声，PR 对照以 `benchstat` 为准。",
        "",
    ]

    if args.base:
        base, _, _ = parse_bench(Path(args.base))
        lines.extend(
            [
                "## 相对基线",
                "",
                f"- 基线提交: `{args.base_sha}`",
                f"- 共同基准 ns/op 几何平均变化: `{geomean_ratio(base, head) or '—'}`",
                "",
            ]
        )
        lines.extend(
            [
                "| Benchmark | 基线 ns/op | 当前 ns/op | 变化 |",
                "| --- | ---: | ---: | ---: |",
            ]
        )
        for name in sorted(set(base) | set(head)):
            old = median(base.get(name, {}).get("ns", []))
            new = median(head.get(name, {}).get("ns", []))
            if old and new:
                change = f"{(new / old - 1.0) * 100:+.1f}%"
            else:
                change = "—"
            lines.append(f"| `{name}` | {fmt_ns(old)} | {fmt_ns(new)} | {change} |")
        lines.append("")
        if args.benchstat and Path(args.benchstat).is_file():
            text = Path(args.benchstat).read_text(encoding="utf-8", errors="replace").strip()
            lines.extend(["### benchstat", "", "```", text or "benchstat 没有输出", "```", ""])
        else:
            lines.extend(["未生成 benchstat 对照。", ""])

    lines.extend(["## 当前结果", ""])
    lines.extend(table_rows(head))
    lines.append("")
    if skipped:
        lines.extend(["跳过的基准：", ""])
        lines.extend(f"- `{name}`" for name in skipped)
        lines.append("")
    return "\n".join(lines)


def main() -> None:
    parser = argparse.ArgumentParser()
    parser.add_argument("--head", required=True)
    parser.add_argument("--base")
    parser.add_argument("--benchstat")
    parser.add_argument("--out", required=True)
    parser.add_argument("--sha", default="unknown")
    parser.add_argument("--base-sha", default="unknown")
    parser.add_argument("--go-version", default="unknown")
    parser.add_argument("--count", default="unknown")
    parser.add_argument("--benchtime", default="unknown")
    parser.add_argument("--redis", default="unknown")
    args = parser.parse_args()
    Path(args.out).write_text(build_report(args), encoding="utf-8")


if __name__ == "__main__":
    main()

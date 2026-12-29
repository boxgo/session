#!/usr/bin/env python3
"""Turn Go benchmark output into a Markdown report."""

from __future__ import annotations

import argparse
import json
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


SESSIONBENCH_OPS = ("Open", "Get", "Refresh", "ListByUser")


def parse_sessionbench(path: Path) -> dict:
    configs: list[dict] = []
    phases: dict[tuple[int, str], dict[str, list[float]]] = defaultdict(lambda: defaultdict(list))
    errors = 0
    cleanups: list[dict] = []
    footprints: list[dict] = []
    redis_footprints: list[dict] = []
    for raw in path.read_text(encoding="utf-8", errors="replace").splitlines():
        line = raw.strip()
        if not line:
            continue
        try:
            event = json.loads(line)
        except json.JSONDecodeError:
            continue
        kind = event.get("event")
        if kind == "config":
            configs.append(event)
        elif kind == "phase":
            users = int(event["target_users"])
            op = str(event["op"])
            phases[(users, op)]["ops"].append(float(event["ops_per_sec"]))
            phases[(users, op)]["p50"].append(float(event["p50_us"]))
            phases[(users, op)]["p95"].append(float(event["p95_us"]))
            phases[(users, op)]["p99"].append(float(event["p99_us"]))
            phases[(users, op)]["ok"].append(float(event["ok"]))
            phases[(users, op)]["errors"].append(float(event["errors"]))
            errors += int(event.get("errors") or 0)
        elif kind == "cleanup":
            cleanups.append(event)
        elif kind == "footprint":
            footprints.append(event)
        elif kind == "redis_footprint":
            redis_footprints.append(event)
    return {
        "config": configs[-1] if configs else {},
        "trials": len(configs),
        "phases": phases,
        "errors": errors,
        "cleanups": cleanups,
        "footprints": footprints,
        "redis_footprints": redis_footprints,
    }


def sessionbench_users(parsed: dict) -> list[int]:
    users = sorted({key[0] for key in parsed["phases"]})
    if users:
        return users
    config_users = parsed.get("config", {}).get("users") or []
    return [int(n) for n in config_users]


def fmt_rate(value: float | None) -> str:
    if value is None:
        return "—"
    return f"{value:,.0f}"


def fmt_us_as_ms(value: float | None) -> str:
    if value is None:
        return "—"
    return f"{value / 1000:.2f}"


def sessionbench_rows(parsed: dict) -> list[str]:
    rows = [
        "| 累计用户 / 会话 | Open | Get | Refresh | ListByUser |",
        "| ---: | ---: | ---: | ---: | ---: |",
    ]
    per_user = int(parsed.get("config", {}).get("sessions_per_user") or 5)
    for users in sessionbench_users(parsed):
        cells = [f"{users:,} / {users * per_user:,}"]
        for op in SESSIONBENCH_OPS:
            cells.append(fmt_rate(median(parsed["phases"].get((users, op), {}).get("ops", []))))
        rows.append("| " + " | ".join(cells) + " |")
    return rows


def sessionbench_latency_rows(parsed: dict) -> list[str]:
    users = sessionbench_users(parsed)
    if not users:
        return []
    max_users = users[-1]
    rows = [
        f"最大档 {max_users:,} 用户延迟（P50 / P95 / P99，ms）：",
        "",
        "| 操作 | P50 | P95 | P99 |",
        "| --- | ---: | ---: | ---: |",
    ]
    for op in SESSIONBENCH_OPS:
        series = parsed["phases"].get((max_users, op), {})
        rows.append(
            "| {op} | {p50} | {p95} | {p99} |".format(
                op=op,
                p50=fmt_us_as_ms(median(series.get("p50", []))),
                p95=fmt_us_as_ms(median(series.get("p95", []))),
                p99=fmt_us_as_ms(median(series.get("p99", []))),
            )
        )
    return rows


def append_sessionbench_section(lines: list[str], args: argparse.Namespace) -> None:
    if not args.sessionbench:
        return
    head = parse_sessionbench(Path(args.sessionbench))
    config = head["config"]
    lines.extend(
        [
            "## sessionbench（Redis Cluster）",
            "",
            "负载与 README 压测程序相同：每用户 5 条会话，按 1,000 / 10,000 / 100,000 用户递增。",
            "CI 在 runner 本机拉起 3 主 Redis Cluster，数字用于观察同一流水线前后变化。",
            "",
            f"- 后端: `{config.get('backend', 'redis')}`",
            f"- Codec: `{config.get('codec', 'unknown')}`",
            f"- Workers / samples: `{config.get('workers', 'unknown')}` / `{config.get('samples', 'unknown')}`",
            f"- 轮次: `{head['trials'] or args.sessionbench_trials}`",
            f"- 错误数: `{head['errors']}`",
            "",
        ]
    )
    remaining = [item.get("remaining") for item in head["cleanups"]]
    if remaining:
        lines.append(f"- 清理后剩余键: `{', '.join(str(n) for n in remaining)}`")
        lines.append("")

    if args.sessionbench_base and Path(args.sessionbench_base).is_file():
        base = parse_sessionbench(Path(args.sessionbench_base))
        lines.extend(
            [
                "### 相对基线",
                "",
                "| 累计用户 / 会话 | 操作 | 基线 次/秒 | 当前 次/秒 | 变化 |",
                "| ---: | --- | ---: | ---: | ---: |",
            ]
        )
        per_user = int(config.get("sessions_per_user") or 5)
        for users in sorted(set(sessionbench_users(base)) | set(sessionbench_users(head))):
            for op in SESSIONBENCH_OPS:
                old = median(base["phases"].get((users, op), {}).get("ops", []))
                new = median(head["phases"].get((users, op), {}).get("ops", []))
                if old and new:
                    change = f"{(new / old - 1.0) * 100:+.1f}%"
                else:
                    change = "—"
                lines.append(
                    f"| {users:,} / {users * per_user:,} | {op} | {fmt_rate(old)} | {fmt_rate(new)} | {change} |"
                )
        lines.append("")

    lines.extend(["### 吞吐（次/秒）", ""])
    lines.extend(sessionbench_rows(head))
    lines.append("")
    latency = sessionbench_latency_rows(head)
    if latency:
        lines.extend(latency)
        lines.append("")


BATCHBENCH_OPS = (
    ("seq_create_open", "连续 Create + Create", None),
    ("batch_create_open", "Batch 内两次 Create", "seq_create_open"),
    ("seq_get_refresh", "连续 Get + Refresh", None),
    ("batch_get_refresh", "Batch 内 Get + Refresh", "seq_get_refresh"),
    ("batch_preload_refresh", "Batch 内 Preload 后 Get + Refresh", "seq_get_refresh"),
)


def parse_batchbench(path: Path) -> dict:
    configs: list[dict] = []
    phases: dict[str, dict[str, list[float]]] = defaultdict(lambda: defaultdict(list))
    errors = 0
    cleanups: list[dict] = []
    for raw in path.read_text(encoding="utf-8", errors="replace").splitlines():
        line = raw.strip()
        if not line:
            continue
        try:
            event = json.loads(line)
        except json.JSONDecodeError:
            continue
        kind = event.get("event")
        if kind == "config" or (kind is None and "workers" in event and "op" not in event):
            configs.append(event)
            continue
        if kind == "cleanup":
            cleanups.append(event)
            continue
        op = event.get("op")
        if not op:
            continue
        phases[str(op)]["ops"].append(float(event["ops_per_sec"]))
        if "p50_us" in event:
            phases[str(op)]["p50"].append(float(event["p50_us"]))
            phases[str(op)]["p95"].append(float(event["p95_us"]))
            phases[str(op)]["p99"].append(float(event["p99_us"]))
        elif "p50_ms" in event:
            phases[str(op)]["p50"].append(float(event["p50_ms"]) * 1000)
            phases[str(op)]["p95"].append(float(event["p95_ms"]) * 1000)
            phases[str(op)]["p99"].append(float(event["p99_ms"]) * 1000)
        errors += int(event.get("errors") or 0)
    return {
        "config": configs[-1] if configs else {},
        "trials": max(len(configs), max((len(series["ops"]) for series in phases.values()), default=0)),
        "phases": phases,
        "errors": errors,
        "cleanups": cleanups,
    }


def batch_speedup(current: float | None, baseline: float | None) -> str:
    if not current or not baseline:
        return "—"
    return f"{current / baseline:.2f}x"


def append_batchbench_section(lines: list[str], args: argparse.Namespace) -> None:
    if not args.batchbench:
        return
    head = parse_batchbench(Path(args.batchbench))
    config = head["config"]
    lines.extend(
        [
            "## Batch 对照（Redis Cluster）",
            "",
            "同一用户下，连续两次 `Manager` 调用对照 Batch 一次提交。",
            "创建阶段分别写入两个前缀下的凭证会话和账号会话；读取阶段对已有记录做一次 Get 加一次 Refresh。",
            "CI 在 runner 本机 3 主 Redis Cluster 上运行，数字用于观察同一流水线前后变化。",
            "",
            f"- Workers / calls: `{config.get('workers', 'unknown')}` / `{config.get('calls', 'unknown')}`",
            f"- 轮次: `{head['trials'] or args.batchbench_trials}`",
            f"- 错误数: `{head['errors']}`",
            "",
        ]
    )
    remaining = [item.get("remaining") for item in head["cleanups"]]
    if remaining:
        lines.append(f"- 清理后剩余键: `{', '.join(str(n) for n in remaining)}`")
        lines.append("")

    if args.batchbench_base and Path(args.batchbench_base).is_file():
        base = parse_batchbench(Path(args.batchbench_base))
        lines.extend(
            [
                "### 相对基线",
                "",
                "| 调用 | 基线 次/秒 | 当前 次/秒 | 变化 |",
                "| --- | ---: | ---: | ---: |",
            ]
        )
        for op, label, _ in BATCHBENCH_OPS:
            old = median(base["phases"].get(op, {}).get("ops", []))
            new = median(head["phases"].get(op, {}).get("ops", []))
            if old and new:
                change = f"{(new / old - 1.0) * 100:+.1f}%"
            else:
                change = "—"
            lines.append(f"| {label} | {fmt_rate(old)} | {fmt_rate(new)} | {change} |")
        lines.append("")

    lines.extend(
        [
            "### 连续调用与 Batch",
            "",
            "| 调用 | 吞吐（次/秒） | 相对连续调用 | P50（ms） | P95（ms） | P99（ms） |",
            "| --- | ---: | ---: | ---: | ---: | ---: |",
        ]
    )
    for op, label, baseline_op in BATCHBENCH_OPS:
        series = head["phases"].get(op, {})
        current = median(series.get("ops", []))
        baseline = median(head["phases"].get(baseline_op, {}).get("ops", [])) if baseline_op else None
        speedup = "1.00x" if baseline_op is None and current else batch_speedup(current, baseline)
        lines.append(
            "| {label} | {ops} | {speedup} | {p50} | {p95} | {p99} |".format(
                label=label,
                ops=fmt_rate(current),
                speedup=speedup,
                p50=fmt_us_as_ms(median(series.get("p50", []))),
                p95=fmt_us_as_ms(median(series.get("p95", []))),
                p99=fmt_us_as_ms(median(series.get("p99", []))),
            )
        )
    lines.append("")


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
    append_sessionbench_section(lines, args)
    append_batchbench_section(lines, args)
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
    parser.add_argument("--sessionbench")
    parser.add_argument("--sessionbench-base")
    parser.add_argument("--sessionbench-trials", default="1")
    parser.add_argument("--batchbench")
    parser.add_argument("--batchbench-base")
    parser.add_argument("--batchbench-trials", default="1")
    args = parser.parse_args()
    Path(args.out).write_text(build_report(args), encoding="utf-8")


if __name__ == "__main__":
    main()

"""Render saved optimizer comparisons. No Spanner client or database is needed."""

import argparse
import copy
import json
import os
from pathlib import Path
import subprocess

HERE = Path(__file__).resolve().parent
RENDERER = "github.com/apstndb/spannerplan/cmd/rendertree@v0.3.5"


def query_plan(data, run, mode):
    # For these captures, PLAN and PROFILE had identical planNodes after
    # removing executionStats. Several runs also shared an entire PLAN.
    plan = copy.deepcopy(data["plans"][run["plan"]])
    if mode == "PLAN":
        return plan

    # Replace, never merge. Even the PLAN root can have stats for DML.
    stats = run["profile_stats"].copy()
    for node in plan["planNodes"]:
        node.pop("executionStats", None)
        key = str(node.get("index", 0))
        if key in stats:
            node["executionStats"] = stats.pop(key)
    if stats:
        raise ValueError(f"Unknown PROFILE node IDs: {list(stats)}")
    if "profile_query_advice" in run:
        plan["queryAdvice"] = run["profile_query_advice"]
    return plan


def render_diff(data, args, parser):
    binary = os.environ.get("OPTIMIZER_TREE_DIFF")
    command = [binary] if binary else [
        "go", "-C", str(HERE.parents[5] / "tools"), "run", "./optimizer-tree-diff"
    ]
    command += ["--mode", args.mode]
    if args.counters is not None:
        if args.mode != "PROFILE" or not args.counters.strip():
            parser.error("--counters needs --diff in PROFILE mode and a nonempty list")
        command += ["--counters", args.counters]

    runs = data["captures"]
    later = int(args.boundary[1:])
    if not runs or len(runs) % 2:
        parser.error("Expected complete version pairs")
    sections = []
    for i in range(0, len(runs), 2):
        left, right = runs[i:i + 2]
        keys = ("runtime", "package", "optimizer_statistics_package")
        if (any(left[k] != right[k] for k in keys)
                or (left["optimizer_version"], right["optimizer_version"]) != (later - 1, later)):
            parser.error(f"Incompatible captures {i + 1} and {i + 2}")

        header = (f"v{later - 1} -> v{later} | {left['runtime']} {left['package']} | {args.mode}"
                  f" | {left['optimizer_statistics_package']}")
        lines = [header]
        # The v5 UPDATE needed a hint to keep its effective version.
        if left["sql"] != right["sql"]:
            lines.extend([f"Before SQL  {left['sql']}", f"After SQL   {right['sql']}"])
        if args.mode == "PROFILE":
            lines.append(f"Rows scanned {left['rows_scanned']:,} -> {right['rows_scanned']:,}"
                         f" | result rows {data['result_rows']:,}")
        pair = [query_plan(data, run, args.mode) for run in (left, right)]
        result = subprocess.run(command, input=json.dumps(pair), text=True, stdout=subprocess.PIPE)
        if result.returncode:
            raise SystemExit(result.returncode)
        sections.append("\n".join(lines + [result.stdout.rstrip()]))
    print("\n\n".join(sections))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument(
        "boundary", choices=[f"v{i}" for i in range(2, 10)],
        help="Later effective version of the pair",
    )
    parser.add_argument("--mode", type=str.upper, choices=["PLAN", "PROFILE"], default="PROFILE")
    display = parser.add_mutually_exclusive_group()
    display.add_argument("--diff", action="store_true", help="Compare each adjacent version pair")
    parser.add_argument("--counters", help="PROFILE --diff columns, e.g. Read,Seek or Rows,Exec,Passes")
    display.add_argument(
        "--json", type=int, metavar="N",
        help="Print the Nth QueryPlan (1-based) without calling rendertree",
    )
    args = parser.parse_args()
    data = json.loads((HERE / f"{args.boundary}.json").read_bytes())
    runs = data["captures"]
    if args.diff:
        render_diff(data, args, parser)
        return
    if args.counters is not None:
        parser.error("--counters requires --diff")
    if args.json is not None:
        if not 1 <= args.json <= len(runs):
            parser.error(f"Choose a capture from 1 to {len(runs)}")
        print(json.dumps(query_plan(data, runs[args.json - 1], args.mode), indent=2))
        return

    binary = os.environ.get("RENDERTREE")
    command = [binary] if binary else ["go", "run", RENDERER]
    command += ["--mode", args.mode, "--print", "enhanced", "--compact"]
    if args.mode == "PROFILE":
        command += ["--custom-file", str(HERE / "columns.yaml")]

    for i, run in enumerate(runs, 1):
        print(f"\n{i}. {run['runtime']} v{run['optimizer_version']} {args.mode}"
              f" | {run['package']} ({run['optimizer_statistics_package']})")
        print(run["sql"])
        if data["int64_params"]:
            print("INT64", json.dumps(data["int64_params"]))
        if args.mode == "PROFILE":
            print(f"Rows scanned {run['rows_scanned']:,} | result rows {data['result_rows']:,}")
        plan = query_plan(data, run, args.mode)
        print(flush=True)
        subprocess.run(command, input=json.dumps(plan), text=True, check=True)


if __name__ == "__main__":
    main()

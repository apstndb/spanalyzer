"""Render saved optimizer comparisons. No Spanner client or database is needed."""

import argparse
import copy
import json
import os
from pathlib import Path
import subprocess

HERE = Path(__file__).resolve().parent
RENDERER = "github.com/apstndb/spannerplan/cmd/rendertree@v0.3.4"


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


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument(
        "boundary", choices=[f"v{i}" for i in range(2, 10)],
        help="Later effective version of the pair",
    )
    parser.add_argument("--mode", type=str.upper, choices=["PLAN", "PROFILE"], default="PROFILE")
    parser.add_argument(
        "--json", type=int, metavar="N",
        help="Print the Nth QueryPlan (1-based) without calling rendertree",
    )
    args = parser.parse_args()
    data = json.loads((HERE / f"{args.boundary}.json").read_bytes())
    runs = data["captures"]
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

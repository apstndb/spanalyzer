"""Expand the recorded SQL and mutation inputs offline. No RPCs or credentials."""

import argparse
import csv
import hashlib
import json
from pathlib import Path

ROOT = Path(__file__).resolve().parent


def load(name):
    return json.loads((ROOT / name).read_text(encoding="utf-8"))


def records(name):
    with (ROOT / name).open(newline="", encoding="utf-8") as stream:
        yield from csv.DictReader(stream)


def initial_rows():
    for table, size in (("ScaledL", 12000), ("ScaledR", 1000), ("ScaledS", 10)):
        yield table, "Id K", [(i, 1 + i % 1000 if table == "ScaledL" else i)
                              for i in range(1, size + 1)]
    yield "Sales.Items", "Id A B V Pad", [
        (i, i % 4, i % 4, 3 * i, "x" * 512) for i in range(20000)]
    yield "Line", "Tenant Code D J Score Note", [
        (i // 4096, f"p{i // 64 % 64:02d}", f"2024-01-{i // 8 % 8 + 1:02d}",
         i % 8, i % 1000, "x" * 96) for i in range(16384)]
    yield "BigT", "Id K V", [(i, 1 + (i - 1) % 1000, 0) for i in range(1, 12001)]
    yield "GroupSlim", "a b c d", [
        (i // 256, i // 32 % 8, f"{i % 32:02d}" + "p" * 6, i) for i in range(16384)]
    yield "Parents", "P PV", [(i, 7 * i) for i in range(240)]
    yield "Children", "P C K V Pad", [
        (i // 100, i % 100, 17 * i % 100, 3 * i, "x" * 256) for i in range(24000)]
    yield "Choice", "Id A B Payload", [
        (i, 1 if i <= 5000 else 1000, (i - 1) % 1000 + 1, "x" * 128)
        for i in range(1, 10001)]
    yield "Vertices", "Id Name CreatedAt", [
        (i, f"S{i}", f"2024-01-{i:02d}T00:00:00Z") for i in range(1, 6)]
    yield "Edges", "Id Src Dst", [(i, i, i % 5 + 1) for i in range(1, 6)]


def mutations(operation, table, columns, rows):
    size = 2500 if table == "Choice" else 1600
    for offset in range(0, len(rows), size):
        yield {operation: {"table": table, "columns": columns.split(),
                           "values": [[str(x) for x in row]
                                      for row in rows[offset:offset + size]]}}


def fixture():
    schema = load("schema.json")
    yield {"ddl": schema["ddl"]}
    yield {"ddl": [schema["graph"]]}
    for table, columns, rows in initial_rows():
        yield from mutations("insert", table, columns, rows)
    yield from mutations("update", "Sales.Items", "Id A B", [
        (i, i % 1000, (7 * i + 3) % 1000) for i in range(20000)])
    yield {"ddl": ["ANALYZE"], "retain_as": "s1"}
    yield from mutations("update", "Choice", "Id A B", [
        (i, (i - 1) % 1000 + 1, 1 if i <= 5000 else 1000) for i in range(1, 10001)])
    yield {"ddl": ["ANALYZE"], "retain_as": "s2"}


def paired():
    record = load("paired.json")
    output = {}
    for group in record["batches"]:
        for name, token, plan, result, error, emulator, parsed in group["cases"]:
            key = group["id"] + "-" + name
            if key in output or group["sql"].count("{{H}}") != 1:
                raise ValueError(key)
            row = {"id": key, "version": group["v"],
                   "sql": group["sql"].replace("{{H}}", token).strip(),
                   "parse": parsed, "emulator": emulator}
            if error is None:
                row["plan"], row["operators"] = record["plans"][plan]
                row["outputs"] = record["outputs"][result]
            else:
                row["error"] = record["errors"][error]
            output[key] = row
    return output


def input_sets():
    """Reconstruct the inputs shared by the hint inventory and the service comparison."""
    catalog = load("hints.json")
    versions = {
        r["case"]: {"sql": r["sql"], "version": int(r["version"]), "package": r["package"],
                    "int64_params": json.loads(r["int64_params"]), "rollback": r["rollback"] == "True"}
        for r in records("versions.csv")
    }
    examples = {}
    for group in catalog["groups"]:
        for values in group["cases"]:
            case = dict(zip(catalog["columns"], values))
            key = group["group"] + "-" + case["variant"]
            examples[key] = {
                "sql": group["sql"].replace("{{H}}", case["token"]).strip(),
                "version": group["v"], "package": group["package"],
                "int64_params": group["int64_params"], "rollback": group["rollback"],
            }
    return versions, examples


def controls():
    """Look up either side of the named examples, including jointly required hints."""
    versions, examples = input_sets()
    for item in records("names.csv"):
        source = examples if item["evidence"] == "hints.json" else versions
        yield {**item, "before": source[item["control"]], "after": source[item["example"]]}


def physical():
    """Resolve each input once and preserve the measured order of the managed run."""
    versions, hints = input_sets()
    for key in versions.keys() & hints.keys():
        if versions[key] != hints[key]:
            raise ValueError(f"Conflicting inputs for {key}")
    inputs = {**versions, **hints}
    for row in records("physical.csv"):
        key = row["case"]
        request = inputs[key]
        if (str(request["version"]), request["package"]) != (row["version"], row["package"]):
            raise ValueError(f"Option mismatch for {key}")
        yield {"case": key, "history": row["history"].split("|") if row["history"] else [],
               "input": {**request, "ordered": row["ordered"] == "1"},
               "observation": {k: v for k, v in row.items()
                               if k not in ("case", "history", "version", "package", "ordered")}}


def digest(items):
    """Hash newline-terminated canonical JSON for each step in execution order."""
    sha = hashlib.sha256()
    for item in items:
        value = json.dumps(item, sort_keys=True, separators=(",", ":"), ensure_ascii=False)
        sha.update((value + "\n").encode())
    return sha.hexdigest()


def check_physical():
    rows = list(physical())
    receipt = load("physical-receipt.json")
    hashes = receipt["fixture"]
    if digest(fixture()) != hashes["fixture_sha256"]:
        raise ValueError("Changed DDL, seed or statistics creation order")
    if digest({"case": r["case"], **r["input"]} for r in rows) != hashes["requests_sha256"]:
        raise ValueError("Changed physical request inputs or order")
    labels = load("labels.json")
    versions = {r["case"]: r for r in records("versions.csv")}
    if len(rows) != 378 or len({r["case"] for r in rows}) != 378:
        raise ValueError("Incomplete physical comparison")
    requests = {json.dumps(row["input"], sort_keys=True) for row in rows}
    if len(requests) != 351 or sum(bool(row["history"]) for row in rows) != 210:
        raise ValueError("Unexpected input or history coverage")
    if sum(int(r["managed_physical_pairs"]) for r in records("coverage.csv")) != len(rows):
        raise ValueError("Physical coverage disagrees with the case count")
    successes = {}
    for row in rows:
        key, obs = row["case"], row["observation"]
        outcome = {obs[service + "_status"].split(":", 1)[0] for service in ("omni", "managed")}
        if outcome == {"INVALID_ARGUMENT"}:
            if any(v for k, v in obs.items() if not k.endswith("_status") and k != "managed_runs"):
                raise ValueError(f"Unexpected execution data on a rejected request {key}")
            continue
        if outcome != {"ok"} or obs["omni_effective"] != obs["managed_effective"]:
            raise ValueError(f"Unexpected outcome or effective version for {key}")
        if row["input"]["ordered"] != bool(obs["ordered_hash"]):
            raise ValueError(f"Order check mismatch for {key}")
        for service in ("omni", "managed"):
            if not obs[service + "_effective"] or not obs[service + "_package"]:
                raise ValueError(f"Missing settings for {key}")
            scans = obs[service + "_scans"].split(" / ")
            counts = [s.rsplit(":", 2)[1] for s in scans if s]
            if sum(int(n) for n in counts if n != "None") != int(obs[service + "_read"]):
                raise ValueError(f"Scan count mismatch for {key} on {service}")
            for field, pool in (("plan", "plan_hash"), ("tree", "tree")):
                if not 1 <= int(obs[service + "_" + field]) <= len(labels[pool]):
                    raise ValueError(f"Unknown {field} for {key}")
        for field in ("types", "result", "ordered_hash"):
            if field == "ordered_hash" and not obs[field]:
                continue
            if not 1 <= int(obs[field]) <= len(labels[field]):
                raise ValueError(f"Unknown {field} for {key}")
        if key in versions:
            recorded = versions[key]
            for field in ("effective", "plan", "tree", "read"):
                if recorded[field] != obs["omni_" + field]:
                    raise ValueError(f"Inconsistent Omni {field} for {key}")
            if recorded["result"] != obs["result"]:
                raise ValueError(f"Inconsistent Omni result for {key}")
        rerun = any(obs["omni_" + k] != obs["managed_" + k] for k in ("plan", "package"))
        if int(obs["managed_runs"]) != (3 if rerun else 1):
            raise ValueError(f"Unexpected repeat count for {key}")
        successes[key] = obs

    def matches(field):
        return sum(r["omni_" + field] == r["managed_" + field] for r in successes.values())

    summary = {
        "pairs": len(rows), "distinct_inputs": len(requests),
        "plan_rejections": len(rows) - len(successes), "successes": len(successes),
        "ordered": sum(row["input"]["ordered"] for row in rows),
        "managed_repeated_twice": sum(r["managed_runs"] == "3" for r in successes.values()),
        "same_result": sum(bool(r["result"]) for r in successes.values()),
        "same_effective_version": matches("effective"), "same_package_role": matches("package"),
        "same_plan_nodes": matches("plan"), "same_operator_tree": matches("tree"),
        "same_scan_count": matches("read"),
    }
    if summary != receipt["comparison"]:
        raise ValueError("Physical comparison disagrees with receipt")
    if len({item for r in rows for item in r["history"]}) != 15:
        raise ValueError("Unexpected history entry coverage")
    expected = {
        "v5-s1-4-base": (50010, 110),
        "v6-outer-shift-filter-6-base": (1444, 724),
        "v6-s2-5-base": (12000, 24),
        "v6-s2-5-api": (24, 24),
        "v7-s1-6-k2": (22, 22),
        "v7-s1-7-k0": (10011, 10011),
        "v9-s2-9-base": (4858, 40),
        "v9lit-s2-9-base": (40, 40),
        "v9-bounds-abs-9-base": (10, 10),
        "v9-bounds-abs-9-f": (800, 800),
    }
    for key, counts in expected.items():
        obs = successes[key]
        if (int(obs["omni_read"]), int(obs["managed_read"])) != counts:
            raise ValueError(f"Unexpected read count for {key}")
    if (successes["v6-s2-5-api"]["managed_effective"] != "4"
            or successes["v6-s2-5-base"]["managed_effective"] != "5"
            or successes["stats-s1-latest"]["managed_package"] != "empty-string"):
        raise ValueError("Unexpected option control")
    print(f"Verified {len(rows)} physical pairs. Among {len(successes)} successes, "
          f"{matches('plan')} node arrays, {matches('tree')} trees and {matches('read')} scan counts match.")


def check_inventory():
    rows = list(controls())
    primary = [r for r in rows if r["source"] == "query-syntax"]
    if len(primary) != 23 or len({r["key"] for r in primary}) != 22:
        raise ValueError("Incomplete reference inventory")
    if sum(r["plan"] == "different" for r in primary) != 13:
        raise ValueError("Unexpected PLAN matches")
    for item in rows:
        assignment = item["key"] + "=" + item["value"]
        a, b = item["before"], item["after"]
        if assignment.upper() not in b["sql"].upper() or a["sql"] == b["sql"]:
            raise ValueError(item["example"])
        for key in ("version", "package", "int64_params", "rollback"):
            if a[key] != b[key]:
                raise ValueError((item["example"], key))
    contexts = list(records("context.csv"))
    if len(contexts) != 6 or len({r["sql"] for r in contexts}) != 6:
        raise ValueError("Incomplete context controls")
    for item in contexts:
        shifted = " AT (TRUE)" in item["sql"]
        if item["NONE,+MEASURE_CONTEXT_SHIFT"] != "ok" or (item["NONE"] == "ok") == shifted:
            raise ValueError(item["case"])
        if shifted:
            if "keyword AT" not in item["omni"] or "AT clause" not in item["managed"]:
                raise ValueError(item["case"])
        elif item["managed"] != "4" or item["omni"] != "4":
            raise ValueError(item["case"])


def check():
    check_inventory()
    check_physical()
    pairs = paired()
    if len(pairs) != 701 or sum("plan" in c for c in pairs.values()) != 576:
        raise ValueError("Unexpected paired outcome counts")
    for name in ["inline-edge"] + [f"edge-INNER-{n}" for n in
            (1, 2, 4, 8, 16, 20, 24, 30, 32, 36, 39, 40, 41, 48, 64, 128, 240)]:
        def shape(suffix):
            row = pairs[name + "-" + suffix]
            return row["plan"], row["operators"], row["outputs"]
        if not (shape("4-base") == shape("5-loop") != shape("5-base") == shape("4-hash")):
            raise ValueError(name)
    versions = {r["case"]: r for r in records("versions.csv")}
    if len(versions) != 269:
        raise ValueError("Missing version controls")
    for a, b, read in [
        ("v3-sorttop-2-base", "v3-sorttop-3-deny", 12000),
        ("v4-s2-3-byk", "v4-s2-4-base", 480),
        ("v4-s2-3-base", "v4-s2-4-table", 24000),
        ("v5-expr-4-hash", "v5-expr-5-base", 480),
        ("v5-expr-4-base", "v5-expr-5-loop", 57840),
        ("v6-s2-5-base", "v6-s2-6-table", 12000),
        ("v7-s1-6-k2", "v7-s1-7-base", 22),
        ("v7-s1-6-base", "v7-s1-7-k0", 10011),
        ("order-stmt-7-base", "order-stmt-8-false", 13120),
        ("v9lit-s2-8-base", "v9lit-s2-9-table", 4858),
        ("v9-bounds-abs-8-base", "v9-bounds-abs-9-f", 800),
    ]:
        left, right = versions[a], versions[b]
        for key in ("plan", "result", "read"):
            if not left[key] or left[key] != right[key]:
                raise ValueError((a, b, key))
        if int(left["read"]) != read:
            raise ValueError(a)
    if sum(len(rows) for _, _, rows in initial_rows()) != 112028:
        raise ValueError("Unexpected seed size")
    print("Verified 701 paired cases, 18 join reversals and 11 physical plan matches.")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    mode = parser.add_mutually_exclusive_group(required=True)
    mode.add_argument("--fixture", action="store_true", help="Print ordered setup steps as JSON Lines")
    mode.add_argument("--hint", metavar="KEY", help="Show the control and hinted SQL for a key")
    mode.add_argument("--paired", metavar="CASE", help="Print one paired case or all IDs with list")
    mode.add_argument("--physical", metavar="CASE", help="Show a physical comparison, list IDs or expand all")
    mode.add_argument("--history", metavar="ID", help="Expand cases for a version history entry, such as 9.6")
    mode.add_argument("--check", action="store_true", help="Check the saved comparisons offline")
    args = parser.parse_args()
    if args.fixture:
        for step in fixture():
            print(json.dumps(step, separators=(",", ":")))
    elif args.hint:
        found = [r for r in controls() if r["key"] == args.hint.upper()]
        if not found:
            parser.error("Unknown hint key. See names.csv for the tested keys.")
        print(json.dumps(found, indent=2))
    elif args.physical is not None or args.history is not None:
        selected = [r for r in physical() if args.physical in ("list", "all", r["case"])
                    or args.history in r["history"]]
        if not selected:
            parser.error("No physical comparison for that case or history entry.")
        for row in selected:
            print(row["case"] if args.physical == "list" else json.dumps(row, separators=(",", ":")))
    elif args.paired:
        cases = paired()
        if args.paired == "list":
            print("\n".join(cases))
        else:
            if args.paired not in cases:
                parser.error("Unknown case. Use --paired list to print case IDs.")
            print(json.dumps(cases[args.paired], indent=2))
    else:
        check()

#!/usr/bin/env python3
"""Tries to smuggle YAML into the manifests through every value of an order.

A tenant writes the values, and the platform applies the result with its own
rights. A value with line breaks that reaches a template without quotes could
add an object or a field of the tenant's choice, so for every value the chart
must either refuse such text or keep it inside one string.

    check-injection.py [--values JSON] [--skip CHART]... CHART_DIR...

--values are the settings that a chart cannot be rendered without. They are
used for charts that do not render with their defaults.
"""
import argparse
import concurrent.futures
import json
import pathlib
import subprocess
import sys

import yaml

OBJECT = "---\napiVersion: v1\nkind: ConfigMap\nmetadata: {name: smuggled}\n"
TEXTS = [
    f"x\n{OBJECT}data:\n  rest: |2\n",
    f'x"\n{OBJECT}#',
    "x\nsmuggled: 1",
    '{{ fail "smuggled template" }}',
]


def paths(schema, values, path=()):
    """Every value of the chart that is not itself an object with settings."""
    properties = schema.get("properties", {})
    values = values if isinstance(values, dict) else {}
    for key in {**properties, **values}:
        inner = properties.get(key, {})
        value = values.get(key)
        if inner.get("type") == "object" or isinstance(value, dict):
            yield from paths(inner, value, (*path, key))
        elif inner.get("type") == "array" or isinstance(value, list):
            yield (*path, key, 0)
        else:
            yield (*path, key)


def merged(base, change):
    out = dict(base)
    for key, value in change.items():
        both = isinstance(value, dict) and isinstance(out.get(key), dict)
        out[key] = merged(out[key], value) if both else value
    return out


def render(chart, values):
    command = ["helm", "template", "order", str(chart), "--namespace", "tenant-check", "--values", "-"]
    return subprocess.run(command, input=json.dumps(values), capture_output=True, text=True)


def smuggled(node):
    if isinstance(node, dict):
        return "smuggled" in node or node.get("name") == "smuggled" or any(map(smuggled, node.values()))
    return isinstance(node, list) and any(map(smuggled, node))


def problem(chart, base, path, text):
    value = text
    for key in reversed(path):
        value = [value] if key == 0 else {key: value}
    result = render(chart, merged(base, value))
    name = f"{chart.name}: {'.'.join(map(str, path))}"
    if result.returncode:
        if "error calling fail: smuggled template" in result.stderr:
            return f"{name} is run as a template"
        if "YAML parse error" in result.stderr or "error converting YAML" in result.stderr:
            return f"{name} reaches a template without quotes"
        return None
    if any(map(smuggled, yaml.safe_load_all(result.stdout))):
        return f"{name} can add objects or fields to the manifests"
    return None


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--values", type=json.loads, default={})
    parser.add_argument("--skip", action="append", default=[])
    parser.add_argument("charts", nargs="+", type=pathlib.Path)
    options = parser.parse_args()
    problems, jobs = [], []
    for chart in options.charts:
        if chart.name in options.skip:
            print(f"check-injection: {chart.name} is skipped")
            continue
        base = next((v for v in ({}, options.values) if render(chart, v).returncode == 0), None)
        if base is None:
            problems.append(f"{chart.name} does not render, so its values are not checked: {render(chart, options.values).stderr.strip()}")
            continue
        schema = chart / "values.schema.json"
        found = paths(
            json.loads(schema.read_text()) if schema.exists() else {},
            yaml.safe_load((chart / "values.yaml").read_text()),
        )
        jobs += [(chart, base, path, text) for path in found for text in TEXTS]
    with concurrent.futures.ThreadPoolExecutor() as pool:
        problems += filter(None, pool.map(lambda job: problem(*job), jobs))
    for line in dict.fromkeys(problems):
        print(f"check-injection: {line}", file=sys.stderr)
    if problems:
        sys.exit(1)
    print(f"check-injection: {len(jobs)} orders refused or kept in one string")


if __name__ == "__main__":
    main()

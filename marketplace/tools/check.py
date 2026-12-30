#!/usr/bin/env python3
"""Checks of the catalog, on the tree that is published.

`cozypkg validate` checks the layout of the repository. These checks are about
the rest: that references lead to artifacts that exist, that schemas and values
agree, that every pod keeps to the restricted Pod Security Standard, and that
the programs on a machine cannot read the token of the administrator.

Each check then runs again on a tree that was broken in the way it is there to
notice, and has to fail.
"""
from __future__ import annotations

import argparse
import importlib.util
import json
import pathlib
import re
import shutil
import subprocess
import sys
import tempfile
from collections.abc import Callable

import yaml

HERE = pathlib.Path(__file__).resolve().parent
MARKET = HERE.parent
ROOT = MARKET.parent
NAME = next(p.name for p in (MARKET / "repos").iterdir() if p.is_dir())
HOST = ["--set", "host=api.example.org"]
INDEX_FIELDS = {"name", "ociRef", "version", "description", "homepage", "maintainer", "tags", "signing"}

_spec = importlib.util.spec_from_file_location("gen", HERE / "gen-appdefs.py")
gen = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(gen)


class Broken(Exception):
    """What a check found."""


def need(ok: object, why: str) -> None:
    if not ok:
        raise Broken(why)


def app(tree: pathlib.Path, part: str = "") -> pathlib.Path:
    return tree / "packages" / "apps" / f"{NAME}{part}"


def system(tree: pathlib.Path, part: str) -> pathlib.Path:
    return tree / "packages" / "system" / f"{NAME}-{part}"


def helm(chart: pathlib.Path, *args: str) -> list[dict]:
    cmd = ["helm", "template", f"{NAME}-x", str(chart), "--namespace", "tenant-x", *args]
    run = subprocess.run(cmd, capture_output=True, text=True, check=False)
    need(run.returncode == 0, f"{chart.name} does not render: {run.stderr.strip()[-400:]}")
    return [doc for doc in yaml.safe_load_all(run.stdout) if doc]


def rejects(chart: pathlib.Path, *args: str) -> bool:
    try:
        helm(chart, *args)
    except Broken:
        return True
    return False


def load(path: pathlib.Path) -> dict:
    return yaml.safe_load(path.read_text(encoding="utf-8"))


def source(tree: pathlib.Path) -> dict:
    return load(tree / "packages" / "sources" / f"{NAME}.yaml")


def artifacts(tree: pathlib.Path) -> dict[str, dict]:
    """The components of the PackageSource, by the name of their artifact."""
    src = source(tree)
    return {gen.artifact_name(src["metadata"]["name"], v["name"], c["name"]): c
            for v in src["spec"]["variants"] for c in v["components"]}


# --- the checks ---


def layout(tree: pathlib.Path) -> None:
    links = [p for p in tree.rglob("*") if p.is_symlink()]
    need(not links, f"symlinks do not get into an artifact: {links}")
    components = list(artifacts(tree).values())
    for c in components:
        need((tree / "packages" / c["path"] / "Chart.yaml").is_file(), f"no chart at {c['path']}")
    installed = [c["name"] for c in components if "install" in c]
    need(installed == [f"{NAME}-rd"], f"connecting the catalog should install only the entries, not {installed}")


def definitions(tree: pathlib.Path) -> None:
    need(not gen.stale(system(tree, "rd")), "the ApplicationDefinitions are out of date; run make gen")
    docs = helm(system(tree, "rd"))
    apps = {c["name"] for c in artifacts(tree).values() if c["path"].startswith("apps/")}
    need({d["metadata"]["name"] for d in docs} == apps, "not every application has one definition")
    for d in docs:
        ref = d["spec"]["release"]["chartRef"]["name"]
        need(ref in artifacts(tree), f"{d['metadata']['name']} refers to {ref}, which is not in the catalog")


def references(tree: pathlib.Path) -> None:
    known = artifacts(tree)
    releases = helm(app(tree, "-workbench"), "--set", "labHost=lab.example.org")
    need(len(releases) == 3, f"expected 3 HelmReleases, not {len(releases)}")
    names = {f"{NAME}-workbench-{{{{ .name }}}}{r['metadata']['name'].removeprefix(f'{NAME}-x')}" for r in releases}
    shown = next(d for d in helm(system(tree, "rd")) if d["metadata"]["name"] == f"{NAME}-workbench")["spec"]["services"]
    need(set(shown["include"][0]["resourceNames"]) == names, "the workbench does not show the Services of its parts")
    for r in releases:
        ref = r["spec"]["chartRef"]["name"]
        need(ref in known, f"{r['metadata']['name']} refers to {ref}, which is not in the catalog")
        need(r["metadata"]["labels"].get("sharding.fluxcd.io/key") == "tenants",
             f"{r['metadata']['name']} is not for the controllers of tenants")
        # The values it passes have to be values of that chart.
        chart = tree / "packages" / known[ref]["path"]
        unknown = r["spec"]["values"].keys() - load(chart / "values.yaml").keys() - {"_cluster", "_namespace"}
        need(not unknown, f"{r['metadata']['name']} sets {sorted(unknown)}, which {chart.name} does not have")
        with tempfile.NamedTemporaryFile("w", suffix=".yaml") as values:
            yaml.safe_dump(r["spec"]["values"], values)
            values.flush()
            helm(chart, "-f", values.name)


def schemas(tree: pathlib.Path) -> None:
    for chart in sorted((tree / "packages" / "apps").iterdir()):
        schema = json.loads((chart / "values.schema.json").read_text(encoding="utf-8"))
        values = load(chart / "values.yaml")
        need(schema["properties"].keys() == values.keys(), f"{chart.name}: the schema and values.yaml have different keys")
        need("additionalProperties" not in schema, f"{chart.name}: Cozystack adds keys to the root, it has to stay open")
        for key, prop in schema["properties"].items():
            need(prop.get("description"), f"{chart.name}: {key} has no description")
            need("default" not in prop or prop["default"] == values[key], f"{chart.name}: two defaults for {key}")
        helm(chart, "--set", "_cluster.issuer-name=x,_namespace.ingress=y")
        for key, prop in schema["properties"].items():
            wrong = "maybe" if prop["type"] == "boolean" else "Not/valid:at all"
            if prop["type"] in ("boolean", "integer", "object") or "pattern" in prop:
                need(rejects(chart, "--set-string", f"{key}={wrong}"), f"{chart.name} accepts {key}={wrong}")


def workloads(tree: pathlib.Path) -> list[dict]:
    docs = [d for part in ("", "-handbook", "-lab") for d in helm(app(tree, part), *HOST)]
    return [d for d in docs if d["kind"] in ("Deployment", "StatefulSet")]


def restricted(tree: pathlib.Path) -> None:
    """What the restricted Pod Security Standard asks for, and no key to the cluster."""
    for d in workloads(tree):
        pod, name = d["spec"]["template"]["spec"], d["metadata"]["name"]
        context = pod["securityContext"]
        need(context["runAsNonRoot"] and context["seccompProfile"]["type"] == "RuntimeDefault", f"{name} may run as root")
        need(pod.get("automountServiceAccountToken") is False, f"{name} gets a token of the cluster")
        for c in pod["containers"]:
            need(c["securityContext"]["allowPrivilegeEscalation"] is False
                 and c["securityContext"]["capabilities"]["drop"] == ["ALL"], f"{name}/{c['name']} is not restricted")
            need(c["resources"]["limits"].keys() == {"cpu", "memory"}, f"{name}/{c['name']} has no limits")


def separated(tree: pathlib.Path) -> None:
    """The agent runs the programs, so it must not mount what the administrator has."""
    pod = next(d for d in workloads(tree) if d["kind"] == "StatefulSet")["spec"]["template"]["spec"]
    agent = next(c for c in pod["containers"] if c["name"] == "agent")
    mounted = {m["name"] for m in agent["volumeMounts"]}
    for v in pod["volumes"]:
        if v["name"] in mounted and "secret" in v:
            need([i["key"] for i in v["secret"].get("items", [])] == ["ca.crt"], f"the agent mounts more than the CA: {v}")
    need(not pod.get("shareProcessNamespace"), "the agent sees the processes of the other container")


def certificates(tree: pathlib.Path) -> None:
    """Every name that a client may use is in the certificate, and the keys are of one pair."""
    docs = helm(app(tree), "--set", "host=api.example.org,address=192.0.2.7,external=true")
    args = next(d for d in docs if d["kind"] == "Deployment")["spec"]["template"]["spec"]["containers"][0]["args"]
    names = next(a for a in args if a.startswith("--tls-san=")).removeprefix("--tls-san=").split(",")
    secrets = {d["metadata"]["name"]: d for d in docs if d["kind"] == "Secret"}
    configs = secrets[f"{NAME}-x-admin-kubeconfig"]["stringData"]
    for key in ("admin.conf", "admin.svc"):
        cluster = yaml.safe_load(configs[key])["clusters"][0]["cluster"]
        need(cluster["server"].removeprefix("https://") in names, f"{cluster['server']} is not in the certificate")
        ca = secrets[f"{NAME}-x-keys"]["data"]["ca.crt"]
        trusts_ca = cluster.get("certificate-authority-data") == ca
        need(trusts_ca == (key == "admin.svc"), f"{key} has the wrong CA")


def labels(tree: pathlib.Path) -> None:
    """Flux adds +<digest> to the version of a chart, and a label must not have a plus."""
    valid = re.compile(r"([A-Za-z0-9]([-A-Za-z0-9_.]{0,61}[A-Za-z0-9])?)?")
    for chart in (tree / "packages" / "apps").iterdir():
        with tempfile.TemporaryDirectory() as tmp:
            copy = pathlib.Path(tmp) / chart.name
            shutil.copytree(chart, copy)
            meta = load(copy / "Chart.yaml")
            meta["version"] += "+3bd221ada6f9"
            (copy / "Chart.yaml").write_text(yaml.safe_dump(meta), encoding="utf-8")
            docs = helm(copy)
        for d in docs:
            inner = d.get("spec", {}).get("template", {}).get("metadata", {}) if d["kind"] in ("Deployment", "StatefulSet") else {}
            for key, value in {**d["metadata"].get("labels", {}), **inner.get("labels", {})}.items():
                need(valid.fullmatch(str(value)), f"{chart.name}: {d['kind']} has the invalid label {key}={value}")


def pages(tree: pathlib.Path) -> None:
    config = next(d for d in helm(app(tree, "-handbook")) if d["metadata"]["name"].endswith("-pages"))
    need("index.html" in config["data"], "the handbook has no first page")
    size = sum(len(v) for v in config["data"].values())
    need(size < 900_000, f"the handbook has {size} bytes, too many for a ConfigMap")


def images(tree: pathlib.Path) -> None:
    for part in ("", "-handbook", "-lab"):
        values = load(app(tree, part) / "values.yaml")
        version = load(app(tree, part) / "Chart.yaml")["version"]
        for image in values.get("images", {"": values.get("image")}).values():
            if not image.startswith("ghcr.io/tym83/"):
                need("@sha256:" in image, f"{image} is not pinned")
            elif version != "0.0.0-dev":
                need(image.endswith(f":v{version}"), f"{image} is not the image of v{version}")
            else:
                need(re.search(r"-apiserver:v[0-9.]+$|-(gateway|agent|lab):dev$", image), f"{image} is not the image of dev")


def index(tree: pathlib.Path) -> None:
    entry = load(MARKET / "index" / f"{NAME}.yaml") if not (tree / "index.yaml").exists() else load(tree / "index.yaml")
    need(entry.keys() == INDEX_FIELDS, f"the index entry has to have the fields {sorted(INDEX_FIELDS)}")
    need(entry["name"] == NAME == source(tree)["spec"]["sourceRef"]["name"], "the entry and the source have different names")
    need(re.fullmatch(r"v\d+\.\d+\.\d+", entry["version"]), "the version of the entry is not vX.Y.Z")
    need(entry["ociRef"].startswith("oci://") and entry["ociRef"].count(":") == 1, "ociRef has to be without a tag")


# --- the ways to break each of them ---


def sub(path: Callable[[pathlib.Path], pathlib.Path], old: str, new: str) -> Callable[[pathlib.Path], None]:
    def change(tree: pathlib.Path) -> None:
        file = path(tree)
        text = file.read_text(encoding="utf-8")
        if old not in text:
            sys.exit(f"a mutation is out of date: {file} has no {old!r}")
        file.write_text(text.replace(old, new), encoding="utf-8")
    return change


SOURCE = lambda t: t / "packages" / "sources" / f"{NAME}.yaml"
CONTROL = lambda t: app(t) / "templates" / "controlplane.yaml"
MACHINES = lambda t: app(t) / "templates" / "machines.yaml"
HELPERS = lambda t: app(t) / "templates" / "_helpers.tpl"
KEYS = lambda t: app(t) / "templates" / "keys.yaml"
RELEASES = lambda t: app(t, "-workbench") / "templates" / "releases.yaml"

CHECKS: dict[Callable, list[tuple[str, Callable[[pathlib.Path], object]]]] = {
    layout: [
        ("a chart is a symlink", lambda t: (t / "packages" / "link").symlink_to(app(t))),
        ("a component without a chart", sub(SOURCE, f"path: apps/{NAME}-lab", "path: apps/nope")),
        ("an application is installed at once", sub(SOURCE, f"path: apps/{NAME}-lab", f"path: apps/{NAME}-lab\n          install: {{}}")),
    ],
    definitions: [
        ("a schema changed after make gen", sub(lambda t: app(t) / "values.schema.json", '"maximum": 10', '"maximum": 11')),
        ("a source with another name", sub(SOURCE, f"name: {NAME}.apps", f"name: {NAME}.other")),
    ],
    references: [
        ("a renamed component", sub(SOURCE, f"name: {NAME}-lab", f"name: {NAME}-exercises")),
        ("a release without a shard", sub(RELEASES, "sharding.fluxcd.io/key: tenants", "other: tenants")),
        ("a value that the application does not have", sub(lambda t: app(t) / "values.yaml", "address:", "adress:")),
        ("a part with another name", sub(RELEASES, "}}-app{{", "}}-api{{")),
    ],
    schemas: [
        ("a value that is not in the schema", sub(lambda t: app(t) / "values.yaml", "external: false", "external: false\nextra: 1")),
        ("a closed root", sub(lambda t: app(t, "-lab") / "values.schema.json", '"$comment"', '"additionalProperties": false, "$comment"')),
        ("another default", sub(lambda t: app(t) / "values.yaml", "linuxMachines: 2", "linuxMachines: 3")),
    ],
    restricted: [
        ("a pod that may run as root", sub(HELPERS, "runAsNonRoot: true", "runAsNonRoot: false")),
        ("a pod with a token of the cluster", sub(MACHINES, "automountServiceAccountToken: false", "automountServiceAccountToken: true")),
    ],
    separated: [
        ("the agent mounts the Secret of the administrator", sub(MACHINES, "- {name: ca, mountPath", "- {name: admin, mountPath")),
        ("the containers share their processes", sub(MACHINES, "enableServiceLinks: false", "shareProcessNamespace: true")),
    ],
    certificates: [
        ("an address that is not in the certificate", sub(CONTROL, "with .Values.host", "with .Values.nothing")),
        ("a private CA in the kubeconfig for a host", sub(KEYS, "if not (and", "if (and")),
    ],
    labels: [("a version with a plus in a label", sub(HELPERS, ' | replace "+" "_"', ""))],
    pages: [("a handbook without pages", lambda t: (app(t, "-handbook") / "site" / "index.html").unlink())],
    images: [
        ("an image without a digest", sub(lambda t: app(t, "-handbook") / "values.yaml", "@sha256:", "-")),
        ("the lab of another version", sub(lambda t: app(t, "-lab") / "values.yaml", "-lab:", "-lab:v0.0.1-")),
    ],
    index: [("a ninth field", lambda t: (t / "index.yaml").write_text(
        (MARKET / "index" / f"{NAME}.yaml").read_text(encoding="utf-8") + "type: app\n", encoding="utf-8"))],
}


def documents(release: str) -> list[str]:
    """What is wrong with the versions in INSTALL.md: strangers copy them."""
    text = (ROOT / "INSTALL.md").read_text(encoding="utf-8")
    entry = load(MARKET / "index" / f"{NAME}.yaml")["version"]
    wrong = [f"the index entry has {entry}"] if release and entry != release else []
    # Its own versions stand after its own names; other projects have theirs.
    own = re.findall(r"tym83/uncontained[-/\w.]*?[:@/]v?(\d+\.\d+\.\d+)|charts/uncontained\S* --version (\d+\.\d+\.\d+)|^version=v(\d+\.\d+\.\d+)$", text, re.M)
    found = {v for groups in own for v in groups if v}
    if found != {entry.removeprefix("v")}:
        wrong.append(f"INSTALL.md has the versions {sorted(found)}, and the index entry {entry}")
    if re.search(r"<version>|:latest\b|releases/latest", text):
        wrong.append("INSTALL.md has a version that is not one")
    return wrong


def main() -> None:
    parser = argparse.ArgumentParser(description="Check the catalog.")
    parser.add_argument("--release", default="", help="the version that is being released, vX.Y.Z")
    args = parser.parse_args()
    failed = 0

    def say(ok: bool, text: str) -> None:
        nonlocal failed
        failed += not ok
        print(f"{'ok  ' if ok else 'FAIL'} {text}")

    for why in documents(args.release) or [""]:
        say(not why, f"versions in INSTALL.md{': ' + why if why else ''}")
    say(bool(documents("v999.0.0")), "versions in INSTALL.md notices an old index entry")

    with tempfile.TemporaryDirectory() as tmp:
        tree = pathlib.Path(tmp) / "staged"
        subprocess.run([str(HERE / "stage.sh"), str(tree), "dev"], check=True, stdout=subprocess.DEVNULL)
        if cozypkg := shutil.which("cozypkg"):
            run = subprocess.run([cozypkg, "validate", str(tree)], capture_output=True, text=True, check=False)
            say(run.returncode == 0, f"cozypkg validate{'' if run.returncode == 0 else ': ' + run.stdout + run.stderr}")
        else:
            print("skip cozypkg validate: there is no cozypkg in PATH")
        for check, mutations in CHECKS.items():
            try:
                check(tree)
                say(True, check.__name__)
            except Broken as why:
                say(False, f"{check.__name__}: {why}")
                continue  # it would fail on a broken tree for the same reason
            for what, change in mutations:
                copy = pathlib.Path(tmp) / "broken"
                shutil.copytree(tree, copy)
                change(copy)
                try:
                    check(copy)
                    say(False, f"{check.__name__} does not notice {what}")
                except Broken:
                    say(True, f"{check.__name__} notices {what}")
                shutil.rmtree(copy)
    sys.exit(f"{failed} failed" if failed else 0)


if __name__ == "__main__":
    main()

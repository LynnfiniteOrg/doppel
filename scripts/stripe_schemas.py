#!/usr/bin/env python3
"""Trim Stripe's official OpenAPI files to the answers the fake Stripe sends.

Writes internal/fakes/stripe/testdata/schemas.json.gz, which only tests read.
Each version is pinned to a commit of https://github.com/stripe/openapi in
stripe_schemas.json. --cache is a folder that keeps the downloaded files.
"""

from __future__ import annotations

import argparse
import gzip
import hashlib
import json
from pathlib import Path
import urllib.request


ROOT = Path(__file__).resolve().parent.parent
PINS = Path(__file__).with_suffix(".json")
OUT = ROOT / "internal/fakes/stripe/testdata/schemas.json.gz"
OBJECTS = (
    "account account_link application_fee balance billing_portal.configuration billing_portal.session capability charge "
    "checkout.session coupon customer discount fee_refund invoice invoice_payment item line_item login_link payment_intent "
    "payment_method price product refund setup_intent subscription subscription_item transfer transfer_reversal webhook_endpoint"
).split()


def load(version: str, pin: dict[str, str], cache: Path) -> dict:
    path = cache / f"{version}.json"
    if not path.exists():
        url = f"https://raw.githubusercontent.com/stripe/openapi/{pin['commit']}/{pin['path']}"
        with urllib.request.urlopen(url, timeout=60) as response:
            path.write_bytes(response.read())
    data = path.read_bytes()
    if hashlib.sha256(data).hexdigest() != pin["sha256"]:
        raise SystemExit(f"{path} doesn't match its pinned hash")
    spec = json.loads(data)
    if spec["info"]["version"] != version:
        raise SystemExit(f"{path} is version {spec['info']['version']}, not {version}")
    return spec["components"]["schemas"]


def name_of(ref: str) -> str:
    return ref.rsplit("/", 1)[1]


def trim(schema: dict) -> dict:
    out: dict = {}
    if "$ref" in schema:
        out["ref"] = name_of(schema["$ref"])
    if schema.get("nullable"):
        out["null"] = True
    if "type" in schema:
        out["type"] = schema["type"]
    if schema.get("enum"):
        out["enum"] = schema["enum"]
    alternatives = schema.get("anyOf") or schema.get("oneOf")
    if alternatives:
        out["any"] = [trim(a) for a in alternatives]
    if "items" in schema:
        out["items"] = trim(schema["items"])
    if "properties" in schema:
        out["props"] = {k: trim(v) for k, v in schema["properties"].items()}
    if schema.get("required"):
        out["required"] = schema["required"]
    if schema.get("additionalProperties"):
        out["open"] = True
    return out


def refs(schema) -> set[str]:
    if isinstance(schema, list):
        return set().union(*map(refs, schema)) if schema else set()
    if not isinstance(schema, dict):
        return set()
    found = {schema["ref"]} if isinstance(schema.get("ref"), str) else set()
    for value in schema.values():
        found |= refs(value)
    return found


def reachable(schemas: dict) -> dict[str, dict]:
    keep: dict[str, dict] = {}
    todo = [name for name in OBJECTS if name in schemas]
    while todo:
        name = todo.pop()
        if name in keep:
            continue
        properties = schemas[name].get("properties", {})
        if name not in OBJECTS and "object" in properties and "id" in properties:
            keep[name] = {"other": True, **trim({"type": "object", "properties": {"object": properties["object"]}})}
            continue
        keep[name] = trim(schemas[name])
        todo += sorted(refs(keep[name]))
    return keep


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--cache", type=Path, required=True)
    args = parser.parse_args()
    args.cache.mkdir(parents=True, exist_ok=True)
    pins = json.loads(PINS.read_text(encoding="utf-8"))
    versions, before = [], {}
    for version in sorted(pins):
        now = reachable(load(version, pins[version], args.cache))
        changed = {k: v for k, v in sorted(now.items()) if before.get(k) != v}
        versions.append({"version": version, "changed": changed, "gone": sorted(before.keys() - now.keys())})
        before = now
    data = json.dumps(versions, separators=(",", ":"), sort_keys=True).encode()
    OUT.write_bytes(gzip.compress(data, 9, mtime=0))
    print(f"{len(versions)} versions, {len(data)} bytes, {OUT.stat().st_size} compressed")


if __name__ == "__main__":
    main()

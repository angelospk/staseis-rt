#!/usr/bin/env -S uv run --script
# /// script
# requires-python = ">=3.11"
# dependencies = ["pyyaml", "jsonschema>=4.18", "gtfs-realtime-bindings"]
# ///
"""Regression test for fields added to the daily statistics contract."""

import importlib.util
import copy
import pathlib

from jsonschema import Draft202012Validator, FormatChecker
from referencing import Registry, Resource
from referencing.jsonschema import DRAFT202012
import yaml


ROOT = pathlib.Path(__file__).resolve().parent.parent
module_spec = importlib.util.spec_from_file_location("check_openapi_live", ROOT / "scripts/check-openapi-live.py")
check = importlib.util.module_from_spec(module_spec)
module_spec.loader.exec_module(check)


def test_daily_stats_new_fields():
    spec = yaml.safe_load((ROOT / "docs/openapi/openapi.yaml").read_text())
    registry = Registry().with_resource(
        "urn:openapi", Resource(check.closed_spec(spec), DRAFT202012)
    )
    schema = {"$ref": "urn:openapi#/components/schemas/StatsDay"}
    day = {
        "version": 1,
        "date": "2026-12-28",
        "tz": "Europe/Athens",
        "generated_at": 1,
        "first_fix": 1,
        "last_fix": 2,
        "files": 1,
        "fixes": 1,
        "vehicles": 1,
        "lines": 1,
        "hours": [{"h": h, "fixes": 0, "vehicles": 0, "lines": 0, "dist_m": 0, "time_s": 0} for h in range(24)],
        "by_line": [{"line": "040", "fixes": 1, "vehicles": 1, "dist_m": 0, "time_s": 0}],
        "trips": {
            "gtfs": "test", "gtfs_expired": False, "min_coverage": 0.5,
            "planned": 1, "run": 1, "partial": 0, "missed": 0, "unmeasured": 0,
            "by_line": [{
                "line": "040", "planned": 1, "run": 1, "partial": 0, "missed": 0,
                "unmeasured": 0, "missed_trips": None,
                "bands": [{"band": "am_peak", "planned": 1, "run": 1, "partial": 0, "missed": 0, "unmeasured": 0}],
            }],
        },
        "validity": {"valid": True, "reasons": []},
    }
    validator = Draft202012Validator(schema, registry=registry, format_checker=FormatChecker())
    errors = list(validator.iter_errors(day))
    assert not errors, [error.message for error in errors]

    old_day = copy.deepcopy(day)
    old_day.pop("validity")
    old_day["trips"]["by_line"][0].pop("bands")
    assert not list(validator.iter_errors(old_day))

    undocumented = copy.deepcopy(day)
    undocumented["unexpected"] = True
    assert any("unexpected" in error.message for error in validator.iter_errors(undocumented))


if __name__ == "__main__":
    test_daily_stats_new_fields()
    print("ok: daily stats validity and bands match the OpenAPI schema")

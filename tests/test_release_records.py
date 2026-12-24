import importlib.util
import sys
from pathlib import Path

spec = importlib.util.spec_from_file_location(
    "release_records", Path(__file__).parents[1] / "scripts" / "release_records.py"
)
assert spec and spec.loader
records = importlib.util.module_from_spec(spec)
sys.modules["release_records"] = records
spec.loader.exec_module(records)


def test_a_stale_pypi_listing_never_moves_latest_back():
    # PyPI's cached listing doesn't have 4.2.11 yet, but an earlier run recorded it
    versions = records.current_versions(
        ["4.2.9", "4.2.10"], {"4.2.9", "4.2.10"}, {"4.2.9", "4.2.10", "4.2.11"}
    )
    assert records.channel_targets("fastmcp", versions)["latest"] == "4.2.11"


def test_a_yanked_version_is_not_latest():
    versions = records.current_versions(
        ["4.2.10"], {"4.2.10", "4.2.11"}, {"4.2.10", "4.2.11"}
    )
    assert records.channel_targets("fastmcp", versions)["latest"] == "4.2.10"

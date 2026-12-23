"""Give Prefect Cloud the package versions in uv.lock.

Cloud installs packages by name, from a list in each deployment and each code node,
and never reads uv.lock. Left with version ranges it would install whatever PyPI
served that minute. So the committed files hold placeholders, and the deploy fills
them with every package uv.lock pins, dependencies of dependencies included.

    locked.py requirements [GROUP ...]   print the pins as a JSON list
    locked.py prefect-file OUTPUT        write prefect.yaml with the pins filled in

Run it from the directory that holds the pyproject.toml and uv.lock to read.
"""

import json
import subprocess
import sys
from pathlib import Path

import yaml
from packaging.requirements import Requirement

# Where Cloud runs both kinds of code, whatever machine deploys them.
CLOUD = {
    "implementation_name": "cpython",
    "os_name": "posix",
    "platform_machine": "x86_64",
    "platform_python_implementation": "CPython",
    "platform_system": "Linux",
    "python_full_version": "3.12.0",
    "python_version": "3.12",
    "sys_platform": "linux",
}
PINS = "__LOCKED_REQUIREMENTS__"
PREFECT = "__LOCKED_PREFECT_VERSION__"


def requirements(*groups: str) -> list[str]:
    """`name==version` for each locked package the flows and `groups` need in Cloud."""
    exported = subprocess.run(
        [
            *("uv", "export", "--locked", "--no-default-groups", "--quiet"),
            *("--no-hashes", "--no-annotate", "--no-header"),
            *(f"--group={group}" for group in groups),
        ],
        check=True,
        stdout=subprocess.PIPE,
        text=True,
    ).stdout
    pins = []
    for line in exported.splitlines():
        requirement = Requirement(line)
        if requirement.marker is None or requirement.marker.evaluate(CLOUD):
            requirement.marker = None
            pins.append(str(requirement))
    if not pins:
        raise SystemExit("uv.lock pins no packages")
    return pins


def prefect_file() -> dict:
    """prefect.yaml with the image and packages of every deployment filled in.

    A commit from before the placeholders existed (a rollback) passes through as is.
    """
    config = yaml.safe_load(Path("prefect.yaml").read_text())
    config.pop("definitions", None)
    pins = requirements()
    (version,) = [pin.partition("==")[2] for pin in pins if pin.startswith("prefect==")]
    for deployment in config["deployments"]:
        variables = deployment["work_pool"]["job_variables"]
        variables["image"] = variables["image"].replace(PREFECT, version)
        if variables["pip_packages"] == PINS:
            variables["pip_packages"] = pins
    return config


if __name__ == "__main__":
    match sys.argv[1:]:
        case ["requirements", *groups]:
            print(json.dumps(requirements(*groups)))
        case ["prefect-file", output]:
            Path(output).write_text(json.dumps(prefect_file(), indent=2))
        case _:
            raise SystemExit(__doc__)

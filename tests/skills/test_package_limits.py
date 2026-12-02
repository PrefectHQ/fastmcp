import importlib.resources
import sys
import zipfile
from collections.abc import Generator
from pathlib import Path
from typing import Any

import pytest

from fastmcp.skills import Skill
from fastmcp.skills._constants import MAX_SKILL_BYTES, MAX_SKILL_FILES


class ReadBudget:
    def __init__(self) -> None:
        self.opened = 0
        self.bytes_read = 0
        self.requested: list[int] = []
        self.max_chunk: int | None = None


@pytest.fixture(params=[False, True], ids=["directory", "zip"])
def package(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch, request: pytest.FixtureRequest
) -> Generator[Any, None, None]:
    package_name = f"packaged_skills_{'zip' if request.param else 'directory'}"
    root = tmp_path / package_name
    root.mkdir()
    (root / "__init__.py").write_text("")
    skill = root / "skills" / "review"
    skill.mkdir(parents=True)
    (skill / "SKILL.md").write_text(
        "---\nname: review\ndescription: Review changes\n---\n# Review\n"
    )

    def build() -> tuple[str, ReadBudget]:
        if request.param:
            archive = tmp_path / "skills.zip"
            with zipfile.ZipFile(
                archive, "w", compression=zipfile.ZIP_DEFLATED
            ) as zipped:
                for file in root.rglob("*"):
                    if file.is_file():
                        zipped.write(file, file.relative_to(tmp_path).as_posix())
            monkeypatch.syspath_prepend(str(archive))
        else:
            monkeypatch.syspath_prepend(str(tmp_path))
        resource = importlib.resources.files(package_name).joinpath("skills", "review")
        path_type = type(resource)
        original_open = path_type.open
        budget = ReadBudget()

        class ObservedRead:
            def __init__(self, stream: Any) -> None:
                self.stream = stream

            def __enter__(self) -> Any:
                self.stream.__enter__()
                return self

            def __exit__(self, *args: Any) -> Any:
                return self.stream.__exit__(*args)

            def read(self, size: int = -1) -> bytes:
                budget.requested.append(size)
                if budget.max_chunk is not None and size >= 0:
                    size = min(size, budget.max_chunk)
                content = self.stream.read(size)
                budget.bytes_read += len(content)
                return content

        def observed_open(path: Any, *args: Any, **kwargs: Any) -> Any:
            stream = original_open(path, *args, **kwargs)
            mode = kwargs.get("mode", args[0] if args else "r")
            if "r" in mode and "b" in mode:
                budget.opened += 1
                return ObservedRead(stream)
            return stream

        monkeypatch.setattr(path_type, "open", observed_open)
        return package_name, budget

    yield skill, build
    sys.modules.pop(package_name, None)


def test_package_file_count_limit_stops_before_opening_extra_files(package):
    folder, build = package
    for index in range(MAX_SKILL_FILES):
        (folder / f"extra-{index}.txt").write_bytes(b"content")
    package_name, budget = build()

    with pytest.raises(ValueError, match="at most.*files"):
        Skill.from_package(package_name, "skills/review")

    assert budget.opened <= MAX_SKILL_FILES


def test_package_size_limit_bounds_the_total_bytes_read(package):
    folder, build = package
    with (folder / "large.bin").open("wb") as file:
        file.truncate(MAX_SKILL_BYTES + 4096)
    package_name, budget = build()

    with pytest.raises(ValueError, match="at most.*bytes"):
        Skill.from_package(package_name, "skills/review")

    assert budget.bytes_read <= MAX_SKILL_BYTES + 1
    assert all(0 < requested <= MAX_SKILL_BYTES + 1 for requested in budget.requested)


def test_package_loading_preserves_valid_file_bytes(package):
    folder, build = package
    (folder / "notes.bin").write_bytes(b"\x00\xff\r\n")
    (folder / "refs").mkdir()
    (folder / "refs" / "notes.md").write_bytes(b"# Notes\r\n")
    expected = Skill.from_directory(folder)
    package_name, budget = build()
    budget.max_chunk = 2

    assert Skill.from_package(package_name, "skills/review") == expected


@pytest.mark.parametrize("limit", ["count", "bytes"])
def test_package_at_existing_limits_is_still_accepted(package, limit: str):
    folder, build = package
    if limit == "count":
        for index in range(MAX_SKILL_FILES - 1):
            (folder / f"extra-{index}.txt").write_bytes(b"content")
    else:
        with (folder / "large.bin").open("wb") as file:
            file.truncate(MAX_SKILL_BYTES - (folder / "SKILL.md").stat().st_size)
    package_name, _ = build()

    skill = Skill.from_package(package_name, "skills/review")

    if limit == "count":
        assert len(skill.files) == MAX_SKILL_FILES
    else:
        assert sum(map(len, skill.files.values())) == MAX_SKILL_BYTES

import gc
from collections.abc import Generator

import pytest


@pytest.fixture
def no_gc_pauses() -> Generator[None]:
    """Keep the garbage collector out of a timed test.

    A collection walks every object the test process holds, over a million late
    in a full run, so its cost says nothing about the code being timed. The
    incremental collector in Python 3.14.0-3.14.4 can do most of that walk at
    any allocation.
    """
    gc.collect()
    gc.disable()
    yield
    gc.enable()

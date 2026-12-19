import json
import logging
import sys
from collections.abc import Iterator
from datetime import datetime
from pathlib import Path

import pytest
from rich.logging import RichHandler

import fastmcp
from fastmcp.utilities.logging import (
    JsonFormatter,
    _clamp_logger,
    _unclamp_logger,
    configure_logging,
    get_logger,
)


def test_logging_doesnt_affect_other_loggers(caplog):
    # set FastMCP loggers to CRITICAL and ensure other loggers still emit messages
    original_level = logging.getLogger("fastmcp").getEffectiveLevel()

    try:
        logging.getLogger("fastmcp").setLevel(logging.CRITICAL)

        root_logger = logging.getLogger()
        app_logger = logging.getLogger("app")
        fastmcp_logger = logging.getLogger("fastmcp")
        fastmcp_server_logger = get_logger("server")

        with caplog.at_level(logging.INFO):
            root_logger.info("--ROOT--")
            app_logger.info("--APP--")
            fastmcp_logger.info("--FASTMCP--")
            fastmcp_server_logger.info("--FASTMCP SERVER--")

        assert "--ROOT--" in caplog.text
        assert "--APP--" in caplog.text
        assert "--FASTMCP--" not in caplog.text
        assert "--FASTMCP SERVER--" not in caplog.text

    finally:
        logging.getLogger("fastmcp").setLevel(original_level)


def test_configure_logging_with_traceback_kwargs():
    """Test that traceback-related kwargs can be passed without causing duplicate argument errors."""
    # This should not raise TypeError about duplicate keyword arguments
    configure_logging(enable_rich_tracebacks=True, tracebacks_max_frames=20)

    # Verify the logger was configured
    logger = logging.getLogger("fastmcp")
    assert logger.handlers
    assert len(logger.handlers) == 2  # One for normal logs, one for tracebacks


def test_configure_logging_suppresses_framework_package_paths():
    configure_logging(enable_rich_tracebacks=True)

    traceback_handler = logging.getLogger("fastmcp").handlers[-1]
    assert isinstance(traceback_handler, RichHandler)
    suppressed_packages = {
        Path(path).name
        for path in traceback_handler.tracebacks_suppress
        if isinstance(path, str)
    }
    assert {"fastmcp", "mcp", "pydantic"} <= suppressed_packages


def test_configure_logging_traceback_defaults_can_be_overridden():
    """Test that default traceback settings can be overridden by kwargs."""
    configure_logging(
        enable_rich_tracebacks=True,
        tracebacks_max_frames=20,
        show_path=True,
        show_level=True,
    )

    logger = logging.getLogger("fastmcp")
    assert logger.handlers
    # The traceback handler should have been created with custom values
    # We can't directly inspect RichHandler internals easily, but we verified no error was raised


def test_configure_logging_with_rich_disabled():
    """Test that disabling rich logging uses standard StreamHandler."""
    original_enable_rich = fastmcp.settings.enable_rich_logging
    try:
        fastmcp.settings.enable_rich_logging = False
        configure_logging()

        logger = logging.getLogger("fastmcp")
        assert logger.handlers
        # Should only have one handler when rich logging is disabled
        assert len(logger.handlers) == 1
        # Should be a StreamHandler, not RichHandler
        assert isinstance(logger.handlers[0], logging.StreamHandler)
        assert not hasattr(
            logger.handlers[0], "console"
        )  # RichHandler has console attribute
    finally:
        fastmcp.settings.enable_rich_logging = original_enable_rich
        # Reconfigure to restore state
        configure_logging()


def test_configure_logging_with_rich_enabled():
    """Test that enabling rich logging uses RichHandler."""
    original_enable_rich = fastmcp.settings.enable_rich_logging
    try:
        fastmcp.settings.enable_rich_logging = True
        configure_logging()

        logger = logging.getLogger("fastmcp")
        assert logger.handlers
        # Should have two handlers when rich logging is enabled (normal + traceback)
        assert len(logger.handlers) == 2
        # Both should be RichHandler instances
        assert all(isinstance(h, RichHandler) for h in logger.handlers)
    finally:
        fastmcp.settings.enable_rich_logging = original_enable_rich
        # Reconfigure to restore state
        configure_logging()


def test_configure_logging_with_json_format(capsys: pytest.CaptureFixture[str]):
    """JSON log format installs one plain handler and takes precedence over Rich."""
    original_log_format = fastmcp.settings.log_format
    original_enable_rich = fastmcp.settings.enable_rich_logging
    try:
        fastmcp.settings.log_format = "json"
        fastmcp.settings.enable_rich_logging = True
        configure_logging()

        logger = logging.getLogger("fastmcp")
        assert len(logger.handlers) == 1
        handler = logger.handlers[0]
        assert isinstance(handler, logging.StreamHandler)
        assert not isinstance(handler, RichHandler)
        assert isinstance(handler.formatter, JsonFormatter)

        get_logger("json_test").info("hello %s", "world")
        line = capsys.readouterr().err.strip()
        payload = json.loads(line)
        assert payload["level"] == "INFO"
        assert payload["logger"] == "fastmcp.json_test"
        assert payload["message"] == "hello world"
    finally:
        fastmcp.settings.log_format = original_log_format
        fastmcp.settings.enable_rich_logging = original_enable_rich
        configure_logging()


def test_json_formatter_includes_timestamp_and_exception():
    formatter = JsonFormatter()
    try:
        raise ValueError("boom")
    except ValueError:
        exc_info = sys.exc_info()

    record = logging.LogRecord(
        name="fastmcp.test",
        level=logging.ERROR,
        pathname=__file__,
        lineno=1,
        msg="request failed: %s",
        args=("boom",),
        exc_info=exc_info,
    )
    payload = json.loads(formatter.format(record))

    assert payload["level"] == "ERROR"
    assert payload["logger"] == "fastmcp.test"
    assert payload["message"] == "request failed: boom"
    assert datetime.fromisoformat(payload["timestamp"]).tzinfo is not None
    assert "ValueError: boom" in payload["exception"]


def test_json_formatter_omits_exception_without_error():
    formatter = JsonFormatter()
    record = logging.LogRecord(
        name="fastmcp.test",
        level=logging.INFO,
        pathname=__file__,
        lineno=1,
        msg="hello",
        args=(),
        exc_info=None,
    )
    payload = json.loads(formatter.format(record))

    assert payload == {
        "timestamp": payload["timestamp"],
        "level": "INFO",
        "logger": "fastmcp.test",
        "message": "hello",
    }


def test_json_formatter_preserves_unicode():
    formatter = JsonFormatter()
    record = logging.LogRecord(
        name="fastmcp.test",
        level=logging.INFO,
        pathname=__file__,
        lineno=1,
        msg="檢查更新",
        args=(),
        exc_info=None,
    )
    line = formatter.format(record)

    assert "檢查更新" in line
    assert json.loads(line)["message"] == "檢查更新"


@pytest.fixture
def clamped_logger() -> Iterator[logging.Logger]:
    logger = logging.getLogger("test_logging.clamped")
    yield logger
    _unclamp_logger(logger)
    logger.setLevel(logging.NOTSET)


@pytest.mark.parametrize(
    "level",
    [logging.INFO, logging.WARNING, logging.ERROR, logging.CRITICAL],
    ids=logging.getLevelName,
)
def test_max_clamp_drops_record_the_logger_is_not_enabled_for(
    caplog: pytest.LogCaptureFixture, clamped_logger: logging.Logger, level: int
):
    """A record lowered to DEBUG is dropped when the logger is only enabled for INFO."""
    clamped_logger.setLevel(logging.INFO)
    _clamp_logger(clamped_logger, max_level="DEBUG")

    clamped_logger.log(level, "hello")

    assert caplog.records == []


@pytest.mark.parametrize(
    "level",
    [logging.INFO, logging.WARNING, logging.ERROR, logging.CRITICAL],
    ids=logging.getLevelName,
)
def test_max_clamp_lowers_record_the_logger_is_enabled_for(
    caplog: pytest.LogCaptureFixture, clamped_logger: logging.Logger, level: int
):
    clamped_logger.setLevel(logging.DEBUG)
    _clamp_logger(clamped_logger, max_level="DEBUG")

    clamped_logger.log(level, "hello")

    assert [(r.levelno, r.levelname, r.getMessage()) for r in caplog.records] == [
        (logging.DEBUG, "DEBUG", "hello")
    ]


def test_min_clamp_raises_record_to_min_level(
    caplog: pytest.LogCaptureFixture, clamped_logger: logging.Logger
):
    clamped_logger.setLevel(logging.DEBUG)
    _clamp_logger(clamped_logger, min_level="WARNING")

    clamped_logger.debug("hello")

    assert [(r.levelno, r.levelname, r.getMessage()) for r in caplog.records] == [
        (logging.WARNING, "WARNING", "hello")
    ]

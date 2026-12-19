"""日志：普通日志走默认格式；调用流水用 JSON 行，每行一条，便于采集。"""

from __future__ import annotations

import json
import logging
import sys
from datetime import UTC, datetime

AUDIT_LOGGER_NAME = "xingyun-ai.audit"

audit_log = logging.getLogger(AUDIT_LOGGER_NAME)


class JsonLineFormatter(logging.Formatter):
    """把日志记录写成一行 JSON。record.data 里的键会平铺到顶层。"""

    def format(self, record: logging.LogRecord) -> str:
        payload: dict = {
            "ts": datetime.fromtimestamp(record.created, tz=UTC).isoformat(
                timespec="milliseconds"
            ),
            "level": record.levelname,
            "event": record.getMessage(),
        }
        data = getattr(record, "data", None)
        if isinstance(data, dict):
            payload.update(data)
        if record.exc_info:
            payload["exception"] = self.formatException(record.exc_info)
        return json.dumps(payload, ensure_ascii=False, default=str)


def setup_logging(level: str = "INFO") -> None:
    root = logging.getLogger()
    if not any(
        isinstance(h, logging.StreamHandler) and h.stream is sys.stdout
        for h in root.handlers
    ):
        handler = logging.StreamHandler(sys.stdout)
        handler.setFormatter(
            logging.Formatter("%(asctime)s %(levelname)s %(name)s: %(message)s")
        )
        root.addHandler(handler)
    root.setLevel(level)
    # HTTP 客户端每个请求打一行，太吵；调用流水已经记录了每次工具调用
    logging.getLogger("httpx2").setLevel(logging.WARNING)

    # 流水日志单独一个 handler，不向根日志传播，避免同一行打两遍
    if not audit_log.handlers:
        handler = logging.StreamHandler(sys.stdout)
        handler.setFormatter(JsonLineFormatter())
        audit_log.addHandler(handler)
    audit_log.setLevel(logging.INFO)
    audit_log.propagate = False

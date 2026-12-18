"""启动网关：python -m app。配置读环境变量和当前目录的 .env。"""

from __future__ import annotations

import pathlib
import sys

from app.config import ConfigError, Settings
from app.server import run


def main() -> None:
    try:
        settings = Settings.load(env_dir=pathlib.Path.cwd())
    except ConfigError as exc:
        print(f"配置错误：{exc}", file=sys.stderr)
        sys.exit(2)
    run(settings)


if __name__ == "__main__":
    main()

# 与装箱计算服务同一款基础镜像（91 上通过 daocloud 镜像源拉取）
FROM docker.m.daocloud.io/library/python:3.12-slim

# PIP_INDEX_URL 可在构建时换成国内镜像源：
#   docker compose build --build-arg PIP_INDEX_URL=https://mirrors.aliyun.com/pypi/simple/
ARG PIP_INDEX_URL=https://pypi.org/simple
# 发布的提交号，写进镜像供 /health 显示；由 compose 从环境变量 GIT_COMMIT 传入
ARG GIT_COMMIT=unknown

ENV PYTHONDONTWRITEBYTECODE=1 \
    PYTHONUNBUFFERED=1 \
    TZ=Asia/Shanghai \
    MCP_HOST=0.0.0.0 \
    MCP_PORT=8090 \
    XINGYUN_AI_COMMIT=${GIT_COMMIT}

WORKDIR /app

COPY requirements.txt .
RUN pip install --no-cache-dir -i ${PIP_INDEX_URL} -r requirements.txt

COPY app ./app

EXPOSE 8090

# 以非 root 用户运行
RUN useradd --system --uid 10001 xingyun && chown -R xingyun:xingyun /app
USER xingyun

HEALTHCHECK --interval=30s --timeout=5s --start-period=15s --retries=3 \
  CMD python -c "import urllib.request; urllib.request.urlopen('http://127.0.0.1:8090/health', timeout=3)"

CMD ["python", "-m", "app"]

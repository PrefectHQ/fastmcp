#!/usr/bin/env bash
# 一键发布到 91：检查工作区干净 → 跑单元测试 → 打包当前提交 → 上传 → 在 91 上重建并重启 → 健康检查。
#
# 用法（在仓库根目录的 Git Bash 里）：
#   ./deploy.sh              # 完整流程
#   ./deploy.sh --no-test    # 跳过单元测试
#
# 91 连不上 GitHub，所以不走 git pull，而是把本地已提交的内容打包上传。
# 可用环境变量覆盖默认值：
#   DEPLOY_HOST=zzhco@10.16.100.91   DEPLOY_DIR=/home/zzhco/apps/xingyun-ai   DEPLOY_PORT=8090
#   PIP_INDEX_URL=https://mirrors.aliyun.com/pypi/simple   （91 直连 PyPI 失败时用）
set -euo pipefail

DEPLOY_HOST="${DEPLOY_HOST:-zzhco@10.16.100.91}"
DEPLOY_DIR="${DEPLOY_DIR:-/home/zzhco/apps/xingyun-ai}"
DEPLOY_PORT="${DEPLOY_PORT:-8090}"
RUN_TESTS=1
if [[ "${1:-}" == "--no-test" ]]; then
  RUN_TESTS=0
fi

cd "$(dirname "$0")"

step() { printf '\n==> %s\n' "$*"; }

step "检查工作区"
if [[ -n "$(git status --porcelain --untracked-file=no)" ]]; then
  echo "有未提交的改动。先提交再发布，这样 91 上跑的就是仓库里的某个提交。" >&2
  exit 1
fi
COMMIT="$(git rev-parse --short HEAD)"
echo "将发布提交 ${COMMIT}"

if [[ "$RUN_TESTS" == 1 ]]; then
  step "单元测试"
  PYTHON="${PYTHON:-.venv/Scripts/python.exe}"
  if [[ ! -x "$PYTHON" ]]; then
    PYTHON=python
  fi
  "$PYTHON" -m pytest -q
fi

step "打包"
PKG="$(mktemp -d)/xingyun-ai-src.tar.gz"
git archive -o "$PKG" HEAD

step "上传到 ${DEPLOY_HOST}:${DEPLOY_DIR}"
ssh "$DEPLOY_HOST" "mkdir -p '$DEPLOY_DIR'"
scp "$PKG" "$DEPLOY_HOST:$DEPLOY_DIR/xingyun-ai-src.tar.gz"

step "在 91 上解压、重建镜像并重启"
# --wait：等容器通过健康检查才返回
ssh "$DEPLOY_HOST" "cd '$DEPLOY_DIR' && tar -xzf xingyun-ai-src.tar.gz && GIT_COMMIT=$COMMIT${PIP_INDEX_URL:+ PIP_INDEX_URL=$PIP_INDEX_URL} sg docker -c 'docker compose up -d --build --wait'"

step "健康检查"
HOST_ONLY="${DEPLOY_HOST##*@}"
for _ in $(seq 1 15); do
  if BODY="$(curl -s -m 3 "http://${HOST_ONLY}:${DEPLOY_PORT}/health")" && [[ "$BODY" == *'"status":"ok"'* ]]; then
    echo "$BODY"
    if [[ "$BODY" != *"$COMMIT"* ]]; then
      echo "健康检查里的提交号和本次发布的不一致。" >&2
      exit 1
    fi
    step "发布完成：${COMMIT}"
    exit 0
  fi
  sleep 2
done

echo "服务没有在预期时间内就绪。到 91 上查看：sg docker -c 'docker compose logs --tail 100'" >&2
exit 1

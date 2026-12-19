#!/usr/bin/env bash
# 一键发布：检查本目录没有未提交的东西 → 跑单元测试 → 打包当前提交里的本目录 → 上传 → 在服务器上重建并重启 → 健康检查。
#
# 用法（在本目录的 Git Bash 里）：
#   ./deploy.sh              # 完整流程
#   ./deploy.sh --no-test    # 跳过单元测试
#
# 服务器连不上 GitHub，所以不走 git pull，而是把本地已提交的内容打包上传。
# 部署目标（服务器、目录、端口）写在同目录的 deploy.env 里，不入库；格式见 deploy.env.example。
# 命令行传入的环境变量优先于 deploy.env：
#   DEPLOY_PORT=8091 ./deploy.sh
#   PIP_INDEX_URL=https://mirrors.aliyun.com/pypi/simple ./deploy.sh   （服务器直连 PyPI 失败时用）
set -euo pipefail

cd "$(dirname "$0")"

if [[ -f deploy.env ]]; then
  # 先存住命令行传入的值，source 之后再写回
  _HOST="${DEPLOY_HOST:-}"
  _DIR="${DEPLOY_DIR:-}"
  _PORT="${DEPLOY_PORT:-}"
  # shellcheck disable=SC1091
  source deploy.env
  DEPLOY_HOST="${_HOST:-${DEPLOY_HOST:-}}"
  DEPLOY_DIR="${_DIR:-${DEPLOY_DIR:-}}"
  DEPLOY_PORT="${_PORT:-${DEPLOY_PORT:-}}"
fi
: "${DEPLOY_HOST:?缺少 DEPLOY_HOST（能 ssh 到服务器的 账号@地址）。写进 deploy.env，或用环境变量传入。}"
: "${DEPLOY_DIR:?缺少 DEPLOY_DIR（服务器上放本服务的目录）。写进 deploy.env，或用环境变量传入。}"
DEPLOY_PORT="${DEPLOY_PORT:-8090}"
RUN_TESTS=1
if [[ "${1:-}" == "--no-test" ]]; then
  RUN_TESTS=0
fi

step() { printf '\n==> %s\n' "$*"; }

step "检查工作区"
# 连未跟踪的文件也看：没提交的新文件不会进打包，发布出去就会缺
if [[ -n "$(git status --porcelain -- .)" ]]; then
  echo "本目录有未提交或未跟踪的文件。先提交再发布，这样服务器上跑的就是仓库里的某个提交。" >&2
  exit 1
fi
COMMIT="$(git rev-parse --short HEAD)"
echo "将发布提交 ${COMMIT}"

if [[ "$RUN_TESTS" == 1 ]]; then
  step "单元测试"
  PYTHON="${PYTHON:-}"
  if [[ -z "$PYTHON" ]]; then
    if [[ -x .venv/Scripts/python.exe ]]; then
      PYTHON=.venv/Scripts/python.exe
    elif [[ -x .venv/bin/python ]]; then
      PYTHON=.venv/bin/python
    else
      PYTHON=python
    fi
  fi
  "$PYTHON" -m pytest -q
fi

step "打包"
# 在本目录里执行，git archive 只打包当前提交里对应的这一部分，不带 xingyun-ai/ 前缀，
# 服务器上解压出来的目录结构和这里一样。
# 不要写成 HEAD:xingyun-ai：那是在仓库根目录里的写法，在本目录里执行会得到一个空包。
PKG="$(mktemp -d)/xingyun-ai-src.tar.gz"
git archive -o "$PKG" HEAD

step "上传到 ${DEPLOY_HOST}:${DEPLOY_DIR}"
ssh "$DEPLOY_HOST" "mkdir -p '$DEPLOY_DIR'"
scp "$PKG" "$DEPLOY_HOST:$DEPLOY_DIR/xingyun-ai-src.tar.gz"

step "在服务器上解压、重建镜像并重启"
# --wait：等容器通过健康检查才返回
ssh "$DEPLOY_HOST" "cd '$DEPLOY_DIR' && tar -xzf xingyun-ai-src.tar.gz && GIT_COMMIT=$COMMIT${PIP_INDEX_URL:+ PIP_INDEX_URL=$PIP_INDEX_URL} sg docker -c 'docker compose up -d --build --wait'"

step "健康检查"
HOST_ONLY="${DEPLOY_HOST##*@}"
for _ in $(seq 1 15); do
  if BODY="$(curl -s --noproxy '*' -m 3 "http://${HOST_ONLY}:${DEPLOY_PORT}/health")" && [[ "$BODY" == *'"status":"ok"'* ]]; then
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

echo "服务没有在预期时间内就绪。到服务器上查看：sg docker -c 'docker compose logs --tail 100'" >&2
exit 1

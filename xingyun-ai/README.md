# xingyun-ai：星云 ERP 的 MCP 网关

把星云 ERP 的只读接口以 MCP 工具的形式开放给 AI 客户端（Cursor、Claude Code、百炼等）。
网关自己不连数据库，所有数据都通过 ERP 现有的 REST 接口取得。

```
内网 AI 客户端 ──HTTP /mcp，Bearer 共享令牌──▶ xingyun-ai ──REST，X-Auth-Token──▶ erp:8080
               （<服务器>:8090，不经 nginx）   FastMCP       User-Agent: xingyun-ai/<版本>
```

## 这个目录是什么

本目录所在的仓库是 FastMCP 框架源码加上这个网关。源码来自上游 [PrefectHQ/fastmcp](https://github.com/PrefectHQ/fastmcp)，
网关放在分支 `xingyun-ai` 上，日常的改动和发布都在这个分支上做。

- 这个分支基于**官方稳定版标签 `v4.2.10`**。仓库里的框架源码（`fastmcp_slim/` 等）就是这一版的原文，只用来读实现。
- 镜像里装的 FastMCP 是 PyPI 上**官方发布的同一个版本**，在 `requirements.txt` 里锁死，不是从本仓库的源码构建的。
- 仓库推送到 GitHub 上的**私有仓库**（远端名 `private`），因为代码里有 ERP 的接口和登录逻辑。
  公开的 fork `Mini-Bar/fastmcp` 和 `main` 分支保持跟上游一致，不放网关的东西。

## 现状与边界

- 所有工具**只读**，不会修改任何数据。
- 网关用**一个服务账号**登录 ERP。这个账号在 ERP 里没有的权限，工具也查不到。
- 入口用**一个共享令牌**，只解决“不裸奔”，不区分是谁在调用。按人控权是后续阶段。
- 首期只在**内网**开放，不经 nginx，也不在公网隧道里。

## 工具

| 工具 | 作用 | ERP 接口 | 服务账号需要的权限 |
|---|---|---|---|
| `erp_whoami` | 自检：确认能连上 ERP，返回当前账号 | `GET /auth/info` | 无 |
| `search_sku` | 分页搜索 SKU | `GET /custom/sku/query` | 无 |
| `get_sku_detail` | 取一个 SKU 的完整信息 | `GET /custom/sku` | 无 |
| `search_series` | 分页搜索 SKU 系列 | `GET /custom/skuseries/query` | 无 |
| `search_msku` | 分页搜索 MSKU | `GET /custom/msku/query` | 无 |
| `search_supplier` | 分页搜索供应商 | `GET /basedata/supplier/query` | `base-data:supplier:query` |
| `get_supplier_detail` | 取一个供应商的完整档案 | `GET /basedata/supplier` | `base-data:supplier:query` |
| `query_new_product_orders` | 分页查询新品下单总表 | `GET /custom/new-product-order/page` | `custom:npo:query` |

每个工具都返回一个对象：

- 成功：`{"ok": true, "data": ..., "page": {...}}`。分页结果在 `data.items`，没数据时是空数组。
- 失败：`{"ok": false, "error": {"code", "message", "hint", "trace_id"}}`。

常见的 `error.code`：

| code | 含义 | 怎么处理 |
|---|---|---|
| `erp_not_configured` | 没配置 ERP 账号 | 在 `xingyun-ai.env` 里填 `ERP_USERNAME` / `ERP_PASSWORD` 后重启 |
| `erp_login_failed` | 登录失败 | 检查账号、密码、租户 ID；账号是否被停用或锁定 |
| `erp_login_cooldown` | 登录失败后的冷却期 | 为了防止连续失败锁号。先解决上一条 |
| `erp_captcha_required` | ERP 打开了登录验证码 | 在 ERP 系统参数里把 `login-captcha.enabled` 设为 false |
| `erp_forbidden` | 服务账号没有权限 | 在 ERP 里给服务账号补上对应的权限码 |
| `erp_unavailable` | ERP 不可达、超时或返回异常 | 检查 ERP 是否在运行、`ERP_BASE_URL` 是否正确 |
| `erp_error` | ERP 返回的其它业务错误 | 看 `message`，拿 `trace_id` 查 ERP 日志 |

## 本地开发

都在本目录里操作。网关用自己的 `.venv`，里面装的是 PyPI 官方发布的 FastMCP，和线上镜像一致。
不要拿仓库根目录的 `.venv` 来跑网关：那一套装的是框架源码的可编辑安装，版本不一定相同。

```bash
# 1. 建虚拟环境。用本机已有的 Python（3.11 或以上），不新装 Python
<python可执行文件> -m venv .venv
.venv/Scripts/python.exe -m pip install -r requirements-dev.txt     # Linux / macOS 是 .venv/bin/python

# 2. 配置
cp .env.example .env     # 填 ERP_BASE_URL（本地 ERP 的地址）、ERP_TENANT_ID、开发环境账号、令牌

# 3. 单元测试（不连 ERP）
.venv/Scripts/python.exe -m pytest -q

# 4. 启动并对它做端到端检查
.venv/Scripts/python.exe -m app
.venv/Scripts/python.exe smoke_test.py http://127.0.0.1:8090/mcp <令牌>
```

## 配置项

见 `.env.example`，每一项都有说明。真实值的文件（`.env`、`xingyun-ai.env`、`deploy.env`）不入库。

## 部署

网关是一个独立的小栈，放在服务器上自己的目录里（`deploy.env` 的 `DEPLOY_DIR`）。
它只共享 ERP 主栈的容器网络，**不改主栈的任何文件**。

首次部署（重装时参考）：

```bash
# 服务器上
mkdir -p <部署目录> && cd <部署目录>
tar -xzf xingyun-ai-src.tar.gz                    # 传入的源码包
cp .env.example xingyun-ai.env && chmod 600 xingyun-ai.env
vim xingyun-ai.env                                # ERP_BASE_URL、ERP_TENANT_ID、账号密码、令牌
sg docker -c "docker compose up -d --build"       # 账号已在 docker 组的话，直接 docker compose up -d --build
```

- 改了配置：`sg docker -c "docker compose up -d"`（重建容器使新配置生效）。
- 看日志：`sg docker -c "docker compose logs -f --tail 100"`。每次工具调用有一行 JSON 流水。
- 回滚到没有这个服务：`sg docker -c "docker compose down"`，然后删除目录。

## 更新发布流程

服务器连不上 GitHub，所以发布不走 `git pull`，而是把本地**已提交**的内容打包上传：

```bash
./deploy.sh
```

部署目标（哪台服务器、哪个目录、哪个端口）写在本目录的 `deploy.env` 里，这个文件不入库。
第一次用先 `cp deploy.env.example deploy.env` 再填。

脚本依次做：检查本目录没有未提交或未跟踪的文件 → 跑单元测试 → 打包当前提交里的本目录 → 上传 →
重建镜像并重启容器 → 健康检查，并核对 `/health` 里的提交号和本次发布的一致。

所以日常改东西的节奏是：改代码 → `pytest` → `git commit` → `git push`（推到私有仓库）→
`./deploy.sh`（同步到服务器）。

- `/health` 里的提交号是整个仓库的提交号（框架源码和网关在同一个仓库里）。
- 忘了提交就发布，脚本会拦住。服务器上跑的永远是仓库里的某个提交。
- 服务器直连 PyPI 失败时：`PIP_INDEX_URL=https://mirrors.aliyun.com/pypi/simple ./deploy.sh`。
- 回到旧版本：`git checkout <旧提交>` 后再 `./deploy.sh`，完了切回 `xingyun-ai`。
- 确认服务器上跑的是哪个提交：`curl http://<服务器>:8090/health`，看 `commit`。

## 客制化指南

| 想改什么 | 改哪里 |
|---|---|
| 加工具、改工具 | `app/tools/` 下对应业务域的模块；新业务域在 `app/server.py` 的 `TOOL_MODULES` 里注册 |
| 给模型的总体说明（该怎么用这些工具） | `app/server.py` 的 `INSTRUCTIONS` |
| 不交给模型的字段、电话打码规则 | `app/tools/_common.py` 的 `DROP_FIELDS`、`_PHONE_KEY` |
| 分页默认条数和上限 | 环境变量 `TOOL_PAGE_SIZE_DEFAULT` / `TOOL_PAGE_SIZE_MAX` |
| 限流、返回体上限 | `app/server.py` 的 `RATE_PER_SECOND` / `RATE_BURST` / `MAX_RESPONSE_BYTES` |
| 登录失败后的冷却时间 | `app/erp/client.py` 顶部的几个常量 |
| ERP 地址、账号、令牌、端口 | 服务器上的 `xingyun-ai.env`（本地开发是 `.env`） |
| 发布到哪台服务器、哪个目录 | 本目录的 `deploy.env` |
| 服务名、版本号 | `app/server.py` 的 `name=`，`app/__init__.py` 的 `__version__` |

每次改完跑 `pytest -q`，给新工具或新规则补一条测试，再提交发布。加工具的详细步骤见下文。

### 关于 FastMCP 框架源码

镜像里装的是 PyPI 官方发布的 FastMCP，版本在 `requirements.txt` 里锁死（现在是 4.2.10）。
仓库里的框架源码停在官方稳定版标签 `v4.2.10`，和它对得上：读源码看到的就是线上跑的那一版。

跟进新的官方稳定版时，两边要一起动，保持“读到的源码 = 线上跑的版本”：

```bash
git remote add upstream https://github.com/PrefectHQ/fastmcp.git   # 只需做一次
git fetch upstream --tags
git merge v4.2.11                                                 # 框架源码推进到新的稳定版
# 再把 requirements.txt 里的 fastmcp== 改成同一版本，重装依赖、跑测试，然后发布
```

日常加工具、改规则都不需要动框架源码。只有确实要改框架本身时，才需要让镜像改用从本仓库源码构建出来的包，
到时再调整 Dockerfile。

## 客户端怎么连

Streamable HTTP，地址 `http://<服务器>:8090/mcp`，请求头 `Authorization: Bearer <令牌>`。

Cursor（`.cursor/mcp.json`）：

```json
{
  "mcpServers": {
    "xingyun-erp": {
      "url": "http://<服务器>:8090/mcp",
      "headers": { "Authorization": "Bearer <令牌>" }
    }
  }
}
```

Claude Code：

```bash
claude mcp add --transport http xingyun-erp http://<服务器>:8090/mcp --header "Authorization: Bearer <令牌>"
```

## 怎么加一个工具

1. 在 `app/tools/` 对应业务域的模块里加一个函数，套上 `@mcp.tool(annotations=READ_ONLY)` 和 `@erp_tool`。
2. 函数体里用 `client().get(路径, params=...)` 调 ERP。分页参数用 `paging()`，空参数用 `compact()` 去掉。
3. 返回 `ok(data)` 或 `ok(page=Page.from_data(data))`。失败不用自己处理，`erp_tool` 会把 `ErpError` 转成结构化返回。
4. 函数的文档字符串就是模型看到的工具说明：写清做什么、什么时候用、每个参数的含义、数据口径和时点。
5. 在 `tests/test_tools.py` 里补一条参数映射的用例，并更新 `EXPECTED_TOOLS` 和上表。

新增业务域时，在 `app/server.py` 的 `TOOL_MODULES` 里注册模块。

## 设计上的几条硬规则

- 登录前先确认 ERP 不要求验证码；要求就不登录。
- ERP 连续 5 次密码错误会锁号，所以登录失败后有冷却期：失败 1 次冷却 60 秒，10 分钟内失败 3 次冷却 30 分钟。
- 每 60 分钟无请求时保活一次，避免令牌 2 小时无操作被冻结，也避免反复登录堆积会话。
- 不交给模型的字段（创建人、修改人等）会被裁掉，电话号码会打码。
- 金蝶数据只读、主数据不与金蝶绑定、ERP 不做转单：不要添加违反这三条的写工具。

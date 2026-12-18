# xingyun-ai：星云 ERP 的 MCP 网关

把星云 ERP 的只读接口以 MCP 工具的形式开放给 AI 客户端（Cursor、Claude Code、百炼等）。
网关自己不连数据库，所有数据都通过 ERP 现有的 REST 接口取得。

```
内网 AI 客户端 ──HTTP /mcp，Bearer 共享令牌──▶ xingyun-ai ──REST，X-Auth-Token──▶ erp:8080
                （91:8090，不经 nginx）          FastMCP        User-Agent: xingyun-ai/<版本>
```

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

```bash
# 1. 建虚拟环境（用本机已有的 Python 3.11，不新装 Python）
E:/Miniconda3/envs/py311/python.exe -m venv .venv
.venv/Scripts/python.exe -m pip install -r requirements-dev.txt

# 2. 配置
cp .env.example .env     # 填 ERP_BASE_URL=http://127.0.0.1:8088、ERP_TENANT_ID、开发环境账号、令牌

# 3. 单元测试（不连 ERP）
.venv/Scripts/python.exe -m pytest -q

# 4. 启动并对它做端到端检查
.venv/Scripts/python.exe -m app
.venv/Scripts/python.exe smoke_test.py http://127.0.0.1:8090/mcp <令牌>
```

## 配置项

见 `.env.example`，每一项都有说明。真实值的文件（`.env`、`xingyun-ai.env`）不入库。

## 部署到 91

网关是一个独立的小栈，目录 `/home/zzhco/apps/xingyun-ai/`。它只共享主栈的容器网络，
**不改主栈的任何文件**。

```bash
# 91 上
mkdir -p ~/apps/xingyun-ai && cd ~/apps/xingyun-ai
tar -xzf xingyun-ai-src.tar.gz                    # 传入的源码包
cp .env.example xingyun-ai.env && chmod 600 xingyun-ai.env
vim xingyun-ai.env                                # ERP_BASE_URL=http://erp:8080、ERP_TENANT_ID=1001、账号密码、令牌
sg docker -c "docker compose up -d --build"
```

- PyPI 直连慢或失败时用镜像源：`sg docker -c "PIP_INDEX_URL=https://mirrors.aliyun.com/pypi/simple docker compose build"`，
  然后再 `up -d`。
- 改了配置：`sg docker -c "docker compose up -d"`（重建容器使新配置生效）。
- 看日志：`sg docker -c "docker compose logs -f --tail 100"`。每次工具调用有一行 JSON 流水。
- 验证：`curl http://127.0.0.1:8090/health`；在开发机上跑
  `smoke_test.py http://10.16.100.91:8090/mcp <令牌>`。
- 回滚：`sg docker -c "docker compose down"`，然后删除目录。

## 客户端怎么连

Streamable HTTP，地址 `http://10.16.100.91:8090/mcp`，请求头 `Authorization: Bearer <令牌>`。

Cursor（`.cursor/mcp.json`）：

```json
{
  "mcpServers": {
    "xingyun-erp": {
      "url": "http://10.16.100.91:8090/mcp",
      "headers": { "Authorization": "Bearer <令牌>" }
    }
  }
}
```

Claude Code：

```bash
claude mcp add --transport http xingyun-erp http://10.16.100.91:8090/mcp --header "Authorization: Bearer <令牌>"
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

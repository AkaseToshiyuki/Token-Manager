# TokenManager 开发指南

状态：阶段 1 与阶段 2 后端目录切片已完成

本文说明当前工程的本地开发和持续集成流程。首次 Owner、管理会话、本机密码恢复、后端目录/发现/健康、逻辑路由、推理 API Key 与基础限额、OpenAI/Claude 文本代理、计量仪表盘、定价/账单 Web 与 CSV、incident/SMTP 邮件 Web 和本地安装已经可用；工具/多模态仍是规划。

## 环境要求

- Go：以根目录 `go.mod` 的 `go` 版本为准。
- Node.js 18.18.0 或更高版本；CI 使用 Node.js 20。
- npm、GNU Make、Git，以及 Bash 4.3 或更高版本（同时运行前后端时需要）。
- Linux 或 macOS；`scripts/install.sh` 和 systemd 服务面向 Linux，macOS 仅支持开发流程。

## 首次准备

在仓库根目录执行：

```bash
make deps
```

该命令按照 `go.sum` 和 `web/package-lock.json` 下载锁定依赖。前端安装使用 `npm ci`，不会修改 lockfile。

`make -j ci` 的顶层阶段按 deps → check → test-race → build 顺序执行，避免 npm ci 删除依赖时检查/构建已经开始；阶段内部可并行。请勿在同一工作树同时另开 npm ci 与检查/构建。

## 本地开发

同时启动 Go 服务和 Vite 开发服务器：

```bash
make dev
```

开发脚本默认使用 `configs/tokenmanager.example.yaml`。Go 管理监听器位于 `127.0.0.1:9090`，Vite 使用其输出中显示的开发地址。OpenAI 和 Claude 监听器的默认端口分别是 9091 和 9092。

开发脚本根据同一 YAML 与环境覆盖，通过只读 `tokenmanager config admin-proxy-url` 解析管理地址，把结果传给 Vite 的 `TOKENMANAGER_DEV_ADMIN_URL`；非默认端口无需再改前端。该命令只输出管理 HTTP origin，不启动监听器、不创建数据库或密钥。管理面必须启用且端口非 0。单独执行 `npm --prefix web run dev` 时可显式设置该 URL，否则默认 `http://127.0.0.1:9090`；`--frontend-only` 同样解析所选配置，也可用显式 URL 连接已运行后端。

也可以只启动其中一侧：

```bash
./scripts/dev.sh --backend-only
./scripts/dev.sh --frontend-only
./scripts/dev.sh --config /absolute/path/to/tokenmanager.yaml
```

脚本收到退出信号或其中一个进程结束后，会停止另一个子进程。它不会自动加载 `.env`，避免把本地配置当作 shell 程序执行。需要环境变量覆盖时，应在调用脚本前显式导出，例如：

```bash
export TOKENMANAGER_LOG_LEVEL=debug
export TOKENMANAGER_ADMIN_ADDRESS=127.0.0.1:19090
make dev
```

## 配置

配置优先级为命令行 `--config`、`TOKENMANAGER_CONFIG`、内置默认值。配置文件加载后，下列环境变量可覆盖对应字段：

| 环境变量 | YAML 字段 |
|---|---|
| `TOKENMANAGER_DATABASE_PATH` | `database.path` |
| `TOKENMANAGER_ADMIN_ENABLED` | `listeners.admin.enabled` |
| `TOKENMANAGER_ADMIN_ADDRESS` | `listeners.admin.address` |
| `TOKENMANAGER_OPENAI_ENABLED` | `listeners.openai.enabled` |
| `TOKENMANAGER_OPENAI_ADDRESS` | `listeners.openai.address` |
| `TOKENMANAGER_ANTHROPIC_ENABLED` | `listeners.anthropic.enabled` |
| `TOKENMANAGER_ANTHROPIC_ADDRESS` | `listeners.anthropic.address` |
| `TOKENMANAGER_READ_HEADER_TIMEOUT` | `server.read_header_timeout` |
| `TOKENMANAGER_IDLE_TIMEOUT` | `server.idle_timeout` |
| `TOKENMANAGER_SHUTDOWN_TIMEOUT` | `server.shutdown_timeout` |
| `TOKENMANAGER_MAX_HEADER_BYTES` | `server.max_header_bytes` |
| `TOKENMANAGER_SETUP_TOKEN_PATH` | `security.setup_token_path` |
| `TOKENMANAGER_SESSION_COOKIE_SECURE` | `security.session_cookie_secure` |
| `TOKENMANAGER_SESSION_ABSOLUTE_TTL` | `security.session_absolute_ttl` |
| `TOKENMANAGER_SESSION_IDLE_TTL` | `security.session_idle_ttl` |
| `TOKENMANAGER_LOGIN_MAX_FAILURES` | `security.login_max_failures` |
| `TOKENMANAGER_LOGIN_BASE_DELAY` | `security.login_base_delay` |
| `TOKENMANAGER_LOGIN_LOCKOUT` | `security.login_lockout` |
| `TOKENMANAGER_MAX_JSON_BODY_BYTES` | `security.max_json_body_bytes` |
| `TOKENMANAGER_LOG_LEVEL` | `logging.level` |

仓库中的 `.env.example` 只用于列出变量，不含也不应加入真实秘密。业务凭据的安全加载方式属于后续阶段规划。

## 管理员初始化与恢复

Vite 开发和 preview 服务显式禁用跨域读取许可；同源页面与管理 API 代理正常可用。仅绑定回环地址不能替代浏览器来源策略；不可把开发或 preview 服务作为生产服务器。

开发/preview 的 HTTP Host 只接受 localhost 和 IP 字面量，未知 DNS 主机名在源码转换与代理前返回 403，阻止通过 DNS 重绑定变成同源读取；自定义域名开发不在当前支持范围。

开发配置的 setup token 位于 `./data/setup-token`。该目录必须只允许当前服务用户访问，token 文件必须保持 `0600`；文件或数据库摘要不一致时服务会失败关闭，不会自动覆盖。初始化完成后文件会删除，后续启动不会重新开放 setup。

管理员 API 使用 `tm_admin_session` HttpOnly Cookie 与绑定会话的 `tm_admin_csrf` token。所有响应禁用缓存，登出等写操作要求同源检查和 `X-CSRF-Token`。不要通过 OpenAI/Claude 监听器转发管理 Cookie。

阶段 1 拒绝任何非回环管理监听地址。远程访问必须由同一主机的 HTTPS 反向代理连接回环监听器，并把 `session_cookie_secure` 设为 `true`；Secure Cookie 只保护浏览器 Cookie，不能把明文 HTTP 监听本身变成 TLS。

构建二进制后可执行本机恢复：

```bash
./bin/tokenmanager admin reset-owner-password --config ./configs/tokenmanager.example.yaml --username owner
```

交互式终端会隐藏输入；非 TTY 自动化只能从标准输入提供两行完全相同的密码。不要把密码放入 argv、环境变量或日志。

登录会话在写事务内复核刚验证的完整密码哈希和用户 active 状态；密码恢复提交后，在途的旧密码校验结果不得再签发会话。恢复为同一密码也会重新加盐，旧校验结果同样失效。该检查适用于独立进程/数据库连接的本地恢复。

管理前端受保护请求收到 401 后统一卸载敏感页面并回登录；旧会话的晚到请求不能重新填入新会话。退出时缺少 CSRF Cookie 先重新确认 session，失效 session 按已退出处理；仍有效但 CSRF 缺失时要求重新登录，并明确原会话尚未撤销。页面恢复焦点时确认 session；后台仅在 CSRF Cookie 消失时探测，避免常驻轮询延长闲置 session。

示例和未指定地址的推理监听器默认绑定 `127.0.0.1`，远程客户端不能直接连接。API Key 负责鉴权，不提供传输加密。需远程接入时，优先在网关同机配置 TLS 代理，或在已保护的网络里显式设置推理地址与来源白名单；见[远程调用推理接口](DEPLOYMENT.md#远程调用推理接口)。已有显式地址不随升级改变。

## 常用命令

| 命令 | 用途 |
|---|---|
| `make help` | 查看所有开发目标 |
| `make fmt` | 格式化 Go 与前端代码 |
| `make lint` | 运行 Go vet 与前端 ESLint |
| `make test` | 运行后端和前端单元测试 |
| `make test-race` | 使用 race detector 运行 Go 测试 |
| `make check` | 执行格式、lint、类型检查和单元测试 |
| `make build` | 先构建管理面板，再输出 `bin/tokenmanager` |
| `./scripts/check.sh` | 安装锁定依赖并执行完整 CI 门禁 |

`make build` 的顺序很重要：Vite 产物先写入 `web/dist`，再复制到被忽略的 `internal/webui/dist`，随后 Go 使用 `webui` build tag 将静态资源包含到最终二进制中。普通 `go run` 使用轻量回退页，开发完整界面时由 Vite 提供页面。

## 提交前检查

建议每个逻辑改动在提交前执行：

```bash
./scripts/check.sh
git status --short
```

完整门禁依次执行依赖安装、Go 模块清单/格式检查、`go vet`、Go/前端单元测试、前端 `check`（格式、lint、类型检查）、race detector 和最终构建。检查过程不会读取 Prompt、模型响应、API Key 或 SMTP 凭据。

## 持续集成

`.github/workflows/ci.yml` 在推送到 `main` 和 Pull Request 上运行：

- 后端模块清单、格式、vet、单元测试和 race detector。
- 前端格式、lint、TypeScript、单元测试和生产构建。
- Web 资源与 Go 二进制的集成构建，并保存短期构建产物。
- Gitleaks 仓库秘密扫描。

CI 只授予仓库内容读取权限，并对同一分支的新运行取消旧运行。依赖更新和阶段 8 发布流水线目前仍是规划。

## 多图大请求回归

常规测试用较小的样本检查读入和重写边界。修改请求体限制后，可在内存充足的开发机上执行完整的 256 MiB 用例。该测试使用回环模拟上游，解析与核对图片时可能占用数 GiB 内存，建议单独运行。

```bash
TOKENMANAGER_TEST_LARGE_BODIES=1 go test ./internal/inference -count=1 -v \
  -run '^Test(LargeImageHistory|InferenceRequestLimitsBeforeDispatch|UnknownLengthInferenceBodyIsBounded|RewriteOverflowIsClientError)$'
```

## 故障排查

- 提示缺少 Go：安装 `go.mod` 指定版本后重新运行。
- 提示前端依赖未安装：运行 `make deps`。
- 监听端口冲突：复制示例 YAML 到不提交的本地文件，修改地址后通过 `--config` 指定。
- 只需验证一侧时：使用 `make go-check` 或 `make web-check`，减少反馈时间。

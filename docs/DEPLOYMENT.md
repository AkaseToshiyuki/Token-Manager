# TokenManager 本地安装与服务管理

状态：V1 安装基线；发行包签名、容器镜像、自动升级和跨发行版验收仍为规划

日期：2026-08-21

## 1. 安装布局

`scripts/install.sh` 默认安装到 `/opt/tokenmanager`：

```text
/opt/tokenmanager/
├── bin/tokenmanager
├── bin/tokenmanager-start
├── bin/tokenmanager-stop
├── bin/tokenmanager-status
├── config/tokenmanager.yaml
└── data/                       # 0700；数据库、master-key、setup-token、PID/日志
```

安装目录和三个端口都可交互选择或通过参数指定。新安装的三个监听器都绑定 `127.0.0.1`；省略推理地址的配置也使用这个默认值。普通升级不修改既有配置，显式设置的推理监听地址（包括非回环地址）和端口继续生效。配置不包含 API Key、SMTP 或后端凭据。

### 远程调用推理接口

推荐在网关同机部署经过认证的 **HTTPS 反向代理**，TokenManager 保持默认回环监听。可为 OpenAI 和 Claude 分配独立的推理主机名，分别转发到 `http://127.0.0.1:9091` 和 `http://127.0.0.1:9092`。只转发相应推理路由，不转发管理路由或 Cookie；保留协议所需的 API Key/版本请求头，对日志脱敏，为流式接口关闭响应缓冲，并在代理/防火墙限制来源。客户端确认代理证书有效后，将 SDK Base URL 配置为部署者提供的 HTTPS 地址（OpenAI 含 `/v1`，Claude 用根地址）。管理页面不能自动推断 TLS 入口。

若在受控 VPN 等已经保护传输的网络内需要直连，可显式将 `listeners.openai.address`、`listeners.anthropic.address` 改为网关指定内网网卡地址（例如 `192.168.1.20:9091`、`192.168.1.20:9092`），或在**服务进程**环境设置 `TOKENMANAGER_OPENAI_ADDRESS`、`TOKENMANAGER_ANTHROPIC_ADDRESS`；环境变量优先于 YAML。重启后用 `ss -ltn` 核对实际监听，并检查来源白名单。网关原生推理端口是 HTTP，API Key 鉴权不加密传输，不应把它直接暴露在未受保护的网络上。管理监听器仍仅允许回环地址。

## 2. 构建与安装

推理接口接受最多 256 MiB 的 JSON 请求体，按 Base64 编码后计量。若要接收接近上限的请求，请检查反向代理的请求体限制和上传超时，并为并发请求的 JSON 解析及转发预留内存。

三个 HTTP 监听器统一限制请求头和完整请求读取；`server.read_timeout` 默认 30 秒，包含请求头和请求体。响应使用 `server.write_idle_timeout`（默认 30 秒）在每次写入/flush 前刷新写空闲截止时间，持续有活动的 SSE 不受固定总写超时影响。推理响应的写截止时间同时不能超出单次推理总期限，取消时立即中断阻塞写入。以上配置必须为正数，支持 `TOKENMANAGER_READ_TIMEOUT` 与 `TOKENMANAGER_WRITE_IDLE_TIMEOUT` 覆盖。

响应包装器在 handler 收尾后为 HTTP 最终缓冲区/chunk flush 刷新空闲期限；已经写失败的连接不续期。推理总期限结束且尚未开始响应时，最多另给 1 秒发送既有结构化错误；该窗口不能恢复生成或延长已开始的流。

源码构建需要 Go、Node.js/npm 和 Linux 常用工具。先以普通用户执行 `make deps && make build`，再用 `sudo ./scripts/install.sh --skip-build` 安装已嵌入 Web 管理面的单一二进制。首次安装若未准备 node_modules，脚本明确拒绝构建并给出此操作指引；不要以 root 安装 npm 依赖。

交互安装：

```bash
make deps && make build
sudo ./scripts/install.sh --skip-build
```

非交互、systemd 自动启动：

```bash
sudo ./scripts/install.sh \
  --skip-build \
  --non-interactive \
  --install-dir /opt/tokenmanager \
  --admin-port 9090 \
  --openai-port 9091 \
  --claude-port 9092 \
  --systemd yes
```

手工启动模式：

```bash
sudo ./scripts/install.sh --skip-build --non-interactive --systemd no
sudo /opt/tokenmanager/bin/tokenmanager-start
sudo /opt/tokenmanager/bin/tokenmanager-status
sudo /opt/tokenmanager/bin/tokenmanager-stop
```

`--skip-build` 只在 `bin/tokenmanager` 已由可信构建流程生成时使用；发行流程也可用 `--binary PATH` 指向一个可信的预构建二进制。非交互安装未指定 `--systemd` 时采用手工启动模式。已有配置默认不覆盖；若明确传入 `--force-config`，旧配置先保存为同目录带 UTC 时间戳的备份。替换已有二进制前也会保留备份。安装脚本不删除数据库、master key、setup token 或账本。

## 3. systemd

`--systemd yes` 要求 root，创建不可登录的 `tokenmanager` 系统用户、安装 `/etc/systemd/system/tokenmanager.service`，执行 `daemon-reload` 和 `enable --now`。unit 使用专用用户、`NoNewPrivileges`、只读系统目录和仅 `data` 目录可写策略。

```bash
sudo systemctl status tokenmanager
sudo journalctl -u tokenmanager -f
sudo systemctl restart tokenmanager
```

切换到 systemd 前必须停止手工实例，避免端口或应用单实例锁冲突。SQLite WAL 本身不是进程互斥机制；服务启动在打开 SQLite 前对数据库文件取得非阻塞独占 advisory lock，持有至 handler 收尾及数据库关闭完成。相同数据库（包括 symlink/hardlink 别名）不能以不同端口启动第二个 TokenManager 服务。Linux/macOS 支持此锁；其他平台的文件数据库服务启动失败关闭。`:memory:` 仅用于开发/测试，不提供文件互斥。

锁只协调遵守该协议的 TokenManager 服务，不阻止本机 Owner 密码恢复 CLI 或 SQLite 备份工具，不是数据库加密/访问控制，也不能防止复制数据库后启动多个实例重复占用同一 GPU 后端；部署者仍须确保 Backend 容量只由一个调度实例管理。服务运行中不得替换、删除或重命名数据库文件，升级应先停止服务并备份。

## 4. 首次登录

首次成功启动后，读取仅本机管理员可访问的：

```bash
sudo cat /opt/tokenmanager/data/setup-token
```

打开 `http://127.0.0.1:9090`，输入 token 并设置 Owner。初始化成功后 setup token 文件会被删除。管理员需要远程访问时，应使用同机 TLS 反向代理访问回环监听器并启用 Secure Cookie；当前管理端不允许直接绑定非回环地址。

## 5. 备份与升级边界

- 可恢复备份必须同时包含 SQLite 数据库和 `data/master-key`；缺少任一项都无法恢复后端凭据、可查看 API Key 或历史配置。
- 备份前停止进程，或使用 SQLite 在线备份 API（规划）；不要只复制 WAL 主文件。
- 升级前保留二进制、配置、数据库、WAL/SHM 和 master key 的一致备份。migration 自动前进，自动回滚仍为规划。
- systemd、手工脚本和应用日志都不得打印 setup token、完整 API Key、Prompt、响应正文或凭据。

OpenAI 和 Claude 可设置为相同的固定监听地址与端口。共享端口按 /v1/messages、/v1/chat/completions、/v1/responses、/v1/models、/v1/stats 分流，分别检查协议凭据和 scope。共享端口收到 `/v1/models` 列表或详情请求时，有 `x-api-key` 或 `anthropic-version` 则走 Claude 鉴权，否则走 OpenAI 鉴权。混用两种凭据会被拒绝。管理端口保持独立。端口 0 分别分配临时端口。

### Claude 端口的模型映射

在 `listeners.anthropic` 下配置 `model_aliases`，重启网关生效。省略时使用下列默认值，显式列表整体替换默认值，`model_aliases: []` 恢复原名。每个逻辑模型只配置一个别名。仅对当前 Key 可访问且可路由的模型生效。

```yaml
listeners:
  anthropic:
    model_aliases:
      - id: claude-compat@xulab-flash
        model: DeepSeek-Flash
```

反向代理需放行 `GET /v1/models`、`GET /v1/models/{id}` 和 `POST /v1/messages`。桌面端选 Gateway，填 Claude 根地址，不追加 `/v1`，鉴权选 `x-api-key` 或默认 Bearer。使用 Bearer 时必须保留 `anthropic-version` 头。共享端口缺少该头的 Bearer 模型查询属于 OpenAI。兼容别名指向原逻辑模型，列表的显示名仍标明真实模型。不要按原生 Claude 型号推断窗口、思考或工具能力。客户端的模型发现和实际会话需分别验证。

### 将 SearXNG 作为 Claude Desktop 搜索依赖安装

适用于 Linux x86_64、glibc 2.28 及以上、systemd 249 及以上。先以普通用户在构建机准备离线目录，需要 curl、tar、sha256sum、uv。脚本校验 SearXNG 源码、独立 CPython 和 Python 包的哈希。将 `bin/searxng` 与网关二进制及 scripts 一同交付，服务器无需 Docker、uv 或系统 Python 包。

```bash
make build
make searxng
sudo scripts/install.sh --skip-build --systemd yes --with-searxng
```

已安装 TokenManager 0.2.20 及以上且有自定义服务单元时，可单独运行 `sudo scripts/install-searxng.sh /opt/tokenmanager`，确认搜索可用后重启 tokenmanager。安装器使用独立的 tokenmanager-searxng.service 和 tokenmanager.service.d/60-searxng.conf。后者通过 `TOKENMANAGER_ANTHROPIC_WEB_SEARCH_PORT=18888` 覆盖 YAML 的 `listeners.anthropic.web_search_port`，不改动原配置。网关启动时尝试启动搜索，搜索故障不影响普通对话。省略安装选项保留现有状态。

搜索只监听 `127.0.0.1:18888`。本机其他进程也可调用这个回环端口。启用前确认查询可以发给 360 搜索和 Yandex。请求仅包含模型生成的查询词，可能含用户数据。不要将端口映射到公网。使用 `/opt/tokenmanager/searxng-settings.yml` 选择引擎，安装器保留已有文件。更改后重启 tokenmanager-searxng。通过以下方式验收，实际搜索应返回 JSON 结果。

```bash
systemctl is-active tokenmanager-searxng tokenmanager
curl -fsS http://127.0.0.1:18888/healthz
curl -fsS http://127.0.0.1:18888/search -d 'format=json' --data-urlencode 'q=Go release history site:go.dev'
```

停用时移走专用的 60-searxng.conf，确认 YAML 没有另行启用搜索，执行 `systemctl daemon-reload`、`systemctl restart tokenmanager`、`systemctl disable --now tokenmanager-searxng`。升级前保留旧的离线目录、搜索设置、服务单元和网关备份。SearXNG 使用 AGPL-3.0，离线目录包含其源码和许可证。

### 0.3.0 手工启动验收要求

手工启动时，若 PID 文件指向存活进程，启动脚本须与状态脚本核对同一实例的二进制和配置路径。核验失败时返回非零状态并保留 PID 文件，请检查实例状态后处理。脚本不得向无关进程发送终止信号。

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

安装目录和三个端口都可交互选择或通过参数指定。管理端固定绑定 `127.0.0.1`；OpenAI/Claude 默认绑定 `0.0.0.0`，部署者必须结合主机防火墙限制来源。配置不包含 API Key、SMTP 或后端凭据。

## 2. 构建与安装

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

切换到 systemd 前必须停止手工实例，避免端口或 SQLite 单实例锁冲突。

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

# TokenManager V1 交付说明

状态：V1 单实例核心链路可安装、可运行、可验证；本文列出的扩展项仍为规划

日期：2026-10-08（总览与计量增量优化）

本轮优化：

- 运行总览改为真实聚合数据：健康后端、逻辑模型、有效 Key、排队/执行数、最近 24 小时 Token、已结束请求成功率、计量覆盖率与待处理告警。移除历史阶段进度和静态运行占位，未实现页面仍明确标记为“规划”。
- 优化绿色系首页、信息层级、接入步骤及手机布局；每 30 秒刷新、隐藏标签页暂停轮询，失败保留旧值并提示过期，缺失数据不冒充零。
- 新增仅 Owner 可读且禁止缓存的 `/api/admin/v1/overview` 聚合接口；资源和调度快照有独立时间戳，不承诺跨查询一致性。
- JSON 写入失败及 Claude SSE 中断时保留已收到并通过校验的 usage；失败请求不标记成功。协议接收层与存储层统一单项 Token 上限，异常后续用量不覆盖此前有效观察。

本轮验收：`umask 077; make check` 通过（全部 Go 测试、静态检查、前端 8 文件 / 23 测试、安装脚本回归）；`go test -race ./internal/inference ./internal/metering ./internal/admin` 通过。Chromium 使用合成数据验证 1440px 桌面与 390px 手机、无横向溢出/脚本异常、刷新失败保留旧值。浏览器截图不代表生产数据；真实模型兼容和压力验收未在本轮执行。

本轮本机试用验收（2026-10-08）：`make build` 通过，安装器备份旧二进制并保留原配置/数据库；启动现有用户服务及管理面代理，观测到 `0.0.0.0:9090` 对外监听、内部管理端 `127.0.0.1:19090`、推理端口 9091/9092。页面返回 200，`/healthz` 返回 `ok`，系统已初始化；匿名总览及 OpenAI 模型列表均返回 401。用户服务当前运行但仍未启用开机自启（沿用原设置）；从本机访问局域网地址成功不代表已验证其他机器的防火墙连通性。

本轮临时证据：`/tmp/tokenmanager-check-20261008.log`、`/tmp/tokenmanager-race-20261008.log`、`/tmp/tokenmanager-build-20261008.log`；截图位于 `/tmp/tokenmanager-review-eDMDlJgR/overview-{desktop,mobile}.png`（临时文件可能被系统清理）。后续仍需对真实上游进行压力、故障恢复和协议兼容验收。

## 1. 已交付能力

### Server 兼容与 API Key 分组（2026-10-08）

- llama.cpp、vLLM、SGLang 与通用 OpenAI-compatible 服务可通过同源根地址或 `/v1` API base 接入。新增 SGLang 自动/手工选择、`/model_info` / 旧版 `/get_model_info` 指纹，以及 `/ready` / 旧版 `/health` 检查；模型发现与纯文本 JSON/SSE 继续使用 OpenAI-compatible 接口。
- API Keys 页面提供分组创建、重命名、删除和成员选择。按组原子修改并发、RPM、TPM、UTC 日/月 Token 限额；每项支持保持原值、设置或取消限制。每个 Key 独立计数和计费，删除组不撤销 Key，加入组不自动继承限额。
- 修正运行中启用限额漏算已有请求的问题：正式 Key 在不限额时也维护并发及时间窗口；批量修改不重置用量。管理 Cookie、Owner/CSRF、追加审计和凭据不变性边界保持独立。
- 增量迁移 0015/0016 保留已有数据与安全触发器；迁移失败原子回滚并恢复外键约束。升级前应备份数据库、配置和主密钥；降级应恢复配套备份，不直接让旧二进制读新 schema。

验收：`make check`、`make build` 通过；前端 9 个文件 / 25 项测试通过；store/catalog/provider/backendservice/admin/apikey/quota/inference 的 race 检查通过。受控服务覆盖三种引擎的识别→健康→目录→验证落库，包括 SGLang 新旧端点；带关联数据的升级、外键失败回滚、分组批量事务回滚、鉴权/CSRF、限额热更新和 Key 独立计数有自动化测试。Chromium 的 1440px / 390px 分组界面检查无横向溢出或页面异常。日志位于 `/tmp/tokenmanager-final-check.log`、`/tmp/tokenmanager-feature-race.log`、`/tmp/tokenmanager-final-build.log`，截图为 `/tmp/tokenmanager-groups-{1440,390}.png`（临时文件可能被清理）。未连接真实 GPU 服务；工具、多模态和引擎私有端点仍非本轮兼容范围。

本机更新记录（Server 兼容与分组功能）：已更新 `/home/yang/.local/tokenmanager` 并重启原 user service；管理入口仍为 `http://192.168.6.222:9090`。数据库已升级至 schema 16，integrity/foreign-key 检查通过；healthz/readyz 正常，未登录访问分组 API 返回 401。配置、主密钥和既有管理员记录与升级前一致。停服备份位于 `/home/yang/.local/tokenmanager/backups/compat-groups-20261008-VAA1eA5A/`，包含配套旧二进制、数据库、配置和主密钥，仅限本机受限访问。真实模型接入仍待部署者提供运行中的服务。

### 管理面视觉规范（2026-10-08）

- 使用中性灰白底色、低饱和强调色、细边框和紧凑布局；状态色仅用于需要辨别的状态。
- 删除欢迎横幅、宣传口号、重复英文副标题、阶段进度及实现细节页脚。总览以实时指标和用量为主，导航负责页面跳转。
- 保留错误、过期数据提示、计量口径、权限限制、危险操作确认及凭据自动关闭提醒；不得为视觉简化隐藏风险或改变鉴权、计费与推理行为。
- 桌面与手机均保留可访问标签、清晰焦点及完整操作入口。

本轮仅变更前端呈现，不修改 API、鉴权、调度或计量逻辑。验收：前端格式、ESLint、TypeScript、8 个测试文件 / 23 项测试通过；Chromium 验证 8 个页面、后端编辑表单及登录页的 1440px / 390px 布局，无横向溢出或页面异常，刷新失败仍保留过期数据提示。构建与截图证据保存在临时目录 `/tmp/tokenmanager-visual-TkwfFkf9/`，可能被系统清理。

### 功能范围

| 原始需求 | V1 交付结果 |
|---|---|
| 首次管理员 | 无默认账户；一次性 setup token 创建唯一 Owner，初始化完成后入口永久关闭；提供登录、退出和本机密码恢复。 |
| 多后端与路由 | 可登记多个 llama.cpp、vLLM、SGLang 或通用 OpenAI-compatible 地址，加密保存凭据，自动发现物理模型并组成稳定 LogicalModel 池；内置路由只选择健康目标，并按硬并发、权重、inflight work、TTFT、TPS 与错误惩罚预测完成时间。 |
| 状态监测与通知 | 主动健康探测、熔断/恢复、持久化 incident、确认流程、加密 SMTP 配置、测试邮件、durable outbox、退避重试与恢复通知均已接线。 |
| 兼容 API | OpenAI `GET /v1/models`、`POST /v1/chat/completions` 和 Claude `POST /v1/messages` 的纯文本 JSON/SSE 子集可用；两种协议可使用不同端口。 |
| API Key | Owner 可在创建后随时对未撤销 Key 执行显式、CSRF 保护且受审计的查看；支持创建、轮换、撤销、过期、协议 scope、LogicalModel ACL、0–10 优先级，以及并发/RPM/TPM/UTC 日月 Token 限额。管理 Cookie 不能调用推理接口。 |
| 用量与计费 | 按 Key、LogicalModel、Backend 和时间窗口统计 input/output/total Token、queue、TTFT、TPS、成功率和错误；支持不可变价格版本、按模型输入/输出费率、Key 时段绑定、append-only ledger、幂等内部账单和 CSV。 |
| 模型与压力识别 | 从 provider/model-list 的可信字段生成三态能力和上下文元数据；实时压力面展示队列、优先级、目标 inflight/work、TTFT/TPS 样本和错误惩罚，不暴露地址、凭据或请求正文。 |
| Web 与部署 | 内嵌 React 管理面默认监听 `127.0.0.1:9090`，安装时可修改管理/OpenAI/Claude 端口；安装脚本可选择 systemd 自动启动或手工 start/stop/status。 |
| Git 工作流 | 仓库使用 `main`，提交身份为 `AkaseToshiyuki`；逻辑改动使用 Conventional Commits，当前任务不遗留未提交文件。 |

## 2. 验收证据

提交前门禁：

```bash
make check
make build
go test -race ./internal/quota ./internal/inference ./internal/metering
```

`make check` 覆盖 Go 格式、依赖一致性、`go vet`、全部 Go 测试、前端 Prettier/ESLint/TypeScript/Vitest，以及安装和服务脚本回归；`make build` 生成包含管理面的单一二进制 `bin/tokenmanager`。CI 另外配置全仓库 race detector、生产构建和 gitleaks 历史扫描。

协议测试使用受控 fake upstream 覆盖 llama.cpp/vLLM 共有的 OpenAI-compatible 模型发现、JSON/SSE、取消、错误映射、模型名隔离、计量和调度行为。发布到具体环境后，部署者仍应使用目标 llama.cpp/vLLM 版本完成真实服务兼容、负载和故障注入验收；本仓库不会下载、启动或管理模型进程。

## 3. 安全与数据边界

- 管理面与推理面独立鉴权；管理端默认只绑定回环地址。
- API Key、后端凭据和 SMTP 密码加密封存，主密钥位于数据库外；API Key 列表和普通响应不含明文。
- 查看 API Key 只允许 Owner 对未撤销 Key 发起显式操作；每次操作写追加式审计。撤销后秘密不再可查看，因为该凭据已经永久失效。
- 默认不保存或记录 Prompt、响应正文、完整凭据或后端 URL 到计量、账单、告警和压力快照。
- V1 限额器与调度器是单进程实现；不能让多个 TokenManager 实例共同执行同一 Key 的实时预占。

## 4. 仍为规划

以下能力不属于当前可用承诺：声明式 route rules/试算、同级 per-Key DRR 和等待老化、首 Token 前透明故障改投、上游 slots/KV/metrics 采集、能力手工覆盖/合成探测、工具/结构化内容块/多模态、金额硬额度、adjustment/作废、预计算 rollup、在线备份恢复、MFA/RBAC、多实例 HA，以及更多 OpenAI/Claude 端点。

完整安装步骤见 [DEPLOYMENT.md](DEPLOYMENT.md)，精确接口和安全语义见 [INFERENCE_ACCESS_CONTRACT.md](INFERENCE_ACCESS_CONTRACT.md)、[SCHEDULER_CONTRACT.md](SCHEDULER_CONTRACT.md)、[METERING_CONTRACT.md](METERING_CONTRACT.md)、[BILLING_CONTRACT.md](BILLING_CONTRACT.md) 和 [ALERTING_CONTRACT.md](ALERTING_CONTRACT.md)。

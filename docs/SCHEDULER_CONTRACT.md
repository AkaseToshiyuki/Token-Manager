# TokenManager 调度与容量租约契约

状态：阶段 4 容量租约、预测评分、进程内优先队列、API Key 基础限额与 Owner 实时压力快照已实现

日期：2026-08-21

本文冻结单进程 V1 的路由候选、容量租约和负载评分边界。调度器不访问网络、数据库、API Key 明文或 Prompt；调用方必须在每次派发前从 Catalog 取得新的可路由快照。

## 1. 当前切片

本切片交付：

1. 每个 LogicalModel revision、RouteTarget 与 Backend revision 组成一个容量世代；配置 revision 改变后新请求不能取得旧世代租约。
2. `max_concurrency` 是不可突破的硬上限，成功取得租约时同步增加 inflight，完成、失败或取消时幂等释放。
3. 在候选都有历史样本时采用最小预测完成时间；历史不足时退化为考虑 weight 的最小归一化占用，并用轮转游标打破同分。
4. 成功样本更新 TTFT 和输出 TPS 的 EWMA；失败增加有上限的近期错误惩罚，后续成功逐步衰减惩罚。
5. 提供只读、安全、无高基数字符串正文的内存快照供测试和后续监控使用。
6. 饱和请求进入最多 4096 个 waiter、累计 estimated work 不超过 1,048,576 的进程内有界队列；仅即时取得租约而不驻留队列的请求不受队列上限误拒绝。API Key priority 只接受 0–10，数字越小越先调度。同池同级各 Key 按轮次分配，每轮每 Key 一个请求，同 Key 按入队顺序。等待每满 3 秒提升一级；等待满 30 秒的可派发请求按原始入队顺序优先取得后续容量。
7. 队列不把 waiter 预绑定到后端；每次容量变化都用其已授权候选快照重新评分。高优先级 waiter 若只等待饱和的另一模型，不阻塞有独立可用容量的低优先级 waiter。
8. 调用方取消或达到总请求 deadline 时原子移除 waiter；若取消与派发竞争，已取得的租约会立即释放，不泄漏容量。
9. Owner 可通过 `GET /api/admin/v1/runtime/pressure` 和用量 Web 获取调用瞬间的安全快照：总等待数、估算工作量、0–10 各优先级等待数，以及每个目标世代的 inflight、硬并发、inflight work、TTFT/TPS EWMA、样本数和错误惩罚。响应不包含 Key、请求、Prompt、Backend URL 或凭据。
10. API Key `max_concurrency`、RPM、TPM、UTC 日/月 Token 限额在入队前原子预占，并以可信终态 usage 结算；当前窗口持久化基线使单实例重启后继续执行限额。详细口径见推理访问契约 7.4。
11. Owner 运行总览可读取排队身份投影与手动重排（0.2.7）：`Broker.Waiters()` 按派发顺序输出有界投影（队列 ID、API Key 标识、逻辑路由、基础/生效优先级、入队时刻、可移动标志）；`Broker.ReorderWaiter(request_id, up|down)` 在调度器锁内交换同优先级相邻等待者的轮次/序号键并立即尝试派发，跨优先级层或队列边界返回 `ErrNotSwappable`。与第 9 条的压力快照不同，该投影包含 API Key 标识，仅供 Owner 运行总览使用（`GET/POST /api/admin/v1/runtime/inflight`、`POST /api/admin/v1/runtime/queue/reorder`，后者带 CSRF 并写审计日志）；不包含 Prompt、响应正文或凭据。调度打分使用的 EWMA 状态不因重排或在途观测改变。
12. 推理服务在取得租约后向管理面提供在途进度投影（0.2.7）：每个在途请求的输出 Token 流式累计、首 Token 延迟（首帧交付时刻 − 请求开始时刻的时长，与完成时 TTFT 观测同口径；接口字段 `first_token_ms` 绝不携带绝对时间戳）、输入 Token（usage 观测前为派发前估算）；用于「在途与排队」卡片与性能监测的「总输出速度」（所有在途流瞬时速率之和）。仅聚合计数与标识，不落库、不包含 Prompt 或凭据。

以下能力仍为规划：

- 金额额度、分布式限额、每模型池自定义队列上限与管理员强制中断。
- 上游 running/waiting、槽位、KV cache 等引擎压力采集及 AIMD 动态容量。
- route rules、consistent hash、draining 和跨候选透明重试。
- 调度压力快照的持久化和历史聚合；当前实时快照只存在于单进程内。

## 2. 候选快照

候选至少包含：

- LogicalModel id；
- RouteTarget/PhysicalModel id；
- Backend id 与当前 revision；
- 管理员配置的 weight（1–1000）；
- 管理员配置的硬并发上限（1–1024）。

Catalog 负责排除逻辑模型/目标/后端禁用、物理模型 unavailable、未验证 revision、unhealthy 和非 closed circuit。调度器不缓存“仍然健康”的结论，也不把排队请求预绑定到后端。代理取得租约后、借用凭据前必须重新读取 Catalog：租约世代或目标已经不在新快照时立即释放，以新快照重新排队；模型已失权或无目标则分别返回 404/503。

派发快照是推理面内部结构，可以包含 Backend id/revision、规范化 base URL 和真实上游 model id，但不得包含凭据；这些字段禁止进入调用方响应、普通日志或管理端安全投影。上游凭据只允许在最终选定目标后按精确 Backend revision 临时借用。

同一 RouteTarget 的 LogicalModel revision 或 Backend revision 变化会建立新容量世代。旧请求持有的租约可以正常完成和释放，但不会影响新 revision 的计数，也不能被新请求复用。

## 3. 工作量与评分

调用方提交有限、正数的 `estimated_work`。首个 Chat Completions 适配器将使用输入估算与输出上限形成该值；它只用于调度，不用于结算。

有历史样本时：

```text
predicted_seconds = ewma_ttft_seconds
                  + (inflight_work + estimated_work) / ewma_output_tps
                  + recent_error_penalty_seconds

score = predicted_seconds / weight
```

没有完整历史时：

```text
score = (inflight + 1) / weight
```

只比较尚未达到硬并发上限的候选。浮点输入必须有限且大于零；不得让 NaN、Infinity、零或负数进入状态。完全同分使用进程内轮转游标，避免固定列表顺序造成永久偏置。

## 4. 观测

完成观测只接受有限、非负的 TTFT、输出 Token 数和生成持续时间：

- `output_tokens > 0` 且生成持续时间大于零时计算 output TPS；
- 首个成功样本直接建立基线，后续使用固定 alpha 的 EWMA；
- 失败不伪造 TTFT/TPS 样本，只增加近期错误惩罚；
- 成功使错误惩罚逐步衰减；
- 未形成可信完成观测的取消仅释放容量，不伪造质量样本；后续计量层独立记录取消原因。

租约只能完成一次。重复 Complete/Release 是无操作，inflight 和 inflight work 永不为负。

## 5. 进程生命周期

容量与等待队列状态只存在于单个 TokenManager 进程内，重启后从零开始暖机。它不是账本，也不写 SQLite。队列不跨进程协调；V1 单实例部署必须保证同一个 Backend 的并发容量不会被其他 TokenManager 实例重复占用。停止接单后，应用先停止新租约，再等待活动租约 drain；显式关闭队列与优雅 drain 仍为规划，进程 context 取消会移除尚未派发的请求。

## 6. 必须通过的测试

- 权重与归一化占用影响冷启动选择，同分轮转不固定偏向第一个候选。
- 历史 TTFT/TPS 和错误惩罚影响预测完成时间。
- 达到每目标硬并发上限后不再分配，存在其他候选时自动选择其他目标。
- revision 变化建立独立世代，旧租约释放不修改新世代。
- 取消与重复释放幂等；并发和 10,000 次确定性模拟无负计数、超卖或数据竞争。
- 无候选、全部饱和和所有非法输入返回稳定错误，不泄露模型或后端配置。
- 0–10 优先级、同 Key FIFO、跨 Key 轮次与等待老化；不同模型无队首阻塞；队列满、取消、deadline 与取消/派发竞争不泄漏租约。
- 排队身份投影与重排（0.2.7）：`Waiters()` 与派发排序一致；`ReorderWaiter` 同优先级相邻交换生效、跨优先级与边界拒绝、未知 ID 返回 `ErrUnknownWaiter`，与派发/释放并发（`-race`）不 panic、不丢等待者、不破坏每类轮次记账。

当前可用候选均具备有效流式 TPS 后才比较预测完成秒数。样本不足时整池使用占用和权重评分。客户端取消、下游写入失败或派发前的本地错误仅释放租约；无内容时钟或非流式成功只衰减错误惩罚。生成速度以成功写出的首末内容事件间隔计算，间隔为零或未知时跳过该样本。

一次请求最多向两个不同后端派发。首个后端连接失败、返回 HTTP 429 或 5xx，且客户端尚未收到任何输出、没有已知用量时，在同一请求时限内尝试另一个有空闲容量的授权目标。再次派发前复核目录与凭据，两个 attempt 分别记录，逻辑请求、配额和账单各结算一次。

能力规则将工具定义、助手发起的工具调用和工具结果消息识别为工具请求。Claude Messages 与 Responses 采用各自已校验的消息翻译结果，工具续轮可继续命中同一能力规则。

### 多轮会话与物理实例

网关按 API Key 和逻辑模型隔离会话。支持 X-Session-Affinity、X-Session-ID、Session_Id，以及 OpenAI 请求中的 prompt_cache_key。DSH 的本地 Chat 适配器未发送会话标识时，使用首条用户消息的进程内带密钥摘要识别相同前缀。同一 Key 和路由下，首条消息相同的无标识对话共享前缀亲和，显式标识可以区分它们。各轮继续提交完整模型可见历史。

首次分配在通过路由规则、健康和容量筛选的候选中，优先选择负载较低的实例，同负载按权重分摊最近绑定的会话。后续轮次固定到该物理实例；实例暂时满载时进入既有优先队列。目标被移除、下线或触发已允许的首 Token 前改投时重新绑定。进程最多保留 8192 个绑定，空闲 30 分钟释放。重启后重新分配；会话标识、首条消息和摘要均不写入日志或数据库。

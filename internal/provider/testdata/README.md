# Provider contract fixtures

这些 fixture 是仅保留协议判定所需字段的有界 JSON，不是运行时响应转储，也不包含 URL、请求头、凭据、Prompt 或模型响应正文。

冻结基线（采集/复核日期：2026-08-16）：

- `llama_props_10bf611e.json` 与 `llama_health_10bf611e.json`：llama.cpp server commit `10bf611e533d81f739128304991c5e133c6aebd8`，依据该不可变 commit 的 `tools/server/README.md` 中 `/props`、`/health` 契约手工最小化。来源：<https://github.com/ggml-org/llama.cpp/blob/10bf611e533d81f739128304991c5e133c6aebd8/tools/server/README.md>。测试未使用容器镜像，因此没有可记录的镜像 digest。
- `vllm_version_v0.27.1.json`：vLLM stable release tag `v0.27.1`、commit `6e448d0ea9bf3d88d898b65449ca6dc2aec170ac` 的 OpenAI-compatible server `/version` 契约手工最小化。来源：<https://github.com/vllm-project/vllm/tree/6e448d0ea9bf3d88d898b65449ca6dc2aec170ac>。测试未使用容器镜像，因此没有可记录的镜像 digest。
- `openai_models_minimal.json`：上述两个固定版本共同使用的 OpenAI-compatible `/v1/models` 最小交集，未知字段特意保留以验证过滤行为。

冻结必需字段：

- vLLM `/version`：顶层 object，`version` 为有界版本字符串。
- llama.cpp `/props`：顶层 object，正整数 `total_slots`，以及包含正整数 `n_ctx` 的 `default_generation_settings` object。
- llama.cpp `/health`：HTTP 200 且顶层 object 的 `status` 严格等于 `ok`。
- `/v1/models`：顶层 object、`data` array、每项有合规 `id`，可选合规 `owned_by`。

这些基线以不可变 commit 固定，不以漂移的 `master`/`latest` 作为测试证据；升级目标版本时必须先更新本说明和对应 contract tests。

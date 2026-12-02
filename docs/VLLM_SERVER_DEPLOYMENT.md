# 共享 GPU 服务器 vLLM 部署

日期：2026-11-02。状态：安装命令已在后台启动，尚未确认完成；用户已明确暂不部署模型，并要求停止验证。

## 目标与边界

在 `100.79.212.85` 上安装所有账户可使用的 vLLM 环境，并验证服务器 GPU 可用。用户在模型选择阶段明确暂不部署模型，因此停止模型下载，不加载权重、不启动常驻服务、不开放 API 端口。未来模型服务仍为规划。不改变 TokenManager 应用行为，也不自动登记后端或修改已有计算任务。

安装环境为 Ubuntu 24.04.4 / x86_64、Python 3.12.3、NVIDIA 驱动 595.112.07、8 张 RTX 5090（每张约 32 GB）。检查时 GPU 0、2 空闲，其余 GPU 有 GROMACS 计算任务。驱动报告 CUDA 13.2，系统另有 CUDA Toolkit 13.0；实际 PyTorch CUDA runtime 版本以安装后检查为准。

## 安装设计

- Python 隔离环境位于 `/usr/local/lib/vllm`，公共入口位于 `/usr/local/bin/vllm`；所有账户可读取、执行，仅管理员可修改。
- 模型位于 `/srv/vllm/models`，运行缓存位于 `/var/cache/vllm`，配置位于 `/etc/vllm`；不依赖个人 home 或 Conda 环境。
- 专用不可登录账户 `vllm` 已建立，home 为 `/var/lib/vllm`，shell 为 `/usr/sbin/nologin`；为后续服务预留，不代表服务已启动。不改驱动、不重启主机、不终止其他计算任务。
- 原默认模型 `Qwen/Qwen3-8B` 下载已停止，尚未加载；清理本次未完成下载。用户指定模型后再部署。
- 后续规划：通过 systemd 使用专用账户运行，固定选定 GPU；API 绑定 Tailscale 地址并启用独立 Bearer Key。密钥不进入 Git、进程参数或部署记录。
- 后续服务配置必须关闭请求正文日志和使用情况遥测。当前不生成服务密钥、不安装或启用服务 unit。

## 实际执行记录

- 已创建系统账户 `vllm`（UID 997、GID 984），不可交互登录；没有加入 sudo 组。
- 已创建 `/usr/local/lib/vllm/venv`（系统 Python 3.12.3 的独立环境）和模型、缓存、配置目录；目录不在个人 home 下。
- 已安装公共工具 `/usr/local/bin/uv`、`uvx`，版本 0.13.6；下载的 PyPI wheel 已与官方元数据中的 SHA-256 比对。
- 后台安装命令为 `sudo /usr/local/bin/uv pip install --python /usr/local/lib/vllm/venv/bin/python 'vllm==0.32.0'`；日志为服务器 `/var/tmp/vllm-install-20261102.log`。已观察到依赖解析完成并开始下载，但未观察安装命令退出，不能认定环境已经可用。
- 模型下载工具安装在 `/usr/local/lib/vllm/tools`。Qwen3-8B 的下载进程已停止，未完成的 `/srv/vllm/models/Qwen3-8B` 已清理；没有加载过模型。
- 已准备服务器 `/usr/local/share/vllm/check-gpu.py`，但未运行。用户要求停止验证后不再执行任何 GPU 或推理验证。
- `/usr/local/bin/vllm` 公共入口尚未创建；未生成 API Key，未安装 systemd unit，未启动推理服务。本次最后一次观测没有 `vllm` 用户进程。
- 本地仓库已有其他任务的未提交改动，本次仅提交此部署记录，不更改应用代码。

## 后续事项（规划，本次不执行）

1. 用户要求继续时，先查看安装日志和实际包状态；如后台安装已中断，使用相同固定版本命令续装。
2. 完成公共命令入口，并按用户授权决定是否检查依赖、跨账户执行和 GPU 运算。
3. 用户指定模型及部署要求后，再配置服务并执行模型推理验收。

模型部署后的健康检查、鉴权、非流式/流式推理和重启恢复均为规划，本次不执行，不将 CUDA 运算测试当成模型推理验收。

## 官方依据

- [vLLM GPU 安装](https://docs.vllm.ai/en/stable/getting_started/installation/gpu/)：使用独立 Python 环境与匹配的 PyTorch/CUDA wheel。
- [OpenAI-compatible 服务](https://docs.vllm.ai/en/stable/serving/openai_compatible_server/)：模型目录与 Chat Completions 接口。

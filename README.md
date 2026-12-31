# Rivermooter-Warden

> 这是 [Rivermooter](https://github.com/Rivermooter/Rivermooter) 的一部分。整体架构、已定的事和待办见[交接文档](https://github.com/Rivermooter/Rivermooter/blob/main/HANDOFF.md)。

Rivermooter 的 agent 底座，用 Go 写。一个 Warden 实例就是一个 bot：从 [Ford](https://github.com/Rivermooter/Ford) 收 [Rune](https://github.com/Rivermooter/Rune) 消息，调模型和工具，把回复交回 Ford。


## 能做什么

- 连 Ford：WebSocket 上按 Rune v0.2 收发，带 last_seq 重连补发，30 秒 ping 一次，90 秒收不到东西就重连。
- 收消息先落盘再 ack。私聊都回，群里只回 @ 它的（`-trigger all` 改成每条都回）；没 @ 它的群消息留作上下文，下次被 @ 时一起交给模型。
- 可选的规则触发、连续消息合并、上下文滚动压缩和定时任务。见[使用说明](docs/conversation.md)和[不启用沙箱的本地示例](examples/conversation.yaml)。
- 代理循环：每个会话一个 goroutine，每一步都从 SQLite 里的对话记录推出下一步，所以进程随时崩掉都能接着走。
- 工具：内嵌 `run_code`（bash、python、node）、`read_file`、`write_file`，都经过 `sandbox.Sandbox` 接口。还能接 MCP 服务（stdio 和 Streamable HTTP）、加载 SKILL.md 技能、打开可选的长期记忆，见 [docs/tools.md](docs/tools.md)。工具开跑前先记一笔，崩溃后能重跑的（读写文件、只读的 MCP 工具）重跑，不能重跑的（跑命令）告诉模型“结果未知”。
- 沙箱：本机目录（开发用）、Docker 容器、Instabox 机器（通过它的 MCP）。沙箱里有 `/etc/hold/AGENTS.md` 的话（Hold 装机脚本会写），启动时读进系统提示词，模型就知道里面装了什么。
- 发件箱：回复和对话记录在同一个事务里写进库，Ford 确认了才算发出；没确认的按原 echo 重发，Ford 按 echo 去重。
- 模型：四种协议都接了，Anthropic Messages（Claude 用官方 Go SDK）、OpenAI Chat Completions、OpenAI Responses、Gemini。DeepSeek、通义千问、OpenRouter、Ollama、vLLM 等走兼容接口，有现成预设。默认流式，工具调用和思考内容按各家规则处理，见 [docs/models.md](docs/models.md)。另有一个不调模型的 `echo`，没有密钥时用来跑通整条链路。

## 目录

| 目录 | 内容 |
| --- | --- |
| `cmd/warden` | bot 本体 |
| `cmd/fakeford` | 本地假 Ford，在终端里打字就是发消息 |
| `agent` | 代理循环 |
| `trigger` | 消息触发规则和缓冲时间 |
| `compact` | 上下文预算与滚动摘要 |
| `scheduler` | 定时、延迟任务与重启补跑 |
| `ford` | 连 Ford 的客户端，含发件箱重发 |
| `store` | SQLite 落盘：收件、会话、对话记录、工具调用、发件箱 |
| `config` | 配置文件和模型预设 |
| `provider` | 模型接口：`anthropic`、`openai`、`responses`、`gemini`；`echo` 和 `scripted` 用于测试 |
| `tools` | 内嵌工具 |
| `mcpclient` | 把 MCP 服务的工具接进来 |
| `skills` | 加载 SKILL.md，`load_skill` 工具 |
| `memory` | 可选的长期记忆工具 |
| `sandbox` | 沙箱接口：`Local`（只用于开发）、`Docker`、`MCP`（Instabox） |
| `fakeford` | 假 Ford 的实现，测试也用它 |

## 跑起来

需要 Go 1.26 以上。

```sh
# 终端一：假 Ford
go run ./cmd/fakeford

# 终端二：不调模型，先跑通链路
go run ./cmd/warden -provider echo

# 或者接 Claude
ant auth login   # or set ANTHROPIC_API_KEY, ant CLI: https://platform.claude.com/docs/en/cli-sdks-libraries/cli/quickstart
go run ./cmd/warden -provider anthropic

# 或者接 DeepSeek
export DEEPSEEK_API_KEY=...
go run ./cmd/warden -provider deepseek

# 正式用法：一个 bot 一个配置文件
go run ./cmd/warden -config examples/bot.yaml
```

在终端一里输入 `@你好`，bot 的回复会打印出来。行首的 `@` 表示 @ 了 bot。

接真 Ford 时，把配置里的 `ford.url` 指向 Ford 的 `/v1/ws`，`ford.token_env` 的值和 Ford 配置里这个 bot 的 token 一样。QQ 默认使用 [Ford-QQ](https://github.com/Rivermooter/Ford-QQ) 官方机器人接入端。旧版 OneBot 模拟客户端 `fakeqq` 见 [Ford-QQ-NapCat](https://github.com/Rivermooter/Ford-QQ-NapCat#本地试)。

几个说明：

- `claude-opus-5-6` 要求组织开着 30 天数据保留；零数据保留的组织请加 `-model claude-opus-5-5`。
- 接 Claude 官方接口时打开了服务端拒答回退（测试版功能）：模型因安全分类拒答时，服务端换一个模型重答。不想要就在代码里把 `anthropic.Config.NoFallbacks` 设为 true。
- `Local` 沙箱只是把路径限制在 `-workdir` 里，命令能做本机用户能做的一切。正式运行请用 Docker 或 Instabox，见 `examples/full.yaml`。

## 历史检索、记忆与模型用量

`history.enabled` 允许查当前会话原文；`memory.enabled` 开启长期记忆。二者默认关闭，详见[工具与作用域](docs/tools.md)。多群共用时建议关闭 `memory.allow_global`。

```sh
go run ./cmd/warden -config examples/bot.yaml -usage -usage-days 7
```

该命令只读已有数据库，不连接 Ford、不启动模型。按 UTC 日期、用途（`chat` 对话和定时回复、`summary` 摘要）、服务预设和模型统计请求次数、失败次数、输入输出 token 和平均耗时（毫秒）。每次重试单独计数，`NO_USAGE` 表示输入和输出均为零的调用次数（含未上报用量、失败或 echo）；不以估算值替代。日报不写入消息正文、密钥或服务地址。统计从升级后开始，不能代替供应商账单。

## 测试

```sh
go test ./...
```

端到端测试会起一个假 Ford、连上 Warden，走完“写文件 → 跑代码 → 回话”，并测 Ford 出错重发、断线补发、工具跑到一半崩溃后的重放、工具轮数上限。各家模型都用本地假服务器测请求格式、流式拼接和思考内容的回传，不花钱。

## 还没做

- 文件上传下载（`upload_file`、`get_file`）和多媒体回复

## 许可证

[MIT](LICENSE)

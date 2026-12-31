# 工具、MCP、技能和记忆

模型能用的工具有四类，都在 `tools.Registry` 里，按名字排序交给模型。

## 内置工具

`run_code`（bash、python、node）、`read_file`、`write_file`，都经过沙箱接口。

## MCP

在配置文件的 `mcp.servers` 里列出服务。本地进程填 `command`（走 stdio），远程填 `url`（走 Streamable HTTP）。
鉴权头用 `headers_env` 从环境变量读，配置文件里不写密钥。`tools` 可以只开放其中几个工具。

- 交给模型的工具名是 `服务名__工具名`，比如 `fetch__fetch`。
- 服务标了只读（readOnlyHint）或幂等（idempotentHint）的工具，进程崩溃后可以重跑；其余的按“结果未知”告诉模型。
- 连接断了，下次调用时自动重连。
- 用作沙箱的那个服务（`sandbox.server`）的工具不会交给模型，免得模型去建、删机器。

用的是官方 Go SDK `github.com/modelcontextprotocol/go-sdk`。

## 技能（SKILL.md）

`skills.dirs` 里的每个子目录是一个技能，里面有 `SKILL.md`：

```markdown
---
name: hello
description: 一句话说明什么时候用
---

正文：具体怎么做。
```

- 系统提示词里只列名字和一句话说明。
- 模型调 `load_skill` 时拿到正文，技能目录里的其他文件复制到沙箱的 `skills/<名字>/` 下（单个文件最大 2 MB，一共 20 MB，隐藏文件不复制）。
- 例子见 `examples/skills/hello`。

## 查消息原文（可选）

`history.enabled: true` 注册 `get_history`、`search_messages`、`get_message`。三个工具都通过现有连接使用 Ford 的 `search_messages` 扩展，需配套更新 Ford；旧 Ford 不支持，不会回退到范围更宽的查询。

地址来自当前会话，模型不能指定其他会话。支持 `query`（所有关键词都要出现）、`sender_id`、`kind`、`since` 和 `until`（Unix 毫秒，左闭右开）。按 Ford ID 从新到旧，`before_id` 翻页，每次默认 20 条，工具最多 50 条，输出最多约 24 KB。原文进入模型上下文；即使 `context.collect: triggered`，主动查询仍能读取同一会话内其他已归档消息。需要严格限制时不要开启。

## 记忆（可选）

`memory.enabled: true` 打开。三个工具：`memory_save`、`memory_search`、`memory_delete`，存在 bot 自己的 SQLite 里。

- 默认 `scope: chat` 只在当前会话可见；`user` 限当前会话最近一次触发者，定时任务等没有触发用户时不可用。由收件记录确定身份，模型不能指定用户。群聊上下文和发出的群消息仍然共享，不能当作私密存储。
- `scope: global` 是本实例所有会话共用。兼容旧配置，默认允许；多个群共用实例时建议设 `memory.allow_global: false`，同时禁用共享记忆的读、写和删除。
- `memory_save` 支持 `importance`（1~5，默认 3）和 `ttl`（如 `24h`，至少 1 秒，省略则长期保留）。同一范围同一文本只存一份，再次保存会更新元数据和有效期。保存时记录触发消息 ID；非全局搜索结果中显示来源，可配合 `get_message` 查原文。没有触发消息时不记录来源。
- `memory_search` 按重要性、更新时间倒序，过期记忆不再返回，但不自动清除数据库里的内容。删除记忆不删除历史对话。

## 沙箱

| kind | 说明 |
| --- | --- |
| `none` | 禁用执行命令和读写文件的沙箱工具。 |
| `local` | 本机目录，只限制路径，不隔离进程。只用于开发。 |
| `docker` | 一个常驻容器，`docker exec` 执行。容器不存在就用 `image` 建，停了就启动。命令外面套 `timeout`，超时连同子进程一起杀。也可以用 podman（`binary: podman`）。 |
| `mcp` / `instabox` | 用一个 MCP 服务的 `exec`、`read_file`、`write_file` 工具当沙箱，参数格式按 Instabox MCP。`arguments` 里的参数每次都带上，比如 `machine`。 |

镜像和机器怎么装，见 [Rivermooter/Hold](https://github.com/Rivermooter/Hold)。

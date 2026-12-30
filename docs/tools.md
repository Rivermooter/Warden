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

## 记忆（可选）

`memory.enabled: true` 打开。三个工具：`memory_save`、`memory_search`、`memory_delete`，存在 bot 自己的 SQLite 里。

- 默认存在当前会话里，`scope: global` 是这个 bot 的所有会话共用。
- 一个会话看不到、也删不掉另一个会话的记忆。
- 同样的文字只存一份，所以崩溃后重跑不会重复。

## 沙箱

| kind | 说明 |
| --- | --- |
| `local` | 本机目录，只限制路径，不隔离进程。只用于开发。 |
| `docker` | 一个常驻容器，`docker exec` 执行。容器不存在就用 `image` 建，停了就启动。命令外面套 `timeout`，超时连同子进程一起杀。也可以用 podman（`binary: podman`）。 |
| `mcp` / `instabox` | 用一个 MCP 服务的 `exec`、`read_file`、`write_file` 工具当沙箱，参数格式按 Instabox MCP。`arguments` 里的参数每次都带上，比如 `machine`。 |

镜像和机器怎么装，见 [Rivermooter/Hold](https://github.com/Rivermooter/Hold)。

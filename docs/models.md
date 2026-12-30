# 接模型

每个 bot 在配置文件的 `model` 一节里选一家服务。四种协议：

| 协议 | 代码 | 用在 |
| --- | --- | --- |
| Anthropic Messages | `provider/anthropic`（官方 Go SDK） | Claude；DeepSeek 等的 Anthropic 兼容接口 |
| OpenAI Chat Completions | `provider/openai` | OpenAI；DeepSeek、通义千问、OpenRouter、Ollama、vLLM 等所有兼容接口 |
| OpenAI Responses | `provider/responses` | OpenAI 的推理模型（o 系列、GPT-5 等） |
| Gemini | `provider/gemini` | Google Gemini 原生接口 |

内置预设（`warden -list-providers`）：

| provider | 协议 | 默认地址 | 密钥环境变量 | 默认模型 |
| --- | --- | --- | --- | --- |
| `anthropic` | Anthropic | 官方 | `ANTHROPIC_API_KEY`（或 `ant auth login`） | `claude-opus-5-6` |
| `anthropic-compatible` | Anthropic | 必填 | 自己填 | 必填 |
| `deepseek-anthropic` | Anthropic | `https://api.deepseek.com/anthropic` | `DEEPSEEK_API_KEY` | `deepseek-chat` |
| `openai` | Chat Completions | `https://api.openai.com/v1` | `OPENAI_API_KEY` | 必填 |
| `openai-responses` | Responses | `https://api.openai.com/v1` | `OPENAI_API_KEY` | 必填 |
| `openai-compatible` | Chat Completions | 必填 | 自己填（可不填） | 必填 |
| `deepseek` | Chat Completions | `https://api.deepseek.com` | `DEEPSEEK_API_KEY` | `deepseek-chat` |
| `qwen` | Chat Completions | `https://dashscope.aliyuncs.com/compatible-mode/v1` | `DASHSCOPE_API_KEY` | 必填 |
| `openrouter` | Chat Completions | `https://openrouter.ai/api/v1` | `OPENROUTER_API_KEY` | 必填 |
| `ollama` | Chat Completions | `http://localhost:11434/v1` | 不用 | 必填 |
| `vllm` | Chat Completions | `http://localhost:8000/v1` | 不用 | 必填 |
| `gemini` | Gemini | `https://generativelanguage.googleapis.com/v1beta` | `GEMINI_API_KEY` | 必填 |
| `echo` | 不调模型 | | | |

密钥只从环境变量读，配置文件里只写变量名。

## 配置项

```yaml
model:
  provider: deepseek
  model: deepseek-reasoner
  base_url: ...          # 覆盖预设地址
  api_key_env: ...       # 覆盖预设的环境变量名
  max_tokens: 8192
  effort: high           # 思考力度，含义见下
  stream: true           # 默认开
  extra: {}              # 原样合进请求体，开各家自己的开关
  headers: {}            # 额外的请求头
```

`effort` 在不同协议里的意思：

- Claude：`low` `medium` `high` `xhigh` `max`，官方接口默认 `medium`。兼容接口默认不发。
- Chat Completions、Responses：作为 `reasoning_effort` / `reasoning.effort` 发出，只有推理模型认。
- Gemini：Gemini 3 的 `thinkingLevel`（`low`、`high`）。Gemini 2.5 用 `thinking_budget`（token 数，`-1` 自动）。

## 思考内容怎么处理

模型的思考内容（或它的签名、加密形式）原样存在对话记录里，换模型后就不再带回去，各家的规则不同：

- Claude：思考块带签名，原样送回同一个模型。
- DeepSeek、千问、vLLM 的 `reasoning_content`，Ollama、OpenRouter 的 `reasoning`：默认只在同一轮工具调用里带回，用户发了新消息后旧的不带（DeepSeek 文档要求这样）。`reasoning_replay: none` 一律不带，`all` 全带。
- Responses：请求带 `store: false` 和 `include: [reasoning.encrypted_content]`，加密的思考项按原顺序带回。
- Gemini：每个 part 的 `thoughtSignature` 原样带回，工具调用 part 的签名跟着它自己。

## 各家的开关举例

```yaml
# DeepSeek V3.x 在 deepseek-chat 上开思考
model: {provider: deepseek, model: deepseek-chat, extra: {thinking: {type: enabled}}}

# 通义千问开思考（流式才行）
model: {provider: qwen, model: qwen-plus, extra: {enable_thinking: true}}

# 本地 Ollama
model: {provider: ollama, model: qwen3:8b}

# 别的兼容服务，比如 Moonshot
model: {provider: openai-compatible, base_url: https://api.moonshot.cn/v1, api_key_env: MOONSHOT_API_KEY, model: kimi-k2}

# OpenAI 推理模型
model: {provider: openai-responses, model: gpt-5, effort: medium}

# Gemini
model: {provider: gemini, model: gemini-2.5-pro, thinking_budget: -1}
```

## 兼容性的小坑

- 有的服务 `finish_reason` 是 `stop` 却带着工具调用，按要调工具处理。
- 有的服务工具调用没有 id，自动补一个。
- 模型给的工具参数不是合法 JSON 时，包成 `{"_raw_arguments": "..."}` 交给工具，工具报错，模型下一步能看到并改正。
- OpenAI 新模型要 `max_completion_tokens`，`openai` 预设已经这样设；其他兼容服务用 `max_tokens`，可用 `max_tokens_field` 改。
- 流式时默认要求返回用量（`stream_options.include_usage`）；个别老服务不认，用 `stream: false` 关掉流式。

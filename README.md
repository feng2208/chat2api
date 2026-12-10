<h1 align="center">ChatGPT2API</h1>

<p align="center">基于 Go 实现的轻量级 ChatGPT 网关服务，提供 OpenAI 兼容的 <code>/v1</code> 接口、多账号号池管理、Token 自动刷新、图片本地与 WebDAV 存储以及 Docker 自托管部署能力。</p>

## 快速开始

### Docker 运行

```bash
cp config.example.yaml config.yaml
docker compose up -d
```

启动前请先在 `config.yaml` 中设置 `api-key`，也可以通过环境变量 `CHATGPT2API_AUTH_KEY` 覆盖。

- API 地址：`http://localhost:3000/v1`（`docker-compose.local.yml` 为 `http://localhost:8000/v1`）
- 健康检查：`http://localhost:3000/healthz`
- 数据目录：`./data`（默认 SQLite：`data/chatgpt2api.db`）

### 本地运行

```bash
cp config.example.yaml config.yaml
go run .
```

本地直接运行默认监听 `:3000`，可通过环境变量调整：

- `PORT`：监听端口（默认 `3000`）
- `BIND_ADDR`：监听地址（留空监听全部网卡，如仅允许本机访问可设为 `127.0.0.1`）
- `CHATGPT2API_AUTH_KEY`：覆盖 `config.yaml` 中的 `api-key`
- `DATABASE_URL`：数据库连接串，支持 `sqlite:///...`、PostgreSQL（`postgres://...` / `postgresql://...`）与 MySQL（`mysql://...`）
- `DEBUG`：调试模式开关（`true`/`false`，覆盖 `config.yaml` 中的 `debug`），开启后向标准输出实时原样打印上游 SSE 每行及非流式响应体

部署与升级见 [docs/deployment.md](docs/deployment.md)。

## 功能概览

### `/v1` AI 接口

- `GET /v1/models`：汇总当前可用模型列表（常见如 `auto`、`gpt-6`、`gpt-6-mini`、`gpt-5-6`、`gpt-5-6-mini`、`research` 以及生图模型 `gpt-image-2.6` 等，以实际返回为准）
- `POST /v1/chat/completions`：有状态对话复用接口
  - 请求头**必须携带** `X-Conversation-Id` 与本轮 `X-Assistant-Message-Id`（缺少或为空返回 `400`），续接对话时必须携带 `X-Previous-Assistant-Message-Id`
  - 首轮无记录时 `X-Previous-Assistant-Message-Id` 必须为空；续接时若与库中保存的上一轮 `X-Assistant-Message-Id` 不一致（如中途切换过其他 AI 提供商），直接返回 `409` 拒绝请求
  - 网关在数据库中持久化维护 `X-Conversation-Id` 与上游 `conversation_id`、`parent_message_id`、上一轮 `last_assistant_message_id` 及绑定账号的映射关系，仅在成功回复后保存本轮 `X-Assistant-Message-Id`
  - 若原绑定账号被禁用、异常或删除，直接报错（`409`），不会切换到其他账号或新建对话
  - 每次请求仅提取最后一条 `user` 消息发送到上游，忽略 `system` 提示词与历史消息
  - 自动剥离请求体中的 `tools` 与 `tool_choice`，不向 ChatGPT 发送工具定义
  - 兼容图片模型（`gpt-image-2.6`）与流式 / 非流式文本输出
- `POST /v1/responses`：Responses API 兼容接口，支持文本、联网搜索（`web_search*`）、函数工具与 `image_generation`
- `POST /v1/messages`：Anthropic Messages API 兼容接口，支持文本、函数工具与思考深度设置
- `POST /v1/images/generations`：OpenAI 兼容文生图接口（支持 `n=1~4`、`size`、`quality`、`response_format`、`stream`）
- `POST /v1/images/edits`：OpenAI 兼容图片编辑接口（支持 `multipart/form-data` 上传文件及 JSON 图片 URL）
- `POST /v1/audio/speech`：ChatGPT 官网 voice 语音合成接口
- `POST /v1/audio/transcriptions`：ChatGPT 官网语音转写接口
- `GET /images/*path`、`GET /image-thumbnails/*path`：公开图片与缩略图访问路由（支持本地存储与可选 WebDAV 同步）

### 号池与健康检查

- 仅通过 `access_token` / `refresh_token` 导入与维护账号池
- 定时检查账号状态，基于 OAuth `refresh_token` 自动刷新临期与长静默账号，并在上游返回 `401` 时按需刷新
- 自动更新账号邮箱、套餐类型、生图额度与恢复时间，遇到失效账号可按配置自动标记或剔除
- 提供 `/api/accounts*` 号池管理接口与 `/healthz`、`/version`、`/api/health` 健康检查接口

## API 说明

除公开路由（`/healthz`、`/version`、`/images/*`、`/image-thumbnails/*`）外，其余 `/v1/*` 与 `/api/*` 接口均需携带认证请求头：

```http
Authorization: Bearer <api-key>
```

（`/v1/messages` 也可使用 `x-api-key: <api-key>`。）

<details>
<summary><code>GET /v1/models</code></summary>
<br>

返回当前可用账号支持汇总后的模型列表。

```bash
curl http://localhost:3000/v1/models \
  -H "Authorization: Bearer <api-key>"
```

</details>

<details>
<summary><code>POST /v1/chat/completions</code></summary>
<br>

面向对话复用与图片生成的 Chat Completions 兼容接口。请求时必须在请求头中提供 `X-Conversation-Id` 与 `X-Assistant-Message-Id`；非首轮续接对话时还需提供 `X-Previous-Assistant-Message-Id` 以验证上一轮回复由本服务生成。

```bash
curl http://localhost:3000/v1/chat/completions \
  -H "Content-Type: application/json" \
  -H "Authorization: Bearer <api-key>" \
  -H "X-Conversation-Id: my-session-001" \
  -H "X-Assistant-Message-Id: msg-001" \
  -d '{
    "model": "auto",
    "messages": [
      {
        "role": "user",
        "content": "你好，记住我的代号是 Alpha"
      }
    ]
  }'
```

<details>
<summary>字段与请求头说明</summary>
<br>

| 参数 | 说明 |
|:---|:---|
| `X-Conversation-Id`（请求头） | **必填**，客户端自定义的会话标识；首次请求自动新建 ChatGPT 对话并绑定账号，后续同 ID 请求继续在同一对话中执行 |
| `X-Assistant-Message-Id`（请求头） | **必填**，本轮 AI 回复的消息 ID；仅在成功返回内容后保存，供下一轮校验 |
| `X-Previous-Assistant-Message-Id`（请求头） | 上一轮 AI 回复的消息 ID；首轮必须为空或不传，续接轮次必须与服务保存的上一轮 `X-Assistant-Message-Id` 一致，否则返回 `409` |
| `model` | 文本模型或图片模型（如 `gpt-image-2.6`） |
| `messages` | 仅提取最后一条 `role: "user"` 消息发送给上游，不发送 `system` 与旧轮次历史 |
| `tools` / `tool_choice` | 传入时会被服务端自动删除，不向 ChatGPT 发送 |
| `stream` | 是否启用 SSE 流式返回，支持 `stream_options.include_usage` |
| `thinking_effort` / `reasoning_effort` | 可选，透传上游 `thinking_effort`（如 `low` / `medium` / `high` / `standard` / `extended` / `xhigh` / `max` / `ultra`，`auto` 不发送） |
| `n` | 当 `model` 为图片模型时指定生成数量（`1-4`） |

</details>
</details>

<details>
<summary><code>POST /v1/images/generations</code></summary>
<br>

OpenAI 兼容文生图接口。

```bash
curl http://localhost:3000/v1/images/generations \
  -H "Content-Type: application/json" \
  -H "Authorization: Bearer <api-key>" \
  -d '{
    "model": "gpt-image-2.6",
    "prompt": "一只漂浮在太空里的猫",
    "n": 1,
    "response_format": "b64_json"
  }'
```

<details>
<summary>字段说明</summary>
<br>

| 字段 | 说明 |
|:---|:---|
| `model` | 图片模型，默认配置为 `gpt-image-2.6` |
| `prompt` | 图片生成提示词，必填 |
| `n` | 生成数量，范围 `1-4` |
| `size` | 可选，如 `1024x1024`、`1536x1024`，自动换算为上游 `aspect_ratio` |
| `quality` | 可选，`auto` / `low` / `medium` / `high` |
| `response_format` | 可选，`b64_json`（默认）或 `url` |
| `stream` | 可选，是否流式返回图片结果 |

</details>
</details>

<details>
<summary><code>POST /v1/images/edits</code></summary>
<br>

OpenAI 兼容图片编辑接口，支持上传本地图片或传入图片 URL。

```bash
curl http://localhost:3000/v1/images/edits \
  -H "Authorization: Bearer <api-key>" \
  -F "model=gpt-image-2.6" \
  -F "prompt=把这张图改成赛博朋克夜景风格" \
  -F "n=1" \
  -F "image=@./input.png"
```

```bash
curl http://localhost:3000/v1/images/edits \
  -H "Authorization: Bearer <api-key>" \
  -H "Content-Type: application/json" \
  -d '{
    "model": "gpt-image-2.6",
    "prompt": "把这张图改成赛博朋克夜景风格",
    "images": [
      {"image_url": "https://example.com/input.png"}
    ]
  }'
```

</details>

<details>
<summary><code>POST /v1/audio/speech</code> 与 <code>POST /v1/audio/transcriptions</code></summary>
<br>

语音合成（返回音频二进制）：

```bash
curl http://localhost:3000/v1/audio/speech \
  -H "Content-Type: application/json" \
  -H "Authorization: Bearer <api-key>" \
  -d '{
    "model": "gpt-tts",
    "input": "你好，这是一段语音合成的测试。",
    "voice": "alloy",
    "response_format": "mp3"
  }' \
  --output speech.mp3
```

- `voice`：支持官网音色（`juniper`、`maple`、`cove`、`breeze`、`orbit`、`glimmer`、`ember`、`fathom`、`vale`）与 OpenAI 音色名（`alloy`、`ash`、`coral`、`echo`、`fable`、`onyx`、`nova`、`sage`、`shimmer`）。
- `response_format`：默认 `mp3`。

语音转写（`multipart/form-data` 上传 `file`）：

```bash
curl http://localhost:3000/v1/audio/transcriptions \
  -H "Authorization: Bearer <api-key>" \
  -F "file=@speech.mp3" \
  -F "model=gpt-transcribe"
```

- `response_format`：传 `text` 时返回纯文本，默认返回 `{"text": "..."}`。

</details>

<details>
<summary>号池管理与健康检查接口（<code>/api/*</code>、<code>/healthz</code>、<code>/version</code>）</summary>
<br>

| 方法与路径 | 鉴权 | 说明 |
|:---|:---|:---|
| `GET /healthz` | 公开 | 数据库连通性检查与版本号 |
| `GET /version` | 公开 | 返回当前服务版本 |
| `GET /api/health` | 需要 | 返回服务健康状态、版本号与号池统计 |
| `GET /api/accounts` | 需要 | 分页查询账号列表（支持 `page`、`page_size`、`query`、`type`、`status`） |
| `GET /api/accounts/summary` | 需要 | 获取号池状态汇总 |
| `POST /api/accounts` | 需要 | 批量导入账号（JSON 数组，每项至少包含 `access_token`，建议同时提供 `refresh_token`） |
| `POST /api/accounts/update` | 需要 | 更新指定 `access_token` 账号的 `type`、`status`、`quota` |
| `POST /api/accounts/quota/refresh` | 需要 | 刷新指定 `access_token` 账号信息与额度 |
| `DELETE /api/accounts` | 需要 | 按 `tokens` 数组批量删除账号 |

导入账号示例：

```bash
curl http://localhost:3000/api/accounts \
  -H "Content-Type: application/json" \
  -H "Authorization: Bearer <api-key>" \
  -d '[
    {
      "access_token": "<chatgpt-access-token>",
      "refresh_token": "<oauth-refresh-token>"
    }
  ]'
```

</details>

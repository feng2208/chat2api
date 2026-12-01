# Docker 部署

## 部署

```bash
git clone git@github.com:basketikun/chatgpt2api.git
cd chatgpt2api
cp config.example.yaml config.yaml
```

编辑 `config.yaml` 设置 `api-key`（或通过 `.env` 的 `CHATGPT2API_AUTH_KEY` 覆盖），然后选择编排文件：

| 文件 | 镜像来源 | 端口 |
| --- | --- | --- |
| `docker-compose.yml` | 拉取镜像 | 3000 |
| `docker-compose.local.yml` | 本地构建 | 8000 |

```bash
docker compose up -d
```

本地构建可使用 `docker compose -f docker-compose.local.yml up -d --build`。

- API 地址：`http://localhost:3000/v1`
- 健康检查：`http://localhost:3000/healthz`

仅允许本机访问时，把编排文件里的 `3000:80` 改成 `127.0.0.1:3000:80`；直接运行二进制则设置 `BIND_ADDR=127.0.0.1`（端口仍由 `PORT` 决定）。

需要持久保留 `config.yaml`、`.env`、`data/`。数据库默认 SQLite（`data/chatgpt2api.db`），可通过 `.env` 的 `DATABASE_URL` 切换为 PostgreSQL / MySQL。

## 升级

```bash
git pull
docker compose pull
docker compose up -d
```

## 常用命令

```bash
docker compose ps
docker logs -f chatgpt2api
```

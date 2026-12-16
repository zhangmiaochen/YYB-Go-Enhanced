# YYB-Go-Enhanced（Fork 维护版）

[![Version](https://img.shields.io/badge/version-v0.3.23-c51a63?style=flat-square)](CHANGELOG.md)
[![Docker 构建](https://img.shields.io/github/actions/workflow/status/zhangmiaochen/YYB-Go-Enhanced/docker-publish.yml?branch=main&style=flat-square&logo=docker&label=docker)](https://github.com/zhangmiaochen/YYB-Go-Enhanced/actions/workflows/docker-publish.yml)
[![Release 构建](https://img.shields.io/github/actions/workflow/status/zhangmiaochen/YYB-Go-Enhanced/release.yml?branch=main&style=flat-square&label=release)](https://github.com/zhangmiaochen/YYB-Go-Enhanced/actions/workflows/release.yml)
[![Go 版本](https://img.shields.io/github/go-mod/go-version/zhangmiaochen/YYB-Go-Enhanced?style=flat-square&logo=go)](go.mod)
[![Docker 镜像](https://img.shields.io/badge/ghcr.io-zhangmiaochen%2Fyyb--go--enhanced-2496ED?style=flat-square&logo=docker&logoColor=white)](https://github.com/zhangmiaochen/YYB-Go-Enhanced/pkgs/container/yyb-go-enhanced)

这是 [525815266/YYB-Go-Enhanced](https://github.com/525815266/YYB-Go-Enhanced) 的个人 fork 维护版：
保留原版的全部能力，并修复应用宝扫码回调 `HTTP 403`，同时持续合并上游新功能。

- 镜像：`ghcr.io/zhangmiaochen/yyb-go-enhanced`（`linux/amd64` + `linux/arm64`）
- 当前版本：`v0.3.23`
- 分支：`main`（稳定版 / 默认分支）、`develop`（集成分支）
- 维护说明：[docs/fork-maintenance.md](docs/fork-maintenance.md)

## 本 fork 改了什么

### 1. 修复应用宝扫码 / 快捷登录 403

自 v0.3.22 起，腾讯的应用宝回调 `pcyyb_oauth` 增加了校验：**必须存在该 `guid` 注册的 `wss://yybadaccessuse.3g.qq.com/pcyyb/subscribe` 长连接，且回调时连接仍在线**，断开后约 50ms 内立即返回 403。

v0.3.22 原版只发送一条 `{"guid","type":2}` 登记帧后就断开连接，因此仍会被拒绝。本 fork 在 `internal/qr/appstore_subscribe.go` 中实现了常驻订阅连接池：

- 发送官方客户端订阅帧 `{"guid":"<32位hex>","type":1,"qimei36":"<36位hex>"}`，收到 `{"Ret":0,"Msg":"ok"}` 后才视为在线；
- 同一 `guid` 复用同一条连接：扫码生成二维码前建立、快捷登录准备阶段持有、回调换票全程在线；
- 断线自动重连（100ms 起指数退避，上限 2s），每 20s 发 WebSocket ping 保活；
- 沿用账号代理链路（HTTP CONNECT / SOCKS5 鉴权、`HTTPS_PROXY` / `ALL_PROXY` / `NO_PROXY`）；
- 会话取消、过期或确认完成后释放连接。

### 2. 自动化与维护

- **多架构 Docker 自动构建**：推送 `main` / `develop` / `v*` 标签时自动 buildx 构建并推送到 GHCR，构建阶段自动跑 `go test ./...`；
- **GitFlow**：`main` / `develop` / `feature/*` / `release/*` / `hotfix/*`，发版步骤见 [维护手册](docs/fork-maintenance.md)；
- **上游同步**：`bash scripts/sync-upstream.sh` 一键 fetch 并合并 `upstream/main` 到 `develop`，冲突高发文件与处理原则见维护手册。

> 应用内「检查更新」默认查询原版仓库，仅作为**上游有新版本**的提醒。不要用原版二进制/镜像直接覆盖本 fork 的运行实例（原版不含订阅长连接修复），请先合并上游，再由 fork 的 CI 发版。

## 快速开始（Docker Compose）

环境需要 Docker 与 Docker Compose v2。新建 `compose.yml`：

```yaml
services:
  yyb-go-enhanced:
    image: ghcr.io/zhangmiaochen/yyb-go-enhanced:latest
    container_name: yyb-go-enhanced
    restart: unless-stopped
    ports:
      - "8000:8000"
    environment:
      TZ: Asia/Shanghai
    volumes:
      - ./data/db:/app/resource/db
      - ./data/avatars:/app/resource/avatars
      - ./data/qr:/app/resource/qr
    # 如需在容器/局域网内用 yyb-go:8000 访问本服务，可按需保留：
    # extra_hosts:
    #   - "yyb-go:10.153.1.116"
```

初始化目录权限并启动（容器内以非 root 用户 `yyb` 运行，数据目录必须可写）：

```bash
mkdir -p data/db data/avatars data/qr
docker run --rm --user 0 --entrypoint sh \
  -v "$PWD/data:/data" ghcr.io/zhangmiaochen/yyb-go-enhanced:latest \
  -c 'chown -R yyb:yyb /data/db /data/avatars /data/qr && chmod -R u+rwX /data/db /data/avatars /data/qr'
docker compose up -d
```

浏览器打开 `http://<服务器地址>:8000`。未预设管理员（`YYB_ADMIN_USER` / `YYB_ADMIN_PASSWORD`）时，**第一个注册的用户自动成为管理员**。健康检查接口：`GET /health`。

日常更新：

```bash
docker compose pull
docker compose up -d
```

数据库（默认 SQLite）、账号、代理配置都保存在 `data/db`，升级镜像不会丢失；升级前仍建议备份整个 `data/` 目录。

### 镜像标签

| 标签 | 说明 |
| --- | --- |
| `latest`、`main` | 当前 `main` 分支构建（当前为 `v0.3.23`） |
| `0.3.23`、`v0.3.23` | 固定版本，推荐生产环境使用 |
| `develop` | `develop` 分支最新构建，联调/尝鲜用 |
| `sha-xxxxxxx` | 对应提交的构建，用于回滚定位 |

仅支持 Docker Compose 的 NAS / 服务器（amd64、arm64）直接拉取即可，无需本机编译。原生二进制与 Magisk 包由 tag 触发的 Release 工作流生成，见 [Releases](https://github.com/zhangmiaochen/YYB-Go-Enhanced/releases)。

## 常用配置

Docker Compose 可读取同级 `.env`；有效的优先级为：**命令行参数 > 已存在的进程环境变量 > `.env` > 内置默认值**。修改后需重建容器生效。

| 变量 | 默认值 | 说明 |
| --- | --- | --- |
| `YYB_PORT` | `8000` | 服务端口（Compose 映射到宿主机） |
| `YYB_BIND_ADDRESS` | 容器内 `0.0.0.0` | 监听地址 |
| `YYB_AUTH_DRIVER` / `YYB_AUTH_DSN` | `sqlite` / 空 | 网页登录库：`sqlite`、`mysql`、`none`（仅本机调试） |
| `YYB_ADMIN_USER` / `YYB_ADMIN_PASSWORD` | 空 | 初始化空用户库时的预设管理员；留空则首位注册用户为管理员 |
| `YYB_COOKIE_SECURE` | `false` | HTTPS 反向代理后部署务必设为 `true` |
| `YYB_PROTOCOL_TOKEN` | 空 | `/wx/*` 与 `/wxapp/*` 协议接口令牌，跨机/公网访问强烈建议配置 |
| `PANEL_TYPE` | `qinglong` | 对接面板：`qinglong`、`daidai`、`arcadia` |
| `YYB_QINGLONG_SERVER` | `yyb-go:8000` | 面板脚本回连本服务的默认地址 |
| `YYB_NOTIFY_CHANNEL` / `YYB_NOTIFY_TOKEN` | 空 | 掉线通知：`serverchan`、`pushplus`、`qywx` |
| `YYB_CIRCUIT_BREAKER` / `YYB_CODE_MIN_GAP` | `on` / `3s` | 取码熔断与同账号最小请求间隔，建议保持默认 |
| `YYB_UPDATE_VERSION_URL` | 空 | 自定义版本检查地址（默认查询原版仓库） |

完整环境变量、运行时热调参数与安全建议见 [docs/configuration.md](docs/configuration.md) 与 `.env.example`。

## 基本使用

1. 打开控制台 → 新增账号 → 选择扫码渠道（应用宝、电脑管家、手游助手、QQ 浏览器、雷电模拟器等）→ 手机微信扫码；
2. 扫码成功后自动保存账号，可在控制台配置账号独立代理、保活、同步到青龙 / 呆呆 / Arcadia 面板的 `YYB_SERVER`；
3. 面板脚本读取 `YYB_SERVER` 后调用取码接口：

```bash
# YYB_SERVER 示例（每行一个账号）
http://yyb-go:8000@1
http://yyb-go:8000@账号OpenID

# 获取小程序 wx.login code
curl -X POST http://yyb-go:8000/wxapp/getCode \
  -H 'Content-Type: application/json' \
  -d '{"ref":"1","app_id":"wx0000000000000000"}'
```

公众号 / H5 网页授权请使用 `POST /wx/h5code` 或 `POST /wx/oauth`，**不要**把网站或公众号 AppID 传给 `/wxapp/getCode`。

## 常见问题

| 现象 | 处理 |
| --- | --- |
| 应用宝扫码仍提示 `应用宝授权回调失败（HTTP 403）` | 确认镜像版本 ≥ `0.3.23`（`v0.3.23` / `latest` / `main`）；仍失败时提交 `docker logs yyb-go-enhanced --tail=100` 的脱敏日志 |
| 登录后立刻跳回登录页 | 用 HTTP 访问却开启了 `YYB_COOKIE_SECURE=true`，改回 `false` 或配置 HTTPS |
| SQLite 报 `permission denied` / `unable to open database file` | `data/db` 等挂载目录属主需为容器内 `yyb` 用户，见上方初始化命令 |
| 更新镜像后页面还是旧版 | 不要整目录覆盖挂载 `resource/`，只挂载 `db`、`avatars`、`qr` 三个子目录 |
| 修改环境变量没生效 | 环境变量只在启动时读取，`docker compose up -d` 重建容器后生效 |
| 青龙脚本连不上 `yyb-go:8000` | 确认 YYB 与青龙在同一 Docker 网络，或使用实际可达的宿主机 IP / `extra_hosts` |
| 触发 `-12030` / `-13000` 或取码返回 `429` | 微信侧风控或本地熔断/限速生效，停跑高频脚本并静置，详见 [授权稳定性](docs/authorization-stability.md) |

更多排障与功能说明沿用仓库 `docs/` 下的文档索引：[docs/README.md](docs/README.md)。

## 维护自己的 fork

分支模型与发版流程见 [docs/fork-maintenance.md](docs/fork-maintenance.md)，常用命令：

```bash
# 功能开发
git checkout develop && git checkout -b feature/xxx
go test ./...
git checkout develop && git merge --no-ff feature/xxx && git push origin develop

# 合并上游新功能
bash scripts/sync-upstream.sh

# 发版（示例）
# 1. 从 develop 切 release/x.y.z，改 VERSION、Dockerfile 两处 ARG VERSION、internal/version/version.go、CHANGELOG.md
# 2. 合并到 main 并打 tag：git tag -a vX.Y.Z -m "vX.Y.Z" && git push origin main --follow-tags
# 3. 把 release 分支合回 develop
```

推送 `main` / `develop` / `v*` 标签后，GitHub Actions 会自动构建并推送多架构镜像到 `ghcr.io/zhangmiaochen/yyb-go-enhanced`。

## 风险提示与来源

- 本项目涉及微信 / 应用宝 / 电脑管家等第三方客户端的协议交互，使用可能违反相关平台服务条款，并存在风控、授权吊销或账号受限的风险；请仅用于**本人合法拥有或已获授权**的账号与自托管学习研究场景，风险自负。
- 请勿将控制台暴露在无鉴权的公网环境；公网或跨机部署务必开启 HTTPS、`YYB_COOKIE_SECURE=true` 与高强度 `YYB_PROTOCOL_TOKEN`，不要提交 `.env`、数据库、代理密钥、OpenID 或微信凭据。
- 本项目为免费开源项目，未授权任何商业化运营或收费托管。
- 上游来源：[525815266/YYB-Go-Enhanced](https://github.com/525815266/YYB-Go-Enhanced)，其基于 [SuperNaiBA/YYB_GO](https://github.com/SuperNaiBA/YYB_GO) 整理增强；完整变更记录见 [CHANGELOG.md](CHANGELOG.md)，问题反馈见 [Issues](https://github.com/zhangmiaochen/YYB-Go-Enhanced/issues)。

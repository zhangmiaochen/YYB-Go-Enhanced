# YYB-Go-Enhanced（Fork 维护版）

[![Version](https://img.shields.io/badge/version-v0.3.33-c51a63?style=flat-square)](CHANGELOG.md)
[![Docker 构建](https://img.shields.io/github/actions/workflow/status/zhangmiaochen/YYB-Go-Enhanced/docker-publish.yml?branch=main&style=flat-square&logo=docker&label=docker)](https://github.com/zhangmiaochen/YYB-Go-Enhanced/actions/workflows/docker-publish.yml)
[![Release 构建](https://img.shields.io/github/actions/workflow/status/zhangmiaochen/YYB-Go-Enhanced/release.yml?branch=main&style=flat-square&label=release)](https://github.com/zhangmiaochen/YYB-Go-Enhanced/actions/workflows/release.yml)
[![Go 版本](https://img.shields.io/github/go-mod/go-version/zhangmiaochen/YYB-Go-Enhanced?style=flat-square&logo=go)](go.mod)
[![Docker 镜像](https://img.shields.io/badge/ghcr.io-zhangmiaochen%2Fyyb--go--enhanced-2496ED?style=flat-square&logo=docker&logoColor=white)](https://github.com/zhangmiaochen/YYB-Go-Enhanced/pkgs/container/yyb-go-enhanced)

这是 [525815266/YYB-Go-Enhanced](https://github.com/525815266/YYB-Go-Enhanced) 的个人 fork 维护版：
保留原版的全部能力，并修复应用宝扫码回调 `HTTP 403`，同时持续合并上游新功能。

- 镜像：`ghcr.io/zhangmiaochen/yyb-go-enhanced`（`linux/amd64` + `linux/arm64`）
- 当前版本：`v0.3.33`（已合并上游 `v0.3.30`，含应用宝设备画像与设备标识风控加固）
- 分支：`main`（稳定版 / 默认分支）、`develop`（集成分支）
- 维护说明：[docs/fork-maintenance.md](docs/fork-maintenance.md)

## 本 fork 改了什么

本 fork 的定位是**跟随上游 + 保留自己的发布与维护配置**，目前基于上游 `v0.3.30`：

### 1. 已同步的上游能力（v0.3.23 – v0.3.30）

- **应用宝设备标识与订阅守护**：
  - 每个应用宝账号独立签发真实 PC 型 `qimei36`（snowflake `cpt=1`，类型段 `3000`），旧共享 / 派生 / 非 PC 值自动迁移；更新重扫时不再复用失效账号、跨渠道或刚触发过 403 的旧设备（v0.3.26 / v0.3.27）；
  - 应用宝 / 手游助手常驻 `wss` subscribe 订阅连接：`{"guid","type":1,"qimei36"}` 登记、默认 300s 周期心跳与设备属性上报、启动与每 30s 对账、断线重连、无网启动自愈、孤儿订阅清理、代理切换刷新（v0.3.23 / v0.3.25）；
  - 应用宝 `pcyyb_oauth` 回调 403 问题由订阅长连接 + PC 型设备标识机制解决，真实网关 200/403 联调测试在 `internal/qr/appstore_live_test.go`；回调仅将明确的 HTTP 403 / `-107` 判为设备拒绝（v0.3.29）。
- **公众号 H5 授权**：`/wx/h5code`、`/wxapp/getH5Code`、`/wx/oauth` 支持 A8Key 回退（`snsapi_userinfo` / `snsapi_base`）、`http://` 回调地址、复用账号代理与 Windows 微信 UA，新增 `POST /wxapp/OAuthAuthorize` 与 `GET/POST /wxapp/accounts`；新增 `YYB_H5_A8KEY_FALLBACK`、`YYB_H5_PREFER_NON_APPSTORE` 开关。
- **账号状态与续期（v0.3.29）**：控制台分开显示「续期异常」与「协议异常」，熔断冷却后显示「待验证」；后台续期首次失败满 30 分钟后再次失败按通知设置提醒；多渠道 `fleet_warnings`、逐渠道 `protocol_health` / `renewal_health`；本机管理员 `-list-admin-users`。
- **控制台与其他**：心跳周期进度条、运行参数页订阅心跳配置与在线订阅状态；按账号 ID 精确删除渠道、重扫更新静态代理（v0.3.30 补齐失效账号安全删除）；原生 keepalive 失败进入统一续期健康与提醒；可选跨域配置 `YYB_CORS_ALLOW_ORIGINS`；合并青龙脚本 `幸运星.py`、`MCYP.js`。

> 历史说明：fork 的 `v0.3.23` 初版曾自带一套会话级 `appstore_subscribe.go` 修复 403；合并上游 `v0.3.23` 后订阅 / 会话层统一为上游双通道订阅守护实现，后续版本均直接跟随上游。

### 2. Fork 风控加固（v0.3.31 – v0.3.33）

- 应用宝设备画像改为**整机模板**成套生成（CPU/主板/BIOS/内存/磁盘/GPU/系统匹配），不再把独立随机池拼出不可能组合；
- 订阅 `type=5` 心跳属性帧与 snowflake 注册画像共用同一份设备数据，CPU、内存、磁盘、系统、安装时间完全一致；
- 网卡 MAC 使用真实 OUI、系统 UUID 与 SMBIOS UUID 同源、卷 GUID 使用标准格式，事件/启动时间线落在系统安装之后；
- 主机名按 guid 随机生成，扩大组合熵；签发请求代理配置非法时直接报错，不静默直连；校验 snowflake 返回的 guid 回显。
- v0.3.32 进一步加固：
  - GPU 与 CPU/平台绑定（无核显 CPU 只配独显，UHD 770/Raphael 核显只配对应平台，核显子系统厂商跟随主板）；修正 `i5-14600KF`/`i5-13400` CPUID；浏览器版本池去掉尚未发布的 159；画像时间线参照点改为当前自然月月初；
  - 设备 guid 改为纯随机 32 hex（真机 guid 非 UUIDv4），`yybClient-id` 由 guid 稳定派生 UUIDv4；
  - 回调与订阅握手按真机 CEF cookie jar 发送独立 Cookie 集：`yybClient-id`（纯 UUIDv4）、`guid`、`qimei36`、`pkgname`、`from_channel`、`appid`、`login_from`、`login_method`、`channel`、`wx_sdk_version`、`androws_version`、`logintype`、`openid`、`refreshtoken`、`nickname`、`head_img_url`、`scope`（实网探测证明网关只按分号解析独立 Cookie，逗号复合值不会被解析，详见 CHANGELOG v0.3.33）；
  - `EffectiveAppstoreQimei36` 不再兜底派生非 PC 型假值，缺失时回调明确报错、订阅对账跳过；签发拒绝旧共享黑名单值 `40c13e04...`。

> 说明：应用宝设备 `YYB_APPSTORE_QIMEI36` 覆盖项多账号共用同一台真实设备容易被关联，建议仅单账号或自有真实设备使用；留空则由服务按 guid 自动签发独立 PC 型设备标识。

### 3. Fork 自有配置

- **独立 Docker 镜像**：`ghcr.io/zhangmiaochen/yyb-go-enhanced`（`linux/amd64` + `linux/arm64`），推送 `main` / `develop` / `v*` 自动构建；
- **GitFlow**：`main` / `develop` / `feature/*` / `release/*` / `hotfix/*`；
- **上游同步**：`bash scripts/sync-upstream.sh` 一键合并 `upstream/main` 到 `develop`，流程与冲突处理见 [docs/fork-maintenance.md](docs/fork-maintenance.md)；
- **独立 README 与维护文档**（本文件、`docs/fork-maintenance.md`）。

> 应用内「检查更新」默认查询原版仓库，仅作为**上游有新版本**的提醒；不要用原版二进制/镜像直接覆盖本 fork 的运行实例，请先合并上游，再由 fork 的 CI 发版。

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
| `latest`、`main` | 当前 `main` 分支构建（当前为 `v0.3.33`） |
| `0.3.33`、`v0.3.33` | 固定版本，推荐生产环境使用 |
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
| `YYB_APPSTORE_PING_INTERVAL` / `YYB_APPSTORE_PING_TIMEOUT` | `300s` / `15s` | 应用宝 / 手游助手订阅心跳周期（10s~300s）与 Pong 等待超时（3s~120s），也可在控制台运行参数中热调 |
| `YYB_APPSTORE_QIMEI36` | 空 | 可选：自定义应用宝渠道真实 PC 型 `qimei36`（需类型段 `3000`），留空自动按账号签发 |
| `YYB_H5_A8KEY_FALLBACK` / `YYB_H5_PREFER_NON_APPSTORE` | `true` / `true` | H5 授权 A8Key 回退开关；多渠道编队存在其他存活渠道时优先分流保护应用宝主号 |
| `YYB_CORS_ALLOW_ORIGINS` | 空 | 可选：为 `/wx/*`、`/wxapp/*`、`/health` 开启跨域与 OPTIONS 预检的 Origin 白名单，默认关闭 |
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
| 应用宝扫码仍提示 `应用宝授权回调失败（HTTP 403）` | 确认镜像版本 ≥ `0.3.33`（含上游 `v0.3.24`–`v0.3.30` 设备 qimei36 实签、失效设备防护与 fork 画像/设备标识风控加固，`latest` / `main`）；仍失败时提交 `docker logs yyb-go-enhanced --tail=100` 的脱敏日志 |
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

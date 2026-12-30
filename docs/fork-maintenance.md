# Fork 维护手册（zhangmiaochen/YYB-Go-Enhanced）

本仓库是 [525815266/YYB-Go-Enhanced](https://github.com/525815266/YYB-Go-Enhanced) 的 fork，
定位是**持续同步上游新功能，同时维护自己的镜像构建、分支流程与文档**。

- 当前版本：`v0.3.33`（= 上游 `v0.3.30` + fork 风控加固与配置）
- 上游自 `v0.3.23` 起包含应用宝 / 手游助手订阅长连接与心跳保活实现，`v0.3.24`–`v0.3.30`
  继续补齐应用宝设备 `qimei36` 实签、失效设备复用防护、订阅对账、续期异常提醒、失效账号删除等；fork 跟随上游。
- fork 在 `internal/qr/qimei_profile.go`、`appstore_attribute.go`、`appstore_device.go` 做了应用宝设备画像风控加固
  （整机模板、属性帧与注册画像同源、OUI/UUID/时间线一致、代理失败关闭、guid 回显校验），合并上游时需保留这些改动。
- fork `v0.3.23` 初版自带的 `internal/qr/appstore_subscribe.go` 会话级订阅实现已在 `v0.3.24`
  合并上游时移除，统一使用上游 `internal/qr/appstore_subscription.go` 的双通道订阅守护实现。

## 1. 远程仓库

| 名称 | 地址 | 用途 |
|---|---|---|
| `origin` | `https://github.com/zhangmiaochen/YYB-Go-Enhanced.git` | 自己的 fork，日常 push |
| `upstream` | `https://github.com/525815266/YYB-Go-Enhanced.git` | 原版仓库，只 fetch / 合并新功能 |

首次配置（新机器）：

```bash
git remote add upstream https://github.com/525815266/YYB-Go-Enhanced.git
git fetch upstream --no-tags
```

> fork 与上游可能发布同名版本（例如两边都发过 `v0.3.23`），所以**不要**对 upstream 用
> `git fetch --tags`（会出现 `would clobber existing tag` 警告）；只需要 `upstream/main` 分支即可。

## 2. Fork 自有内容（合并时不要被上游覆盖）

| 文件 | 说明 |
|---|---|
| `README.md` | fork 专用 README |
| `docs/fork-maintenance.md` | 本维护手册 |
| `scripts/sync-upstream.sh` | 上游同步脚本 |
| `.github/workflows/docker-publish.yml` | 支持 `develop` 分支触发；`latest` 只由 `main` / tag 更新 |
| `compose.yaml` | 默认镜像指向 `ghcr.io/zhangmiaochen/yyb-go-enhanced` |
| `Dockerfile` | 仅顶部多架构注释为 fork 新增，构建逻辑与上游一致 |
| `CHANGELOG.md` | fork 版本条目在最上面（含上游对应版本说明） |
| `VERSION` / `internal/version/version.go` / Dockerfile `ARG VERSION` | fork 版本号 |
| `internal/qr/qimei_profile.go` | 应用宝设备画像整机模板（CPU/主板/磁盘/系统一致性、OUI/UUID/时间线） |
| `internal/qr/appstore_attribute.go` | 订阅 type=5 属性帧复用 `buildAppstoreQimeiProfileData(guid)`，与注册画像同源 |
| `internal/qr/appstore_device.go` | 签发请求前校验代理配置（失败关闭不静默直连）；设备 guid 纯随机 32 hex |
| `internal/qr/appstore_identity.go` | 真机 CEF cookie jar（独立 yybClient-id/guid/qimei36 等字段）、稳定 UUIDv4 client id、不再派生非 PC 假 qimei |
| `internal/qr/qimei_risk_test.go` | fork 风控加固回归测试 |

除以上文件外，`internal/`、`cmd/`、`resource/`、`docs/` 其余内容都直接跟随上游，**尽量不要在
这些路径堆积 fork 专属改动**，否则下次同步上游会反复冲突。

## 3. 分支模型（GitFlow）

```
main      ──●──────────────●─────────  稳定版，每次合并/Tag 都自动构建多架构镜像
              \            /
release/0.3.33 ●──●──────●           发布分支：版本号、CHANGELOG、fork 文档/配置
                \        /
develop   ──●────●──●───●──────────    集成分支，新功能与上游同步先合到这里
              \  /
feature/*  ───●─●                      单个功能/修复
```

本地 git-flow 配置（已在本仓库 `.git/config` 写好，换机器时执行一次）：

```bash
git config gitflow.branch.master main
git config gitflow.branch.develop develop
git config gitflow.prefix.feature feature/
git config gitflow.prefix.release release/
git config gitflow.prefix.hotfix hotfix/
git config gitflow.prefix.support support/
git config gitflow.prefix.versiontag ''
```

### 日常开发

```bash
git checkout develop && git pull
git checkout -b feature/xxx

go test ./...
git add -A && git commit -m "feat: xxx"
git push -u origin feature/xxx

git checkout develop && git merge --no-ff feature/xxx
git push origin develop               # 触发 docker-publish，生成 :develop 镜像
```

### 发版

```bash
git checkout -b release/0.3.34 develop
# 改 VERSION、Dockerfile 两处 ARG VERSION、internal/version/version.go、CHANGELOG.md
# 同步更新 README 中的版本号与镜像标签
go test ./...
git commit -am "Release v0.3.34"
git checkout main && git merge --no-ff release/0.3.34
git tag -a v0.3.34 -m "v0.3.34"
git push origin main --follow-tags    # 触发镜像 + 多平台二进制 + GitHub Release
git checkout develop && git merge --no-ff release/0.3.34 && git push origin develop
git branch -d release/0.3.34
```

### 紧急修复

```bash
git checkout -b hotfix/xxx main
# 修复、测试、提交
git checkout main && git merge --no-ff hotfix/xxx
git tag -a v0.3.35 -m "hotfix"
git push origin main --follow-tags
git checkout develop && git merge --no-ff hotfix/xxx && git push origin develop
```

**版本号约定**：fork 版本号要大于已合并的上游版本号（例如上游 `v0.3.30` → fork 发 `v0.3.31`/`v0.3.32`）；
fork tag 只保留在 `origin`，不要抓取上游同名 tag。上游后续发布新版本时，合并后再在下一步发 fork 的版本号。

## 4. 自动构建 Docker（跨平台）

工作流：`.github/workflows/docker-publish.yml`，镜像地址 `ghcr.io/zhangmiaochen/yyb-go-enhanced`。

| 触发 | 镜像 Tag |
|---|---|
| push `develop` | `:develop`、`:sha-xxxxxxx` |
| push `main` | `:main`、`:latest`、`:0.3.33`、`:v0.3.33`（若尚无该版本 tag）、`:sha-xxxxxxx` |
| push tag `v*` | `:0.3.33`、`:v0.3.33`、`:latest`、`:sha-xxxxxxx` |
| 手动 workflow_dispatch | 自定义 `image_tag`，可选同时更新 `latest` |

- 架构：`linux/amd64` + `linux/arm64`（buildx + QEMU；构建阶段固定在 `$BUILDPLATFORM`，
  用 `TARGETOS/TARGETARCH` 交叉编译，运行阶段为对应架构 Alpine）。
- `Dockerfile` 构建阶段执行 `go test ./...`，测试不过不会推送。发版时同时改 `VERSION`、
  `internal/version/version.go` 和 Dockerfile 两处 `ARG VERSION`（`internal/version` 的测试会校验一致）。
- 拉取/启动：

```bash
docker pull ghcr.io/zhangmiaochen/yyb-go-enhanced:latest
docker compose up -d --no-build          # compose.yaml 默认已指向 fork 镜像
```

- 本地多架构构建：

```bash
docker build -t yyb-go:local .
docker buildx build --platform linux/amd64,linux/arm64 \
  -t ghcr.io/zhangmiaochen/yyb-go-enhanced:local --push .
```

## 5. 合并上游新版本

```bash
bash scripts/sync-upstream.sh
```

脚本流程：`git fetch upstream --no-tags` → 从 `develop` 切 `sync/upstream-<时间>` →
`git merge --no-ff upstream/main` → 无冲突时自动 `go test ./...`；有冲突时列出提示。
解决冲突并测试通过后按输出提示合回 `develop`，推送后 CI 构建 `:develop` 镜像。

手工等价命令：

```bash
git fetch upstream --no-tags
git checkout develop && git checkout -b sync/upstream-$(date +%Y%m%d)
git merge --no-ff upstream/main
# 解决冲突后
go test ./...
git checkout develop && git merge --no-ff sync/upstream-YYYYMMDD && git push origin develop
```

### 冲突处理原则

| 文件 | 处理策略 |
|---|---|
| `internal/**`、`cmd/**`、`resource/**`、`docs/*.md`（除本手册） | **以 `--theirs`（上游）为准**；例外：`internal/qr/qimei_profile.go`、`appstore_attribute.go`、`appstore_device.go` 含 fork 风控加固（画像整机模板/属性帧同源/代理失败关闭），冲突时保留 fork 逻辑并合入上游新字段 |
| `CHANGELOG.md` | 新建一个 fork 版本小节放最上面，汇总上游该版本更新 + fork 说明；保留下方历史条目 |
| `VERSION` / `Dockerfile` / `internal/version/version.go` | 取上游版本后 +1 作为 fork 发版号（Dockerfile 保留顶部 fork 注释，两处 `ARG VERSION` 同步改） |
| `.github/workflows/docker-publish.yml` | 保留 fork 版本（`develop` 触发、`latest` 只给 `main`） |
| `compose.yaml` / `README.md` / `scripts/sync-upstream.sh` / `docs/fork-maintenance.md` | fork 自有文件，若上游改动同一文件则手工合并并保留 fork 内容 |

> 经验：合并上游时如果某个上游功能与 fork 之前的改动重叠，优先**采用上游实现**（通常更完整且
> 带真实网关测试），把 fork 定制收敛到上表的自有文件里；不要在 `internal/` 里维护第二套实现。

### 合并后的验收

1. `go test ./...` 全绿；
2. 关注上游新增测试，例如：
   - `go test ./internal/qr -run 'TestAppstore|TestSubscription|TestGameAssist'`
   - `go test ./internal/httpapi -run 'Subscription|H5|OAuth'`
3. 可选真实网关联调（默认跳过的测试）：`YYB_LIVE_APPSTORE=1 go test ./internal/qr -run TestLiveAppstoreSubscription -v`；
4. 部署 `:develop` 镜像实际扫一次码，确认无 `应用宝授权回调失败（HTTP 403）`；
5. 按第 3 节流程发版到 `main`。

> 应用内「检查更新」默认查询上游仓库，可作为“上游有新版本”的提醒。
> 合并上游后由 fork 的 CI 重新发版，不要直接用原版二进制/镜像覆盖 fork 运行实例。

### 回滚

- 合并 upstream 后 `develop` 出现回归：`git revert -m 1 <merge-commit>`（仅个人 fork 且确认无协作者时也可 reset 后强推）。
- 已发布镜像有问题：将 `main` 回退到上一个 `v*` 标签重新推送，或临时改用 `ghcr.io/zhangmiaochen/yyb-go-enhanced:<旧版本>`。

# Fork 维护手册（zhangmiaochen/YYB-Go-Enhanced）

本仓库是 [525815266/YYB-Go-Enhanced](https://github.com/525815266/YYB-Go-Enhanced) 的 fork，
在 v0.3.22 基础上修复了应用宝扫码回调 403（`pcyyb_oauth` 需要 guid 对应的 wss subscribe 长连接保持在线），
并配置了 GitFlow、多架构 Docker 自动构建和上游同步流程。

## 1. 远程仓库

| 名称 | 地址 | 用途 |
|---|---|---|
| `origin` | `https://github.com/zhangmiaochen/YYB-Go-Enhanced.git` | 自己的 fork，日常 push |
| `upstream` | `https://github.com/525815266/YYB-Go-Enhanced.git` | 原版仓库，只 fetch / 合并新功能 |

首次配置（新机器）：

```bash
git remote add upstream https://github.com/525815266/YYB-Go-Enhanced.git
git fetch upstream --tags
```

## 2. 分支模型（GitFlow）

```
main      ──●──────────────●─────────  稳定版，每次合并/Tag 都自动构建多架构镜像
              \            /
release/0.3.23 ●──●──────●           发布分支：只改 VERSION / CHANGELOG / Dockerfile
                \        /
develop   ──●────●──●───●──────────    集成分支，新功能先合到这里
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
# 1. 从 develop 切功能分支
git checkout develop && git pull
git checkout -b feature/xxx

# 2. 开发 + 测试 + 提交
go test ./...
git add -A && git commit -m "feat: xxx"
git push -u origin feature/xxx        # 远端备份，可在 GitHub 开 PR 合到 develop

# 3. 合并进 develop（本地直合或 PR 合并）
git checkout develop && git merge --no-ff feature/xxx
git push origin develop               # 触发 docker-publish，生成 :develop 镜像
```

### 发版

```bash
git checkout -b release/0.3.24 develop
# 改 VERSION、Dockerfile 两处 ARG VERSION、internal/version/version.go、CHANGELOG.md
go test ./...
git commit -am "Release v0.3.24"
git checkout main && git merge --no-ff release/0.3.24
git tag -a v0.3.24 -m "v0.3.24"
git push origin main --follow-tags    # 触发镜像 + 多平台二进制 + GitHub Release
git checkout develop && git merge --no-ff release/0.3.24 && git push origin develop
git branch -d release/0.3.24
```

### 紧急修复

```bash
git checkout -b hotfix/xxx main
# 修复、测试、提交
git checkout main && git merge --no-ff hotfix/xxx
git tag -a v0.3.24-1 -m "hotfix"
git push origin main --follow-tags
git checkout develop && git merge --no-ff hotfix/xxx && git push origin develop
```

## 3. 自动构建 Docker（跨平台）

工作流：`.github/workflows/docker-publish.yml`，镜像地址 `ghcr.io/zhangmiaochen/yyb-go-enhanced`。

| 触发 | 镜像 Tag |
|---|---|
| push `develop` | `:develop`、`:sha-xxxxxxx` |
| push `main` | `:main`、`:latest`、`:0.3.23`、`:v0.3.23`（若尚无该版本 tag）、`:sha-xxxxxxx` |
| push tag `v*` | `:0.3.23`、`:v0.3.23`、`:latest`（非预发布）、`:sha-xxxxxxx` |
| 手动 workflow_dispatch | 自定义 `image_tag`，可选同时更新 `latest` |

- 架构：`linux/amd64` + `linux/arm64`（buildx + QEMU，构建阶段在 `$BUILDPLATFORM` 上用
  `TARGETOS/TARGETARCH` 交叉编译，运行阶段为对应架构 Alpine）。
- `Dockerfile` 构建阶段会执行 `go test ./...`，测试不过镜像不会推送；版本号来自
  `--build-arg VERSION`，本地直接 `docker build .` 时回落到文件内的 `ARG VERSION=0.3.23`，
  发版时记得同时改 `VERSION`、`internal/version/version.go` 和 Dockerfile 两处 `ARG VERSION`。
- 首次推送后 GitHub Packages 默认是私有：需要匿名拉取时到
  `GitHub → 个人头像 → Packages → yyb-go-enhanced → Package settings` 将可见性改为 Public；
  仓库 `Settings → Actions → General` 确认 Workflow permissions 允许 `Read and write`（工作流已声明 `packages: write`）。
- 拉取/启动：

```bash
docker pull ghcr.io/zhangmiaochen/yyb-go-enhanced:latest
docker compose up -d --no-build          # compose.yaml 默认已指向 fork 镜像
```

- 本地自己构建（不依赖 Actions）：

```bash
# 本机架构
docker build -t yyb-go:local .
# 多架构并推送到自己的仓库（本地需 docker buildx + qemu）
docker buildx build --platform linux/amd64,linux/arm64 \
  -t ghcr.io/zhangmiaochen/yyb-go-enhanced:local --push .
```

## 4. 合并原版的新功能

原版一天可能发多个版本，推荐每周或收到 issue 更新提醒时同步一次。

```bash
bash scripts/sync-upstream.sh
```

脚本做的事：`git fetch upstream --tags` → 从 `develop` 切 `sync/upstream-<时间>` →
`git merge --no-ff upstream/main` → 无冲突则自动 `go test ./...`，有冲突则给出提示。
合并完成后按输出提示把 sync 分支合回 `develop`，推送后 CI 会构建 `:develop` 镜像。

手工等价命令：

```bash
git fetch upstream --tags
git checkout develop && git checkout -b sync/upstream-$(date +%Y%m%d)
git merge --no-ff upstream/main
# 解决冲突后
go test ./...
git checkout develop && git merge --no-ff sync/upstream-YYYYMMDD && git push origin develop
```

### 冲突高发文件与处理原则

| 文件 | fork 的改动 | 合并策略 |
|---|---|---|
| `internal/qr/appstore_subscribe.go` | 新增的 subscribe 长连接池 | 上游一般没有此文件，整文件保留 |
| `internal/qr/appstore_device.go` | `resolveAppstoreDevice` 只生成 guid/qimei，不再一次性 ping | 保留 fork 版本；若上游改了设备字段，把新字段补进这里 |
| `internal/qr/qr.go` | `Session.sub` / `Session.Close`、`CreateSession` 和 `GetLoginBufferFromCodeForProductDevice` 里 `acquireSubscription`、`exchangeAppstore` 的 `waitOnline` | 上游新逻辑照收，再把这几处钩子补回去（编译器和测试会提醒） |
| `internal/httpapi/quick_login.go` | `quickLoginSession.release`、`defer session.Release()`、`pruneQuickSessions` 释放 | 保留字段与释放逻辑 |
| `internal/httpapi/app.go` | `dropQRSession` / `pruneQR` 中调用 `login.Session.Close()` | 保留两处 Close |
| `VERSION` / `Dockerfile` / `internal/version/version.go` | fork 版本号 | 取上游更高版本号，再按 fork 节奏 +1 |
| `CHANGELOG.md` | fork 条目 | 两边都留，fork 条目放最上面 |
| `.github/workflows/docker-publish.yml` | 支持 `develop` 分支、`latest` 只给 main | 保留 fork 逻辑 |

合并后的验收：

1. `go test ./...` 全绿，尤其 `go test ./internal/qr -run 'TestAppstore'`；
2. 用真实账号走一次应用宝扫码，确认不出现 `应用宝授权回调失败（HTTP 403）`；
3. 让 `develop` 的 CI 构建通过后再发版到 `main`。

> 应用内「检查更新」默认查询的是原版仓库，可作为“上游有新版本”的提醒。
> 不要用原版二进制/镜像直接覆盖 fork 的运行实例（原版不含订阅长连接修复），
> 应该先按上面的流程把上游改动合进来，再由 fork 的 CI 重新发版。

### 回滚

- 合并 upstream 后 `develop` 出现回归：`git revert -m 1 <merge-commit>`，或直接 `git checkout develop && git reset --hard <上一个提交>` 后强推（仅个人 fork 且确认无协作者时）。
- 已发布镜像有问题：把 `main` 回退到上一个 `v*` 标签重新推送，或直接用 `ghcr.io/zhangmiaochen/yyb-go-enhanced:<旧版本>` 启动。

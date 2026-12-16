#!/usr/bin/env bash
# 将上游 525815266/YYB-Go-Enhanced 的新提交合并到本 fork 的 develop。
# 用法：bash scripts/sync-upstream.sh
set -euo pipefail

cd "$(dirname "$0")/.."

UPSTREAM_REMOTE="${UPSTREAM_REMOTE:-upstream}"
UPSTREAM_BRANCH="${UPSTREAM_BRANCH:-upstream/main}"

if ! git remote get-url "$UPSTREAM_REMOTE" >/dev/null 2>&1; then
  git remote add "$UPSTREAM_REMOTE" https://github.com/525815266/YYB-Go-Enhanced.git
fi

git fetch "$UPSTREAM_REMOTE" --tags --prune
git fetch origin --prune

if git merge-base --is-ancestor "$UPSTREAM_BRANCH" develop; then
  echo "develop 已包含 $UPSTREAM_BRANCH，无需合并。"
  exit 0
fi

branch="sync/upstream-$(date +%Y%m%d-%H%M%S)"
git checkout develop
git checkout -b "$branch"

echo "== 上游新增提交 =="
git log --oneline develop.."$UPSTREAM_BRANCH"

if git merge --no-ff "$UPSTREAM_BRANCH" -m "Merge upstream $UPSTREAM_REMOTE into develop"; then
  echo "== 合并完成，开始跑测试 =="
  go test ./...
  echo "合并分支 $branch 已就绪：检查后合并回 develop 并推送。"
  echo "  git checkout develop && git merge --no-ff $branch && git push origin develop"
else
  cat <<'EOF'
存在冲突，按以下顺序处理：
  1. git status 查看冲突文件；
  2. 重点冲突文件（保留上游新逻辑，同时保留 fork 的订阅长连接钩子）：
     - internal/qr/qr.go              : Session.sub / Session.Close / acquireSubscription 调用点
     - internal/httpapi/quick_login.go: quickLoginSession.release + handleQuickLogin 的 defer Release
     - internal/httpapi/app.go        : dropQRSession / pruneQR 中调用 Session.Close()
     - internal/qr/appstore_subscribe.go : fork 新增文件，上游通常不会改
     - VERSION / Dockerfile / CHANGELOG.md / .github/workflows/docker-publish.yml
  3. git add <已解决文件> && git commit（不要 merge --abort 掉上游改动）
  4. go test ./... 全绿后合并回 develop。
EOF
  exit 1
fi

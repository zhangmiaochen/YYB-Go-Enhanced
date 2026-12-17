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

# 不拉取上游 tag：fork 与上游可能发布同名版本（例如 v0.3.23），只同步分支即可。
git fetch "$UPSTREAM_REMOTE" --no-tags --prune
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
存在冲突，按以下顺序处理（详见 docs/fork-maintenance.md）：
  1. git status 查看冲突文件；
  2. 冲突处理原则：
     - internal/**、cmd/**、resource/**、docs/*.md（除 fork-maintenance.md）：以上游为准
       git checkout --theirs <文件> && git add <文件>
     - CHANGELOG.md：新建 fork 版本小节放最上面，汇总上游更新 + fork 说明
     - VERSION / Dockerfile / internal/version/version.go：取上游版本 +1 作为 fork 发版号
     - .github/workflows/docker-publish.yml / compose.yaml / README.md /
       scripts/sync-upstream.sh / docs/fork-maintenance.md：保留 fork 内容
     - 若上游改动与 fork 定制重叠，优先采用上游实现，不要维护第二套 internal 实现
  3. git add <已解决文件> && git commit（不要 merge --abort 掉上游改动）
  4. go test ./... 全绿后合并回 develop。
EOF
  exit 1
fi

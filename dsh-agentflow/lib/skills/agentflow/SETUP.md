# agentflow Setup Guide

> Canonical public mirror: https://hub.stifer.xyz/agentflow-setup.md  
> **Default install = download Release (no Go, no git clone).**  
> Updated: 2026-12-19 · Release **v0.3.1**

## 概述

agentflow 本地侧是 **三件套**（缺一不可）：

| 组件 | 作用 |
|------|------|
| **Skill** `~/.claude/skills/agentflow/` | `/agentflow`、flows、hooks（含 MCP GATE） |
| **MCP 二进制** + Host stdio | `mcp__agentflow__*` 工具 |
| **Sticky hooks** | `/agentflow on` 跨轮注入规则 |

**本地 MCP 服务器 = Go 二进制 `agentflow stdio`（预编译下载）。**  
不要再走 `agent-company` + Node `agentflow-mcp.mjs` 主路径（已废弃）。

## v0.3.1 共享数据库与评审归档

多个客户端共用同一份 SQLite 数据库时，如果还有旧版进程，请先给每个新版 MCP 服务设置 `AGENTFLOW_INLINE_REVIEWS=1`，让旧版也能读取新增的评审内容。所有客户端升级后，可移除此设置，启用超过 100 KiB 的评审差异压缩和去重。

运行 `agentflow archive-reviews source.db snapshot.db` 可将历史数据导出到一个新文件。目标文件须位于支持硬链接的文件系统。导出的快照仅供 v0.3.1 及以上版本使用。若要用快照替换工作库，先停止所有写入，再导出、核对并统一切换各客户端的 `AGENTFLOW_DB_PATH`。

## 验收三层（不要混）

| 层 | 检查 | 通过才算 |
|----|------|----------|
| 配置 | Claude/Codex 配置中都有 agentflow | 仅「写过配置」 |
| 进程/UI | `/mcp` 与 `codex mcp list` 列出 agentflow 且 **非 failed** | 用户侧必过 |
| **会话工具** | 模型本轮能调用 `mcp__agentflow__flow_ping` | **唯一业务验收** |

`claude mcp list` Connected、`codex mcp list` enabled、`agentflow:on` statusline、Bash 调 stdio 写库 —— **都不算会话工具已加载**。

MCP 未通过时：agent 必须停并让用户修 MCP，**禁止** JSON-RPC / sqlite 旁路继续 goal。

## 推荐安装：一键下载（macOS / Linux）

需要：`curl`、`tar`、Node 18+（hooks）、Python 3.8+（行为树 sidecar，纯标准库无 pip 依赖）。**不需要 Go / git。**

```bash
curl -fsSL https://raw.githubusercontent.com/toustifer/agentflow/master/scripts/install.sh | bash
```

指定版本 / 自动写入 MCP 配置：

```bash
curl -fsSL https://raw.githubusercontent.com/toustifer/agentflow/master/scripts/install.sh \
  | VERSION=v0.3.1 bash -s -- --write-config --write-codex-config
```

脚本会：

1. 下载 `skill.tgz` + 本机 arch 的预编译二进制（GitHub Release）  
2. 安装到 `~/.claude/skills/agentflow/`（含 `bin/agentflow`）  
3. 校验 `MCP GATE` 存在  
4. `--write-config` 写入 Claude，`--write-codex-config` 通过 Codex CLI 写入同一个二进制
5. 打印 sticky hooks 片段

然后：

1. 若未用写入参数：按脚本输出分别注册 Claude 与 Codex
2. 把 sticky hooks 合并进 `~/.claude/settings.json`（**不要整文件覆盖**）  
3. **完全退出并重启 Claude Code 和 Codex**
4. 按下方「验证」清单过一遍  

## Windows（PowerShell）

```powershell
irm https://raw.githubusercontent.com/toustifer/agentflow/master/scripts/install.ps1 | iex
# 或:
# $script = irm 'https://raw.githubusercontent.com/toustifer/agentflow/master/scripts/install.ps1'
# & ([scriptblock]::Create($script)) -Version 'v0.3.1' -WriteConfig -WriteCodexConfig
```

装到 `%USERPROFILE%\.claude\skills\agentflow\`，二进制为 `bin\agentflow.exe`。环境要求：PowerShell、Node 18+、Python 3.8+（纯标准库无 pip 依赖）。

## 手动下载（不用 install 脚本）

Release：https://github.com/toustifer/agentflow/releases/tag/v0.3.1

| 资产 | 用途 |
|------|------|
| `skill.tgz` | skill + hooks + flows（**必下**） |
| `agentflow-darwin-arm64` | Apple Silicon |
| `agentflow-darwin-amd64` | Intel Mac |
| `agentflow-linux-amd64` | Linux x64 |
| `agentflow-windows-amd64.exe` | Windows x64 |

```bash
VERSION=v0.3.1
BASE=https://github.com/toustifer/agentflow/releases/download/$VERSION
DEST=~/.claude/skills/agentflow
mkdir -p "$DEST/bin"
curl -fsSL "$BASE/skill.tgz" | tar -xz -C /tmp
rsync -a /tmp/agentflow/ "$DEST/"
# pick arch:
curl -fsSL "$BASE/agentflow-darwin-arm64" -o "$DEST/bin/agentflow"
chmod +x "$DEST/bin/agentflow"
```

`~/.claude.json`：

```json
{
  "mcpServers": {
    "agentflow": {
      "command": "/Users/YOU/.claude/skills/agentflow/bin/agentflow",
      "args": ["stdio"],
      "type": "stdio"
    }
  }
}
```

`~/.claude/settings.json` sticky（合并）：

```json
{
  "hooks": {
    "UserPromptSubmit": [
      {
        "hooks": [
          {
            "type": "command",
            "command": "node /Users/YOU/.claude/skills/agentflow/hooks/mode-inject.js",
            "timeout": 5
          }
        ]
      }
    ]
  },
  "statusLine": {
    "type": "command",
    "command": "node /Users/YOU/.claude/skills/agentflow/hooks/statusline.js",
    "refreshInterval": 5
  }
}
```

## 验证（全部过才算装好）

1. **完全退出并重启 Claude Code 和 Codex**
2. Claude `/mcp` → 有 `agentflow` 且 **不是 failed**
3. `codex mcp list` → `agentflow` 为 enabled
4. 两边的新会话都能调用 `mcp__agentflow__flow_ping`（**唯一业务验收**）
5. `grep -n "MCP GATE" ~/.claude/skills/agentflow/hooks/mode-lib.js` 有命中
6. `/agentflow on`；statusline 可出现 `MCP:cfg|missing|broken`
7. MCP 不可用时 agent **必须停**，禁止 Bash/JSON-RPC/sqlite 旁路

| Symptom | Fix |
|---------|-----|
| No `/agentflow` | skill 未装到 `~/.claude/skills/agentflow` |
| `/mcp` 无 agentflow / failed | 二进制路径错、缺 `args:["stdio"]`、需重启 |
| `MCP GATE` grep 无 | 仍是旧 skill；重跑 install 或下新 `skill.tgz` |
| 模型 Bash 调 stdio | **无效**；修 MCP，不要接受旁路 |

## 升级 / 版本检查

在 Claude 里：

```text
/agentflow update
```

会**同时**检查：

| 组件 | 查哪里 |
|------|--------|
| Skill | `~/.claude/skills/agentflow/VERSION` |
| MCP 二进制 | `agentflow version`（路径来自 `~/.claude.json` → `mcpServers.agentflow`） |
| 最新版 | GitHub `releases/latest` |
| 会话是否已加载新 MCP | `flow_ping` 的 `version` 字段（升级后需完全重启） |

落后或 skill/MCP 版本不一致时，脚本会打印同一 `VERSION=` 的一键安装命令。

CLI 等价：

```bash
node ~/.claude/skills/agentflow/hooks/version-check.js
# 或
node ~/.claude/skills/agentflow/hooks/mode-cli.js update
```

手动升级：

```bash
curl -fsSL https://raw.githubusercontent.com/toustifer/agentflow/master/scripts/install.sh \
  | VERSION=v0.3.1 bash -s -- --write-config --write-codex-config
```

然后**完全退出并重启 Claude Code 和 Codex**，再跑一次 `/agentflow update`。

## Sticky 使用

```text
/agentflow on
/agentflow status
/agentflow off
```

`agentflow:on` **只表示 mode 开了**，不表示 MCP 可用。

## 附录：开发者从源码构建（非默认）

仅当你要改引擎或无 Release 时：

```bash
git clone https://github.com/toustifer/agentflow.git && cd agentflow
bash scripts/sync-skill.sh
rsync -a skills/agentflow/ ~/.claude/skills/agentflow/
mkdir -p ~/.claude/skills/agentflow/bin
go build -o ~/.claude/skills/agentflow/bin/agentflow ./cmd/agentflow/
# 发布者：
# VERSION=v0.3.1 bash scripts/build-release.sh
# gh release create v0.3.1 dist/agentflow-* dist/skill.tgz
```

## Codex CLI（同一二进制）

推荐让安装器自动注册：

```bash
bash scripts/install.sh --write-config --write-codex-config
```

也可以手动注册或覆盖旧路径：

```bash
codex mcp add agentflow -- "$HOME/.claude/skills/agentflow/bin/agentflow" stdio
codex mcp list
```

Hub：https://hub.stifer.xyz/codex-setup.md

## DeepSeek Harness (DSH)（独立维护分支）

DSH 是 DeepSeek 的宿主，与 Claude/Codex 的差异在 **Skill 装载格式**（必须 frontmatter）与 **MCP 注册方式**（`cordis.patch.yml` + `@deepseek-ai/dsh-mcp-client`），同一 Go 二进制。完整安装与验证见 **`docs/dsh-setup.md`**（分支 `deepseek/dsh-support`）。

要点：

```bash
# Skill → ~/.dsh/skills/agentflow/（SKILL.md 顶部加 name+description frontmatter）
mkdir -p ~/.dsh/skills/agentflow
rsync -a skills/agentflow/ ~/.dsh/skills/agentflow/
```

```yaml
# ~/.dsh/profiles/web/cordis.patch.yml
- insert:
    - id: mcp-agentflow
      name: '@deepseek-ai/dsh-mcp-client'
      config:
        serverName: agentflow
        transport: stdio
        command: /Users/YOU/.dsh/skills/agentflow/bin/agentflow
        args: ['stdio']
```

验收：会话里有 `mcp__agentflow__flow_ping` 且能调通（DSH 无 `/mcp` UI，
以会话工具存在为准）。**无 UserPromptSubmit hooks**——sticky mode 退化为
CLI 脚本，不靠每轮注入。

## 已废弃（勿再教）

- 默认路径要求用户 `git clone` + `go build`  
- `agent-company` + `agentflow-mcp.mjs` + npm SDK  
- 无 `args: ["stdio"]` 的裸 command  
- 把 `claude mcp list` Connected 当会话可用  
- MCP 失败时 Bash JSON-RPC / sqlite 旁路  

## 可选：Hub 团队 MCP + namespace 绑定

```json
"hub": { "type": "http", "url": "https://hub.stifer.xyz/mcp" }
```

**产品模型：一个 namespace ↔ 一个 Hub 团队（4 位 `business_code`，如 `z8gw`）。无整机团队绑定。**

| 层 | 作用 |
|----|------|
| `namespace.metadata["hub.business_code"]` | 该项目绑定的团队（**唯一主真相**） |
| `{workdir}/.mycompany/hub-client.json` | 目录侧镜像 code |
| `~/.agent-hub/config.json` | **仅 JWT**；`business_code` 忽略/在 bind 时清掉 |

解析顺序：`env` → **namespace** → workdir（**没有 home 团队**）。

```text
# JWT 过期/缺失时先登录（两段式设备码，全在 MCP 内完成）
hub_login({})                                    # → code + verification_url
# 用浏览器打开 verification_url 并点 Approve
hub_login({ "code": "<code>" })                  # status=pending_approval 就再调一次；ok 即把 JWT 落到 ~/.agent-hub/config.json
hub_list_teams({})                               # 发现你的 4 位 code（需 JWT；只有 API key 时返回 skipped）

hub_bind_team({ "namespace_id": "insighttutor", "business_code": "z8gw" })
hub_status({ "namespace_id": "insighttutor" })  # source=namespace
```

`hub_login` 只写 JWT，**永远不会把 team code 写进 home**（home 是 JWT-only）。

多项目 = 多个 namespace 各自绑定，不会抢整机默认团队。  
详见 `docs/HUB_SOFT_SYNC.md` 与 https://hub.stifer.xyz/agent-setup.md

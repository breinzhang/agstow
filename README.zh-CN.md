<div align="center">
  <img src="assets/logo.svg" alt="agstow logo" width="96" height="96" />
  <h1>agstow</h1>
  <p><strong>将共享的 AI 编程助手资产（skills、agents、commands）干净地收纳并链接到各个项目工作区。</strong></p>
  <p>
    <a href="README.md">English</a> | <strong>简体中文</strong>
  </p>
  <p>
    <a href="https://github.com/breinzhang/agstow/actions/workflows/ci.yml"><img src="https://img.shields.io/github/actions/workflow/status/breinzhang/agstow/ci.yml?branch=main&label=CI" alt="CI" /></a>
    <img src="https://img.shields.io/badge/Go-1.27%2B-00ADD8?logo=go&logoColor=white" alt="Go 1.27+" />
    <a href="LICENSE"><img src="https://img.shields.io/badge/License-Apache--2.0-blue.svg" alt="Apache-2.0 License" /></a>
    <img src="https://img.shields.io/badge/Platform-macOS%20%7C%20Linux%20%7C%20Windows-lightgrey" alt="macOS | Linux | Windows" />
  </p>
</div>

---

`agstow` 是一个受 GNU Stow 启发的单二进制、零外部依赖 Go CLI 工具，用于在多个仓库之间统一复用与管理 AI 编程助手资产（如 **skills**、**agents**、**commands**），无需复制文件，也不向项目目录写入工具元数据。

## 核心特性

- **零外部依赖**：完全基于 Go 1.27+ 标准库实现。
- **不污染项目仓库**：所有项目级配置与按目标隔离的锁文件统一存放在 `~/.agstow/projects/<project-sha256>/`，项目 Git 仓库保持干净。
- **多类型资产链接**：支持将 `skills`、`agents`、`commands` 或任意自定义顶层类型目录链接至 `.claude`（默认）、任意 `--target` 目录，或通过 `--agent claude,agents` 一次写入多个 agent 目标目录；项目状态 v2 为每个目标目录独立记录声明与锁账本。
- **远程 Git Skills 管理**：通过浅克隆 `git clone --depth 1`（需本地安装 `git`）将第三方仓库中的精选 skill 同步到 `~/.agstow/skills/third-party/<repo>/`，支持 `remote add --discover` 自动扫描发现 `SKILL.md`、`remote pin`/`unpin` 精确锁定/解绑 commit 或 tag，以及 `update remote-skills [repo...]` 按单仓库精准更新并输出可读变更摘要与受影响分组同步提示。
- **功能型分组升级为资产套餐**：在 `~/.agstow/skill-groups.json` 中按场景/角色组织 skills、rules、agents、commands 等多类型资产；支持 `agstow import` 订阅、`agstow unimport` 干净退订，以及 `agstow sync` 跨项目（含项目内全部目标目录）批量同步变更。
- **可选的 `.git/info/exclude` 托管**：开启 `gitExclude` 后，`agstow` 在所在 Git 仓库的 `info/exclude` 中以原子方式维护专属标记区块（含 `git worktree` 共享的 commondir 场景），使受管链接对 `git status` 完全隐藏，区块外用户规则原样保留。
- **资产目录浏览**：`agstow catalog`（别名 `browse`）以完全只读方式盘点资产库中全部可挂载项、已同步的第三方技能与待更新的远程仓库，支持模糊搜索与 JSON 输出。
- **全局项目视图与清理**：`agstow projects` 列出全部已登记项目及健康摘要；`projects prune` 与 `projects forget` 在绝不触碰项目文件的前提下清理中央残留状态。
- **一键健康诊断**：`agstow doctor` 检查全局配置、远程缓存一致性、项目链接健康度与孤儿状态，`--fix` 仅执行安全无损修复（用户修改过的 `changed` 目标永不自动覆盖）。
- **Shell 自动补全**：`agstow completion <bash|zsh|fish|powershell>` 输出开箱即用的补全脚本，支持 group/remote/kind 动态候选。
- **安全预检与失败回滚**：执行任何变更前均进行预检，拦截路径穿越、目标目录内外符号链接祖先，绝不误删非 `agstow` 托管文件或受分组保护的技能；采用单文件原子替换、互斥文件锁与状态写入失败回滚机制；`unlink` 会自动同步项目托管配置，消除配置漂移。
- **精细化代理支持**：支持 `http`、`https`、`socks5`、`socks5h` 代理，仅读取全局 `~/.agstow/agstow.json` 且仅在同步远程 Git skills 时传递给 `git` 子进程。
- **跨平台支持**：完整支持 macOS、Linux 与 Windows（Windows 下目录优先原生 NTFS Junction、文件优先硬链接，并支持符号链接降级）。

## 资产库目录结构

共享本地资产库（`--src`）按顶层资产类型组织：

```text
my-agent-library/
├── skills/
│   ├── custom/
│   │   ├── code-review/
│   │   │   └── SKILL.md
│   │   └── release-notes/
│   │       └── SKILL.md
│   └── workflow/
│       └── refactor/
│           └── SKILL.md
├── agents/
│   └── reviewer.md
└── commands/
    └── audit.md
```

- **Skills**：支持包含 `SKILL.md` 的目录、叶子技能目录以及单文件 skill，可直接置于 `skills/` 下或任意层级分类子目录中（例如 `skills/<category>/<skill-name>/SKILL.md` 或 `skills/team/frontend/<skill-name>/SKILL.md`）；同步的远程 skill 位于 `~/.agstow/skills/third-party/<repo>/<skill-name>/SKILL.md`。
- **通用类型**（`agents`、`commands`、`rules` 或 `--src` 下的其他顶层目录）：其中的文件或子目录会被链接到 `<target>/<kind>/`。

## 安装方式

### 预编译二进制（GitHub Releases）

前往 [GitHub Releases](https://github.com/breinzhang/agstow/releases) 下载对应平台的预编译归档（macOS/Linux 为 `tar.gz`，Windows 为 `zip`，覆盖 `amd64` 与 `arm64`），对照 `checksums.txt` 校验后将 `agstow` 放入 `PATH`。

### Homebrew（macOS / Linux）

```sh
brew install breinzhang/tap/agstow
```

### Scoop（Windows）

```powershell
scoop bucket add breinzhang https://github.com/breinzhang/scoop-bucket
scoop install agstow
```

### 使用 `go install`（需 Go 1.27+）

```sh
go install github.com/breinzhang/agstow@latest
```

### 从源码编译

```sh
git clone https://github.com/breinzhang/agstow.git
cd agstow
go build -o agstow .
```

也可在编译时通过 `-ldflags` 注入版本构建信息（GoReleaser 发布管道默认采用相同方式）：

```sh
go build -ldflags "-X github.com/breinzhang/agstow/internal/cli.Version=v1.0.0 -X github.com/breinzhang/agstow/internal/cli.Commit=$(git rev-parse --short HEAD) -X github.com/breinzhang/agstow/internal/cli.BuildDate=$(date -u +%Y-%m-%dT%H:%M:%SZ)" -o agstow .
agstow version
# agstow v1.0.0 (commit: <sha>, built: <utc-timestamp>)
```

将编译生成的 `agstow` 可执行文件放入 `PATH` 即可。

## 快速开始

1. **初始化全局配置**，指定共享资产库路径：

   ```sh
   agstow init --src /path/to/my-agent-library
   ```

   该命令会创建 `~/.agstow/agstow.json`（包含 `"foreignSkills": []`），并在不存在时创建空的 `~/.agstow/skill-groups.json`（`{"groups": {}}`）。可选 flags：`--agent claude,codex`（写入 `defaultTargets`）、`--target <dir>`（旧式单一默认目标）、`--git-exclude` / `--no-git-exclude`（`info/exclude` 托管全局默认）。重复执行 `init` 会保留已有 `foreignSkills`、`proxy`、`defaultTargets`/`targetRoot`、`gitExclude` 与分组定义。

2. **在项目中链接所需资产**（可一次写入多个 agent 目标目录）：

   ```sh
   cd /path/to/your-project
   agstow link skills custom/code-review
   agstow link agents reviewer.md
   agstow link --agent claude,agents skills custom/release-notes
   ```

3. **检查当前项目已托管的链接状态**：

   ```sh
   agstow status
   ```

   （`agstow list` 和 `agstow ls` 均为 `agstow status` 的别名。）

## 完整命令参考

| 命令 | 说明 |
| --- | --- |
| `agstow init --src <dir> [--proxy <url>] [--target <dir>] [--agent <a...>] [--git-exclude \| --no-git-exclude]` | 写入全局 `~/.agstow/agstow.json` 并在缺失时初始化 `~/.agstow/skill-groups.json`（`--agent` 写入 `defaultTargets`；重复执行会保留已有 `foreignSkills`、`proxy`、`defaultTargets`/`targetRoot`、`gitExclude` 与分组定义）。 |
| `agstow link \| add [flags] <kind> <name...>` | 将指定资产链接到目标目录，并在未使用 `--config` 时把选择记录到项目托管配置中。 |
| `agstow unlink \| remove \| rm \| clean [flags] <kind> [name...]` | 安全移除已托管的链接（使用 `--all` 或 `kind=all` 可移除该类型全部链接），并自动同步项目托管配置。 |
| `agstow apply [flags] [--prune] [--all]` | 按项目配置的 `links` 和 `skillGroups` 应用链接；仅在未配置的项目上允许配合 `--all` 链接全部可用类型。 |
| `agstow status \| list \| ls [flags]` | 查看各目标目录锁文件中记录的所有链接，并校验输出每项的实际状态（`ok`、`missing`、`broken` 或 `changed`）；未指定 `--target`/`--agent` 时展示全部已配置目标。 |
| `agstow catalog \| browse [kind] [--query <关键词>] [--json] [--src <dir>] [--config <file>]` | 完全只读的资产目录盘点：按层级展示技能限定名、其他类型相对路径、已同步 `third-party/<repo>/<skill>` 条目、待更新远程仓库/选择器，并为所有类型条目交叉标注所属多类型分组。 |
| `agstow projects [--json]` | 列出全部已登记项目（按项目根排序）及其全部目标目录、订阅分组、受管链接总数与健康摘要。 |
| `agstow projects prune [--dry-run] [--json]` | 清理僵尸项目状态目录（项目根已从磁盘消失，或完全为空的记录）；疑似损坏的目录永远保留。 |
| `agstow projects forget [<path>] [--dry-run] [--json]` | 注销单个项目，仅删除其中央状态目录（缺省为当前目录；绝不触碰项目文件或链接）。 |
| `agstow remote list \| ls` | 列出已配置的远程 Git skill 仓库、`pin=<pin>` 状态以及同步/缓存状态。 |
| `agstow remote add <alias> [<git-url>] [--ref <ref>] (--path <p>... [--name <n>] \| --discover) [--sync]` | 添加远程仓库或向已有别名追加 skill 路径；传入 `--discover` 可自动扫描仓库内全部 `SKILL.md` 目录（与 `--path`/`--name` 互斥），传入 `--sync` 可立即同步。 |
| `agstow remote pin <alias> [<commit-or-tag>]` | 将远程仓库锁定到指定 commit SHA/tag；省略参数时自动锁定为当前锁文件中已同步的 commit SHA（保留 `ref` 以便后续 `unpin` 恢复）。 |
| `agstow remote unpin <alias> [--ref <ref>]` | 清除远程仓库的 `pin` 锁定（可选同步更新跟踪的 `--ref`）。 |
| `agstow remote remove \| rm <alias> [--path <p>]` | 移除整个远程仓库或其中单个已配置的 skill 路径。 |
| `agstow update remote-skills [repo-alias...]` | 同步所有已配置的远程 Git skills，或仅精准更新指定的仓库别名（完整保留其余仓库缓存与锁记录），并输出 `UNCHANGED`/`UPDATED`/`ADDED`/`REMOVED` 变更摘要与受影响分组同步提示（需要 `git`）。 |
| `agstow group list \| ls` | 列出所有功能型分组及其各类型成员数量。 |
| `agstow group show <group>` | 查看 `<group>` 中各类型（skills/rules/agents/commands 等）的全部条目以及已订阅该分组的注册项目路径。 |
| `agstow group add [--no-validate] [--kind <k>] <group> <item...>` | 创建分组或向指定类型（`--kind` 默认 `skills`）追加去重后的条目（默认校验可解析性，传入 `--no-validate` 可跳过校验）。 |
| `agstow group remove \| rm [--kind <k>] <group> <selector...>` | 从指定分组中精准移除某一类型（默认 `skills`）的一个或多个 selector。 |
| `agstow group delete \| del <group>` | 删除指定分组（若仍有已注册项目订阅该分组则拒绝删除）。 |
| `agstow import [flags] <group>` | 在当前项目订阅 `<group>`，并把该分组内全部类型（skills/rules/agents/commands 等）的资产挂载到所选目标目录。 |
| `agstow unimport [--target .claude \| --agent <name>...] [--git-exclude\|--no-git-exclude] [--dry-run] <group>` | 取消当前项目对 `<group>` 的订阅，并按归属来源跨全部类型安全清理不再被其他分组或显式链接需要的链接。 |
| `agstow sync [--dry-run] [--git-exclude\|--no-git-exclude] <group>` | 将 `<group>` 的最新成员变更同步到所有已订阅的注册项目。 |
| `agstow doctor [--all-projects] [--fix] [--json] [--git-exclude\|--no-git-exclude] [--config <file>]` | 一键健康诊断（全局配置、远程缓存、项目链接、孤儿状态）。存在错误时先完整输出报告再以非零退出。`--fix` 仅执行安全无损修复；用户修改过的（`changed`）目标绝不覆盖。`--git-exclude`/`--no-git-exclude` 在 `--fix` 时最高优先级覆盖项目/全局配置。 |
| `agstow completion <bash\|zsh\|fish\|powershell>` | 输出可直接 source/eval 的 Shell 补全脚本，覆盖全部命令、常用 flags 以及 group/remote/kind 动态候选。 |
| `agstow version \| --version \| -v` | 输出版本与构建元数据（`agstow <Version> (commit: <Commit>, built: <BuildDate>)`）。 |
| `agstow help \| --help \| -h` | 输出命令行用法摘要。 |

### 退出码说明

| 退出码 | 含义 |
| --- | --- |
| `0` | 命令执行成功（对 `doctor` 而言表示零 `ERROR`，仅含 `WARN` 时仍以 `0` 退出）。 |
| `1` | 参数或 flag 非法、安全预检拦截、Git/文件系统错误，或 `doctor` 检测到至少一项 `ERROR`（完整报告输出后退出）。 |
| `2` | 未传入任何参数运行（输出用法摘要后以 `2` 退出）。 |

链接类命令（`link`、`unlink`、`apply`、`status`、`import`）支持的通用选项：
- `--src <dir>`：临时覆盖资产库根目录。
- `--target <dir>`：项目内目标根目录（默认 `.claude`）。
- `--agent <name...>`：可重复、可逗号分隔、大小写不敏感的 agent 预设，解析为目标目录——`claude` → `.claude`、`agents`/`codex` → `.agents`、`cursor` → `.cursor`、`gemini` → `.gemini`、`copilot` → `.github/copilot`（自动去重；未知名称会列出全部支持的预设）。与 `--target` 合并去重。
- `--git-exclude` / `--no-git-exclude`：临时覆盖 `info/exclude` 托管开关（两者同时传入会报错）。
- `--config <file>`：只读外部 JSON 配置叠加文件（详见下方契约说明）。
- `--dry-run`：仅预览操作，不修改任何链接、配置、锁文件或 `info/exclude`。
- `--force`：当已有符号链接指向其他源路径时强制替换（适用于 `apply`、`link`、`import`）。
- `--prune`：移除不再属于目标集合的已托管链接（适用于 `apply`）。

### 外部 `--config` 行为契约

- 外部 `--config` 文件**始终为严格只读叠加层**，`agstow` 永不修改该文件。在所有支持 `--config` 的命令（`apply`、`link`、`unlink`、`import`、`status`、`catalog`、`doctor`）中，若传入的路径别名指向、穿过或位于 `~/.agstow/` 目录内任意位置（覆盖全局 `agstow.json`、`skill-groups.json`、`remote-skills.lock.json`、中央项目 `agstow.json`、`.state.lock` 与目标锁文件），或指向任何即将被替换、清理或移除的链接目标，都会在获取项目状态锁之前以只读预检直接拒绝（写入类命令会在持锁后二次校验），保证零副作用（连 `.state.lock` 都不会创建）。
- `apply --config <file>` 与 `link --config <file>` 绝不修改外部 `--config` 文件，绝不把叠加配置中的 `links` 或 `skillGroups` 写入中央托管配置 `~/.agstow/projects/<id>/agstow.json`，也绝不将仅来自叠加配置的 `skillGroups` 持久化到锁文件的 `ownerGroups`（仅由叠加配置安装的链接按直接链接记录，可正常 `unlink` 或清理）；在非 `--dry-run` 模式下，会更新对应目标目录的锁文件，并仅在中央项目状态中更新规范化的 `projectRoot` 字段（原样保留所有既有键、未知字段与显式空数组如 `"skillGroups": []`）。
- 环境变量展开（`$VAR`、`${VAR}`、`%VAR%`）仅对命令行原始参数与外部 `--config` 叠加文件执行单遍展开；持久化存储的全局配置与项目配置按字面量读取，绝不二次展开。
- `unlink --config <file>` 会移除匹配的托管链接并更新该目标目录的锁文件（除非同时传入 `--dry-run`），绝不修改外部 `--config` 文件，也绝不修改中央项目托管配置 `~/.agstow/projects/<id>/agstow.json`。
- `unlink` 对分组保护遵循 fail-closed 原则：同时检查锁文件记录的分组归属来源（`ownerGroups`）并分别结合持久化项目配置与叠加配置解析受保护的 `skillGroups`，任一解析失败或命中分组成员都会在修改磁盘前中止。
- `import --config <file> <group>` 会将订阅分组、根目录与 `projectRoot` 记录到中央项目托管状态中，且不修改外部 `--config` 文件。
- 未使用 `--config` 时，写入类命令通过 `--agent`/`--target` 选择目标目录。v1 旧式项目（顶层 `targetRoot`/`skillGroups`/`links`）保持单一目标绑定，直到下一次非 `--dry-run` 写盘时无损迁移为 v2，之后即可自由混用目标：裸 `apply` 依次应用项目全部已配置目标，`unlink` 同步更新对应目标的声明。相对路径 `--target` 必须保持在项目根目录以内；指向项目外部目录必须使用显式绝对路径。在大小写不敏感的文件系统（macOS APFS、Windows 以及大小写不敏感的 Linux 挂载）上，指向同一已存在目录的大小写变体（如 `.Mixed` 与 `.mixed`）会解析并复用同一份锁文件。

### 多目标项目（schemaVersion 2）

项目托管配置在首次非 `--dry-run` 写盘时无损迁移为 `"schemaVersion": 2`；每个目标目录独立保存 `skillGroups`/`links` 声明，并拥有独立的 `locks/` 锁文件：

```json
{
  "schemaVersion": 2,
  "projectRoot": "/path/to/my-project",
  "sourceRoot": "/path/to/src",
  "gitExclude": true,
  "targets": {
    ".claude": {
      "skillGroups": ["backend"],
      "links": {
        "rules": ["memory.md"]
      }
    },
    ".agents": {
      "skillGroups": ["backend"]
    }
  }
}
```

默认目标目录解析优先级：显式 `--agent`/`--target` → 项目已登记的 `targets` → 全局 `defaultTargets` → 全局 `targetRoot` → `.claude`。

### 托管 `.git/info/exclude`

当 `gitExclude` 生效（通过 `init --git-exclude` 设置全局默认、项目配置 `gitExclude` 覆盖，或单次运行 `--git-exclude`/`--no-git-exclude`）且项目位于 Git 仓库中时，写入类命令会在 `info/exclude` 中维护一个专属标记区块：

```text
# >>> agstow managed (do not edit manually) >>>
/.claude/skills/my-skill
/.claude/rules/memory.md
# <<< agstow managed <<<
```

- 区块内路径相对 Git 仓库根、以 `/` 开头、统一正斜杠、去重并按字典序排序；汇总当前项目全部有效目标锁文件中位于仓库内的受管路径。
- 普通 Git 仓库写入 `<repo>/.git/info/exclude`；`git worktree` 会解析 `gitdir:` 与 `commondir`，写入**共享的** `commondir/info/exclude`——受管链接在 worktree 与主仓中的 `git status --porcelain` 均保持为空。
- 区块外的用户规则原样保留；关闭开关或受管路径清空时原子移除区块；非 Git 目录静默跳过；缺失 `info/` 目录按需创建；拒绝符号链接形式的 `info/exclude` 及其祖先。
- `doctor` 在区块漂移时（启用但内容过期，或关闭但残留区块）报 `WARN`，`doctor --fix` 安全刷新；`--dry-run` 绝不写盘。

## 资产目录浏览

`agstow catalog`（别名 `browse`）完全只读地盘点 `agstow` 可挂载的一切。它绝不创建 `~/.agstow/`，绝不获取任何锁，支持与其他命令相同安全契约的外部 `--config` 叠加，且零写盘：

```sh
# 浏览全部：资产库各类类型、已同步第三方技能、待更新远程仓库
agstow catalog

# 只看 skills，按 kind/name/group/source 大小写不敏感模糊过滤
agstow catalog skills --query review

# 供脚本使用的结构化 JSON（空列表序列化为 []，绝不输出 null）
agstow catalog --json
```

技能按层级限定名展示（如 `custom/code-review`），其他类型按统一正斜杠的相对路径展示，已同步远程技能以 `third-party/<repo-alias>/<skill-name>` 列出。每项都附带按字母排序的所属资产套餐列表（跨该条目所属的全部类型交叉标注）；已配置但尚未同步的远程仓库或选择器会在 `pending` 区域单独提示，并给出重新同步指引（`agstow update remote-skills`）。

## 全局项目视图与清理

`agstow projects` 以只读方式展示 `~/.agstow/projects/` 下全部已登记项目：

```sh
agstow projects
# 共 2 个已登记项目：
# - /work/api-server
#     health=ok, projectRoot 在磁盘上, targets=[.agents, .claude], groups=[backend], links=5 (ok=5 missing=0 broken=0 changed=0)
# - /work/old-prototype
#     health=orphan, projectRoot 磁盘缺失, targets=[.claude], groups=[], links=2 (ok=0 missing=1 broken=0 changed=1)
#     note: projectRoot is missing on disk

agstow projects --json     # 供脚本使用的结构化输出
```

`projects prune` 清理两类僵尸状态目录：项目根已从磁盘消失的项目，以及完全为空的记录（无 links、无订阅分组、无锁条目）。疑似损坏的目录（配置损坏、缺失 `projectRoot` 等）永远保留并报告：

```sh
agstow projects prune --dry-run   # 预览，零写盘
agstow projects prune             # 先获取状态锁，再安全移除
```

`projects forget` 注销单个项目（缺省为当前目录），仅删除其 `~/.agstow/projects/<id>/` 状态目录——项目文件、链接及非托管内容绝不触碰：

```sh
cd /path/to/your-project
agstow projects forget --dry-run  # 预览
agstow projects forget            # 仅移除中央状态
agstow projects forget /work/old-prototype
```

未登记的路径会得到明确提示，并指向 `agstow import`。

## 健康诊断（doctor）

`agstow doctor` 执行四大类检查并输出带 `OK`、`WARN`、`ERROR` 三级的逐项报告。存在任一错误时，进程在完整输出报告后以非零退出——脚本与人工都能看到全部信息：

1. **全局配置**：`~/.agstow/agstow.json` 语法、sourceRoot 目录是否存在、proxy URL 合法性、`skill-groups.json` 语法，以及所有分组内全部类型成员能否解析到本地或远程资产。
2. **远程缓存一致性**：`foreignSkills` 配置 vs `remote-skills.lock.json` vs `~/.agstow/skills/third-party/` 缓存（未同步仓库、缓存缺失、孤立缓存或锁条目）。
3. **项目链接健康度**：`broken`、`missing`、`changed` 及声明漂移（配置或分组已声明但锁中缺失，或锁中残留已无人声明的条目）。
4. **孤儿状态**：已登记项目 projectRoot 磁盘不存在、`projectRoot` 哈希与目录名 `<project-sha256>` 不匹配、或项目配置/锁文件损坏。

```sh
agstow doctor                    # 全局检查 + 当前项目
agstow doctor --all-projects     # 全局检查 + 全部已登记项目
agstow doctor --json             # 供 CI/脚本使用的结构化报告
agstow doctor --fix              # 仅执行安全修复
```

`--fix` 只执行安全无损修复——重建缺失的已声明链接（跨全部目标目录）、重指源仍存在的失效符号链接/junction（包括资产库重组后的场景）、清理失效无源的未声明链接及对应锁条目，并安全刷新漂移的 `info/exclude` 托管区块。**用户修改过的（`changed`）目标绝不覆盖、删除或强行替换**：它们保持 `WARN` 并提示手动处理——先自行备份并删除被替换的文件或目录；之后再按需运行 `agstow apply` 重建链接（若不再需要纳管，可运行 `agstow apply --prune` 清理过期锁条目）。`agstow unlink` 会拒绝 changed 目标，因此被替换目标的删除始终是手动步骤；绝不要试图用 `agstow apply` 重建未声明的链接。最终退出码始终反映修复后的真实健康度。

`--all-projects` 与 `--config` 互斥；外部 `--config` 始终只读、绝不被修改。`--fix` 不能与 `--config` 组合使用。

## Shell 自动补全

```sh
# bash：在 ~/.bashrc 中 source（macOS 自带 bash 3.2，不支持 `source <(...)`
# 进程替换——请使用 eval 写法）
source <(agstow completion bash)
eval "$(agstow completion bash)"   # 兼容 macOS bash 3.2

# zsh：保存到 fpath
agstow completion zsh > "${fpath[1]}/_agstow"

# fish
agstow completion fish > ~/.config/fish/completions/agstow.fish

# PowerShell
agstow completion powershell | Out-String | Invoke-Expression
```

脚本覆盖全部命令与常用 flags（含 `--agent` 及其预设名、`--git-exclude`/`--no-git-exclude`、`group add/remove --kind`、`remote add --discover`、`remote pin`、`remote unpin --ref`），并通过隐藏的只读辅助命令 `agstow __complete` 动态提示 group 名称（`group`/`import`/`unimport`/`sync`）、remote 别名（`remote remove`/`pin`/`unpin`、`update remote-skills`）与资产类型；该辅助查询快速、零写盘，且在 `~/.agstow/` 未初始化时静默返回空输出。

## 远程 Skills 管理

直接通过 CLI 管理第三方 Git skill 仓库（持久化至 `~/.agstow/agstow.json`）。同步过程使用浅克隆 `git clone --depth 1`，需要 `PATH` 中可用的 `git`。仓库 URL 禁止内嵌明文凭据、查询串、fragment 或 `-` 开头的选项注入，请使用 SSH 密钥或 Git credential helper。

```sh
# 添加远程仓库与多个 skill 路径（支持 --ref 与带引号的通配符如 --path "skills/*"）
agstow remote add acme https://github.com/example/skills.git --ref main --path skills/lint --path skills/test

# 或自动扫描仓库内全部 SKILL.md 目录（跳过 .git 与符号链接；未发现任何 SKILL.md 时零写盘报错）
agstow remote add acme https://github.com/example/skills.git --discover --sync

# 向已有仓库别名追加新 skill、指定自定义名称并立即同步
agstow remote add acme --path packs/release --name release-helper --sync

# 锁定远程仓库至当前已同步的 commit SHA，或显式锁定到指定 commit/tag
agstow remote pin acme
agstow remote pin acme v1.2.0

# 解除锁定并恢复跟踪配置的 ref（或通过 --ref 切换跟踪分支/标签）
agstow remote unpin acme
agstow remote unpin acme --ref main

# 查看已配置的远程仓库、pin 锁定状态及同步/缓存状态
agstow remote list

# 同步全部远程仓库，或按别名精准更新指定的一个或多个仓库
agstow update remote-skills
agstow update remote-skills acme

# 移除单个路径或整个仓库别名
agstow remote remove acme --path skills/test
agstow remote remove acme
```

`agstow update remote-skills` 会对比更新前后的锁状态并输出逐仓库变更摘要（`UNCHANGED`、`UPDATED <old-sha> -> <new-sha>`、`ADDED third-party/<repo>/<skill>`、`REMOVED third-party/<repo>/<skill>`）；若变更的远程技能被 `~/.agstow/skill-groups.json` 中的分组引用，还会列出受影响分组并提示运行 `agstow sync <group>`。

同步后的远程 skill 位于 `third-party/<repo-alias>/<skill-name>` 命名空间下，使用方式与本地 skill 完全一致：

```sh
agstow link skills third-party/acme/lint
```

### 代理配置

远程 Git 同步支持 `http`、`https`、`socks5`、`socks5h` 代理，可在全局 `~/.agstow/agstow.json` 中配置：

```sh
agstow init --src /path/to/my-agent-library --proxy socks5://127.0.0.1:1080
```

代理环境变量**仅**在 `agstow update remote-skills`、`agstow remote add ... --discover` 和 `agstow remote add ... --sync` 执行期间传递给 `git` 子进程，且仅从全局 `~/.agstow/agstow.json` 读取。

## 功能型分组升级为通用资产套餐

在 `~/.agstow/skill-groups.json` 中按场景/角色组织资产，并通过 `agstow group` 进行管理。旧格式为纯字符串数组（等价于 `skills`），新格式可按资产类型声明多类成员（`rules`、`agents`、`commands` 等）：

```json
{
  "groups": {
    "go-backend": {
      "skills": ["superpowers/test-driven-development", "third-party/example/code-review"],
      "rules": ["go-style.md"],
      "agents": ["reviewer.md"],
      "commands": ["git/commit.md"]
    },
    "docs": ["custom/writing-skill"]
  }
}
```

```sh
# 创建分组并添加经过校验的 skill selectors
agstow group add backend custom/code-review third-party/acme/lint

# 向同一套餐追加 rules 与 commands
agstow group add backend --kind rules go-style.md
agstow group add backend --kind commands git/commit.md

# 提前添加尚未创建的 selector
agstow group add backend custom/upcoming-skill --no-validate

# 按类型查看分组成员及所有订阅该分组的项目
agstow group show backend

# 在当前项目订阅分组（挂载组内全部类型资产）
cd /path/to/your-project
agstow import backend

# 调整分组成员并批量同步到所有已订阅项目（含项目内全部目标目录）
agstow group remove backend --kind rules go-style.md
agstow sync backend

# 在当前项目退订分组（会自动保留仍被其他分组或显式链接使用的资产）
agstow unimport backend

# 当没有任何项目订阅时删除分组
agstow group delete backend
```

## Apply 与 Unlink 行为说明

### 收紧裸 `apply` 与新增 `apply --all`

- 当项目既没有配置 `links` 也没有订阅 `skillGroups` 时，直接运行 `agstow apply` 会返回清晰指引错误（提示使用 `link`、`import` 或 `apply --all`），且保持零副作用（不会创建任何链接、目标目录、锁文件或项目状态目录/锁文件）。项目已有多个已配置目标时，裸 `apply` 会依次应用全部目标；`--agent`/`--target` 可将其限定到所选目标。
- 若希望在未配置的新项目中显式链接资产库和远程技能中的所有可用类型，请传入 `--all`：

  ```sh
  agstow apply --all
  ```

- 若项目已存在 `links` 或 `skillGroups` 配置，传入 `--all` 会被拒绝，避免误将显式配置扩大为全量链接。

### 无漂移的 `unlink` 与回滚保障

- `agstow status` 会校验每条锁记录并报告实际状态：`ok`、`missing`、`broken`（悬空符号链接/目录联接，或源文件已缺失的硬链接）或 `changed`。未指定 `--target`/`--agent` 时按目标目录分节展示全部已配置目标；单一目标时输出与旧版完全一致。
- 在修改磁盘前，`agstow unlink` 仅以项目+目标锁文件作为归属依据（绝不误删用户手工创建的符号链接；悬空托管符号链接仍可安全清理，而源文件缺失的硬链接继续受 `os.SameFile` 安全校验保护），按严格优先级匹配 selector（精确目标/名称 > 分组/分类 > 唯一简写，拒绝歧义简写），并以 fail-closed 方式校验分组归属（结合锁文件记录的 `ownerGroups` 及持久化/叠加配置中的 `skillGroups`）。若命中分组托管的 skill，`unlink` 会在修改任何文件前中止，并提示运行 `agstow unimport <group>` 或修改分组后执行 `agstow sync <group>`。
- 在未使用 `--config` 且目标匹配项目托管 `targetRoot` 移除显式配置的资产时，`agstow` 会先结合持久化项目配置预计算并校验更新后的锁文件与 `~/.agstow/projects/<id>/agstow.json`：
  - 若某个 selector 解析出的全部目标均被移除，则直接删除该 selector。
  - 若某个分类 selector（例如 `custom`）或 `*` 仅移除了部分子项，`agstow` 会将其拆分为剩余项的精确限定 selector 并输出提示，确保后续 `agstow apply` 不会“复活”已移除的链接。历史上作为分类记录的 skill selector 始终严格限定在该分类的 `Group` 范围内（即便原分类目录已移除，也绝不会回退到其他分类中的同名 skill；若拆分覆盖关系无法验证，会在修改任何文件前直接中止）。
- 对于支持 `--config` 的命令（`apply`、`link`、`unlink`、`import`、`status`、`catalog` 与 `doctor`），传入外部 `--config` 时会先在获取 `.state.lock` 之前执行只读预检（写入类命令并在持锁后二次校验），按 POSIX 内核顺序（`namei`）逐段展开路径、中间目录/文件符号链接与 `..`（绝不提前跨符号链接折叠 `..`）：若该配置文件别名指向、穿过或位于 `~/.agstow/` 目录内或任何受影响的链接目标内，命令会以零副作用拒绝执行。
- 在 `link`、`unlink`、`apply`、`apply --prune`、`import`、`unimport` 与 `sync` 中，被替换或移除的链接会使用短定长临时名通过同目录 `os.Rename` 暂存（Windows 下对 junction、hardlink 与 symlink 均无需管理员权限即可回滚），状态文件通过单文件原子替换写入（并拒绝覆盖符号链接等非普通文件）。若锁文件或中央状态写入失败，`agstow` 会统一回滚所有新建、替换、清理/移除的链接，清理新建的空父目录，并还原先前的锁文件内容（任何回滚或提交后清理失败都会明确返回错误）。
- `agstow unimport <group>` 基于锁文件记录的归属来源（`ownerGroups` 与 `directOwner`）精确清理：仅由该分组引入的链接即便此前通过 `group remove` 移出了分组定义也能彻底清理，而原本通过 `link` 或 `apply --all` 直接创建、或仍被其他分组共用的链接会被安全保留——即使期间经过 `apply` 或 `sync`，保留链接上原有的 `directOwner` 标记也始终保持不变。通过 `--config` 叠加应用的分组链接仅当该分组位于项目持久化的 `skillGroups` **且**当前 `targetRoot` 与项目持久化的订阅 `targetRoot` 一致时才会写入 `ownerGroups`；应用到其他目标目录的叠加分组链接始终保持为直接归属（`directOwner: true`），因此直接运行 `unlink --target <alt>` 可正常移除，而在 `unlink --config <overlay>` 中仍会遵守该叠加配置文件显式声明的 `skillGroups` 保护。

## Windows 链接行为

在 macOS 和 Linux 上，`agstow` 默认创建指向绝对源路径的标准符号链接（symlink）。

在 Windows 上，`agstow` 优先采用无需开发者模式或管理员权限即可稳定工作的原生链接机制，并在失败时回退到符号链接：

- **目录资产**（如 skills）：对本地路径优先通过原生 Windows API（`DeviceIoControl` / `FSCTL_SET_REPARSE_POINT`，不调用 `cmd.exe`）创建 **NTFS 目录联接（junction）**；对 UNC 路径（`\\server\share\...`）或创建失败时回退到符号链接（`os.Symlink`）。
- **文件资产**（如 agents、commands）：优先创建 **硬链接（`os.Link`）**；若创建失败（例如跨磁盘卷）则回退到符号链接（`os.Symlink`）。

实际链接类型（`junction`、`hardlink` 或 `symlink`）会记录在项目+目标锁文件中，`status`、`apply`、`unlink` 与 `sync` 均据此安全校验与清理，避免误触非托管文件。

## 配置文件布局

所有状态均存储在项目工作区之外的 `~/.agstow/` 目录中：

```text
~/.agstow/
├── agstow.json                         # 全局配置（sourceRoot、targetRoot/defaultTargets、proxy、foreignSkills、gitExclude）
├── skill-groups.json                   # 功能型分组定义（旧数组格式或多类型对象格式）
├── remote-skills.lock.json             # 远程第三方 Git skills 同步锁文件
├── skills/
│   └── third-party/
│       └── <repo-alias>/
│           └── <skill-name>/SKILL.md   # 远程 skills 本地缓存
└── projects/
    └── <sha256-of-project-root>/
        ├── agstow.json                 # 项目托管配置（schemaVersion 2：按目标目录隔离的 skillGroups/links）
        └── locks/
            └── <sha256-of-target-root>.lock.json  # 按目标目录隔离的托管链接账本
```

最小初始化示例见 [`agstow.example.json`](agstow.example.json) 与 [`skill-groups.example.json`](skill-groups.example.json)。也可以按需在 `~/.agstow/agstow.json` 中配置可选的 `proxy`、`defaultTargets`（或旧式 `targetRoot`）、`gitExclude` 与全局默认 `links`：

```json
{
  "sourceRoot": "/path/to/my-agent-library",
  "targetRoot": ".claude",
  "defaultTargets": [".claude", ".agents"],
  "gitExclude": false,
  "proxy": "http://127.0.0.1:8080",
  "foreignSkills": [],
  "links": {
    "rules": ["style-guide.md"]
  }
}
```

## 参与贡献

欢迎提交 Issue 和 Pull Request！提交前请先阅读 [CONTRIBUTING.md](CONTRIBUTING.md)。

## 开源协议

本项目基于 [Apache License, Version 2.0](LICENSE) 开源。

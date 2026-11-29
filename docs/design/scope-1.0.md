# Clavis 1.0 范围真相

日期：2026-11-29（基线 `main` `a73155a`）
目标：macOS 主力稳定版 1.0
状态：范围冻结，Wave 7 已合入，机械门禁通过，真实环境签收待完成

这份文档定义用户在 README、Settings 和 ROADMAP 里能看到的 1.0 承诺。代码里已经存在的基础库、测试 fixture 和跨平台构建目标继续保留，但没有通过真实环境验收的能力不写成 ready。当前基线包含 release QA 与 Windows parity hardening，并已合入 Herdr 0.9.5 Console、Settings sync foundation、App Schema v6、Capture Asset Library 的 Pocket/View/Board 与离线 OCR。代码保留 `⌘9 Assets Hub` 移除和 `liquid_glass` 默认收敛，资产能力通过已有入口和轻量视图承载。

## 1.0 承诺

| 能力 | 1.0 口径 |
| --- | --- |
| Launcher / Omnibox | macOS 键盘启动器，支持 Actions、Clipboard、Snippets、AI、Glossary、Agent 六个 tab，以及 Stats、Manage 两个运营面板。 |
| 剪贴板与媒体 | 本地 SQLite/FTS5 剪贴板历史、图片与文件元数据、pin/delete、隐私过滤、MediaStore 缩略图和预览。 |
| Security Vault | 本地 AES-256-GCM 密文存储、Keychain/`0600 vault.key` 回退、metadata-only SecretRef、用户显式 TTL 复制和撤销删除。 |
| QuickJump | `#` 书签、目录、工作树、URL 模板和 Herdr 不可用时的终端降级。 |
| 截图与标注 | macOS 交互截图、Annotate 矢量工具、PNG 保存/复制和 AI OCR/Ask AI 入口。必须先完成 Screen Recording 和 A1–A16 手测。 |
| AI 基础流 | 已配置 profile 时提供文本 AI、Vision OCR、翻译、续写和 diff review。没有 key 或 provider 不可用时显示稳定诊断，不阻塞启动。 |
| Herdr Console | `⌘8` Console、Herdr 0.9.5 status/grammar、只读发现、显式确认的 focus/rename/send/wait 控制和无 binary 降级。Herdr daemon 本身不是 1.0 安装前提。 |
| Capture Asset Library | Schema v6 的 capture asset 元数据、OCR 状态/FTS、Pocket、Grid/Masonry/List/Canvas View、Board 节点和离线 OCR。原始文件留在文件系统，Vault 内容禁止进入资产索引。 |
| Snippets / Glossary / Templates / Workflows | 本地 TOML 配置、校验、Composer 接线和 secure-input 防护。远端模板市场不属于 1.0。 |
| 输入法引擎 | 作为 opt-in second-IME 能力保留。默认配置不把它当作已完成的系统输入法替代品。 |

## 不属于 1.0 承诺

| 能力 | 处理方式 |
| --- | --- |
| Windows parity | 保留代码、CI vet/build 和测试。Windows 真机键钩子、IME、UIPI、区域截图尚未签收，1.0 不写 Windows ready。 |
| 多设备同步 | 保留 v2 crypto、DirTransport、CLI 和只读 Settings 状态。初始化、配对、恢复码和冲突 UI 未闭环，1.0 不写“同步可用”。 |
| P5 annotation store / taxonomy | 保留 schema、纯函数和测试。当前没有 runtime consumer，不写成统一标签系统或已交付注释中心。 |
| P5 identities | `identities.toml` 只作为兼容配置保留。当前没有 persona/env profile 数据模型、编辑器或运行时身份管理器，不提供身份中心。 |
| Magpie 专页 | 不新增 provider 专用页面。保留通用 AI profile、`api_key_env_var` 和 self-check 的 key source 诊断。 |
| ACP | 当前仓库没有 ACP 实现、入口或验收，不新增协议层。Herdr 控制面和冻结的 MCP 内部包各自保持现状。 |
| 独立 Assets Hub | 不作为 1.0 产品入口承诺。Capture Asset Library 的 Pocket/View/Board 通过现有资产、剪贴板和设置入口承载。 |
| 多设备同步用户闭环 | Settings sync foundation、keystore、DirTransport 和 CLI 已合入。初始化、配对、恢复码、冲突 UI 的双设备 E2E 仍属于 1.1。 |
| 空间 3D 默认路线 | 保留稳定的 classic/liquid glass 和 Reduce Motion。spatial 3D 不作为 1.0 价值承诺。 |
| 公共分发链路 | 1.0 目标是 macOS 自用。Developer ID 签名和干净安装验证仍是发布门槛，公证、自动更新、模板市场、团队云账号和 CRDT 协作延期。 |

## 发布前阻断

以下条件完成前，版本只能标为“范围已冻结，发布未验收”。

1. `make ci-pr` 在候选 SHA 上通过，且 `go test -race ./internal/watcher ./uiapp` 连续通过。
2. macOS A1–A16 GUI 手测完成，覆盖 Capsule、Clipboard、输入法 opt-in、Selection Bar、Annotate、Vault TTL 复制和 Herdr fallback。
3. Onboarding/Diagnostics 明确显示 Accessibility、Input Monitoring、Screen Recording 三类权限及受影响功能。
4. 至少一个真实文本 provider、一个真实 Vision provider、缺 key、超时和无 Herdr 五条 smoke 路径完成。离线契约由 `scripts/provider-smoke.sh offline` 覆盖，真实请求由 `scripts/provider-smoke.sh real` 覆盖。
5. 旧 App DB v0/v1/v2 到 v6 的迁移、WAL、备份回验和 failpoint rollback 完成，入口为 `scripts/migration-drill.sh`。
6. macOS arm64 包完成签名、干净目录安装、`--smoke-check`、`--self-check` 和版本校验。

## 证据基线

- `make ci-pr` 已在 `a73155a` 通过，包含全量测试、`uiapp`/`internal/watcher` race、三平台 vet/build、隔离 smoke/self/sync plan。
- `scripts/provider-smoke.sh offline` 已通过文本、Vision、缺 key、超时和无 Herdr 的稳定错误码契约。真实 provider 仍需绑定候选 SHA 和维护者提供的非生产凭据。
- `scripts/migration-drill.sh` 已通过 v0/v1/v2 重开迁移到 v6、WAL/备份摘要和 failpoint rollback。
- 隔离 self-check 记录 Screen Recording 未授权，并显示 Annotate/OCR 受影响。Accessibility、Input Monitoring、Screen Recording 的真实桌面授权仍需 A1–A16 签收。
- 当前同步用户闭环仍未达到 1.0 ready，Settings sync foundation 作为 1.1 基础保留。
- 详细功能、竞品、技术债和取舍见 [`launch-readiness-2026-11-25.md`](launch-readiness-2026-11-25.md)。

# Clavis 推进路线（Single Source of Truth）

> **权威基线**：`main` `a73155a`（2026-11-29，Wave 7 五条分支统一合入后的签收基线）
>
> **状态口径**：本文件是 Clavis 全仓唯一的推进路线与阶段状态真源。历史规划与专项设计见 §5 文档索引；任何旧文档与本文件冲突时，以本文件与当前代码为准。

---

## 0. 一句话结论与 1.x 完成口径

Clavis 1.0 的范围是 **macOS 主力稳定版**。承诺面包含 Launcher、剪贴板、Security Vault、QuickJump、截图标注、已配置 profile 的 AI/OCR，以及带安全降级的 Herdr 控制面；输入法保持 opt-in second-IME。Wave 1–6 的产品化与 CI/打包基础已经合入，Wave 7 在当前基线收口了 Herdr 0.9.5 Console、Settings sync foundation、Capture Asset Library（Pocket/View/Board）和离线 OCR，并补齐了本地 provider/migration 验收入口。Windows parity（CI 保留可移植信号）、多设备同步的用户闭环、P5 元数据层、Magpie 专页、ACP、独立 Assets Hub 和公开分发/自动更新链路不属于 1.0 承诺。详见 [docs/design/scope-1.0.md](design/scope-1.0.md)。

| 里程碑 | 状态 | 目标定义 | 验收门槛 |
| --- | --- | --- | --- |
| **1.0 自用稳定版** | 🔴 范围已冻结，机械门禁通过，人工与真实服务验收阻断 | macOS 日常主力启动器、剪贴板、Vault、QuickJump、截图/OCR/AI 基础流、Capture Asset Library 和安全降级的 Herdr Console | `make ci-pr`、离线 provider/migration smoke 已通过；仍需 A1–A16 GUI、真实文本/Vision provider、权限和签名包安装验收 |
| **1.1 跨设备与模板完善** | ⏳ 上线后补 | 用户同步初始化/配对/恢复码/冲突 UI、模板 catalog 和跨设备 E2E | 双目录/双设备端到端验证，Settings 不再只是只读状态 |
| **1.2 工程与双平台收口** | ⏳ 延后 | Windows 真机 parity、跨平台硬件签收、可复现签名分发 | Windows 实机手测签收和平台包安装验收 |

---

## 1. 四项锁定架构决策（D1–D4）

以下决策已锁定，后续批次严格遵守，不再反复摇摆：

| 编号 | 决策内容 | 落地约束 |
| --- | --- | --- |
| **D1** | **多设备同步采用「共享目录密文同步」优先** | 基于 iCloud Drive / Dropbox / Syncthing 等用户自有同步盘读写加密信封（零服务端运维），密码学升级为 v2 双向可解模型后再视需要扩展 LAN/HTTP 传输；禁止明文落盘敏感数据。 |
| **D2** | **彻底移除 IMK 死残留；冻结 `plugins` / `skills`；MCP 可选且 ACP 不做** | 删除 `cmd/clavis-imk/` 与零调用的 `internal/bridge/imk_ipc.go`（`imk_install.go` 仅保留至 `selfcheck.go` 解耦完成）；Clavis 坚持「第二输入法（Inline Hook）」定位；`internal/plugins/` 与 `internal/skills/` 进入冻结态；MCP stdio 只保留为冻结的可选内部包，ACP 不新增。 |
| **D3** | **1.x 坚持自用优先 + CI 与可靠打包** | 聚焦个人多设备效率与工程稳定性（GitHub CI、`ldflags` 版本注入、本地可复现打包），不引入 2.0 面向外部大众分发的签名公证/自动更新器/模板发布市场等纯维护负担。 |
| **D4** | **Security Vault 密文隔离存储，与 `ai-keys.toml` 完全解耦** | Vault 密钥正文独立加密落盘至 `vault_secrets.enc`（AES-256-GCM，32 字节主密钥优先 OS Keychain、回退 `0600` `vault.key`），严禁混入明文 `ai-keys.toml`；Agent 与诊断路径永远只能观测元数据 `SecretRef` 与 `CopyReceipt`。 |

---

## 2. 五阶段统一执行计划（`CLV-P0` – `CLV-P4`）

### Phase 0（`CLV-P0`）：安全与核心正确性止血 — **Completed**

| 批次 | 状态 | 合并提交（实现提交） | 核心交付 |
| --- | --- | --- | --- |
| `CLV-P0-1` | ✅ Completed | `b5c086d` (`c161c7f`) | Security Vault `vault_secrets.enc` AES-256-GCM 加密与 `ai-keys.toml` 隔离（D4）、撤销即删底层密文、`FileStore` 并发竞态修复、安全剪贴板 TTL 归属校验清理 |
| `CLV-P0-2` | ✅ Completed | `0468f29` (`d378f8c`) | Agent 会话控制态按会话隔离（防跨面板串态）、Herdr 参数防选项注入与统一密钥拦截、过滤态 Capsule 导航索引修复 |
| `CLV-P0-3` | ✅ Completed | `9dff5b0` (`6ffd7fa`) | 标注文字 CJK 字体回退与 MediaStore 入库、`NSScreenCaptureUsageDescription` 补齐、Shader 时间/Alpha 修复、翻译换源自动重置方向、Hub 导航与设置页滚动修复 |
| `CLV-P0-4` | ✅ Completed | `5cde130` (`f507087`) | 桌面端剪贴板隐私过滤与 AI 用量遥测接线、翻译/AI 续写（rune 安全切片 + 5s 退格撤销 + 安全输入门禁）/划词悬浮条修复、Annotate 窗口生命周期收口 |

---

### Phase 1（`CLV-P1`）：核心引擎、接线与 120Hz 性能闭环 — **Completed**

| 批次 | 状态 | 合并提交（实现提交） | 核心交付 |
| --- | --- | --- | --- |
| `CLV-P1-1` | ✅ Completed | `021e44c` (`398861b`) | 输入法 Bigram 前缀匹配修复、词典热更新 `DictionaryWatcher` stat/故障恢复加固、starter 词典摘要校验 |
| `CLV-P1-2` | ✅ Completed | `621b980` (`be4118c`) | macOS IME 钩子重置与自应用防递归守卫、输入引擎动态开关候选 UI、用户黑名单与词库接线、`--self-check` 严格只读化 |
| `CLV-P1-3` | ✅ Completed | `da85969` (`b869603`) | Codex `state_5.sqlite`（`mode=ro`，禁 `immutable=1`）与 `pkg/core/terminal` Resolver 接入 Agent 会话、设置页 IPC 缓存、去重设置卡片 |
| `CLV-P1-4` | ✅ Completed | `79d325b` (`f8c7b58`) | 剪贴板卡顿治理 Commit 4：COW Capsule 状态快照（`sealSlice`）、行元数据与预览缓存、60 行首屏预览上限，达成 120Hz 帧预算基准 |

---

### Phase 2（`CLV-P2`）：架构减债、守护生命周期与文档真源 — **Completed**

| 批次 | 状态 | 合并提交（实现提交） | 核心交付 |
| --- | --- | --- | --- |
| `CLV-P2-1` | ✅ Completed | `76bdbe0` (`e859e49`) | `uiapp` 架构重构：消除全局侧表、按领域拆分控制器（`controller_ai/clipboard/settings/workflow/substates`）、绑定生命周期上下文与侧表测试守卫 |
| `CLV-P2-2` | ✅ Completed | `efc4b08` (`2f1b408`) | i18n 守卫与 UX 抛光：迁移 8 个 `uiapp` 视图至中英双语表，新增 AST i18n 守卫单测 |
| `CLV-P2-3` | ✅ Completed | `f7efe8e` (`452163f`) | 守护进程生命周期收口：追踪主进程 goroutine/timer、启用主动 Watchdog 自愈与遥测上报、移除死代码 `lru` |
| `CLV-P2-4` | ✅ Completed | `32108e5` (`0404df8`) | IMK 死残留清理（删除 `cmd/clavis-imk/` 与 `internal/bridge/imk_ipc.go`）、确立 `docs/ROADMAP.md` 唯一真源、刷新 `README.md`、补齐 11-23~24 新特性三篇事实规格 |
| `CLV-P2-5` | ✅ Completed | `fa500e5` | 收口清理最后一张全局侧表 `clipboardTTLSync` 并对齐拆文件后的 i18n AST 守卫基线 |

---

### Phase 3（`CLV-P3`）：数据一致性、模板平台与多设备密文同步 — **Completed**

| 批次 | 状态 | 合并提交（实现提交） | 核心交付 |
| --- | --- | --- | --- |
| `CLV-P3-1` | ✅ Completed | `84ea939` (`bcf8c6e`) | 统一 SQLite Schema 迁移框架（单库独立版本号、迁移前自动备份、单库事务与未知版本 fail-closed）、Bigram 冷启动快照与可交换 `MergeLearning` 合并（原计划 P3-1 + P3-2 合并落地，参见 `docs/backend/schema-migration.md` 与 `docs/design/ime-dictionary-architecture.md`） |
| `CLV-P3-2` | ✅ Completed | `f3d1bc3` (`a1c7291`) | Template Platform T5：解锁多语言模板契约、激活设置页模板库管理 UI（`uiapp/settings_templates.go`）与 Prompt Composer 完整接线（参见 `docs/design/template-platform.md`） |
| `CLV-P3-3` | 🟡 基础层已合入，用户闭环未验收 | `3166819` (`027d280`) | 密码学 v2、ADK 轮换、共享目录 `DirTransport`、`clavis sync` CLI 与只读状态接线已存在；初始化、配对、恢复码和冲突 UI 尚未形成 1.0 可用闭环 |

---

### Phase 4（`CLV-P4`）：跨平台校验、CI/打包与可选扩展 — **In Progress**

| 批次 | 状态 | 范围与交付进展 |
| --- | --- | --- |
| `CLV-P4-1` | 🔄 In Progress（代码推进中；⏳ 待 Windows 真机签收） | Windows Parity 收口与桥接测试：补齐 `internal/bridge/*_windows_test.go`、`internal/capture` 区域框选、交叉编译门禁与诊断能力对账（参见 `docs/windows-parity-audit.md`）；**真实 Windows 硬件手测签收待机主完成** |
| `CLV-P4-2` | ✅ Completed（Wave 4 `clv/p4-ci-packaging`） | GitHub Actions 跨平台 CI（`.github/workflows/ci.yml`：三平台 `go vet`、`go test -race`、Windows 测试交叉编译、`--smoke-check` / `--self-check` / `clavis sync plan`）、`version.go` `-ldflags -X` 注入与单测、`scripts/package.sh` / `package-all.sh` / `version.sh` / `device-beat.sh` / `device-beat.ps1` 加固（含多平台 `clavis-cli` 打包、Linux `.tar.gz` 与 `.sha256` 清单）（D3） |
| `CLV-P4-3` | 🔄 可选扩展，非 1.0 | `NotificationStore`、本地模型 C1 路由和 MCP stdio 继续保持隔离。Magpie 专页、ACP 和通用多步 Agent 编排不进入路线。 |

### Wave 7（CLV-W7）：统一基线后的签收收口 — **Merged, sign-off pending**

| 合入提交 | 当前事实 | 1.0 口径 |
| --- | --- | --- |
| e5dbfc6 | Windows bridge/hook/capture parity helpers and portability tests | 保留三平台 vet/build/test 信号；Windows 真机仍不计入 1.0 ready |
| ed619e0 | Release QA race/fixture/self-check hardening | 已进入当前门禁；真实桌面权限和 A1–A16 仍需人工签收 |
| 7f8abbc | Settings sync foundation、独立 sync keystore、DirTransport 和受控 GUI 流程 | 基础层可用；初始化/配对/恢复码/冲突的跨设备 E2E 仍归 1.1 |
| 0f761c7 | Herdr 0.9.5 grammar、Console（含 ⌘8）、受控 focus/rename/send/wait 和实时诊断 | 作为 macOS 1.0 控制面，Herdr binary 仍可缺省并安全降级 |
| a73155a | App Schema v6、Capture Asset Library 的 Pocket/View/Board、OCR FTS 和离线 OCR 队列 | 资产元数据和本地关系能力合入；不新增独立 ⌘9 Assets Hub 承诺 |

当前机械证据入口如下，所有输出都应绑定待签收的候选 SHA：

```bash
make ci-pr
scripts/provider-smoke.sh offline
scripts/provider-smoke.sh real   # 需要维护者提供非生产文本/Vision 凭据
scripts/migration-drill.sh
```

make ci-pr 已包含 uiapp、internal/watcher race、三平台 vet/build、全量测试和隔离 --smoke-check / --self-check / clavis sync plan。real provider、桌面权限、A1–A16 与 make setup-signing && make install-local 属于真实环境签收，不由离线命令代替。

#### 硬件与人工签收待办（Pending Owner Hardware Verification）

以下两项无法由无头 CI 或纯单测替代，须由机主在真实桌面环境完成最终签收后方可关闭对应里程碑：

- [ ] **Windows 真机硬件签收**：在真实 Windows 设备拉取 `main` 构建运行，执行 `scripts/device-beat.ps1` 记录心跳，手测验证低级键钩子/热键恢复、IMM32/TSF 输入法切换、`ProbeSelection` 划词与区域截图标注流程。
- [ ] **macOS 交互式 A1–A16 GUI 手测矩阵**：在已授予 Accessibility / Input Monitoring / Screen Recording 权限的 macOS 桌面会话中，逐项回归验证 Capsule、第二输入法候选窗、划词悬浮条、区域截图标注、Security Vault 安全剪贴板与 Herdr 控制面交互。

---

## 3. 明确不做与冻结范围

- **原生 IMK / TSF 输入法宿主**：永久否决（D2）。Clavis 定位为英文系统输入法之上的「第二输入法」，不追求内联组字或提权窗口接管。
- **`internal/plugins` 与 `internal/skills` 扩展**：代码保持编译通过与冻结状态（D2），不再新增宿主扩展面。
- **2.0 外部商业分发链路**：苹果公证、自动更新器、模板发布市场、团队云账号与实时 CRDT 协同不在 1.x 路线内（D3）。
- **通用多步 Agent 编排**：超过单步/受控提示的复杂编排交由 `herdr` 独立处理，Clavis 仅提供发现、预览与显式确认控制面。
- **ACP、Magpie 专页和身份中心**：当前没有可验收的 ACP 实现，Magpie 只使用通用 profile，`identities.toml` 只保留兼容配置。它们不属于 1.0 产品入口。
- **P5 统一标签/注释系统与独立 Assets Hub**：P5 的 schema、纯函数和测试继续保留，直到有 runtime consumer 前不作为已交付用户能力；Assets 通过 Omnibox、Manage 和 Settings 访问。

---

## 4. 风险与协作纪律

1. **禁止未关账的旧文档继续误导**：每个阶段合入后须同步更新本文件状态与基线 SHA，避免重复盘点已落地项。
2. **并行 worktree 文件归属隔离**：同一目录不同职责必须按文件显式划分（尤其是 `uiapp/` 与 `internal/bridge/`），严禁使用 `git add -A`。
3. **跨平台编译门禁常绿**：任何合入前必须通过 `go vet ./...`、`GOOS=windows GOARCH=amd64 go vet ./...`、`GOOS=linux GOARCH=amd64 go vet ./...` 与相关包 `-count=1` 单测，并确保 `.github/workflows/ci.yml` 全绿。

---

## 5. 设计文档索引

### 当前事实规格（Ground Truth）
- **截图标注与媒体存储**：[`docs/design/capture-annotate-spec.md`](design/capture-annotate-spec.md)
- **Herdr 控制面与 Agent 会话**：[`docs/design/herdr-control-plane-spec.md`](design/herdr-control-plane-spec.md)
- **AI 工作台、OCR/翻译与续写**：[`docs/design/ai-workbench-spec.md`](design/ai-workbench-spec.md)
- **视觉语言与空间 3D 规范**：[`docs/design/visual-language.md`](design/visual-language.md)
- **模板平台（Phase 3 已落地）**：[`docs/design/template-platform.md`](design/template-platform.md)
- **多设备同步（Phase 3 基础层已合入，用户闭环待补）**：[`docs/design/multi-device.md`](design/multi-device.md)
- **SQLite 迁移契约（Phase 3 已落地）**：[`docs/backend/schema-migration.md`](backend/schema-migration.md)
- **Windows 能力对账（Phase 4）**：[`docs/windows-parity-audit.md`](windows-parity-audit.md)
- **1.0 范围真相**：[`docs/design/scope-1.0.md`](design/scope-1.0.md)

### 已取代 / 历史归档文档（顶部已标注状态横幅）
- [`docs/design/security-vault-plan.md`](design/security-vault-plan.md)（已实现并由 `CLV-P0-1` 升级为 `vault_secrets.enc` AES-256-GCM）
- [`docs/design/clipboard-jank-review.md`](design/clipboard-jank-review.md)（方案 B 全部 4 个 commit 已于 `CLV-P1-4` 收口）
- [`docs/design/agent-integration-spec.md`](design/agent-integration-spec.md)（已由 `herdr-control-plane-spec.md` 与 `CLV-P0-2`/`CLV-P1-3` 取代）
- [`docs/design/clavis-followup-spec.md`](design/clavis-followup-spec.md)（已拆分收口至 `CLV-P0`–`CLV-P4`）
- [`docs/design/backend-roadmap.md`](design/backend-roadmap.md)（2026-11-20 盘点，剩余项并入 `CLV-P3`/`CLV-P4`）
- [`docs/design/unmerged-branches.md`](design/unmerged-branches.md)（2026-11-22 分支盘点历史记录）

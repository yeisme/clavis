# Clavis 1.0 签收记录

基线：main a73155a（2026-11-29）
工作区：feat/1.0-signoff-docs
签收状态：**机械门禁通过，真实 provider、桌面手测和签名安装待维护者完成**

## 机械门禁

| 证据 | 命令 | 状态 | 结果 |
| --- | --- | --- | --- |
| 完整 PR 门禁 | make ci-pr | ✅ | 三平台 go vet、Windows/Linux build、全量测试、uiapp 与 internal/watcher race、隔离 --smoke-check / --self-check / clavis sync plan 全部通过 |
| 离线 Provider Smoke | scripts/provider-smoke.sh offline | ✅ | 文本、Vision、缺 key、超时、无 Herdr 五条稳定契约通过 |
| 旧库迁移演练 | scripts/migration-drill.sh | ✅ | v0/v1/v2 重开迁移到 v6、WAL/备份摘要、未知版本拒绝和 failpoint rollback 通过 |
| 真实 Provider Smoke | scripts/provider-smoke.sh real | ⏳ | 需要维护者提供非生产 OpenAI-compatible 文本/Vision endpoint、model 和一次性凭据。凭据不写入仓库或日志 |

make ci-pr 的隔离 self-check 显示 Screen Recording 未授权，因此 Annotate/OCR 的真实桌面验收仍保持阻断。离线测试通过不等于 provider 已调用，也不等于桌面权限已签收。

## A1–A16 macOS 手测矩阵

在签收机上完成。每项记录日期、macOS 版本、候选包 SHA-256、权限状态和实际结果。Pending 不能计入 1.0 ready。

| ID | 场景 | 操作与通过条件 | 状态 | 证据 |
| --- | --- | --- | --- | --- |
| A1 | 首次启动与权限引导 | 干净用户目录启动，Onboarding 显示 Accessibility、Input Monitoring、Screen Recording 及受影响功能 | ⏳ | |
| A2 | Capsule / Leader | 双击 Right Option/Command 呼出，Capsule 锚定当前应用并可 Esc 退出 | ⏳ | |
| A3 | Omnibox 六 Tab | ⌘1–⌘6、Tab/Shift+Tab 切换，搜索和主/次动作正确 | ⏳ | |
| A4 | Clipboard 历史 | 复制文本、图片、文件，搜索、预览、粘贴、Pin/Delete 和隐私过滤正确 | ⏳ | |
| A5 | Capture / Annotate | 允许 Screen Recording 后完成区域截图、Rect/Arrow/Mosaic/Text、撤销/重做、PNG 保存/复制 | ⏳ | |
| A6 | Asset Library | 从资产入口搜索 OCR 文本，切换 Grid/Masonry/List/Canvas，创建 Pocket 并确认关系持久化 | ⏳ | |
| A7 | Asset Board / Pin | Canvas 节点缩放/平移、视口裁剪、PinWindow 打开图片，Vault 路径被拒绝 | ⏳ | |
| A8 | Vision OCR | 使用真实 Vision provider 与本地离线 OCR 各完成一张图片，文本和错误状态可区分 | ⏳ | |
| A9 | AI 文本流 | 已配置 profile 完成文本请求，流式输出、停止、重试和 usage 记录正确 | ⏳ | |
| A10 | AI 缺 key / 超时 | 去掉 key 或使用受控超时 endpoint，显示稳定诊断且应用不阻塞启动 | ⏳ | |
| A11 | Selection Bar / Translate | 选中文本触发悬浮条，Translate/Continuation 遵守 Secure Input 和撤销约束 | ⏳ | |
| A12 | Vault TTL | 用户复制 SecretRef，TTL 到期前后粘贴板归属和撤销删除正确，agent 只能看到 metadata | ⏳ | |
| A13 | Herdr Console | ⌘8 打开 Console，status/tasks/agents/diagnostics 可刷新，Herdr 0.9.5 grammar 正确 | ⏳ | |
| A14 | Herdr 无 binary 降级 | 暂时移出 herdr PATH，QuickJump/Console 显示 herdr_unavailable，终端 fallback 可用 | ⏳ | |
| A15 | Second-IME opt-in | 开启 inline-hook second-IME，中文候选和 context rule 生效；关闭后系统输入法恢复 | ⏳ | |
| A16 | 重启与升级恢复 | 退出并重新打开应用，设置、Pocket、Board、Vault metadata、clipboard 和权限提示保持一致 | ⏳ | |

## 签名与本机安装清单

在保留现有 /Applications/Clavis.app 可回滚的 macOS 机器上执行，并把每个命令的 SHA、版本和产物摘要贴回本页。

~~~bash
make setup-signing
make install-local
~~~

| 检查 | 状态 | 证据 |
| --- | --- | --- |
| Clavis Local Signing 身份存在且可用于当前用户 | ⏳ | |
| 安装脚本已备份现有 /Applications/Clavis.app | ⏳ | |
| 新包 codesign --verify --deep --strict 通过，Bundle ID 与版本正确 | ⏳ | |
| 干净用户目录执行 --smoke-check 与 --self-check | ⏳ | |
| 重启后 TCC 权限和 A1–A16 关键路径保持可用 | ⏳ | |
| 记录 .app、ZIP/DMG（如生成）和 CLI 的 SHA-256 | ⏳ | |

本次工作区未自动执行上述安装步骤，因为它们会写入用户钥匙串并替换 /Applications/Clavis.app。签收者完成后应将实际输出、候选 SHA-256、设备和 macOS 版本补入本页。

## 复核命令

~~~bash
git status --short --branch
git diff --check
bash -n scripts/provider-smoke.sh scripts/migration-drill.sh
make ci-pr
scripts/provider-smoke.sh offline
scripts/migration-drill.sh
~~~

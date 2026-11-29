# Clavis 轻资产库 M1–M3 规格

## 目标

轻资产库把截图和本地媒体的**元数据、OCR 文本、用户关系**集中到现有 app SQLite。Pocket 是收集袋，View Popover 是唯一视图切换入口，Board 是可选的空间关系视图。M1 完成入库、Pocket、统一查询和离线 OCR。M2 完成 Board、PinWindow 流转和 120Hz 缓存基线。M3 补齐 Pocket 快捷入袋、顺序 Paste Stack、无限画布拖拽、多选网格对齐、离线主色过滤和 Cmd+8 性能指标。

## 边界

- 文件内容留在原文件路径，SQLite 只保存路径、尺寸、时间、OCR 文本和关系元数据。
- Security Vault 的密文、恢复码、SecretRef 对应的原文和派生内容永远不进入 `capture_assets`、FTS5、Pocket 或 Board。
- OCR 使用 `internal/vision`。darwin 调用 Apple Vision，其他平台返回 `ErrVisionUnavailable`。任务通过 `WorkPool` 的 `LaneBackground` 串行化到低优先级队列。
- 旧 app 数据库按 `migrate.go` 的备份、单事务、fail-closed 契约升级。未知版本只读拒绝，迁移失败保留旧版本和旧表。

## 数据模型

Schema v6 在现有 `capture_assets` 上增加 `ocr_text`、`ocr_status`、`ocr_engine`、`ocr_updated_at_ns` 和 `tags_json`。新增关系表如下。

| 表 | 用途 |
| --- | --- |
| `asset_pockets` | Pocket 名称、颜色、归档状态和更新时间 |
| `pocket_items` | Pocket 与资产的幂等成员关系 |
| `canvas_nodes` | 每个资产一个可持久化 Board 节点，记录坐标、尺寸、层级和状态 |
| `capture_assets_fts` | `ocr_text`、kind、mime、路径和标签 JSON 的 FTS5 外部内容索引 |

`capture_assets_fts` 由 insert/update/delete 触发器保持一致。Pocket 查询使用关系表，标签和收藏使用 `AnnotationStore` 的 `entity_kind=asset` 元数据。

## 查询契约

`taxonomy.ParseFilterQuery` 支持 `#tag`、`-#tag`、`is:fav`、`kind:` 和 `pocket:`。自由文本先走 `capture_assets_fts MATCH`，再用统一 taxonomy 规则收敛标签、收藏和 facet。查询结果按 pinned、创建时间和 ID 稳定排序。

## OCR 生命周期

1. 资产入库后可调用 `AssetOCRIndexer.Enqueue`。
2. 入队立即写入 `ocr_status=pending`。
3. 后台任务读取本地图片，调用 Vision，成功写入 `ready`、引擎和文本，失败写入 `failed` 或 `unavailable`。
4. 同一资产使用 `SubmitLatest` 去重，取消只通过 context 同步传播。

OCR 路径会拒绝 Vault 目录、`vault_secrets.enc` 和 `.vault` 文件段。数据库不接收原始图片字节。主色提取只读取允许的本地图片路径，采用有界 RGB 直方图写入 `color:<family>` 和 `color-hex:<hex>` 元数据标签。`color:` 查询先使用已索引标签，再对旧资产做离线回退提取。

## UI 状态

`uiapp/asset_pockets.go` 保存每个 `AppController` 的查询、Pocket、密度、元数据开关和视图模式。媒体截图、截图标注结果和活动 Pin 均可一键入袋。Pocket 到 Paste Stack 按 `added_at_ns` 升序入栈，沿用 Paste Stack 的 FIFO/LIFO 播放规则。`asset_view_popover.go` 提供 Grid、Masonry、List、Canvas 四种轻量视图。`asset_board_view.go` 提供 viewport 裁剪、0.25–4 倍缩放、节点拖拽 300ms debounce 持久化、多选自动网格对齐、`pkg/core/annotate` 的 Text/Arrow 语义和现有 PinWindow Ghost Mode 双向同步。

Board 只布局视口相交节点，10,000 节点基准使用同一裁剪路径。缩略图由 `ByteLRU` 字节预算缓存承载，缓存驱逐不影响持久化节点。Paste Stack 只通过现有媒体 ID 关联 Pocket，不把纯文本复制进轻资产表。

## 验收门槛

- v5 数据库迁移到 v6，并覆盖 before/after failpoint 回滚。
- storage、vision、taxonomy、uiapp 定向测试和 race 测试通过。
- `capture_assets_fts` OCR 查询、Pocket 过滤、收藏和标签查询覆盖单测。
- 三平台 `go vet` 通过。ByteLRU/Board 视口 benchmark 记录条目数、字节占用和每帧布局预算。
- Cmd+8 Console 资产性能卡显示 120Hz 帧预算、视口节点数、ByteLRU 命中率/字节占用和离线 OCR 队列深度。

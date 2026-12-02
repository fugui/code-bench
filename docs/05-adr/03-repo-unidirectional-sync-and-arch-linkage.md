# ADR-03: 代码仓单向治理流（`code-pipeline -> code-bench`）与三端架构关联联动

- **文档编号**：`03-repo-unidirectional-sync-and-arch-linkage.md`
- **日期**：2026-12-02
- **状态**：`Accepted（已审阅定稿 — v1.1）`
- **主责仓库**：`code-common`（共享 `Repository` 模型扩展）、`code-bench`（共享表 DDL 唯一归口、单向同步接收 API、权限收口、代码仓只读总目录与架构树联动）、`code-pipeline`（物理仓唯一源头与修订入口、内部同步客户端、审批与后台增量推送、被管大盘关联展示）
- **兼容/零破坏核查仓库**：`code-shield`、`code-archdoc`、`code-contract`、`code-pdm`、`code-markdocx`
- **关联文档**：[ADR-01 架构元素四级层级演进](01-arch-element-product-tier-and-metadata-extension.md)、[ADR-02 部门表树化与 iData 组织人事自动同步](02-department-tree-and-idata-sync.md)、[ADR-03 详细设计与任务分解](03-repo-unidirectional-sync-tasks.md)

### 修订记录

| 版本 | 日期 | 修订说明 |
| :--- | :--- | :--- |
| **v1.0** | 2026-12-02 | 初稿提案：确立 `Git 托管平台 -> code-pipeline -> code-bench -> 下游消费方` 严格单向数据流与零反向依赖原则；定义 `managed_repositories <-> repositories <-> architecture_elements` 数据映射与主外键模型；设计服务端内部同步 API（人工透传 + 后台服务 JWT）、存量基线 M-0 双模式回迁、权限收口与超管兜底、以及三端关联展示与互操作闭环。 |
| **v1.1** | 2026-12-02 | 审阅通过定稿，正式启动五阶段 TDD 实施。 |

---

## 1. 背景与现状基线 (Context)

目前平台内围绕“代码仓与软件架构”存在三个核心工作面，共享同一个 PostgreSQL 数据库（`code_shield`）并挂载在 CodeBench 门户下，但相互之间长期处于**弱关联甚至信息孤岛**状态：

| 工作面与路由入口 | 核心表与当前代码位置 | 当前定位 | 现存割裂与痛点 |
| :--- | :--- | :--- | :--- |
| **1. 被管代码仓大盘**<br>`/pipeline/managed-repos/hub` | `managed_repositories`<br>`code-pipeline/models/models.go`<br>`code-pipeline/frontend/src/pages/ManagedRepos.tsx` | 从远程 Git 平台（CodeHub）按嵌套组递归同步的**物理代码仓全景与治理台账**（主键 `ID` 即远程 `ProjectID`） | ① 同步进来的仓（`services/group_sync_queue.go`）无法感知哪些已在 `code-bench` 纳管；<br>② 缺少 `PATCH /managed-repos/:id` 修订接口，同步进来的存量仓无法补填负责人/部门/子系统；<br>③ 看不到仓库被哪些功能组/功能模块绑定。 |
| **2. CodeBench 代码仓管理**<br>`/admin/teams/repositories` | `repositories`<br>`code-bench/models/models.go`<br>`code-bench/frontend/src/pages/Repositories.tsx` | 面向全平台（`code-shield`、`code-archdoc`、`code-contract`、`code-pipeline` 流水线）消费的**业务纳管共享台账** | ① 与 `managed_repositories` 双轨并存，人工贴 URL 或 CSV 导入易漏 `project_id` 或产生元数据漂移；<br>② 看不到仓库在托管平台的所属分组、远程归档状态及分支健康；<br>③ 只展示粗粒度子系统，看不到挂载的具体架构功能模块。 |
| **3. CodeBench 架构元素**<br>`/admin/teams/architecture` | `architecture_elements`<br>`code-bench/models/models.go`<br>`code-bench/frontend/src/pages/ArchitectureTab.tsx` | 四级架构树：<br>`product -> subsystem -> group -> module` | ① 选中 `product`/`subsystem` 时看不到其下归属的代码仓清单；<br>② 选中 `group`/`module` 时“关联代码仓”仅渲染为裸 Git 外链，无法直达 Bench 台账或 Pipeline 管控大盘；<br>③ 代码仓下拉为原生 `<select>` 且无法选择尚未纳管进 Bench 的托管仓。 |

### 关键架构约束（已在讨论中拍板）

1. **严格单向流动，禁止反向依赖**：平台整体分层是 `code-bench` 作为全平台共享主数据底座，各业务子系统单向依赖 `code-bench`。若由 `code-bench` 修改 `repositories` 后去反向写 `code-pipeline` 私有表 `managed_repositories`，将引入循环依赖。因此必须逐步收口 `code-bench` 中代码仓的修订能力，将数据流确立为 **`Git 托管平台 -> code-pipeline -> code-bench -> 其它消费子系统`** 的有向无环图（DAG）。
2. **存量数据先基线回迁，再锁定单向流**：历史上大量仓库的 `owner_id`、`department_id`、`subsystem_id`、`related_members` 仅维护在 `code-bench` 的 `repositories` 中，而 `managed_repositories` 相应字段多为空。切换前必须先执行一次性对齐回迁（M-0），再启用持续单向推送，防止反向覆盖丢失历史人工维护的元数据。
3. **服务端内部推送为主，保留超管应急兜底**：`code-pipeline -> code-bench` 的同步通过**服务端内部调用 `code-bench` 同步 API** 完成（支持人工动作与后台定时同步自动推进）；`code-bench` 原则上不应存在脱离 `code-pipeline` 独立维护的代码仓，但对 `super_admin` 保留受控手工兜底入口。

---

## 2. 目标与非目标 (Goals / Non-Goals)

### 目标
- **G-1 确立单向治理流（零反向依赖）**：`code-pipeline` 作为代码仓物理发现与元数据修订唯一源头，通过服务端内部 HTTP API 单向 Upsert 同步至 `code-bench`；`code-bench` 不读、不写 `managed_repositories` 表。
- **G-2 稳定主键与精准对齐**：建立 `CAST(managed_repositories.id AS TEXT) = repositories.project_id`（主锚点）与标准化 URL 路径（兜底锚点）的映射契约；同步过程保持 `repositories.id` 稳定不删不建，确保 `code-shield`、`code-archdoc`、`code-contract`、`architecture_elements.repo_id`、`execution_schemes.repository_id` 等下游外键零破坏。
- **G-3 存量基线平滑回迁**：提供幂等、支持 `dry-run` 预检与差异核对报告的 M-0 回迁工具，安全合并两表存量元数据。
- **G-4 权限收口与受控兜底**：`code-bench` `/admin/teams/repositories` 对 `bench_admin` 转为只读总目录；代码仓写接口收口为 `super_admin` 专属兜底；同时补齐 `code-pipeline` 的单/批量元数据编辑能力与 `/api/arch-elements` 写接口角色鉴权。
- **G-5 三端关联展示与互操作闭环**：在 `/pipeline/managed-repos/hub`、`/admin/teams/repositories`、`/admin/teams/architecture` 三端实现“纳管态 + 托管态 + 架构关联态”双向/三向可见、跨微前端深链互跳与一步闭环操作。

### 非目标
- **N-1 不合并两张仓库表**：保留 `managed_repositories`（托管平台全量镜像与治理台账）与 `repositories`（经“纳管”动作发布的平台共享只读台账）各自独立的业务生命周期，不强制将未纳管的历史测试仓/临时仓全部写入 `repositories`。
- **N-2 不迁移 `architecture_elements` 归属**：四级架构树仍归属 `code-bench` 作为全平台共享主数据维护；`code-pipeline` 仅只读读取或通过 `code-bench` API 发起快捷模块绑定。
- **N-3 不强绑定物理删除**：远程仓库被归档或删除、或在 `code-pipeline` 取消纳管时，不物理删除 `repositories` 记录，统一采用软停用（`is_active = false` / `is_archived = true`）以保护历史扫描报告、文档与审计追溯。
- **N-4 独立部署零强耦合**：当 `code-pipeline` 以 `standalone_mode: true` 运行且未配置 `bench_sync.base_url` 时，本地托管功能仍可正常工作，不强依赖 `code-bench` 在线。

---

## 3. 方案选型 (Options Considered)

### 3.1 元数据同步方向选型

| 候选方案 | 核心做法 | 优点 | 缺点与风险 | 结论 |
| :--- | :--- | :--- | :--- | :---: |
| **A. 双向同步** | `code-bench` 改后写 `managed_repositories`，`code-pipeline` 改后写 `repositories` | 两个页面都能改 | 引入循环依赖；并发修改易覆盖打架；须维护双边冲突解决 | ❌ **否决** |
| **B. 跨服务直写共享库** | `code-pipeline` 直接用 SQL/GORM 写 `repositories` 表 | 无 HTTP 调用开销 | 绕过 `code-bench` 校验与 `commonAudit` Diff 审计；违反多服务 DDL/写边界契约 | ❌ **否决** |
| **C. 严格单向流 + 服务端内部 API** | `code-pipeline` 修订后通过服务端内部 HTTP API 调 `code-bench` Upsert 接口；`code-bench` 仅留超管兜底 | **零反向依赖（DAG）**；复用 `code-bench` 防重/消歧/审计；支持后台队列自动同步归档与重命名 | 需新增 `code-pipeline` 修订界面、内部服务 JWT 鉴权与失败重试标记 | ✅ **采纳** |

### 3.2 `code-bench` 感知托管状态的方式

| 候选方案 | 核心做法 | 优点 | 缺点与风险 | 结论 |
| :--- | :--- | :--- | :--- | :---: |
| **A. `code-bench` 直查 `managed_repositories` 表** | 在 `code-bench/handlers/repo.go` Join 查询 `managed_repositories` | 无需新增列 | 造成 `code-bench` 底座反向依赖 `code-pipeline` 私有表，独立单测与部署受限 | ❌ **否决** |
| **B. `repositories` 冗余只读托管快照字段** | `repositories` 新增 `source_type`、`managed_group_path`、`is_archived`、`source_synced_at`，由同步 API 单向写入 | `code-bench` 零跨表依赖；任意下游消费方都能直接感知是否归档与来源分组 | 需在 `code-common` 与 `code-bench` 扩充 4 个通用字段 | ✅ **采纳** |

---

## 4. 详细设计 (Detailed Design)

### 4.1 整体单向架构与关联模型

```mermaid
flowchart LR
    GIT["远程 Git 托管平台 (CodeHub)"]
    PIPE["code-pipeline: managed_repositories\n(唯一代码仓发现、修订与生命周期源头)"]
    BENCH["code-bench: repositories\n(全平台共享只读台账)"]
    ARCH["code-bench: architecture_elements\n(四级架构树: 产品/子系统/功能组/模块)"]
    SUBS["下游消费方\n(code-shield / code-archdoc / code-contract / pipeline 流水线)"]

    GIT -- "1. 按嵌套组递归同步 & 审批建仓" --> PIPE
    PIPE -- "2. 服务端内部 API 单向 Upsert\n(人工透传 / 后台服务 JWT)" --> BENCH
    PIPE -. "只读参考产品与子系统\n快捷调用 API 绑定模块" .-> ARCH
    BENCH -- "3. 粗粒度归属: subsystem_id" --> ARCH
    ARCH -- "4. 细粒度代码落地: repo_id + subdirectory" --> BENCH
    BENCH -- "5. 共享只读主数据" --> SUBS
```

**关联锚点与两层架构关系说明**：
1. **托管仓 ↔ Bench 仓唯一映射**：
   - **主锚点**：`CAST(managed_repositories.id AS TEXT) = repositories.project_id`（托管平台 Project ID）。
   - **兜底锚点**：历史记录 `project_id` 为空时，基于标准化仓库路径 `extractRepoPath(url)`（去除协议、端口与末尾 `.git`）进行对齐并回填 `project_id`。
   - **主键稳定性**：同步始终执行 **Upsert**（命中则原地 `UPDATE`，未命中才 `INSERT`），**严禁删后重建**，保证 `repositories.id` 永久稳定。
2. **架构与代码仓的两层正交关系**：
   - **归属层（子系统级）**：`repositories.subsystem_id -> architecture_elements(type='subsystem')`（同时维护快照 `service_group = elem.identifier`），表达“该代码仓归属哪个产品下的哪个子系统”。
   - **落地层（功能组/模块级）**：`architecture_elements.repo_id -> repositories.id`（配合 `subdirectory` 与 `build_dir`），表达“该架构节点的代码落在哪个代码仓的哪个目录”，天然支持 Monorepo 一仓挂多模块、跨子系统代码复用。

---

### 4.2 数据模型与索引契约

> 延续 ADR-02 确立的“共享表 DDL 唯一归口 `code-bench`”原则：共享模型定义在 `code-common/backend/models/`，**禁止在共享模型 GORM struct tag 中使用 PostgreSQL 专属语法或给可为空串的唯一键加 `uniqueIndex` tag**，保证 SQLite 单测隔离库兼容；PostgreSQL 部分唯一索引由 `code-bench/database` 幂等迁移助手创建。

#### 4.2.1 `code-common/backend/models/repository.go`（`code-bench` 同表同步）

```go
type Repository struct {
	// 既有字段保持不变: ID, DepartmentID, Department, Name, ProjectID, URL, HTTPURL,
	// OwnerID, Owner, Branch, SubsystemID, ServiceGroup, RelatedMembers, IsActive,
	// LastCommitHash, ReportCount, CreatedAt

	// 新增通用托管元信息快照（由 code-pipeline 单向推送写入，code-bench 只读展示）
	SourceType       string     `gorm:"size:20;default:'manual';index" json:"source_type"` // "managed" | "manual"
	ManagedGroupPath string     `gorm:"size:255;default:''" json:"managed_group_path"`     // 如 "tech/infra"
	IsArchived       bool       `gorm:"default:false;index" json:"is_archived"`            // 托管平台是否已归档
	SourceSyncedAt   *time.Time `json:"source_synced_at,omitempty"`                        // 最近一次来源同步时间
}
```

#### 4.2.2 `code-bench/models/models.go` 与 `code-archdoc/models/shared.go` 同步说明
- `code-bench/models/models.go` 的 `Repository` 结构体须同步补充上述 4 个字段及索引 tag（且保留原有的 `ProductID`、`Subsystem` 关联字段）。
- `code-shield/models/models.go` 与 `code-contract`（已直接别名 `commonModels.Repository`）因不在生产启动迁移共享表，仅在读取需要时可自然识别新字段，零停机兼容。
- `code-archdoc/models/shared.go` 已直接别名 `commonModels.Repository`，自动获得全部新字段类型定义。

#### 4.2.3 PostgreSQL 幂等索引助手（`code-bench/database/repo_indexes.go`）
参考 `EnsureDepartmentTreeIndexes`（`code-bench/database/dept_indexes.go`）模式，在 `code-bench` 启动与迁移工具中幂等执行：
- `CREATE UNIQUE INDEX IF NOT EXISTS idx_repositories_project_id ON repositories (project_id) WHERE project_id <> '';`（消除不同仓误绑同一远程 `project_id` 的隐患，同时允许手工仓 `project_id=''` 共存）。
- `CREATE INDEX IF NOT EXISTS idx_architecture_elements_repo_id ON architecture_elements (repo_id);`（加速“按代码仓反查架构模块”及三端聚合）。

#### 4.2.4 `code-pipeline/models/models.go`（`ManagedRepository` 与审批单扩展）

```go
// ManagedRepository 新增字段（由 code-pipeline 自行 AutoMigrate OwnModels）
RelatedMembers  datatypes.JSON `json:"related_members"`                              // 抄送/相关人员列表（上收至唯一源头）
SyncToBench     bool           `gorm:"default:false;index" json:"sync_to_bench"`     // 是否已启用纳管至 CodeBench
BenchSyncStatus string         `gorm:"size:20;default:''" json:"bench_sync_status"`  // "" | "synced" | "failed"
BenchSyncError  string         `gorm:"type:text" json:"bench_sync_error,omitempty"`  // 最近同步失败原因
BenchSyncedAt   *time.Time     `json:"bench_synced_at,omitempty"`                    // 最近成功推送到 Bench 的时间
```

同步在 `ManagedRepoApproval`（`type = 'repo_create'`）增加：
```go
SyncToBench bool `gorm:"default:true" json:"sync_to_bench"` // 审批建仓通过后是否自动纳管至 CodeBench（默认开启）
```

---

### 4.3 服务端内部单向同步机制（`code-pipeline -> code-bench`）

#### 4.3.1 配置与双模鉴权设计

在 `code-pipeline/models/config.go` 新增 `BenchSyncConfig`：
```yaml
bench_sync:
  base_url: "http://127.0.0.1:8000" # code-bench 后端地址；为空时跳过同步（兼容独立部署）
  timeout: 10s                       # 单次内部 HTTP 请求超时
  retry_count: 2                     # 网络瞬断/5xx 重试次数
```

**双模鉴权策略（复用现有统一 JWT 体系 `code-common/backend/auth`）**：
1. **人工操作透传模式**（前端触发单/批量纳管、编辑元数据、审批建仓、重试同步）：
   `code-pipeline` 服务端从请求头提取当前用户的 `Authorization: Bearer <token>`，直接透传给 `code-bench`。`code-bench` 解析 JWT 后，`commonAudit` 能精确记录真实操作人的 `UserID`/`Name`/`Email`，保持审计链路不断裂。
2. **后台任务内部签名模式**（`services/group_sync_queue.go` 递归同步、定时分支审计感知改名/归档）：
   无用户 HTTP 上下文时，`code-pipeline` 使用与 `code-bench` 共享的 `auth.jwt_secret`，结合配置的 `auth.system_user_id`（默认 `1`），调用 `commonAuth.GenerateToken(..., roles: ["pipeline_admin"], duration: 2 * time.Minute)` 动态签发短时效内部 JWT 发起请求。`code-bench` 通过 `RequireAdmin(RoleBenchAdmin, RolePipelineAdmin)` 放行并记录系统自动同步审计。

```mermaid
sequenceDiagram
    autonumber
    participant User as "管理员 / 研发"
    participant PipeUI as "ManagedRepos 前端"
    participant PipeSrv as "code-pipeline 后端"
    participant BenchAPI as "code-bench 内部同步 API"
    participant Audit as "sys_audit_logs"

    User->>PipeUI: "编辑仓库或勾选纳管至 CodeBench"
    PipeUI->>PipeSrv: "PATCH /api/managed-repos/:id 或 POST /onboard-bench"
    PipeSrv->>PipeSrv: "更新本地 managed_repositories\n(事务保存, 不阻断)"
    alt "sync_to_bench == true 且 bench_sync.base_url 已配置"
        PipeSrv->>BenchAPI: "POST /api/repos/sync-from-managed\n(透传用户 Bearer Token)"
        BenchAPI->>BenchAPI: "鉴权(bench_admin/pipeline_admin)\n按 project_id / URL Upsert repositories\n保持 ID 不变"
        BenchAPI->>Audit: "记录字段级 Diff 审计 (source=pipeline_sync)"
        BenchAPI-->>PipeSrv: "返回 sync_results (bench_repo_id, action)"
        PipeSrv->>PipeSrv: "更新 bench_sync_status='synced', bench_synced_at"
    else "推送失败或超时"
        PipeSrv->>PipeSrv: "标记 bench_sync_status='failed', 记录 bench_sync_error"
    end
    PipeSrv-->>PipeUI: "返回最新仓库状态及同步结果提示"
```

#### 4.3.2 `code-bench` 同步接收接口契约

1. **`POST /api/repos/sync-from-managed`**（单条或批量 Upsert，单批上限 200 条）
   - **权限**：`commonAuth.RequireAdmin(commonAuth.RoleBenchAdmin, commonAuth.RolePipelineAdmin)`（`super_admin` 自动放行）。
   - **匹配优先级**：
     1. 精确匹配 `project_id = item.project_id`（非空）；
     2. 兜底匹配标准化路径 `extractRepoPath(url)` / `extractRepoPath(http_url)`；
     3. 均未命中则检查 `LOWER(name)` 是否冲突：若已有同名且 `project_id` 为空则按同名异常报 `conflict`（交由运维确认，不盲目合并避免误覆盖）；无冲突则 `INSERT` 新记录。
   - **字段覆盖规则**：
     - 同步写入：`name`、`project_id`、`url`、`http_url`、`branch`、`owner_id`（若推送为 `0` 且原记录已有非空负责人则保留原值或按系统兜底策略校验存在性）、`department_id`、`subsystem_id`（及其快照 `service_group`）、`related_members`（若请求体显式携带）、`source_type = "managed"`、`managed_group_path`、`is_archived`、`source_synced_at`。
     - 活跃态规则：`is_active = !item.is_archived && item.is_active`（当托管仓被远程归档时，自动置 `is_archived = true`、`is_active = false`，但不删除记录）。
   - **响应**：逐条返回 `{ project_id, bench_repo_id, action: "created" | "updated" | "conflict" | "error", error? }`，支持部分成功。

2. **`POST /api/repos/deactivate-from-managed`**（取消纳管软停用）
   - **权限**：`commonAuth.RequireAdmin(commonAuth.RoleBenchAdmin, commonAuth.RolePipelineAdmin)`。
   - **行为**：按 `project_ids` 批量将匹配记录设为 `is_active = false`、`source_synced_at = now`（保留 `repositories` 行与历史外键），并返回受影响的架构元素数量及详情提示，方便前端提醒操作人处理已挂载模块。

#### 4.3.3 `code-pipeline` 四类推送触发点

| 触发场景 | 接口 / 执行位置 | 同步时机与失败策略 |
| :--- | :--- | :--- |
| **1. 手动纳管 / 取消纳管** | `POST /api/managed-repos/onboard-bench`（单/批）<br>`POST /api/managed-repos/offboard-bench` | 更新 `sync_to_bench` 后立即调用 `code-bench` 同步；若 `code-bench` 返回失败或部分冲突，返回结构化明细，失败项置 `bench_sync_status = "failed"` 供重试。 |
| **2. 修订仓库元数据** | 新增 `PATCH /api/managed-repos/:id` 与 `PATCH /api/managed-repos/batch` | 先持久化 `managed_repositories`；若 `sync_to_bench == true`，立即推送到 `code-bench`；推送失败不回滚本地修订，仅记录 `bench_sync_status = "failed"` 并透出告警。 |
| **3. 审批建仓核准通过** | `ApproveManagedApproval`（`handlers/managed_approval.go`） | 若审批单 `sync_to_bench == true`（默认开启），远程建仓并保存 `ManagedRepository` 后自动推送至 `code-bench`。 |
| **4. 后台递归同步感知变更** | `syncSingleGroupDirect`（`services/group_sync_queue.go`） | 仅针对 `sync_to_bench == true` 且在本次拉取中发生 `name`、`ssh_url`、`http_url`、`is_archived`、`managed_group_path` 变化的仓库（或之前处于 `bench_sync_status = "failed"` 的仓库），在组同步结束后汇总批次推送（使用服务 JWT）。 |

此外提供幂等重试接口：`POST /api/managed-repos/:id/retry-sync`（及批量重试），专用于补偿 `bench_sync_status = "failed"` 的记录。

---

### 4.4 存量数据基线回迁方案（M-0 双模式迁移工具）

在锁定单向流与收口 `code-bench` 编辑能力前，必须在 `code-bench/scripts/migrate_repo_baseline.go`（或统一运维工具）提供一次性幂等对齐脚本，避免历史数据丢失。

| 模式 | 核心行为 | 产出物 / 安全保障 |
| :--- | :--- | :--- |
| **Mode 1: `--mode=precheck`（只读预检）** | 1. 加载全量 `repositories` 与 `managed_repositories`；<br>2. 按 `project_id`（主）和 `extractRepoPath(url)`（兜底）建立双向匹配；<br>3. 识别字段差异（`owner_id`、`department_id`、`subsystem_id`、`branch`、`related_members`、`is_archived`）；<br>4. 识别未命中 `managed_repositories` 的 Bench 孤立仓与远程未同步的仓库。 | 仅读库零写入，输出 3 份 CSV：<br>① `matched_backfill.csv`（待打通对齐清单）；<br>② `field_conflicts.csv`（两边都有非空值且不一致的复核清单）；<br>③ `bench_orphans.csv`（Bench 中存在但 Pipeline 尚无记录的孤立仓，供管理员决定先同步对应 Group 还是保留为 `manual`）。 |
| **Mode 2: `--mode=execute`（事务执行 + 回滚快照）** | 在单事务或分批事务中执行：<br>1. 先导出 `snapshot.json` 备份两表受影响记录；<br>2. **匹配到的仓库**：<br>&nbsp;&nbsp;- 补全 `repositories.project_id = strconv.Itoa(mg.ID)`、`source_type = "managed"`、`managed_group_path`、`is_archived`、`source_synced_at`；<br>&nbsp;&nbsp;- 将 `managed_repositories.sync_to_bench = true`、`bench_sync_status = "synced"`；<br>&nbsp;&nbsp;- 将 `repositories` 中人工维护的非空 `owner_id` / `department_id` / `subsystem_id` / `related_members` / `branch` **基线回填到 `managed_repositories`**（若两边均非空且冲突，默认以 `repositories` 为初始基线，支持 `--prefer=managed` 参数切换）；<br>3. **未命中的 Bench 孤立仓**：保持原样并标记 `source_type = "manual"`，绝不自动删除。 | 执行前自动调用索引助手创建 PG 部分唯一索引；支持 `--mode=rollback --snapshot=...` 一键回滚。 |

---

### 4.5 权限收口与超管兜底策略

| 接口 / 页面 | 当前状态 | 改造后权限与行为契约 |
| :--- | :--- | :--- |
| `code-bench`: `POST /api/repos`、`PATCH /api/repos/:id`、`DELETE /api/repos/:id`、`POST /api/repos/import` | 仅校验已登录（`apiProtected`），未加角色校验 | 1. 路由挂载 `commonAuth.RequireAdmin()`（**仅 `super_admin` 可调用**，作为系统级兜底入口）；<br>2. 对 `source_type == "managed"` 的仓库，**默认拒绝** `PATCH` 修改核心元数据（返回 `409` 提示“请前往 Code-Pipeline 被管代码仓大盘修订”）；仅当 `super_admin` 显式传入 `force_override=true` 时才允许应急修正，并写入 `AuditLevelP0` 审计。 |
| `code-bench`: `POST/PATCH/DELETE /api/arch-elements` | 仅校验已登录，未加管理员角色校验 | 补充 `commonAuth.RequireAdmin(commonAuth.RoleBenchAdmin)`，防止普通用户越权篡改全局四级架构树。 |
| `code-bench`: `POST /api/repos/sync-from-managed` & `deactivate-from-managed` | 新增 | `commonAuth.RequireAdmin(commonAuth.RoleBenchAdmin, commonAuth.RolePipelineAdmin)`。 |
| `code-pipeline`: `/api/managed-repos*` 写与同步接口 | 已有 `RequireAdmin(RolePipelineAdmin)` | 延续 `RequireAdmin(RolePipelineAdmin)`（`super_admin` 自动放行）；普通用户仅可查看大盘只读关联状态、提交审批申请与跨页跳转。 |
| 前端 `/admin/teams/repositories` | 全员菜单仅管理员可见，所有按钮直接开放 | 1. 对 `bench_admin` 转为**只读共享台账**：移除普通新增/导入/删除按钮，行操作「编辑」改为「去管控大盘修订 ↗」（仅当 `pipeline` 模块已启用且 `project_id` 非空）；<br>2. 仅对 `isSuperAdmin` 在右上角折叠菜单保留「超管兜底：手工录入外部仓 / 强制编辑 / 删除」入口，并带明确警示。 |

---

### 4.6 三端关联展示与互操作设计

#### 4.6.1 读取聚合原则（坚持零反向依赖）
- **`code-pipeline`（上游汇聚视图）**：遵循现有只读共享表模式（如同 `models.Subsystem` 映射 `architecture_elements`），通过新增聚合查询接口 `GET /api/managed-repos/linkage-summary`（或合入 `GetManagedRepos` 可选参数 `with_linkage=true`），在服务端用批量 `IN` 查询 `repositories` 与 `architecture_elements` 并在内存组装 Map（避免 N+1，且前置 `DB.Migrator().HasTable(...)` 防御判断以兼容独立部署）。
- **`code-bench`（底座视图）**：`/admin/teams/repositories` 与 `/admin/teams/architecture` **不查询 `managed_repositories`**，完全基于本库 `repositories`（含新增的 `source_type`、`managed_group_path`、`is_archived`、`source_synced_at`）与 `architecture_elements` 完成关联聚合与展示。

#### 4.6.2 工作面 1：`/pipeline/managed-repos/hub`（代码仓唯一维护源头）

1. **顶部全景统计与可点击筛选条**：
   展示并支持一键点击筛选：`全部同步仓` | `已纳管 Bench` | `未纳管` | `已绑架构模块` | `未关联架构` | `同步失败待重试` | `远程已归档(仍纳管)`。
2. **表格新增「Bench 纳管态」与「架构关联」列**：
   - **Bench 纳管态**：
     - 已纳管（且正常）：绿色胶囊 `已纳管`（展示关联的 `Bench ID`，点击通过深链跳转 `/admin/teams/repositories?repo_id=<bench_id>`）；
     - 同步失败：红色警示胶囊 `同步失败`（Hover 展示 `bench_sync_error`，旁置「重试同步」小按钮）；
     - 已归档未停用或未纳管：灰色胶囊 `未纳管` + 行内快捷「纳管」按钮（仅管理员可见）；
   - **架构关联态**：
     - 第一行展示归属 `产品 / 子系统`（若与 Bench 台账不一致则标轻微告警）；
     - 第二行展示落地模块胶囊：如 `已绑 3 个模块`（Hover 浮层显示 `产品A / 子系统 / 模块名` + `subdirectory`，点击直达 `/admin/teams/architecture?element_id=<id>`）；无绑定且无子系统时显示 `未关联`。
3. **补齐单仓 & 批量元数据修订能力**：
   - 行操作新增「编辑元数据」抽屉（复用 `Drawer`）：编辑 `owner_id`、`department_id`（`<DepartmentTreeSelect>`）、`product_id` + `subsystem_id` 级联、`default_branch`、`language`、`machine_type`、`tags`、`related_members`、`description` 及「同步纳管至 CodeBench」开关。
   - 多选工具栏支持「批量纳管至 Bench」「批量取消纳管」「批量指派子系统/部门/负责人」。
4. **管控抽屉新增第 3 个 Tab：`台账与架构`**：
   - 展示对应 CodeBench 台账信息（含只读直达链接）；
   - 展示挂载在本仓的所有架构元素清单（名称、路径、类型、FD 编码、`subdirectory`、`build_dir`）；
   - 提供「快捷绑定已有模块」与「在此子系统下新建并绑定模块」表单（调用 `code-bench` `/api/arch-elements` 接口完成写入，要求当前用户具备架构编辑权限或在无权限时提示跳转）。
5. **支持深链进入**：识别 `?repo_id=<managed_id>&tab=links|branches|acl`，自动定位分组/过滤该仓并打开管控抽屉定位到指定 Tab。

#### 4.6.3 工作面 2：`/admin/teams/repositories`（全平台共享只读台账）

1. **表格与筛选项增强**：
   - 新增「来源与托管状态」列：基于 `source_type`、`managed_group_path`、`is_archived`、`is_active` 展示托管所属嵌套组胶囊、归档/停用警告徽标，以及 `source_synced_at`（不查 `managed_repositories`）；
   - 「归属产品 / 子系统」列追加显示「挂载模块数（如 `2 个模块`）」，点击气泡展开模块路径并支持一键跳转 `/admin/teams/architecture?element_id=<id>`；
   - 筛选区增加「来源类型（托管同步 / 超管手工）」「是否已归档」「是否已绑定架构模块」过滤。
2. **只读化与跨页修订入口**：
   - 对 `bench_admin` 隐藏原修改/导入/删除表单；行操作提供「查看详情」（只读抽屉，底部附带托管信息摘要及挂载的架构元素清单）与「去管控大盘修订 ↗」（仅在 `pipeline` 模块已启用且 `project_id` 非空时展示，跳转 `/pipeline/managed-repos/hub?repo_id=<project_id>`）；
   - `super_admin` 保留受控折叠兜底入口（手工新增 / 强制覆盖 / 删除）。
3. **支持深链进入**：识别 `?repo_id=<id>` 或 `?project_id=<project_id>`，自动精准过滤并高亮目标行（必要时打开只读详情抽屉）。

#### 4.6.4 工作面 3：`/admin/teams/architecture`（四级软件架构树）

1. **左侧树视觉指示**：在 `group` / `module` 树节点尾部增加轻量图标区分“已绑代码仓 / 未绑代码仓”，方便快速识别悬空未落地模块。
2. **选中 `product` / `subsystem` 节点时**：
   - 右侧下方从单一子表升级为双 Tab：**`下级架构元素 (N)` | `归属代码仓 (M)`**。
   - 「归属代码仓」Tab 列出该产品（或子系统）下所有 `repositories`：展示仓名、来源分组、活跃/归档状态、负责人、已落地的下级模块数（标记“已归属子系统但尚未落地到模块”的仓库），并提供跳转 Bench 代码仓管理与 Pipeline 管控大盘的快捷链接。
3. **选中 `group` / `module` 节点时**：
   - 详情卡的「关联代码仓」字段升级为**多入口代码仓胶囊**：展示仓库名、活跃/归档状态、所属子系统，并提供 3 个入口：① 远程 Git 仓库、② CodeBench 台账（`?repo_id=<id>`）、③ Pipeline 管控大盘（`?repo_id=<project_id>`，仅当 `project_id` 非空且 `pipeline` 模块可用）。
   - 若绑定的 `repo.subsystem_id` 与当前节点所属祖先子系统不一致，展示温和的“跨子系统代码复用”标识，避免架构师误判。
4. **编辑抽屉代码仓选择器升级**：
   - 将原生 `<select>` 升级为**可搜索、按「当前子系统代码仓（优先） / 其它子系统代码仓」分组的选择器**（过滤隐藏/标记已停用仓），若目标仓库尚未在 Bench 纳管，提供快捷跳转链接 `/pipeline/managed-repos/hub` 先完成纳管。
5. **支持深链进入**：识别 `?element_id=<arch_id>`，自动展开从根节点到目标节点的所有祖先路径并选中该节点。

---

## 5. 跨仓影响矩阵与兼容核查 (Cross-Repo Impact Matrix)

| 仓库 | 影响等级 | 具体变更范围 | 兼容性与独立运行说明 |
| :--- | :---: | :--- | :--- |
| **`code-common`** | 🔴 **P0** | `backend/models/repository.go` 新增 `SourceType`、`ManagedGroupPath`、`IsArchived`、`SourceSyncedAt` 4 个字段（禁加 PG 专属 tag）。 | 仅扩展结构体字段，无破坏性修改，向后完全兼容。 |
| **`code-bench`** | 🔴 **P0** | 1. 同步扩展 `models.Repository` 并新增 `database/repo_indexes.go`；<br>2. 新增 `POST /api/repos/sync-from-managed`、`POST /api/repos/deactivate-from-managed` 及 `GET /api/repos` 附带架构统计/过滤；<br>3. `/api/repos` 写接口收口为 `super_admin` 兜底、`/api/arch-elements` 写接口加 `RequireAdmin(RoleBenchAdmin)`；<br>4. 编写 `scripts/migrate_repo_baseline.go`（M-0 双模式工具）；<br>5. 改造 `Repositories.tsx` 与 `ArchitectureTab.tsx`。 | 零反向依赖 `code-pipeline`；`GetModules` 探测到未部署 `pipeline` 时自动隐藏「去管控大盘」跳转按钮。 |
| **`code-pipeline`** | 🔴 **P0** | 1. `models/models.go` 扩展 `ManagedRepository` 与 `ManagedRepoApproval`；<br>2. 新增 `bench_sync` 配置与 `services/bench_sync_client.go`（透传/内部 JWT 双模 + 重试）；<br>3. 新增 `PATCH /managed-repos/:id`、`PATCH /managed-repos/batch`、`POST /onboard-bench`、`POST /offboard-bench`、`POST /:id/retry-sync` 及关联只读聚合查询；<br>4. 改造 `ApproveManagedApproval` 与 `group_sync_queue.go` 增量推送；<br>5. 改造 `ManagedRepos.tsx` 与 `ManagedApprovals.tsx`。 | `bench_sync.base_url` 为空时跳过外部同步；读取 `repositories`/`architecture_elements` 前做 `HasTable` 防御判断，独立模式不崩溃。 |
| **`code-shield`** | 🟢 **零破坏** | `models/models.go` 本地 `Repository` 暂不改即可兼容生产读写；后续仅需注意其只查询 `is_active = true` 的仓库（`code-bench` 软停用后自动不再触发新扫描）。 | 生产启动不迁移共享表；历史报告与扫描记录完全保留。 |
| **`code-archdoc`** | 🟢 **零破坏** | 已别名复用 `commonModels.Repository`，`SharedMasterStore` 默认按 `is_active = true` 过滤；仓库软停用后自动退出新覆盖率统计，历史文档与任务无损。 | 无 DDL 改动。 |
| **`code-contract`** | 🟢 **零破坏** | 已别名复用 `commonModels.Repository`，`platform_sync_job` 过滤 `is_active = true`；同步停止后历史契约接口文档完整保留。 | 无 DDL 改动。 |
| **`code-pdm` / `code-markdocx`** | 🟢 **无影响** | `code-pdm` 与 `code-markdocx` 均不消费 `repositories` 与 `architecture_elements`。 | 无需修改或发版。 |

---

## 6. 风险与缓解 (Risks & Mitigation)

| 风险 | 等级 | 缓解措施 |
| :--- | :---: | :--- |
| **未先回迁直接覆盖，导致 Bench 人工维护的部门/负责人/子系统丢失** | 🔴 | 强制 **M-0 存量基线回迁**作为上线前置硬门禁；上线窗口先跑 `--mode=precheck` 核对冲突 CSV 再执行 `--mode=execute`，并保留 `snapshot.json` 回滚能力。 |
| **`repositories.id` 变更引发下游外键断裂** | 🔴 | 同步接口严格执行 **Upsert**（`project_id` 主匹配 + URL 标准化路径兜底匹配），绝不删除重建；同名无 `project_id` 冲突报 `conflict` 阻断人工介入，防止误合并。 |
| **双服务之间瞬时网络抖动导致状态短暂不一致** | 🟠 | 推送失败不回滚 `managed_repositories` 本地保存，明确落库 `bench_sync_status = "failed"` 与原因，并在后台组同步与界面「重试同步」入口提供幂等补偿。 |
| **`code-pipeline` 独立运行或 `code-bench` 未启用 `pipeline` 模块时出现死链或报错** | 🟡 | `bench_sync.base_url` 为空时自动降级；`code-pipeline` 跨表只读聚合前置 `HasTable` 检查；`code-bench` 前端根据 `/api/modules` 列表动态判断是否存在 `pipeline` 模块再渲染跳转按钮。 |
| **老版本 `repositories` 中 `project_id` 存在重复值导致 PG 部分唯一索引创建失败** | 🟠 | M-0 `--mode=precheck` 第一步即扫描 `project_id` 重复与非法记录并输出清理清单，清理确认后再执行 `EnsureRepoSyncIndexes`。 |

---

## 7. 待审阅确认的极少数细节

1. **单向锁定后的超管强改是否允许**：本设计默认对 `source_type = "managed"` 的仓库拒绝 `code-bench` 直接 `PATCH`，仅 `super_admin` 传 `force_override=true` 时放行并记 `P0` 审计。如希望彻底禁止（连超管也只能去 `code-pipeline` 改），在 Milestone 4 可直接移除 `force_override` 分支。
2. **取消纳管后的历史任务与文档行为**：`offboard-bench` 或远程归档会将 `repositories.is_active` 设为 `false`，这意味着 `code-shield` 定时扫描、`code-archdoc` 覆盖率、`code-contract` 平台同步将自动停止对该仓增量作业，但保留历史数据与架构树展示（带停用徽标）。请确认该软停用语义符合预期。

---

> 详细的模型字段、API 入出参契约、五阶段（Milestone 1 ~ 5）任务拆解与 TDD 验收矩阵见 [03-repo-unidirectional-sync-tasks.md](03-repo-unidirectional-sync-tasks.md)。

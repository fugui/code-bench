# ADR-03 详细设计与分阶段 TDD 实施任务分解

- **关联 ADR**：[ADR-03 代码仓单向治理流（`code-pipeline -> code-bench`）与三端架构关联联动（Accepted v1.1）](03-repo-unidirectional-sync-and-arch-linkage.md)
- **日期**：2026-12-02
- **覆盖仓库**：`code-common`、`code-bench`、`code-pipeline`（兼容核查：`code-shield`、`code-archdoc`、`code-contract`、`code-pdm`、`code-markdocx`）

---

## 1. 数据模型与索引契约

### 1.1 `code-common/backend/models/repository.go` & `code-bench/models/models.go`

在共享 `Repository` 结构体末尾追加 4 个通用字段（禁止在 struct tag 中写入 PostgreSQL 专属语法）：

| 字段 | Go 类型 | GORM Tag | JSON Key | 语义说明 |
| :--- | :--- | :--- | :--- | :--- |
| `SourceType` | `string` | `gorm:"size:20;default:'manual';index"` | `source_type` | 来源类型：`"managed"`（由 `code-pipeline` 同步推送）/ `"manual"`（超管兜底手工录入） |
| `ManagedGroupPath` | `string` | `gorm:"size:255;default:''"` | `managed_group_path` | 托管平台嵌套组完整路径快照（如 `"tech/infra"`），`code-bench` 只读展示免跨表 Join |
| `IsArchived` | `bool` | `gorm:"default:false;index"` | `is_archived` | 托管平台是否已归档（`true` 时联动 `is_active = false`） |
| `SourceSyncedAt` | `*time.Time` | `""` | `source_synced_at,omitempty` | 最近一次由 `code-pipeline` 同步或停用的时间戳 |

### 1.2 PostgreSQL 幂等索引助手（`code-bench/database/repo_indexes.go`）

参考 `EnsureDepartmentTreeIndexes`（`code-bench/database/dept_indexes.go`）实现 `EnsureRepoSyncIndexes(db *gorm.DB) error`（非 `postgres` 方言自动跳过）：

```sql
CREATE UNIQUE INDEX IF NOT EXISTS idx_repositories_project_id
    ON repositories (project_id) WHERE project_id <> '';
CREATE INDEX IF NOT EXISTS idx_architecture_elements_repo_id
    ON architecture_elements (repo_id);
```

### 1.3 `code-pipeline/models/models.go`

1. **`ManagedRepository`** 新增 5 个字段（由 `code-pipeline` `OwnModels()` 自行 `AutoMigrate`）：
   - `RelatedMembers datatypes.JSON`（`json:"related_members"`）
   - `SyncToBench bool`（`gorm:"default:false;index" json:"sync_to_bench"`）
   - `BenchSyncStatus string`（`gorm:"size:20;default:''" json:"bench_sync_status"`，枚举 `""` / `"synced"` / `"failed"`）
   - `BenchSyncError string`（`gorm:"type:text" json:"bench_sync_error,omitempty"`）
   - `BenchSyncedAt *time.Time`（`json:"bench_synced_at,omitempty"`）
2. **`ManagedRepoApproval`** 新增 1 个字段：
   - `SyncToBench bool`（`gorm:"default:true" json:"sync_to_bench"`）

### 1.4 `code-pipeline/models/config.go` 配置扩展

新增 `BenchSyncConfig` 结构体及 `config.yaml.example` 注释示例：
- `BaseURL string`（`yaml:"base_url"`，空串时自动跳过远程推送，保证独立部署兼容）
- `Timeout time.Duration`（`yaml:"timeout"`，默认 `10s`）
- `RetryCount int`（`yaml:"retry_count"`，默认 `2`，仅对网络错误与 5xx 重试）

---

## 2. 核心 API 契约汇总

| 仓库 | 接口路径 | 鉴权要求 | 入参要点 | 出参 / 状态码契约 |
| :--- | :--- | :--- | :--- | :--- |
| **`code-bench`** | `POST /api/repos/sync-from-managed` | `RequireAdmin(RoleBenchAdmin, RolePipelineAdmin)` | `{ items: [...] }`（上限 200 条/批）：`project_id`(必填)、`name`、`url`、`http_url`、`branch`、`owner_id`、`department_id`、`subsystem_id`、`related_members`、`managed_group_path`、`is_archived`、`is_active` | `200 OK`：`{ results: [{ project_id, bench_repo_id, action: "created"\|"updated"\|"conflict"\|"error", error? }], summary: { created, updated, conflict, error } }`；超出 200 条返 `400`；越权返 `403`；逐条写 `commonAudit` Diff 审计。 |
| **`code-bench`** | `POST /api/repos/deactivate-from-managed` | `RequireAdmin(RoleBenchAdmin, RolePipelineAdmin)` | `{ project_ids: string[], reason?: string }`（上限 200） | `200 OK`：`{ results: [{ project_id, bench_repo_id, affected_arch_count, action: "deactivated"\|"not_found" }] }`；软停用 `is_active=false` 不硬删。 |
| **`code-bench`** | `GET /api/repos` | 已登录 | 既有分页/筛选 + 新增 `source_type`、`is_archived`、`has_arch_modules`、`repo_id`、`project_id` | `200 OK`：每条记录附带 `arch_module_count` 与精简 `arch_modules` 列表（`id`, `identifier`, `name_cn`, `type`, `subdirectory`）。 |
| **`code-bench`** | `POST/PATCH/DELETE /api/repos` & `POST /api/repos/import` | `RequireAdmin()`（**仅 `super_admin`**） | `PATCH /api/repos/:id` 增加 `force_override?: bool` | 非超管返 `403`；对 `source_type="managed"` 未传 `force_override=true` 返 `409`；超管强改记 `AuditLevelP0` 审计。 |
| **`code-bench`** | `POST/PATCH/DELETE /api/arch-elements` | `RequireAdmin(RoleBenchAdmin)` | 既有请求体 | 非管理员返 `403`。 |
| **`code-pipeline`** | `PATCH /api/managed-repos/:id` & `PATCH /api/managed-repos/batch` | `RequireAdmin(RolePipelineAdmin)` | 可改 `owner_id`、`department_id`、`subsystem_id`、`default_branch`、`language`、`machine_type`、`tags`、`related_members`、`description`、`sync_to_bench` | `200 OK`：先保存本地再按 `sync_to_bench` 推送 Bench；推送失败不回滚本地，响应透出 `bench_sync_status` 与 `bench_sync_error`。 |
| **`code-pipeline`** | `POST /api/managed-repos/onboard-bench` & `POST /api/managed-repos/offboard-bench` | `RequireAdmin(RolePipelineAdmin)` | `{ repo_ids: uint[] }` | `200 OK`：更新 `sync_to_bench` 并调用 `code-bench` 同步/停用接口，返回逐条状态与受影响架构模块提示。 |
| **`code-pipeline`** | `POST /api/managed-repos/:id/retry-sync` | `RequireAdmin(RolePipelineAdmin)` | 路径参数 `id` | `200 OK` / `502 Bad Gateway`：幂等重推单仓至 `code-bench` 并刷新 `bench_sync_status`。 |
| **`code-pipeline`** | `GET /api/managed-repos/linkage-summary` | 已登录 | 可选 `repo_ids`（逗号分隔）或 `group_id` | `200 OK`：批量只读聚合返回每个被管仓对应的 `bench_repo`（`id`, `is_active`, `subsystem_id`, `owner_id`, `department_id`, `metadata_drift`）及 `arch_modules` 列表。 |

---

## 3. 五阶段实施路线与任务分解 (Milestones)

> 严格遵守 TDD 红线（Red -> Green -> Refactor）与逐阶段门禁：前一 Milestone 的 `make test && make lint && make build` 全绿通过后，方可推进下一 Milestone。

### Milestone 1：共享模型底座、单向同步 API 与索引助手（`code-common` + `code-bench`）
- [x] **M1-1**：升级 `code-common/backend/models/repository.go` 与 `code-bench/models/models.go` 的 `Repository` 模型，新增 `SourceType`、`ManagedGroupPath`、`IsArchived`、`SourceSyncedAt`。
- [x] **M1-2**：实现 `code-bench/database/repo_indexes.go`（`EnsureRepoSyncIndexes`）及 PG 隔离库幂等测试（验证重复执行幂等、空 `project_id` 允许共存、非空重复 `project_id` 拦截）。
- [x] **M1-3**：在 `code-bench/handlers/repo.go`（或拆分 `repo_sync.go`）实现 `SyncReposFromManaged`（`POST /api/repos/sync-from-managed`）与 `DeactivateReposFromManaged`（`POST /api/repos/deactivate-from-managed`），挂 `RequireAdmin(RoleBenchAdmin, RolePipelineAdmin)` 与 `commonAudit` 字段级 Diff 审计。
- [x] **M1-4**：扩展 `code-bench` `GetRepos` 支持 `repo_id`、`project_id`、`source_type`、`is_archived`、`has_arch_modules` 筛选，并批量聚合返回 `arch_module_count` / `arch_modules`（单次 `IN` 查询无 N+1）。
- [x] **M1-5**：编写 `code-bench` 后端单测并验证 `code-common` 与 `code-bench` 的 `make test && make lint && make build` 全绿。

### Milestone 2：`code-pipeline` 唯一修订入口、内部同步客户端与增量推送
- [x] **M2-1**：升级 `code-pipeline/models/models.go`（`ManagedRepository` 5 字段、`ManagedRepoApproval.SyncToBench`）与 `models/config.go`（`BenchSyncConfig`）及 `config.yaml.example`。
- [x] **M2-2**：实现 `code-pipeline/services/bench_sync_client.go`（透传用户 Token / 签发 2 分钟内部服务 JWT 双模鉴权、超时与指数退避重试、`base_url` 为空优雅降级）。
- [x] **M2-3**：实现 `PATCH /api/managed-repos/:id`、`PATCH /api/managed-repos/batch`、`POST /api/managed-repos/onboard-bench`、`POST /api/managed-repos/offboard-bench`、`POST /api/managed-repos/:id/retry-sync`。
- [x] **M2-4**：改造 `ApproveManagedApproval`（建仓审批默认联动同步 Bench）与 `services/group_sync_queue.go`（`syncSingleGroupDirect` 增量感知改名/URL/归档/分组变化及历史 `failed` 记录后自动批次推送）。
- [x] **M2-5**：实现 `GET /api/managed-repos/linkage-summary`（批量 `IN` 查询 `repositories` 与 `architecture_elements`，前置 `HasTable` 防御）。
- [x] **M2-6**：使用 `httptest.Server` 模拟 `code-bench` 编写 `code-pipeline` 全套单测，验证 `make test && make lint && make build` 全绿。

### Milestone 3：存量数据基线回迁工具（M-0）与生产演练验证
- [ ] **M3-1**：编写 `code-bench/internal/repomigrate/` 与 `code-bench/scripts/migrate_repo_baseline.go`，实现 `--mode=precheck`、`--mode=execute`、`--mode=rollback` 三模式及 3 份 CSV + `snapshot.json` 产物落盘。
- [ ] **M3-2**：在 PostgreSQL 隔离库（`testdb.SetupIsolatedDB(t)`）编写端到端测试：覆盖 `project_id` 精确匹配、URL 路径兜底匹配、字段冲突优先策略（默认 `repositories` 优先 vs `--prefer=managed`）、孤立仓保留为 `manual`、索引创建及 `rollback` 事务还原。
- [ ] **M3-3**：执行 `code-bench` `make test && make lint && make build` 验证全绿。

### Milestone 4：`code-bench` 权限收口与超管兜底机制
- [ ] **M4-1**：在 `code-bench/main.go` 收口 `/api/repos` 写路由（`POST`/`PATCH`/`DELETE`/`POST /import`）为 `RequireAdmin()`（仅 `super_admin`），为 `/api/arch-elements` 写路由增加 `RequireAdmin(RoleBenchAdmin)`。
- [ ] **M4-2**：更新 `code-bench/handlers/repo.go` 的 `UpdateRepo`：对 `source_type == "managed"` 仓默认返回 `409`，仅 `super_admin` 显式传 `force_override=true` 时允许修改并记录 `AuditLevelP0` 审计。
- [ ] **M4-3**：补充权限越权、409 拦截与 `force_override` 审计级别单测，验证 `make test && make lint && make build` 全绿。

### Milestone 5：三端关联展示、互操作闭环与深链互跳（前端）
- [ ] **M5-1（`code-pipeline`）**：改造 `ManagedRepos.tsx` 与 `ManagedApprovals.tsx`：
  - 顶部统计筛选条（已纳管/未纳管/已绑架构/同步失败/已归档）；
  - 表格新增「Bench 纳管态」与「架构关联」列；
  - 新增单/批量编辑元数据抽屉、单/批量纳管操作、失败重试入口；
  - 管控抽屉新增第 3 个 Tab「台账与架构」（支持查看/跳转/快捷绑定架构模块）；
  - 支持 `?repo_id=&tab=` 深链；`ManagedApprovals` 建仓申请支持 `sync_to_bench` 勾选（默认选中）。
- [ ] **M5-2（`code-bench` 代码仓页）**：改造 `Repositories.tsx`：
  - 新增「来源与托管状态」「关联架构模块（气泡展开 + 跳架构树）」展示及对应筛选项；
  - 对 `bench_admin` 转为只读台账，行操作提供只读详情抽屉与「去管控大盘修订 ↗」（检测 `pipeline` 模块可用且 `project_id` 非空）；
  - `super_admin` 折叠区保留兜底手工录入与强制覆盖入口；支持 `?repo_id=` / `?project_id=` 深链。
- [ ] **M5-3（`code-bench` 架构元素页）**：改造 `ArchitectureTab.tsx`：
  - 左侧树 `group`/`module` 节点增加轻量绑仓状态图标；
  - 选中 `product`/`subsystem` 时右侧下方升级为双 Tab「下级架构元素 | 归属代码仓（含模块落地与归档预警）」；
  - 选中 `group`/`module` 时升级为多入口代码仓胶囊（Git / Bench / Pipeline）+ 跨子系统复用提示；
  - 编辑抽屉升级可搜索、按当前子系统优先分组的代码仓选择器；支持 `?element_id=` 深链。
- [ ] **M5-4**：全仓执行 `make test && make lint && make build`（含 `check-overlay-guard.mjs` 弹层守卫检查），全部零警告通过并完成交付。

---

## 4. TDD 核心测试用例矩阵

| 编号 | 所属 Milestone | 测试用例名 / 场景 | 验证要点 |
| :--- | :---: | :--- | :--- |
| **T-01** | M1 | `TestEnsureRepoSyncIndexes_IsolatedPG` | PG 隔离库重复执行幂等；空 `project_id` 多条允许共存；非空重复 `project_id` 触发唯一约束拦截。 |
| **T-02** | M1 | `TestSyncReposFromManaged_UpsertAndStableID` | 首次按 `project_id` 创建（`source_type='managed'`）；二次推送更新字段且 `repositories.id` 不变；无 `project_id` 历史仓按标准化 URL 命中并自动回填 `project_id`。 |
| **T-03** | M1 | `TestSyncReposFromManaged_NameConflictAndArchive` | 同名无 `project_id` 记录返回 `conflict` 不覆盖；`is_archived=true` 时同步置 `is_archived=true` 且 `is_active=false`，记录不删除；校验写 `commonAudit`。 |
| **T-04** | M1 | `TestDeactivateReposFromManaged_WithArchCount` | 软停用后 `is_active=false`，准确返回关联的 `architecture_elements` 数量；RBAC 越权（普通用户）返回 `403`。 |
| **T-05** | M2 | `TestBenchSyncClient_TokenPassthroughAndServiceJWT` | 人工操作透传原 Bearer Token；后台 Worker 签发含 `pipeline_admin` 的短时效 JWT；`base_url` 为空时静默跳过。 |
| **T-06** | M2 | `TestManagedRepoUpdateAndFailureIsolation` | `PATCH /managed-repos/:id` 在 `code-bench` 不可用（502/超时）时本地修订仍成功落库，标记 `bench_sync_status='failed'`，调用 `retry-sync` 后恢复 `'synced'`。 |
| **T-07** | M2 | `TestGroupSyncIncrementalPush` | 后台组同步拉取到已纳管仓改名或归档时自动触发单向推送；未变化或未纳管仓不产生冗余 HTTP 请求。 |
| **T-08** | M3 | `TestMigrateRepoBaseline_EndToEndAndRollback` | `precheck` 零写入产出 3 份 CSV；`execute` 正确将 Bench 非空元数据回填 `managed_repositories` 并打通 `sync_to_bench`、孤立仓置 `manual`；`rollback` 后完全还原。 |
| **T-09** | M4 | `TestRepoWriteGuardAndArchRBAC` | `bench_admin` 调 `POST/PATCH/DELETE /api/repos` 返回 `403`；`super_admin` 改 `managed` 仓默认 `409`，传 `force_override=true` 成功并写 `AuditLevelP0`；普通用户写 `/api/arch-elements` 返回 `403`。 |

---

## 5. 生产上线与回滚 Runbook（概要）

1. **发布新二进制（零停机前置）**：按序发布 `code-bench`、`code-pipeline`（此时可先不收口或保持 M-0 前窗口），`code-bench` 自动完成 `repositories` 新列 `AutoMigrate`，`code-pipeline` 完成 `managed_repositories` 新列 `AutoMigrate`（`bench_sync.base_url` 先配好并验证网络连通）。
2. **执行 M-0 预检（只读）**：
   `go run scripts/migrate_repo_baseline.go --mode=precheck --config=config.yaml --report-dir=./repo_migrate_artifacts/`
   人工核查 `field_conflicts.csv`、`bench_orphans.csv` 及潜在重复 `project_id`。
3. **执行 M-0 基线回迁（自动建索引 + 回填 + 备份快照）**：
   `go run scripts/migrate_repo_baseline.go --mode=execute --config=config.yaml --report-dir=./repo_migrate_artifacts/`
4. **启用单向流与权限收口**：上线 Milestone 4/5 版本并校验三端展示、深链跳转、新增纳管与审批建仓闭环。
5. **紧急回滚**：若基线迁移出现非预期数据问题，执行
   `go run scripts/migrate_repo_baseline.go --mode=rollback --config=config.yaml --snapshot=./repo_migrate_artifacts/snapshot.json`
   在事务内恢复 `repositories` 与 `managed_repositories` 原始快照。

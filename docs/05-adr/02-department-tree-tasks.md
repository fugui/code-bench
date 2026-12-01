# ADR-02 详细设计与分阶段 TDD 实施任务分解

- **关联 ADR**：[ADR-02 部门表树化与 iData 组织人事自动同步（Accepted v2.1）](02-department-tree-and-idata-sync.md)
- **日期**：2026-12-01
- **覆盖仓库**：`code-common`、`code-bench`、`code-shield`、`code-pipeline`、`code-contract`、`code-pdm`、`code-archdoc`

---

## 1. 数据模型与索引契约

### 1.1 共享模型（`code-common/backend/models`）

1. **`Department`（`user.go`）**：
   - `Name`：移除 `uniqueIndex` tag，保留 `gorm:"not null" json:"name"`。
   - `DeptCode`：`gorm:"size:32;default:''" json:"dept_code"`（**严禁加 `uniqueIndex` tag**，且严禁 PG 专属 tag，保证 SQLite 单测正常）。
   - `ParentID`：`*uint` `gorm:"index" json:"parent_id"`；`Parent *Department` `gorm:"foreignKey:ParentID" json:"parent,omitempty"`。
   - `Level`：`int` `gorm:"default:0" json:"level"`（iData 同步为 `1..14`，手工部门为 `0` 或父级 `+1`）。
   - `IDPath`：`string` `gorm:"size:255;default:''" json:"id_path"`（不可变主键路径，如 `"/1/12/45/"`）。
   - `DeptPath`：`string` `gorm:"size:512;default:''" json:"dept_path"`（展示路径，如 `"新凯来/装备业务一部/软件工程部/软件系统组"`）。
   - `ExtSource`：`string` `gorm:"size:16;default:''" json:"ext_source"`（`"idata"` 或 `""`）。
   - `ManagerEmpNo`：`string` `gorm:"size:32;default:''" json:"manager_emp_no"`。
   - `SyncedAt`：`*time.Time` `json:"synced_at,omitempty"`。
2. **`User`（`user.go` & `me.go`）**：
   - `IDPath`：`string` `gorm:"size:255;default:''" json:"id_path"`。
   - `DeptPath`：`string` `gorm:"size:512;default:''" json:"dept_path"`。
   - `DeptSyncedAt`：`*time.Time` `json:"dept_synced_at,omitempty"`。
   - `MeResponse` 透出 `IDPath` 与 `DeptPath`（为空时从预加载的 `Department` 回退）。
3. **`Repository`（`repository.go` 及 `code-bench`/`code-shield`/`code-pipeline` 本地模型）**：
   - `DepartmentID *uint` `gorm:"index" json:"department_id"`（允许 `NULL`，彻底消除 `0` 与 `NULL` 语义混淆）。
   - `Department *Department` `gorm:"foreignKey:DepartmentID" json:"department,omitempty"`。
4. **`gormdb.Connect`（`code-common/backend/gormdb/db.go`）**：
   - 启用 `IgnoreRelationshipsWhenMigrating: true`，防止未列出的关联共享表在子服务 `AutoMigrate` 时被级联校验或重建索引。

### 1.2 PostgreSQL 索引契约（M-2 唯一归口脚本）

```sql
DROP INDEX IF EXISTS idx_departments_name;
CREATE UNIQUE INDEX IF NOT EXISTS idx_departments_dept_code ON departments (dept_code) WHERE dept_code <> '';
CREATE UNIQUE INDEX IF NOT EXISTS idx_departments_parent_name ON departments (COALESCE(parent_id, 0), name);
CREATE INDEX IF NOT EXISTS idx_departments_id_path ON departments (id_path text_pattern_ops);
CREATE INDEX IF NOT EXISTS idx_users_id_path ON users (id_path text_pattern_ops);
```

---

## 2. 公共子树与前端组件契约

### 2.1 `code-common/backend/depttree` API

| 函数签名 | 语义与边界 |
| :--- | :--- |
| `BuildIDPath(parentIDPath string, id uint) string` | 根节点返回 `"/<id>/"`，子节点拼接 `parentIDPath + "<id>/"`（自动补齐首尾 `/`）。 |
| `BuildDeptPath(parentDeptPath, name string) string` | 空父路径返回 `strings.TrimSpace(name)`，否则返回 `"<parent>/<name>"`。 |
| `EscapeLikeLiteral(s string) string` | 转义 `\`、`%`、`_`，配合 SQL `LIKE ? ESCAPE '\'` 防止特殊部门字符破坏查询。 |
| `ResolveSubtreeIDs(db *gorm.DB, deptID uint) ([]uint, error)` | 若 `deptID == 0` 或记录不存在返回空切片；若 `IDPath != ""` 则按 `id_path LIKE EscapeLikeLiteral(id_path) || '%'` 一次查出子树 ID；若 `IDPath == ""` 回退内存防环 BFS 求出后代 ID（始终包含 `deptID` 自身）。 |
| `ResolveSubtreeIDsMulti(db *gorm.DB, deptIDs []uint) ([]uint, error)` | 多个部门 ID 的子树并集去重，供定时任务 `target_mode='team'` 使用。 |
| `RollupCounts(depts []models.Department, directUsers, directRepos map[uint]int64)` | 单次内存拓扑累加直属人数/仓库数至全部祖先（带环路检测），消除 N+1 `Count()`。 |
| `ResolveNearestLeader(db *gorm.DB, deptID *uint, maxDepth int) (*models.User, error)` | 遵循 **P0-V5**：沿 `parent_id` 向上查找第一个非空 `LeaderID` 对应激活用户，防环且深度不超过 `maxDepth`（默认 16）。 |

### 2.2 `@code/common` 前端 API

- `Department` 接口扩展：`dept_code`、`parent_id`、`level`、`id_path`、`dept_path`、`ext_source`、`manager_emp_no`、`synced_at`。
- `departmentUtils.ts`：提供 `getDepartmentDisplayPath`、`getShortDepartmentPath`（默认取末两级）、`flattenDepartmentTree`（拓扑排序 + 缩进深度）、`filterDepartmentsByKeyword`。
- `<DepartmentTreeSelect>`：支持单选/多选、路径搜索、层级缩进、可选「未分配部门」（`includeUnassigned`、`0` 值或约定过滤值）、tooltip 完整路径。
- `MemberSearchSelect` / `MultiMemberSearchSelect` / `UserMenu`：展示末两级部门路径并附完整 `dept_path` tooltip。

---

## 3. 核心业务接口契约

| 仓库 | 接口 / 模块 | 契约要点 |
| :--- | :--- | :--- |
| **`code-bench`** | `GET /api/departments?mode=tree` | 返回含树字段及上卷计数的列表；单次 `GROUP BY` + `depttree.RollupCounts`，无 N+1 查询。 |
| **`code-bench`** | `POST/PATCH/DELETE /api/departments` | 创建支持 `parent_id` 与自动写 `id_path`/`dept_path`；`ext_source='idata'` 仅允许改 `leader_id` 禁止改名/删节点；修改本地部门级联刷新后代与用户 `dept_path`；有子部门返回 `409`。 |
| **`code-bench`** | `POST /api/users/:id/sync-department` | 仅 `super_admin`，立即对指定用户执行 iData 同步并返回同步后用户。 |
| **`code-bench`** | `GET /api/auth/config` | `org_auth.enabled == true` 时强置 `dept_api_url = ""`，屏蔽前端代理覆盖。 |
| **`code-bench`** | `OAuth2Callback` | 短超时（默认 `1500ms`）同步等待 iData 部门同步完成并重载 `User` 注入 `UserContext`；超时转后台 goroutine（含 `recover`）。 |
| **`code-bench`** | `POST /api/me/department` | 兼容按 `department_id` 或 `department` 路径/唯一名匹配（同名多义返回 `409`）；响应附加 `overridden: true`。 |
| **`code-shield`** | `GET /api/analysis/:campaign/departments` | 遵循 **P0-V4**：改以 `department_id` 为主键，返回树字段（`department_id`, `parent_id`, `level`, `dept_path`, `direct_repos`, `has_children`）与子树上卷指标；空部门仓库归入 `department_id=0`「未分配部门」。 |
| **`code-shield`** | `GET /api/analysis/:campaign/repos` & `trends` & `export` | 优先接收 `department_id`（`0` 为未分配，`>0` 走子树查询）；Excel 导出按 `DepartmentID` 分组并展示完整 `DeptPath`。 |
| **`code-shield`** | `GetRepos` / `GetUsers` / `GetTasks` / `GetTaskOverview` / `cron` | 全面接入 `depttree.ResolveSubtreeIDs` / `ResolveSubtreeIDsMulti`。 |
| **`code-pipeline`** | `GetCommitters` / `GetUsers` / `GetSystemOptions` / `GetCommitterFilterOptions` | 下拉返回树字段与 `dept_path`；筛选按 `depttree.ResolveSubtreeIDs` 展开子树。 |
| **`code-archdoc`** | `ListActiveRepositories` / `ListAllActiveRepositories` / `ListDriftedDocuments` / `GetArchTree` | 4 处精确匹配升级为 `depttree.ResolveSubtreeIDs`（含 `0` 未分配筛选）；`DepartmentVO` 增树字段与 `dept_path`。 |
| **`code-contract`** | `SyncJobScopeDepartment` & DTOs | 同步任务按 `depttree.ResolveSubtreeIDs` 展开；DTO 补充 `dept_path`。 |

---

## 4. 四阶段实施路线与 TDD 验收矩阵

### 阶段 1：P0 SDD 定稿 + P1 共享底座与全仓去多头 DDL（M-2 前硬门禁）
- [x] **S1-1**：ADR-02 文档定稿（v2.1 `Accepted`）与任务分解文档创建（`code-bench`）。
- [x] **S1-2**：`code-common` 后端模型升级、`gormdb` 开启 `IgnoreRelationshipsWhenMigrating`、`depttree` 包（含 `TestBuildIDPath`、`TestResolveSubtreeIDs_PrefixIsolation`、`TestResolveSubtreeIDs_BFSFallbackAndCycle`、`TestRollupCounts`、`TestResolveNearestLeader`）。
- [x] **S1-3**：`code-common` 前端 `@code/common` 类型/工具/组件升级与 `<DepartmentTreeSelect>` + `departmentUtils.test.ts`。
- [x] **S1-4**：`code-pdm`、`code-contract`、`code-pipeline`、`code-shield`、`code-archdoc`、`code-bench` 生产停止 `AutoMigrate` 共享表、`code-pipeline` 去本地 `Department` 与默认种子、全仓适配 `Repository.DepartmentID *uint`，各仓 `make test && make lint && make build` 全绿并推送。

### 阶段 2：`code-bench` 索引迁移、iData 多级同步引擎与按名查找全量修复
- [x] **S2-1**：`OrgAuthConfig` 扩展、`config.yaml.example` `org_auth` 缩进修复与单测。
- [x] **S2-2**：`EnsureDepartmentTreeIndexes` M-2 幂等索引助手与 PG 隔离库单测。
- [x] **S2-3**：重构 `idata.go`/`orgsync.go`（L1~L14 动态链、并发安全建节点、改名/调父级联刷新、P0-V2 空主管不清空、换主管感知、短超时同步等待、屏蔽 `dept_api_url`、`POST /api/users/:id/sync-department`）。
- [x] **S2-4**：修复 `GetDepartments`（消 N+1 上卷）、`UpdateDepartment`/`DeleteDepartment`/`ImportDepartments`/`UpdateMyDepartment`、`GetUsers`/`CreateUser`/`UpdateUser`/`ImportUsers`/`ExportUsers`、`GetRepos`/`ImportRepos`、`scripts/import_archinfo.py`（禁静默回退 `dept_list[0]`），补齐单测并全绿推送。

### 阶段 3：跨仓 P0/P1 业务与前端树化适配
- [x] **S3-1**：`code-bench` 前端 `Repositories.tsx`（修 L239 误填 `teams[0].id`）、`TeamsTab.tsx`、`UserManagement.tsx` 树化。
- [x] **S3-2**：`code-shield` 专项治理全链路 `department_id` 树聚合与下钻、筛选/定时/工作台切子树、`notifier.go` 主管回溯、死代码清理与单测。
- [x] **S3-3**：`code-pipeline`、`code-archdoc`、`code-contract` 子树筛选与 `dept_path` 消歧及单测。

### 阶段 4：存量 5 表迁移工具、回滚与全仓回归验证
- [x] **S4-1**：`code-bench/internal/deptmigrate` + `scripts/migrate_department_tree.go`（`m2` / `precheck` / `m3` / `verify` / `rollback` 五大模式），严格落盘 5 表清理 CSV 报告与回滚快照。
- [x] **S4-2**：M-2 -> M-3 -> M-6 -> `rollback` 端到端 TDD 集成测试通过，提交推送并输出上线 Runbook。

---

## 5. 生产上线与回滚 Runbook

1. **M-1（硬门禁先升全部二进制）**：按顺序发布 `code-pdm`、`code-pipeline`、`code-contract`、`code-shield`、`code-archdoc`，确认各服务健康启动；随后发布 `code-bench` 完成新字段 `AutoMigrate`。
2. **推荐方式 — 一站式全量重建（`--mode=rebuild`）**：
   - 先启用 `config.yaml` 中的 `auth.org_auth.enabled: true`（可先保持 `sync_on_login: false` 进行离线预演）；
   - **预演影响范围**：
     `go run scripts/migrate_department_tree.go --mode=rebuild --config=config.yaml --dry-run --report-dir=./dept_migrate_artifacts/`
     检查产出的 `cleanup_report.csv`（含待重配置 `schedule_configs` 清单）与 `snapshot.json`；
   - **正式执行（自动串联：备份快照 -> M-2 清索引重建 -> 清空旧部门与 5 表旧引用 -> 全量用户查 iData 重建部门树与负责人 -> 按 `owner_id` 自动回填 `repositories`/`managed_repositories` -> 自动 `verify`）**：
     `go run scripts/migrate_department_tree.go --mode=rebuild --config=config.yaml --concurrency=5 --qps=10 --report-dir=./dept_migrate_artifacts/`
3. **备选方式 — 分步精细迁移（`m2` -> `precheck` -> 人工复核 -> `m3` -> `verify`）**：
   - 仅当需保留未登录用户原手工部门且按映射 CSV 合并时使用：`--mode=m2` -> `--mode=precheck --out-csv=./precheck_mapping.csv` -> 复核后 `--mode=m3 --mapping-csv=... [--dry-run]` -> `--mode=verify`。
4. **放量与服务重启校验**：
   - 检查输出报告 `verify.passed == true`，并对 `cleanup_report.csv` 中因负责人无部门而留空的仓库与被清空的 `schedule_configs(team)` 在管理后台补全配置；
   - 开启 `sync_on_login: true`（或配置默认值），重启 `code-shield`/`code-pipeline`/`code-contract`/`code-pdm`/`code-archdoc` 验证零索引回弹。
5. **紧急回滚**：若迁移后发现异常，立即执行 `go run scripts/migrate_department_tree.go --mode=rollback --config=config.yaml --snapshot=./dept_migrate_artifacts/snapshot.json` 在单事务内恢复全部 6 张表状态。

# ADR-02: 部门表树化（支持多级部门）与 iData 组织人事自动同步

- **文档编号**：`02-department-tree-and-idata-sync.md`
- **日期**：2026-12-01
- **状态**：`Accepted（已评审定稿 — v2.1）`
- **主责仓库**：`code-common`（共享模型 `User` / `Department` / `Repository`、公共子树解析 `depttree`、前端公共组件 `@code/common`）、`code-bench`（同步逻辑 SSOT、共享表 DDL 唯一归口与组织管理界面）
- **联动仓库**：`code-shield`、`code-pipeline`、`code-contract`、`code-pdm`、`code-archdoc`（均存在必须同步升级去多头 DDL 或业务/查询适配的改动；`code-markdocx` 无数据库及鉴权依赖，确认零影响）
- **关联文档**：[ADR-01 架构元素四级层级演进](01-arch-element-product-tier-and-metadata-extension.md)、[ADR-02 详细设计与任务分解](02-department-tree-tasks.md)

### 修订记录

| 版本 | 日期 | 修订说明 |
| :--- | :--- | :--- |
| **v1.0** | 2026-12-01 | 初稿提案（`Proposed`）：部门表邻接树化 + `dept_path` 冗余缓存；SSO 登录时按 iData 四级链路自动同步；存量 75 部门 / 1160 用户迁移方案。 |
| **v1.1** | 2026-12-01 | **合入评审决议**：Q-1 `person_status=InValid` 为离职（但发现实测矛盾，新增 P0 核实任务）；Q-2 **取消全量 Bootstrap**，严格登录驱动「谁登录同步谁」；Q-3 存量无法对齐部门**直接删除**，随登录重建，涉及仓库归属清理流程；Q-4 部门负责人由 iData `org_manager_number` **自动覆盖**（接口已验证支持），明确解析链路与重试语义。实施计划同步裁剪。 |
| **v1.2** | 2026-12-01 | **P0-V1 核实完成，推翻 Q-1 原判断**：抽样证实 `person_status: "InValid"` **不代表离职**（2/2 在职人员均返回 InValid），真实离职人员在 iData 中**查不到（0 行）**——即接口天然不返回离职人员，无需状态过滤。`exclude_status_values` 机制保留但永久默认空。 |
| **v2.0** | 2026-12-01 | **合入全工作区 8 仓跨模块评审意见**：① 修正「仅 AutoMigrate 加列」误判，补齐 8 仓影响矩阵与必改清单（新增 `code-contract`/`code-pdm`/`code-archdoc`，明确 `code-markdocx` 零影响），消除多服务 AutoMigrate 导致 `idx_departments_name` 回弹或启动崩溃的 P0 隐患；② 修复模型与索引硬伤（`DeptCode` 移出 `uniqueIndex` tag 以兼容部分唯一索引与 SQLite 单测、`COALESCE(parent_id, 0)` 修复 PG 空父级唯一索引漏洞、引入不可变 `id_path` 替代 `dept_path` 前缀匹配防兄弟部门误命中、`Repository.DepartmentID` 统一演进为 `*uint`）；③ 修复 `code-pipeline` 本地重复定义 `Department` 及 M-3 遗漏表（`managed_repositories` / `managed_repo_approvals` / `schedule_configs`），明确 M-3 离线比对字典来源以弥合与 Q-2 的断层；④ 完善 `code-bench` 同步引擎并发建节点、`ManagerEmpNo` 换主管感知、首屏短超时同步与遗留 `dept_api_url` 互斥下线；⑤ 重排严格有序的 5 阶段实施路线。 |
| **v2.1** | 2026-12-01 | **P0-V2 ~ P0-V5 全部拍板定稿（`Accepted`）**：① P0-V2 `org_manager_number` 为空时保持原 `leader_id` 不清空；② P0-V3 M-3 采用双模式（只读预检生成 75 部门映射草案 CSV + 人工复核输入执行）；③ P0-V4 `code-shield` 专项治理排行榜采用树形聚合与逐级下钻口径（含「未分配部门」独立分组）；④ P0-V5 `code-shield` 任务报告抄送沿 `parent_id` 向上回溯最近非空主管（防环上限 16 层）；同步产出 [详细设计与任务分解文档](02-department-tree-tasks.md)。 |

---

## 1. 背景与现状基线 (Context)

### 1.1 现有实现

| 组件 | 现状 |
| :--- | :--- |
| `code-common/backend/models/user.go` | `Department{ID, Name(uniqueIndex), LeaderID, Leader, ...}`，**扁平结构，Name 全局唯一**；`User.DepartmentID *uint` 单外键指向直属部门 |
| `code-common/backend/models/repository.go` & 各仓模型 | `Repository.DepartmentID` 在 `code-common`、`code-bench`、`code-shield`、`code-pipeline` 均定义为**非指针 `uint`**（且后三仓各自重复定义了 `Repository`，未统一别名复用 `commonModels.Repository`） |
| `code-pipeline/models/models.go` | **本地重复定义了 `Department`**（含 `Name uniqueIndex` 与历史冗余列 `Code`，缺失树化与 `LeaderID` 字段），并在启动时与 `commonModels.User` 关联的 `commonModels.Department` 混杂迁移 |
| `code-bench/handlers/department.go` & `user.go` & `repo.go` | 部门 CRUD / CSV 导入导出及 `UpdateMyDepartment` / `ImportUsers` / `ImportRepos` 多处按 `WHERE name = ?` 查重或创建 |
| `code-bench/handlers/idata.go` | 已实现 iData 客户端与登录异步同步雏形（当前仍按 `WHERE name = ?` 扁平 upsert 部门，未建树、未写路径、未解析负责人） |
| `code-bench/frontend/src/App.tsx` | **遗留前端自动同步链路**：若 `/api/auth/config` 返回 `dept_api_url`，前端会在加载 `/api/me` 后自动调 `/api/me/department-proxy` 并覆盖 `POST /api/me/department`，会与后端 iData 同步产生双轨打架 |
| SSO 登录 | IdP 不携带标准多级部门树信息，历史上依赖用户手动选择或旧代理接口，人员调岗后数据易过期 |

### 1.2 存量数据规模与全工作区 8 仓共享基线（2026-12-01 实测）

| 指标 | 数值 / 现状 |
| :--- | :--- |
| departments | **75** 条（扁平，名称如「软件工程部」「仪器设备软件开发部」） |
| users | **1160** 条，其中 88 条无部门；单部门最多 111 人 |
| repositories | **481** 条，其中 470 条挂了 `department_id` |
| 显式 AutoMigrate `Department` 的服务（4 仓） | `code-bench`、`code-shield`、`code-pipeline`、`code-contract` 均在启动阶段对共享库（PostgreSQL `code_shield`）显式执行 `DB.AutoMigrate(&Department{}, ...)` |
| 隐式级联迁移 `departments` 的服务（1 仓） | `code-pdm` 启动仅显式迁移 `&User{}`，但 `code-common/backend/gormdb` 未设置 `IgnoreRelationshipsWhenMigrating: true`，GORM v1.31.2 `ReorderModels` 会沿 `User.Department` 自动将 `departments` 纳入迁移与索引校验 |
| 规范隔离不迁移共享表的服务（1 仓） | `code-archdoc` 生产启动仅迁移自身 22 张 `archdoc_*` 表，仅在单测隔离库中迁移共享表（但存在部门筛选与下拉框强依赖） |
| 无数据库独立服务（1 仓） | `code-markdocx` 仅引入 `code-common/backend/server` 做路由托管，无 GORM/DB，完全不受影响 |

### 1.3 iData 接口实测结论（2026-12-01 真实调用验证）

接口 `POST https://apig.hieds.net/api/idata/hr/v2/projects/{projectId}/getBatchPersonInfo`（APIG 网关，纯请求头鉴权 `tenant_id` / `X-HW-ID` / `X-HW-APPKEY` / `lang`，参考 `w3auth` Java 实现）：

| 要点 | 结论 |
| :--- | :--- |
| 查询参数 | `employee_number` / `uid`(w3账号) / `uuid` / `global_user_id` / `person_mail` / `last_name` / `english_name`；`employee_number` 需带前导零 |
| **最可靠关联键** | **SSO userinfo 的 `uuid`（已映射为本地 `users.unique_id`）与 iData `uuid` 完全一致**，实测精确命中 |
| 部门结构 | `l1_dept_code/name` ~ `l14_dept_code/name` 多级，直属部门 = 最深非空层（样例：L4 `100268` 软件系统组），另有 `dept_code`/`dept_level` 直属冗余字段 |
| 其他可利用字段 | `org_manager_number`（部门负责人工号，实测存在，样例值 `00001683`，**可解析后自动填充 LeaderID**）、`system_person_type`(EMP)、`system_person_type2`(Employee)、`last_update_date` |
| ~~疑点~~ → **已核实（P0-V1, v1.2）** | `person_status` 字段**不反映在职状态**：抽样 3 人（2026-12-01），在职的 00025639（傅贵）、00001562（付章峥）均返回 `"InValid"`；确认离职的 00025192 **返回 0 行**（含去前导零、空 systemPersonType 等变体查询）。即**接口天然不返回离职人员**，无需按状态过滤；该字段仅记录，不作为同步条件 |

---

## 2. 目标与非目标 (Goals / Non-Goals)

**目标**
- G-1 部门表支持多级层级（实测四级：L1 公司 → L2 事业部 → L3 部门 → L4 直属组；预留至 L14）
- G-2 部门数据以 iData 为准自动同步：SSO 登录时自动维护用户部门与负责人，并下线遗留 `dept_api_url` 冲突链路
- G-3 存量 75 部门、1160 用户、470 仓库及子系统关联业务表（`managed_repositories`、`managed_repo_approvals`、`schedule_configs`）平滑迁移，有完整审计与清理台账
- G-4 支持「按任意上级部门聚合查用户/仓库/报告/漂移文档/同步任务」（基于 `id_path` 的零递归子树查询）
- G-5 部门变更（调岗、改名、换主管）自动生效并可审计，前端与报表消除跨父级同名部门歧义
- G-6 收口共享表 DDL 唯一归口 `code-bench`（消除多服务 AutoMigrate 导致的 `idx_departments_name` 索引回弹与崩溃风险），并完成 `code-shield` / `code-pipeline` / `code-archdoc` / `code-contract` 的 P0/P1 关键适配

**非目标**
- 本期只改造受部门树化直接阻断或产生统计/查询错误的消费方路径（见 4.1.4 节清单），不做与业务无关的全面重构
- **不做全量组织同步 / Bootstrap**（Q-2 决议：严格登录驱动，谁登录同步谁）
- 不做基于部门的细粒度权限控制（RBAC 按部门授权留待后续 ADR）
- 不引入独立的组织架构管理大屏（树的可视化在现有 TeamsTab / UserManagement 及 `@code/common` 选择器上增强）

---

## 3. 方案选型 (Options Considered)

| 候选方案 | 核心做法 | 优点 | 缺点与风险 | 结论 |
| :--- | :--- | :--- | :--- | :--- |
| **A. 纯树化** | departments 邻接树，users 单外键不变 | 单一事实源 | 子树查询每次递归/CTE，列表页筛选与展示成本高 | 可行，体验欠佳 |
| **B. users 加 l1~l4 快照列** | 层级压平进用户行 | 改动最小 | 两份数据源、部门改名过期、聚合是假象、后续需求全部重做 | ❌ 否决 |
| **C1. 树化 + 仅 `dept_path` 缓存** | 以名称路径 `dept_path LIKE path \|\| '%'` 做子树匹配 | 结构简单 | 存在兄弟前缀误命中（`软件部` 命中 `软件部二组`）、部门名含 `/`/`%`/`_` 时失效、改名强依赖全树级联更新 | ⚠️ 存在硬伤 |
| **C2. 树化 + `id_path`（查询键） + `dept_path`（展示缓存）** | departments 邻接树（以 `dept_code` 为业务键），节点与用户同时维护不可变 ID 路径 `id_path`（如 `/1/12/45/`）与展示路径 `dept_path` | 树为事实源；`id_path LIKE '/1/12/%'` 零递归、零误命中且免疫部门改名与特殊字符；`dept_path` 专注展示免关联查询 | 需在建节点与用户同步时维护两条路径字段 | ✅ **采纳** |

---

## 4. 详细设计 (Detailed Design)

### 4.1 数据模型与共享底座变更

#### 4.1.1 `Department`（`code-common/backend/models/user.go`）

```go
type Department struct {
    ID           uint        `gorm:"primaryKey" json:"id"`
    Name         string      `gorm:"not null" json:"name"`                         // ⚠️ 移除 uniqueIndex tag（见迁移 M-2）
    DeptCode     string      `gorm:"size:32;default:''" json:"dept_code"`          // iData 部门编码，本地手工部门为空串；部分唯一索引由 M-2 建，禁止写 uniqueIndex tag
    ParentID     *uint       `gorm:"index" json:"parent_id"`                       // 自引用；顶层为 NULL
    Parent       *Department `gorm:"foreignKey:ParentID" json:"parent,omitempty"`
    Level        int         `gorm:"default:0" json:"level"`                       // 层级 1~14；本地手工部门为 0
    IDPath       string      `gorm:"size:255;default:''" json:"id_path"`           // 不可变节点 ID 路径，如 "/1/12/45/"，专用于子树查询
    DeptPath     string      `gorm:"size:512;default:''" json:"dept_path"`         // 物化名称路径 "新凯来/装备业务一部/软件工程部/软件系统组"，专用于展示
    ExtSource    string      `gorm:"size:16;default:''" json:"ext_source"`         // 数据来源: "idata" | ""（本地手工）
    ManagerEmpNo string      `gorm:"size:32;default:''" json:"manager_emp_no"`     // 上次同步的 iData org_manager_number（用于感知换主管）
    SyncedAt     *time.Time  `json:"synced_at,omitempty"`                          // 最近一次与 iData 核对时间
    // LeaderID / Leader / UserCount / RepoCount / CreatedAt 保留不变
}
```

要点：
- **`DeptCode` 禁止加 GORM `uniqueIndex` tag**：若加上 `uniqueIndex`，GORM `AutoMigrate` 会建立覆盖空串的全表普通唯一索引，导致本地手工部门（`dept_code=""`）以及全仓 ~15+ 处仅以 `Department{Name: "..."}` 构造测试数据的单测全部报唯一索引冲突。部分唯一索引 `WHERE dept_code <> ''` 仅由 M-2 迁移脚本在 PostgreSQL 中创建；同时 GORM struct tag 严禁使用 PG 专属语法，确保 `code-shield/models/models_test.go` 等 SQLite 单测正常通过 `AutoMigrate`。
- **同级同名唯一性（PG `NULL != NULL` 修复）**：在 PostgreSQL 中顶层部门 `parent_id IS NULL`，普通 `UNIQUE(parent_id, name)` 允许插入多个同名顶层部门。M-2 统一采用表达式唯一索引 `CREATE UNIQUE INDEX idx_departments_parent_name ON departments (COALESCE(parent_id, 0), name);`（兼容各版本 PG）。
- **不可变 `IDPath` 与 `DeptPath` 职责分离**：节点落库拿到自增 `ID` 后立即回填 `IDPath = parent.IDPath + strconv.Itoa(id) + "/"`（根节点为 `"/" + id + "/"`）。子树检索一律使用 `id_path` 前缀匹配（配合 `text_pattern_ops` 索引），彻底解决 `软件部` 误匹配 `软件部二组` 及部门改名/特殊字符风险。
- `UserCount` / `RepoCount` 仍为查询时计算的 `gorm:"-"` 字段，树化后由后端单次聚合各节点直属数并在内存中沿父子链向上累加子树总数，禁止循环 N+1 查询。

#### 4.1.2 `User`（`code-common/backend/models/user.go`）

```go
// 新增（DepartmentID 保持不变，仍是 SSOT 外键）
IDPath       string     `gorm:"size:255;default:''" json:"id_path"`        // 冗余直属部门 IDPath，如 "/1/12/45/"，子树筛选零递归
DeptPath     string     `gorm:"size:512;default:''" json:"dept_path"`      // 冗余直属部门名称路径，列表展示零关联
DeptSyncedAt *time.Time `json:"dept_synced_at,omitempty"`                  // 最近一次 iData 同步时间
```

#### 4.1.3 `Repository.DepartmentID` 统一演进与兼容性说明

1. **`Repository.DepartmentID` 指针化（消除 `NULL` 与 `0` 混用陷阱）**：
   - 现状：`code-common/backend/models/repository.go` 与 `code-bench`、`code-shield`、`code-pipeline` 均将 `Repository.DepartmentID` 定义为非指针 `uint`（且后三仓未别名复用 `commonModels.Repository`）。
   - 虽然 GORM v2 扫描 SQL `NULL` 到 `uint` 时会静默置零 `0` 而非报错，但存在两类实质隐患：① 前端编辑页面（如 `code-bench/frontend/src/pages/Repositories.tsx:239`）执行 `department_id: repo.department_id || teams[0].id`，会把 M-3 置空的仓库在编辑任意字段时**静默挂到 `teams[0]`（树化后很可能是 L1 顶层公司节点）**；② `code-pipeline` 存在 `managed_repositories.department_id *uint` 与 `repositories.department_id uint` 语义割裂。
   - 建议：将 `Repository.DepartmentID` 统一演进为 `*uint`（`Department *Department`），并在 `code-bench`/`code-shield`/`code-pipeline`/`code-archdoc`/`code-contract` 同步编译适配；过渡期在前端明确禁止将 `0`/`null` 默认回填为 `teams[0].id`，显式展示为「未分配部门（需重指派）」。
2. **审计日志快照口径**：
   - `code-common/backend/models/audit_log.go` 中 `SysAuditLog.DepartmentName` 当前为 `size:128`。现阶段仍存直属部门名以保持兼容；若后续升级为写入完整 `dept_path`（最长 512），须同步将 `SysAuditLog.DepartmentName` 扩列至 `size:512` 或在中间件写入前按 128 字符安全截断，防止触发 PostgreSQL 超长报错。
3. **公共底座抽离（`code-common`）**：
   - **后端公共子树解析 `code-common/backend/depttree`**：提供 `ResolveSubtreeIDs(db *gorm.DB, deptID uint) ([]uint, error)` 及 `SubtreeFilterClause(...)`，由 `code-bench`、`code-shield`、`code-pipeline`、`code-archdoc`、`code-contract` 统一调用，确保树化检索口径唯一且无各仓重复代码。
   - **共享表 DDL 收敛**：`code-shield`、`code-pipeline`、`code-contract`、`code-pdm` 对齐 `code-archdoc` 规范，**停止在生产启动时对共享表（`User` / `Department` / `Repository`）执行 `AutoMigrate`**（仅在单测隔离库迁移），共享表结构变更唯一归口 `code-bench`；并在 `code-common/backend/gormdb/db.go` 评估配置 `IgnoreRelationshipsWhenMigrating: true` 防止通过关联字段意外级联迁移共享表。
   - **前端公共组件 `@code/common`**：升级 `MemberSearchSelect`、`MultiMemberSearchSelect`、`UserMenu` 及 `types/user.ts`，优先展示 `dept_path`（或末两级路径 + hover 完整路径）；新增通用 `<DepartmentTreeSelect>` 组件供各子系统复用。

#### 4.1.4 全工作区 8 仓影响矩阵与必改清单

> 说明：8 仓均通过本地 `replace code-common/backend => ../code-common/backend` 引用共享底座。以下为逐仓实测核查后的影响等级与必改范围：

| 仓库 | 影响等级 | AutoMigrate 共享表现状 | 核心问题与必改清单 |
| :--- | :---: | :--- | :--- |
| **`code-common`** | 🔴 **P0** | 定义共享 SSOT 模型与数据库连接 | 1. 升级 `Department` / `User`（及评估 `Repository.DepartmentID` 指针化），`DeptCode` 禁加 `uniqueIndex` tag；<br>2. 新增 `backend/depttree` 公共子树查询 helper；<br>3. 升级 `@code/common` 选人组件/用户菜单展示 `dept_path`，提供 `<DepartmentTreeSelect>`。 |
| **`code-bench`** | 🔴 **P0** | 显式 AutoMigrate（**唯一 DDL 归口**） | 1. 实现 4.2 节 iData 多级同步引擎（基于 `handlers/idata.go` 重构，含短超时同步等待、并发安全建节点、`ManagerEmpNo` 换主管感知）；<br>2. **屏蔽遗留 `dept_api_url` 自动同步**：`org_auth.enabled=true` 时 `GetAuthConfig` 不下发 `dept_api_url`，防止 `App.tsx` 前端代理覆盖同步结果；<br>3. 补全全部按名查重与路径联动刷新点：`UpdateMyDepartment`、`ImportDepartments`、`ImportUsers`、`ImportRepos`、`CreateUser`/`UpdateUser`、`UpdateDepartment`、`DeleteDepartment`、`GetDepartments`（消 N+1）、`scripts/import_archinfo.py`；<br>4. 修复 `Repositories.tsx:239` 编辑空部门仓误填 `teams[0].id`；TeamsTab / UserManagement 树化改造。 |
| **`code-shield`** | 🔴 **P0** | 显式 AutoMigrate `&Department{}`（**需移除**） | 1. **P0 去多头 DDL**：生产启动停止迁移共享表 `User`/`Department`/`Repository`，同步重编发布；<br>2. **P0 专项治理去部门名主键化**：`services/defectlifecycle/campaign.go`、`handlers/campaign_generic.go`、`handlers/campaign_excel.go`、`CampaignAnalysis.tsx` 全链路改以 `department_id` 为聚合/展开/趋势/缓存键（彻底解决跨父级同名导致指标合并、排行榜翻倍输出、Excel 重复仓库、趋势图查错部门及 React key 冲突）；`department_id IS NULL` 仓归入「未分配部门」不再静默丢弃；明确排行榜聚合口径（见 P0-V4）；<br>3. **P1 子树查询与前端过滤**：`GetRepos`、`GetUsers`、`GetTasks`、`GetTaskOverview`、`cron_jobs/jobs.go`（`target_mode='team'`）全部切入 `depttree`；**同步改造 `ScanManagement.tsx:175` 前端内存精确过滤**；`Workbench.tsx` 支持主管查看下属团队仓库；`ScheduleSidebar.tsx` 替换平铺无滚动的部门 checkbox 群为 `<DepartmentTreeSelect>`；<br>4. **P1 定时配置 & 死代码清理**：M-3 同步清理/告警 `schedule_configs` 中 `target_mode='team'` 悬空旧部门 ID；清理 `handlers/department.go` 与 `user.go` 中未挂载的 `ImportDepartments`/`ImportUsers` 等写死代码；<br>5. **P2 通知回溯**：明确 `services/runner/notifier.go` 在 L4 部门无 `Leader` 时是否沿 `parent_id` 向上回溯（见 P0-V5）。 |
| **`code-pipeline`** | 🔴 **P0** | 本地重复定义 `Department` 且显式 AutoMigrate（**需重构**） | 1. **P0 消除模型冲突与多头 DDL**：删除 `models/models.go:22-27` 本地 `Department` 结构体（含 `Name uniqueIndex` 与废弃 `Code` 列），改为 `type Department = commonModels.Department`；生产启动停止迁移共享表，清理 `database/db.go:77-93` 扁平默认部门 Seed；<br>2. **P0 M-3 覆盖独有表**：M-3 删除存量无法对齐部门前，必须同步重映射或置空 `managed_repositories.department_id` 与 `managed_repo_approvals.department_id`（防止外键违例或悬空 ID 导致 `has_department` 合规检查假阳性/批量失分，并处理 `pending` 审批单）；<br>3. **P1 子树查询与消歧**：`GetCommitters`（`handlers/managed_committer.go`）与 `GetUsers`（`handlers/system_options.go`）切入 `depttree`；`GetSystemOptions`、`GetCommitterFilterOptions` 及前端 `ManagedRepos.tsx`（含新建仓必填所属部门下拉）、`ManagedCommitters.tsx`、`ManagedApprovals.tsx` 补充完整路径展示消歧；<br>4. **安全确认**：审批流（`managed_approval.go`）纯按 `pipeline_admin`/`super_admin` 角色鉴权，不读取 `LeaderID`，不受 Q-4 影响。 |
| **`code-contract`** | 🔴 **P0** | 显式 AutoMigrate `&Department{}`（**需移除**） | 1. **P0 去多头 DDL**：`models/db.go:90-94` 生产启动停止迁移 `Department`/`User`/`Repository`，同步重编上线防止旧二进制重启导致 `idx_departments_name` 回弹或崩溃；<br>2. **P1 同步任务子树化**：`internal/server/gitclient/platform_sync_job.go:277-280` 的 `SyncJobScopeDepartment` 将 `r.department_id = ?` 升级为 `depttree` 子树查询；<br>3. **P2 展示增强**：`git_repo_handler.go`、`proto_governance_handler.go`、`auth.go` 补充返回 `dept_path`。 |
| **`code-pdm`** | 🔴 **P0** | 显式 AutoMigrate `&User{}`（**隐式级联迁移 `departments`**） | 1. **P0 去隐式 DDL**：因 `User.Department` 关联且 `gormdb` 未屏蔽关系迁移，启动迁移 `&User{}` 会触发对 `departments` 表的索引校验与重建；必须将 `User`/`SysAuditLog` 从 `models/db.go:28-33` 生产 `AutoMigrate` 移除并同步重编上线；<br>2. 业务接口与前端完全不消费部门数据，无其他改动。 |
| **`code-archdoc`** | 🟠 **P1** | 不迁移共享表（规范已对齐） | 1. **P1 子树查询**：将 `models/stores.go:164, 190, 2052`（覆盖矩阵、活动仓库、漂移雷达）及 `services/repo_service.go:1037`（架构树裁剪）共 4 处精确 `department_id` 过滤切换为 `depttree` 子树查询；<br>2. **P2 消歧与空部门筛选**：`DepartmentVO`、`GET /api/users`、`RepoCoveragePage.tsx`、`DriftRadarPage.tsx`、`ScopeIdentityCell.tsx` 补充 `dept_path` 展示，并建议支持「未分配部门」筛选承接 M-3 置空仓库；<br>3. **安全确认**：`services/rbac.go` 不依赖部门或 `LeaderID`。 |
| **`code-markdocx`** | 🟢 **无影响** | 无数据库、无 GORM | 仅引用 `code-common/backend/server` 做路由前缀托管，无需任何修改或发版。 |

---

### 4.2 iData 同步引擎（基于 `code-bench/handlers/idata.go` 重构演进）

> 注：仓库内已有 `handlers/idata.go`（450 行）与 `handlers/idata_test.go` 雏形实现，后续统一在该文件及拆分出的 `handlers/orgsync.go` 中演进，严禁保留两套重复客户端/配置解析逻辑。

#### 4.2.1 登录时同步流程

```
SSO 回调成功（OAuth2Callback）
  └─ 短超时同步等待（如 1.5s ctx），超时则无缝转后台 goroutine（panic recover），绝不阻塞登录
       ├─ QueryPerson(uuid=users.unique_id)          // uuid 关联键，实测最可靠
       ├─ 过滤: system_person_type ∈ cfg.FormalTypeValues (默认 [EMP])
       │         system_person_type2 ∈ cfg.FormalType2Values (默认 [Employee])
       │         // 离职过滤：不需要（P0-V1 已核实接口不返回离职人员，返回 0 行即自然跳过）
       │         // person_status 不参与判断，仅记录日志
       ├─ 并发安全构建部门链（事务内 L1→L14 动态深度，类型化优先 L1~L8，L9~L14 动态解析）:
       │     ├─ 按 dept_code 逐级 upsert：INSERT ... ON CONFLICT (dept_code) WHERE dept_code <> '' DO UPDATE
       │     ├─ 若节点新建 → 回填 parent_id、level、id_path（parent.IDPath + id + "/"）、dept_path、ext_source="idata"
       │     └─ 若节点已存在且 name 或 parent_id 变更 → 更新节点并事务级联刷新子树及关联用户的 id_path / dept_path
       ├─ 用户归属: users.department_id → 最深非空层节点（直属部门）
       ├─ 冗余刷新: users.id_path = 直属部门.IDPath, users.dept_path = 直属部门.DeptPath, dept_synced_at = now
       ├─ 负责人（Q-4 自动覆盖 + 换主管感知）: 取直属部门节点 org_manager_number（工号）：
       │     ├─ 仅当 org_manager_number != dept.ManagerEmpNo 或 (org_manager_number != "" && dept.LeaderID == nil) 时触发解析：
       │     ├─ ① 优先按本地 users.employee_id（含前导零对齐）匹配 → 未命中再调 iData 按 employee_number 反查 uuid → 查本地 unique_id
       │     ├─ 命中 → 幂等更新 departments.leader_id = 负责人ID, manager_emp_no = org_manager_number
       │     └─ 未命中（负责人从未登录）→ 暂不写 ManagerEmpNo（或保留待重试标记），下次任一成员登录时重试
       └─ 审计: 模块 user / 动作 sync_department，记录 old→new 完整路径（commonAudit.Push）
```

**关键约束与竞态治理**：
1. **短超时同步等待 + 后台兜底**：`OAuth2Callback` 创建或更新用户后，同步执行最长 1.5s 的部门同步；若 1.5s 内完成，随后注入 `UserContext` 与首次 `/api/me` 即刻返回最新部门（消除首次登录首页无部门闪烁）；若外部网关超时，立即转后台 goroutine 完成，绝不阻塞登录跳转。
2. **下线遗留前端 `dept_api_url` 自动同步**：当 `org_auth.enabled == true` 时，`GET /api/auth/config`（`handlers/oauth2.go:36`）必须返回空的 `dept_api_url`，彻底切断 `code-bench/frontend/src/App.tsx:621-660` 调 `/api/me/department-proxy` 再覆盖 `POST /api/me/department` 的遗留双轨写库路径。
3. **兜底接口语义**：保留 `POST /api/me/department` 作为手工兜底（响应标记 `overridden=true`），但当下次 SSO 登录同步发现 iData 部门有效且与当前值不一致时，以 iData 为准自动纠偏并记录审计。

#### 4.2.2 同步范围（Q-2 决议：严格登录驱动）

**不做全量 Bootstrap**。部门树与用户归属完全由登录行为驱动生长：「谁登录，就查谁、同步谁」，未登录人员的数据保持现状不主动校正。

由此接受的两个边界（已评审确认）：
- **冷启动窗口期**：激活后数天~数周内，部门树与 `id_path` 子树统计只覆盖已登录人群；按 L1/L2 的聚合报表在此期间是**部分数据**，报表页面需注明统计口径
- **永不登录的账号**：其 `department_id` 指向的部门若在 M-3 被删除，则归属显示为空，直到其再次登录时重建

保留轻量运维接口替代全量同步：
- `POST /api/users/:id/sync-department`（仅 `super_admin`）：对单个用户立即执行一次 4.2.1 流程，用于排障与手动补数据。

#### 4.2.3 `code-bench` 内部遗漏的按名查找与路径一致性修复清单

除原计划的 `UpdateMyDepartment`、`ImportDepartments` 外，必须一并修复以下全部调用点：
- `handlers/user.go:519`（`ImportUsers`）：按部门路径/名称精确解析（多义同名时拒绝模糊归属），落库同步填充 `users.id_path` / `users.dept_path`。
- `handlers/repo.go:1053`（`ImportRepos`）：支持按 `dept_path` 或 `(parent_id, name)` 匹配部门，同名多义时报错阻断或提示消歧。
- `handlers/user.go:160, 286`（`CreateUser` / `UpdateUser`）：手工设置或变更 `department_id` 时同步回填 `users.id_path` / `users.dept_path`。
- `handlers/department.go:82`（`UpdateDepartment`）：修改本地手工部门名称时，事务级联刷新该节点、后代节点及归属用户的 `dept_path`。
- `handlers/department.go:106-149`（`DeleteDepartment`）：增加子部门检查（`WHERE parent_id = ?` 非空禁止删除）与来源保护（禁止直接删除 `ext_source = 'idata'` 节点）。
- `handlers/department.go:31-39`（`GetDepartments`）：消除 N+1 `Count()` 循环，改为单次 `GROUP BY department_id` 查直属用户数与仓库数后在内存沿树向上汇聚。
- `scripts/import_archinfo.py:428-434`：支持按完整 `dept_path` 或 `dept_code` 匹配 `--default-dept`，避免同名误命中或默认回落 `dept_list[0]`（L1 公司节点）。

---

### 4.3 存量数据迁移（迁移脚本 `scripts/migrate_department_tree.go`，一次性）

| 编号 | 步骤 | 说明 |
| :--- | :--- | :--- |
| M-1 | **前置二进制升级与加列** | **硬门禁**：先完成 `code-common` 改造并编译上线全部 5 个共享库服务（且 `shield`/`pipeline`/`contract`/`pdm` 已去掉生产共享表 `AutoMigrate`）；由 `code-bench` 执行加列 AutoMigrate |
| M-2 | **索引改造** | 显式执行 PG 迁移 SQL（秒级停写窗口）：<br>`DROP INDEX IF EXISTS idx_departments_name;`<br>`CREATE UNIQUE INDEX IF NOT EXISTS idx_departments_dept_code ON departments(dept_code) WHERE dept_code <> '';`<br>`CREATE UNIQUE INDEX IF NOT EXISTS idx_departments_parent_name ON departments (COALESCE(parent_id, 0), name);`<br>`CREATE INDEX IF NOT EXISTS idx_departments_id_path ON departments (id_path text_pattern_ops);`<br>`CREATE INDEX IF NOT EXISTS idx_users_id_path ON users (id_path text_pattern_ops);` |
| M-3 | **存量部门对齐与 5 表清理（Q-3 决议）** | **离线对齐字典来源（弥合 Q-2 断层）**：迁移前由一次性只读预检脚本查询 iData（按存量 1160 用户反查实际使用的组织路径或只读拉取一次组织名称字典，**不落库未登录部门**），产出 `75 部门 -> dept_code` 映射清单并经人工复核为静态 CSV 输入 M-3。<br>① **命中唯一** → 并入树（回填 `dept_code`/`parent_id`/`level`/`id_path`/`dept_path`），并刷新当前归属用户的 `id_path`/`dept_path`；<br>② **未命中或多义** → **删除前先生成 5 表清理报告 CSV**，随后统一处理全部 5 张关联表再删除部门：<br>&nbsp;&nbsp;- `users.department_id` 置 `NULL`（同时清空 `id_path`/`dept_path`，下次登录自动重建）<br>&nbsp;&nbsp;- `repositories.department_id` 置 `NULL`（进入报告，管理员按报告在仓库页重新指派）<br>&nbsp;&nbsp;- `managed_repositories.department_id`（`code-pipeline`）置 `NULL`（或按映射重指派，进入报告并标注将影响 `has_department` 合规检查）<br>&nbsp;&nbsp;- `managed_repo_approvals.department_id`（`code-pipeline`）置 `NULL`（进入报告，重点标出 `status='pending'` 待审单）<br>&nbsp;&nbsp;- `schedule_configs`（`code-shield`，`target_mode='team'`）扫描 `target_values` JSON 数组：命中映射的就地替换或剔除失效 ID 并输出高优告警清单交管理员重配 |
| M-4 | 用户归属校正 | 仅校正「其部门在 M-3 被删除」的用户（置 `NULL`）；命中并入树的用户同步回填 `id_path`/`dept_path`，待各自登录时再按 iData 精确收敛 |
| M-5 | 仓库归属保持 | 部门命中并入树的仓库引用原地不动，自然获得子树聚合语义（如按 L2「装备业务一部」聚合可查到其下所有仓库） |
| M-6 | 验证 | 对账脚本：① 每个 `ext_source='idata'` 节点 `id_path` 与 `dept_path` 拓扑一致、无环无断链；② 无 `dept_code` 冲突且不存在 `idx_departments_name`；③ `users.id_path`/`dept_path` 与所属节点一致；④ **5 表无悬空 `department_id`（含 `managed_repositories`/`managed_repo_approvals`/`schedule_configs`）**；⑤ **全部 5 个共享库服务重启后验证不会重建 `idx_departments_name`**；⑥ `shield`/`pipeline`/`archdoc`/`contract` 核心场景回归 |

**M-3 清理报告 CSV 字段**：`source_table, record_id, record_name, old_department_id, old_department_name, status, action(并入树/置NULL/剔除失效ID)`。删除动作执行前先落报告存档（`uploads/` 或运维目录），保证可追溯。

**仓库归属补救说明（P4 可选增强，默认关闭）**：若需支持 `org_auth.auto_reassign_repos`（登录同步后自动把用户名下 `department_id IS NULL` 且原部门与新部门同名的仓库挂回），由于 M-3 已删除原部门，必须在 M-3 期间将 `(repo_id -> old_department_name)` 持久化到临时迁移映射表（或 `repositories` 过渡备注列），否则无法比对「原部门同名」。默认保持关闭，推荐由管理员依据 M-3 报告集中指派。

---

### 4.4 查询模式（基于 `id_path` + `code-common/backend/depttree`）

| 场景 | 实现 |
| :--- | :--- |
| 部门树展示 | `GET /api/departments?mode=tree` 返回平铺列表（含 `parent_id`/`level`/`id_path`/`dept_path`/`ext_source`）及内存上卷后的子树计数，前端组树 |
| 子树用户筛选 | 先取目标节点 X 的 `id_path`（如 `"/1/12/"`），执行 `WHERE users.id_path LIKE '/1/12/%'`（命中 `text_pattern_ops` 索引，零递归、零前缀误命中） |
| 子树仓库/报告/漂移/审批/同步任务筛选 | 全仓统一调用 `code-common/backend/depttree.ResolveSubtreeIDs(db, deptID)`（基于 `departments.id_path LIKE X.id_path || '%'` 一次查出子树 ID 集合），用于 `WHERE department_id IN (...)` |
| 跨父级同名消歧 | 由 `(COALESCE(parent_id, 0), name)` 唯一索引 + `dept_code` 全局唯一共同保证；全系统接口与前端展示一律透出 `dept_path` |

---

### 4.5 API 与前端变更

| 变更点 | 所属仓库 | 内容 |
| :--- | :--- | :--- |
| `@code/common` 公共组件 | `code-common` | 升级 `MemberSearchSelect` / `MultiMemberSearchSelect` / `UserMenu` 优先展示 `dept_path`；新增 `<DepartmentTreeSelect>`（支持按路径搜索、层级缩进及可选「未分配部门」项） |
| `GET /api/departments` & `PATCH` / `POST /api/users/:id/sync-department` | `code-bench` | 返树字段与汇聚计数，消除 N+1；`PATCH` 对 `idata` 节点仅允许应急改 `leader_id`；新增单用户触发同步接口 |
| `GET /api/auth/config` | `code-bench` | 当 `org_auth.enabled=true` 时屏蔽 `dept_api_url`，彻底停用前端遗留代理同步 |
| 部门/用户/仓库管理前端 | `code-bench` | `TeamsTab` 升级树形/路径展示；`UserManagement` 展示 `dept_path` 面包屑；`Repositories` 修复编辑空部门仓误回填 `teams[0].id` 的问题并接入 `<DepartmentTreeSelect>` |
| 专项治理 & 扫描 & 定时任务 & 工作台 | `code-shield` | `CampaignAnalysis` 改用 `department_id` + 树聚合口径（含「未分配部门」）；`ReportsOverview`、`ScanManagement`（含移除前端内存精确过滤）、`Workbench`、`ScheduleSidebar` 全面接入子树查询与 `<DepartmentTreeSelect>` |
| 托管仓 & Committer & 审批 | `code-pipeline` | `ManagedRepos`、`ManagedCommitters`、`ManagedApprovals` 及 `GetSystemOptions` / `GetCommitterFilterOptions` 接入 `dept_path` 消歧与子树筛选 |
| 覆盖矩阵 & 漂移雷达 & 架构树 & 仓库同步 | `code-archdoc` / `code-contract` | `code-archdoc` 4 处筛选与 `DepartmentVO`/2 页面下拉升级；`code-contract` `SyncJobScopeDepartment` 升级子树查询及 DTO 补充 `dept_path` |

---

### 4.6 配置扩展（`auth.org_auth`）

```yaml
auth:
  org_auth:
    enabled: true
    # ...已实现的 base_url/project_id/tenant_id/app_key_env/uid_source...
    formal_type_values: ["EMP"]        # system_person_type 白名单
    formal_type2_values: ["Employee"]  # system_person_type2 白名单
    exclude_status_values: []          # person_status 排除名单；P0-V1 已核实该字段不反映在职状态，永久保持空
    sync_on_login: true                # 登录时同步开关（灰度用，Q-2 决议：仅登录驱动）
    sync_wait_timeout: 1500ms          # 登录回调同步等待上限，超时自动转后台 goroutine
    resolve_leader: true               # 是否按 org_manager_number 自动覆盖部门负责人（Q-4 决议）
    auto_reassign_repos: false         # 登录同步后自动补救同名空部门仓库（默认关，需 M-3 保留旧部门名映射）
```

---

## 5. 风险与缓解

| 风险 | 等级 | 缓解 |
| :--- | :---: | :--- |
| **多仓共享表 AutoMigrate 索引回弹 / 启动崩溃** | 🔴 | 显式/隐式迁移共享表的 4 个非 SSOT 服务（`shield`/`pipeline`/`contract`/`pdm`）移除生产 `AutoMigrate` 共享表；**必须在 M-2 删索引前完成全部 5 仓新二进制上线** |
| **`code-pipeline` 本地 `Department` 冲突与 M-3 遗漏表** | 🔴 | 删除 `code-pipeline` 本地重复 `Department` 改用 `commonModels.Department`；M-3 同步清理 `managed_repositories` 与 `managed_repo_approvals` 并输出报告，评估 `has_department` 合规影响 |
| **`code-shield` 专项治理同名翻倍与定时任务悬空** | 🔴 | 专项治理全链路改用 `department_id` + 树口径聚合，空部门归入「未分配部门」；M-3 同步检查重映射 `schedule_configs(team)` 悬空 ID |
| **M-3 删除部门的仓库归属悬空 & `Repositories.tsx` 误回填** | 🔴 | 输出 5 表清理报告交管理员重指派；修复 `Repositories.tsx:239` 防止空部门仓编辑时被默认挂到 L1 顶层部门 |
| **`dept_api_url` 遗留前端代理链路竞态覆盖** | 🟠 | `org_auth.enabled=true` 时 `GetAuthConfig` 不返回 `dept_api_url`，阻断 `App.tsx` 覆盖 iData 结果 |
| **登录驱动的冷启动统计口径（R-4）** | 🟠 | 激活初期子树聚合仅含已登录同步人员，报表页明确提示统计口径；配合 M-3 报告补全关键仓库部门 |
| **SQLite 单测与 `dept_code` 空串唯一索引冲突** | 🟠 | `DeptCode` tag 移除 `uniqueIndex`、禁写 PG 专属语法，部分唯一索引仅在 PG 迁移脚本执行 |
| **`dept_path` 前缀误命中 & 部门改名过期** | 🟡 | 子树查询全面改用不可变 `id_path`（带尾 `/` + `text_pattern_ops`）；改名时事务级联刷新子树及用户 `dept_path` |
| **负责人换届感知与首屏登录空白** | 🟡 | 新增 `ManagerEmpNo` 字段感知 `org_manager_number` 变化并重解；登录回调支持 1.5s 短超时同步等待 |
| **`person_status` 语义与 iData 限流** | 🟢 | P0-V1 已实测接口天然不返回离职人员；严格登录驱动 QPS 极低，无批量限流风险 |

---

## 6. 已决问题与遗留事项

评审决议（2026-12-01）：

| # | 决议 |
| :--- | :--- |
| **Q-1** | ~~`person_status: "InValid"` 确认为离职~~ **v1.2 抽样推翻**：在职人员（00025639、00001562）均返回 `"InValid"`；确认离职的 00025192 接口返回 **0 行**——即 iData 天然不返回离职人员，无需状态过滤，`exclude_status_values` 永久默认空 |
| **Q-2** | iData 有组织树接口但**不作为运行时全量同步数据源**；运行时同步严格登录驱动：「谁登录，就查谁的」，不做全量 Bootstrap |
| **Q-3** | 存量无法与 iData 对齐的部门（如「BOT&TOP软件开发部」）**直接删除**；其用户下次登录自动重建归属，其仓库及 `code-pipeline`/`code-shield` 关联记录按 M-3 清理报告人工重新指派 |
| **Q-4** | 部门负责人由 iData `org_manager_number` **自动覆盖**（接口已实测支持，样例 `org_manager_number: "00001683"`）；配合 `ManagerEmpNo` 感知主管变更，负责人未登录过本地系统时跳过并延后重试 |
| **P0-V2** | iData `org_manager_number` 为空串/`null` 时**保持原 `leader_id` 不清空**，仅在非空且变更（或 `leader_id` 为空）时触发解析并幂等覆盖 |
| **P0-V3** | M-3 离线映射字典采用**双模式**：迁移工具支持只读预检模式（`--mode=precheck`，不落库未登录部门）导出 75 部门映射草案 CSV，经人工复核后作为 `--mapping-csv` 输入 M-3 执行 |
| **P0-V4** | `code-shield` 专项治理排行榜采用**树形聚合与逐级下钻**口径（按 `department_id` 主键聚合 + 子树上卷，可逐级展开子部门及下属仓库，`department_id IS NULL` 单列 `department_id=0` 的「未分配部门」分组） |
| **P0-V5** | `code-shield` 任务报告抄送（`services/runner/notifier.go`）当直属部门 `LeaderID` 为空时，**沿 `parent_id` 向上回溯最近非空主管**（防环 + 最大深度 16 层，由 `depttree.ResolveNearestLeader` 统一提供） |

> 全部 P0 核实与拍板项已于 **v2.1** 完结，详细接口契约、任务分解与 TDD 验收矩阵见 [02-department-tree-tasks.md](02-department-tree-tasks.md)。

---

## 7. 实施计划

| 阶段 | 内容 | 涉及仓库 | 预估 |
| :--- | :--- | :--- | :--- |
| **P0 核实与盘点** | P0-V2~P0-V5 拍板；产出 M-3 75 部门映射清单；盘点 `managed_repositories`、`managed_repo_approvals`、`schedule_configs(team)` 受影响存量记录 | - | 0.5~1 天 |
| **P1 共享底座与全仓二进制升级（M-2 前硬门禁）** | `code-common` 升级模型/新增 `depttree`/升级 `@code/common` 组件；`code-pipeline` 删除本地 `Department`；`shield`/`pipeline`/`contract`/`pdm` 移除生产共享表 `AutoMigrate` 并全部重新编译上线 | `code-common`, `code-bench`, `code-shield`, `code-pipeline`, `code-contract`, `code-pdm` | 1.5 天 |
| **P2 索引迁移与同步引擎** | 执行 M-2 索引迁移；重构 `code-bench/handlers/idata.go`（并发安全 upsert、`ManagerEmpNo` 换主管感知、1.5s 短超时等待、屏蔽 `dept_api_url`）+ 修复遗漏的按名查找/N+1 计数 + 单测 | `code-bench` | 2 天 |
| **P3 跨仓 P0/P1 业务适配** | `code-shield` 专项治理全链路切 `department_id`、筛选/定时/工作台/前端过滤切子树；`code-pipeline` 子树筛选与路径消歧；`code-archdoc` 4 处筛选与下拉消歧；`code-contract` `SyncJobScopeDepartment` 切子树；`code-bench` 管理界面树化 | `code-bench`, `code-shield`, `code-pipeline`, `code-archdoc`, `code-contract` | 2~3 天 |
| **P4 存量 5 表迁移与灰度** | 执行 M-3~M-6（5 表清理报告归档、对齐删旧、全仓回归与重启校验）；灰度开启 `sync_on_login` → 观察审计与失败率 → 全量 | `code-bench`（脚本覆盖 5 表） | 1 天 |

**回滚策略**：
1. 同步引擎由 `org_auth.enabled` / `sync_on_login` 开关控制，随时关闭即回退人工管理；
2. M-3 删除动作前已将全部 5 张受影响表的原始关联落入清理报告 CSV 存档，必要时可通过报告脚本反向恢复 `ext_source=''` 的原始部门及 `users`/`repositories`/`managed_repositories`/`managed_repo_approvals`/`schedule_configs` 绑定关系。

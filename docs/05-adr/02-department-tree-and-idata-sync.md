# ADR-02: 部门表树化（支持多级部门）与 iData 组织人事自动同步

- **文档编号**：`02-department-tree-and-idata-sync.md`
- **日期**：2026-12-01
- **状态**：`Proposed（待评审）`
- **主责仓库**：`code-common`（共享模型 `User` / `Department`）、`code-bench`（同步逻辑 SSOT 与管理界面）
- **联动仓库**：`code-shield`、`code-pipeline`（共享库 AutoMigrate 自动加列，无需代码改动）
- **关联 ADR**：[ADR-01 架构元素四级层级演进](01-arch-element-product-tier-and-metadata-extension.md)

### 修订记录

| 版本 | 日期 | 修订说明 |
| :--- | :--- | :--- |
| **v1.0** | 2026-12-01 | 初稿提案（`Proposed`）：部门表邻接树化 + `dept_path` 冗余缓存；SSO 登录时按 iData 四级链路自动同步；存量 75 部门 / 1160 用户迁移方案。 |
| **v1.1** | 2026-12-01 | **合入评审决议**：Q-1 `person_status=InValid` 为离职（但发现实测矛盾，新增 P0 核实任务）；Q-2 **取消全量 Bootstrap**，严格登录驱动「谁登录同步谁」；Q-3 存量无法对齐部门**直接删除**，随登录重建，涉及仓库归属清理流程；Q-4 部门负责人由 iData `org_manager_number` **自动覆盖**（接口已验证支持），明确解析链路与重试语义。实施计划同步裁剪。 |
| **v1.2** | 2026-12-01 | **P0-V1 核实完成，推翻 Q-1 原判断**：抽样证实 `person_status: "InValid"` **不代表离职**（2/2 在职人员均返回 InValid），真实离职人员在 iData 中**查不到（0 行）**——即接口天然不返回离职人员，无需状态过滤。`exclude_status_values` 机制保留但永久默认空。 |

---

## 1. 背景与现状基线 (Context)

### 1.1 现有实现

| 组件 | 现状 |
| :--- | :--- |
| `code-common/backend/models/user.go` | `Department{ID, Name(uniqueIndex), LeaderID, Leader, ...}`，**扁平结构，Name 全局唯一**；`User.DepartmentID *uint` 单外键指向直属部门 |
| `code-bench/handlers/department.go` | 部门 CRUD / CSV 导入导出，按扁平列表设计；`UpdateMyDepartment` 登录用户手动选部门（按名称 upsert） |
| 部门数据来源 | ① 管理员手动创建/CSV 导入；② 用户首次登录后手动选择（`POST /api/me/department`）；③ 用户管理页管理员指派 |
| SSO 登录 | **不携带部门信息**，依赖用户手动选择，人员调岗后数据静默过期 |

### 1.2 存量数据规模（2026-12-01 实测）

| 指标 | 数值 |
| :--- | :--- |
| departments | **75** 条（扁平，名称如「软件工程部」「仪器设备软件开发部」） |
| users | **1160** 条，其中 88 条无部门；单部门最多 111 人 |
| repositories | **481** 条，其中 470 条挂了 `department_id` |
| 共享消费方 | `code-shield`、`code-pipeline` 与 `code-bench` **对同一数据库 AutoMigrate 同一套共享模型** |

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
- G-2 部门数据以 iData 为准自动同步：SSO 登录时自动维护用户部门，无需人工选择
- G-3 存量 75 部门、1160 用户、470 仓库平滑迁移，**不破坏** shield / pipeline 共享消费
- G-4 支持「按任意上级部门聚合查用户/仓库」（子树查询）
- G-5 部门变更（调岗、改名）自动生效并可审计

**非目标**
- 本期不改 shield / pipeline 的任何业务代码（仅接受共享模型加列）
- **不做全量组织同步 / Bootstrap**（Q-2 决议：严格登录驱动，谁登录同步谁）
- 不做基于部门的细粒度权限控制（RBAC 按部门授权留待后续 ADR）
- 不引入独立的组织架构管理界面（树的可视化仅在现有 TeamsTab / UserManagement 上增强）

---

## 3. 方案选型 (Options Considered)

| 候选方案 | 核心做法 | 优点 | 缺点与风险 | 结论 |
| :--- | :--- | :--- | :--- | :--- |
| **A. 纯树化** | departments 邻接树，users 单外键不变 | 单一事实源 | 子树查询每次递归/CTE，列表页筛选与展示成本高 | 可行，体验欠佳 |
| **B. users 加 l1~l4 快照列** | 层级压平进用户行 | 改动最小 | 两份数据源、部门改名过期、聚合是假象、后续需求全部重做 | ❌ 否决 |
| **C. 树化 + `dept_path` 冗余缓存** | departments 邻接树（以 `dept_code` 为业务键），users 冗余 `dept_path` 字符串 | 树为事实源；路径缓存使列表筛选/展示零递归；同步时顺手刷新缓存 | 需在同步逻辑中维护缓存一致性 | ✅ **采纳** |

---

## 4. 详细设计 (Detailed Design)

### 4.1 数据模型变更（全部加列，向后兼容）

#### 4.1.1 `Department`（code-common，一次修改三仓 AutoMigrate 自动生效）

```go
type Department struct {
    ID        uint   `gorm:"primaryKey" json:"id"`
    Name      string `json:"name"`                      // ⚠️ 移除 uniqueIndex tag（见迁移 M-2）
    DeptCode  string `gorm:"uniqueIndex;size:32;default:''" json:"dept_code"`   // iData 部门编码，全局业务键（本地手工部门为空串）
    ParentID  *uint  `gorm:"index" json:"parent_id"`    // 自引用；顶层为 NULL
    Parent    *Department `gorm:"foreignKey:ParentID" json:"parent,omitempty"`
    Level     int    `gorm:"default:0" json:"level"`    // 层级 1~14；本地手工部门为 0
    DeptPath  string `gorm:"size:512;default:''" json:"dept_path"`  // 物化路径 "新凯来/装备业务一部/软件工程部/软件系统组"
    ExtSource string `gorm:"size:16;default:''" json:"ext_source"`  // 数据来源: "idata" | ""（本地手工）
    SyncedAt  *time.Time `json:"synced_at,omitempty"`   // 最近一次与 iData 核对时间
    // LeaderID / Leader / UserCount / RepoCount / CreatedAt 保留不变
}
```

要点：
- **业务唯一键从 `Name` 迁移到 `DeptCode`**：iData 中部门编码唯一、名称允许跨父级重复。本地手工部门 `DeptCode` 为空串（唯一索引对多个空串——PostgreSQL 唯一索引不冲突多行 NULL，但空串会冲突，**故采用部分唯一索引** `WHERE dept_code <> ''`，见迁移 M-2）。
- `UserCount` / `RepoCount` 仍为查询时计算的 `gorm:"-"` 字段，树化后子树计数改为按 `dept_path` 前缀聚合。

#### 4.1.2 `User`（code-common）

```go
// 新增（DepartmentID 保持不变，仍是 SSOT 外键）
DeptPath    string     `gorm:"size:512;default:''" json:"dept_path"`     // 冗余直属部门路径，列表筛选/展示零递归
DeptSyncedAt *time.Time `json:"dept_synced_at,omitempty"`                // 最近一次 iData 同步时间
```

#### 4.1.3 兼容性评估

| 消费方 | 影响 |
| :--- | :--- |
| `code-shield` / `code-pipeline` | AutoMigrate 自动加列；现有代码仅读 `DepartmentID/Department.Name`，**零改动** |
| 审计日志 | 已冗余快照 `department_id/department_name`，树化后快照语义不变（仍存直属部门名），可选升级为存 `dept_path` |
| 旧版 API 响应 | 新增字段均为 `omitempty`/零值友好，前端旧代码不读新字段则无感 |

### 4.2 iData 同步引擎（code-bench `handlers/orgsync.go`，新文件）

#### 4.2.1 登录时同步（已实现雏形，本 ADR 升级）

```
SSO 回调成功
  └─ goroutine（不阻塞登录，panic recover）
       ├─ QueryPerson(uuid=users.unique_id)          // uuid 关联键，实测最可靠
       ├─ 过滤: system_person_type ∈ cfg.FormalTypeValues (默认 [EMP])
       │         system_person_type2 ∈ cfg.FormalType2Values (默认 [Employee])
       │         // 离职过滤：不需要（P0-V1 已核实，接口不返回离职人员，返回 0 行即自然跳过）
       │         // person_status 字段不反映在职状态（在职亦返回 InValid），仅记录不参与判断
       ├─ 构建部门链: L1→L4 按 lN_dept_code/lN_name 逐级 upsert：
       │     ├─ 按 dept_code 查 departments
       │     ├─ 不存在 → 创建（name, dept_code, parent_id=上级ID, level=N, ext_source="idata"）
       │     ├─ 存在但 name 变更 → 更新 name + 递归刷新子树 dept_path
       │     └─ 逐级回填 ParentID/DeptPath
       ├─ 用户归属: users.department_id → 最深非空层节点（直属部门）
       ├─ 冗余刷新: users.dept_path = 直属部门.DeptPath, dept_synced_at = now
       ├─ 负责人（Q-4: 自动覆盖）: 取直属部门节点 org_manager_number（工号）：
       │     ├─ iData 按 employee_number 反查负责人 → 得到负责人 uuid
       │     ├─ 按 unique_id=uuid 查本地 users：
       │     │     ├─ 命中 → departments.leader_id = 负责人ID（幂等覆盖）
       │     │     └─ 未命中（负责人从未登录过）→ 本轮跳过，下次任一成员登录时重试
       │     └─ 每部门仅首个触发的成员登录时解析一次，结果落库后其余成员复用
       └─ 审计: 模块 user / 动作 sync_department，记录 old→new 完整路径（commonAudit.Push）
```

失败策略：iData 不可达 / 无记录 / 字段缺失 → 仅日志 + 审计，**绝不阻塞登录**；用户仍可走 `POST /api/me/department` 手动兜底（该接口保留，语义调整为「在同步结果之上的人工覆盖」）。

#### 4.2.2 同步范围（Q-2 决议：严格登录驱动）

**不做全量 Bootstrap**。部门树与用户归属完全由登录行为驱动生长：「谁登录，就查谁、同步谁」，未登录人员的数据保持现状不主动校正。

由此接受的两个边界（已评审确认）：
- **冷启动窗口期**：激活后数天~数周内，部门树与 `dept_path` 子树统计只覆盖已登录人群；按 L1/L2 的聚合报表在此期间是**部分数据**，报表页面需注明统计口径
- **永不登录的账号**：其 `department_id` 指向的部门若在 M-3 被删除，则归属显示为空，直到其再次登录时重建

保留一个轻量运维接口替代原全量同步设计：
- `POST /api/users/:id/sync-department`（仅 super_admin）：对单个用户立即执行一次 4.2.1 流程，用于支持排障与手动补数据

#### 4.2.3 层级深度策略

类型化结构体映射 L1~L8（覆盖实测数据与同事配置），同时**保留动态兜底**：若某层 `l9~l14` 非空而 L8 已是末层，则告警日志提示扩展结构体（当前组织 L4 见底，风险低）。

### 4.3 存量数据迁移（迁移脚本 `scripts/migrate_department_tree.go`，一次性）

| 编号 | 步骤 | 说明 |
| :--- | :--- | :--- |
| M-1 | 加列 | 依赖 AutoMigrate 自动完成（三仓任意一个先启动即生效） |
| M-2 | **索引改造** | AutoMigrate **不会删除**旧 `idx_departments_name` 唯一索引，需显式执行：<br>`DROP INDEX IF EXISTS idx_departments_name;`<br>`CREATE UNIQUE INDEX ... ON departments(dept_code) WHERE dept_code <> '';`<br>`CREATE UNIQUE INDEX ... ON departments(parent_id, name);`<br>⚠️ 这是本方案唯一需要停写窗口的操作（秒级） |
| M-3 | **存量部门对齐与清理（Q-3 决议）** | 现有 75 个扁平部门按 `Name` 与 iData 节点精确匹配：<br>① **命中唯一** → 并入树（回填 dept_code/parent_id/level/path），仓库与用户引用原地保留；<br>② **未命中或多义** → **直接删除**，删除前生成清理报告 CSV（见下），删除后按 Q-3 决议「随登录重建」：<br>&nbsp;&nbsp;- 引用它的 `users.department_id` 置 NULL（下次登录自动重建归属）<br>&nbsp;&nbsp;- 引用它的 `repositories.department_id` 置 NULL 并进入清理报告（**仓库不会随登录自动恢复**，需管理员在仓库管理页重新指派，见风险 R-3） |
| M-4 | 用户归属校正 | 仅校正「其部门在 M-3 被删除」的用户（置 NULL）；其余用户保持现值，待各自登录时由同步引擎收敛为 iData 直属部门 |
| M-5 | 仓库归属保持 | 部门**命中并入树**的仓库引用原地不动，自然获得子树聚合语义（如按 L2「装备业务一部」聚合可查到其下所有仓库） |
| M-6 | 验证 | 对账脚本：① 每个 ext_source='idata' 节点 path 与 iData 返回一致；② 无 dept_code 冲突；③ users.dept_path 与所属节点 path 一致；④ shield/pipeline 只读场景回归 |

**M-3 清理报告 CSV 字段**：`department_id, department_name, 引用用户数, 引用仓库数, 处置动作(并入树/删除)`。删除动作执行前先落报告存档（`uploads/` 或运维目录），保证可追溯。

**仓库归属补救建议（P4 可选增强，默认关闭）**：登录同步成功后，若该用户名下存在 `department_id IS NULL` 的仓库且仓库原部门与用户新部门同名，则自动挂到用户新部门。开关 `org_auth.auto_reassign_repos`，默认 `false`，避免隐式变更仓库归属。

### 4.4 查询模式

| 场景 | 实现 |
| :--- | :--- |
| 部门树展示 | `GET /api/departments?mode=tree` 返回平铺 + parent_id，前端组树（数据量 ~百级，无需后端递归） |
| 子树用户筛选 | `GET /api/users?department_id=X&include_subtree=true` → 先取 X 的 `dept_path`，再 `WHERE users.dept_path LIKE path || '%'`（命中 `dept_path` 冗余列，零递归） |
| 子树仓库/统计 | 同上，`repositories` 侧按 `department_id IN (子树节点ID集合)`（子树节点集按 `dept_path LIKE` 一次查出，结果集小可接受） |
| 跨父级同名 | 由 `(parent_id, name)` 唯一索引 + `dept_code` 全局唯一共同保证；展示一律带路径 |

### 4.5 API 与前端变更

| 变更点 | 内容 |
| :--- | :--- |
| `GET /api/departments` | 增加 `mode=tree`；返回项追加 `dept_code/parent_id/level/dept_path/ext_source` |
| `POST /api/users/:id/sync-department` | 新增，super_admin，对单个用户立即执行一次登录同步流程（排障 / 手动补数据，见 4.2.2） |
| `PATCH /api/departments/:id` | 本地手工部门保持全字段可编辑；iData 来源部门仅允许编辑 `leader_id` 的**人工紧急修正**（日常由 `org_manager_number` 自动覆盖，见 Q-4 决议） |
| `POST /api/me/department` | 保留为人工覆盖；响应中带 `overridden=true` 标记，下次登录同步若 iData 结果变化则覆盖人工值并审计 |
| CSV 导入/导出 | 导出追加 `dept_code/parent/level/path` 列；导入支持「仅名称」的向后兼容格式 |
| 前端 TeamsTab / UserManagement | 部门选择器升级为级联树（L1→L4）；用户列表展示路径面包屑（`dept_path` 直接渲染）；MemberSearchSelect 候选项带路径消歧 |
| ArchitectureTab 等 | 不变（仓库挂部门逻辑不动） |

### 4.6 配置扩展（`auth.org_auth`）

```yaml
auth:
  org_auth:
    enabled: true
    # ...已实现的 base_url/project_id/tenant_id/app_key_env/uid_source...
    formal_type_values: ["EMP"]        # system_person_type 白名单
    formal_type2_values: ["Employee"]  # system_person_type2 白名单
    exclude_status_values: []          # person_status 排除名单；P0-V1 已核实该字段不反映在职状态
                                       # （在职亦返回 InValid，离职人员接口直接不返回），保持空、仅留扩展位
    sync_on_login: true                # 登录时同步开关（灰度用，Q-2 决议：仅登录驱动）
    resolve_leader: true               # 是否按 org_manager_number 自动覆盖部门负责人（Q-4 决议）
    auto_reassign_repos: false         # 登录同步后自动补救同名空部门仓库（默认关，见 4.3）
```

---

## 5. 风险与缓解

| 风险 | 等级 | 缓解 |
| :--- | :---: | :--- |
| 三仓共享 AutoMigrate 时序 | 🟢 | 全部加列向后兼容；任意服务先启动都只加列不破坏 |
| Name 唯一索引移除后旧代码按名查重的隐性依赖 | 🟠 | 全局检索 `WHERE name = ?` 调用点（已知：`UpdateMyDepartment`、`ImportDepartments`），本期一并改造为按 `(parent_id, name)` 或 `dept_code` 查找 |
| **R-3（新增）M-3 删除部门的仓库归属悬空** | 🔴 | 仓库不会随登录自动恢复；清理报告 CSV 列出全部受影响仓库交管理员重新指派；可选开启 `auto_reassign_repos` 同名自动补救（默认关） |
| **R-4（新增）登录驱动的冷启动统计口径** | 🟠 | 激活后数天~数周内子树聚合为部分数据；报表页面注明「仅含已登录同步人员」；配合 R-3 清理报告人工补关键部门 |
| 部门改名导致 users.dept_path 过期 | 🟡 | 同步链路中「编码命中但名称变更」分支递归刷新子树 path；用户 path 在登录时幂等刷新 |
| **`person_status` 字段语义不可靠** | 🟢 | P0-V1 已抽样核实（3 人）：该字段不反映在职状态；离职人员接口返回 0 行自然跳过，无过滤需求。字段仅记录日志，不参与判断 |
| **负责人解析依赖负责人曾登录（Q-4）** | 🟡 | 负责人未登录过本地系统时本轮跳过、后续成员登录重试；`resolve_leader` 开关可整体关闭；管理员仍可 `PATCH` 紧急修正 |
| iData 网关限流 | 🟢 | Q-2 决议后仅登录驱动，QPS 为自然登录速率，无批量压测风险 |

---

## 6. 已决问题与遗留事项

评审决议（2026-12-01）：

| # | 决议 |
| :--- | :--- |
| **Q-1** | ~~`person_status: "InValid"` 确认为离职~~ **v1.2 抽样推翻**：在职人员（00025639、00001562）均返回 `"InValid"`；确认离职的 00025192 接口返回 **0 行**——即 iData 天然不返回离职人员，无需状态过滤，`exclude_status_values` 永久默认空 |
| **Q-2** | iData 有组织树接口但**不使用**；同步严格登录驱动：「谁登录，就查谁的」，不做全量 Bootstrap |
| **Q-3** | 存量无法与 iData 对齐的部门（如「BOT&TOP软件开发部」）**直接删除**；其用户下次登录自动重建归属，其仓库按清理报告人工重新指派 |
| **Q-4** | 部门负责人由 iData `org_manager_number` **自动覆盖**（接口已实测支持，样例 `org_manager_number: "00001683"`）；负责人未登录过本地系统时跳过并延后重试 |

遗留事项：

- ~~**P0-V1** 抽样核实 `person_status` 语义~~ **已完成（v1.2）**：结论见已决问题 Q-1——`person_status` 不反映在职状态，离职人员接口天然返回 0 行，无需过滤
- **P0-V2** 与接口方确认 `org_manager_number` 为空串/`null` 的含义（无负责人 or 数据缺失），决定 `leader_id` 是否允许被清空

---

## 7. 实施计划

| 阶段 | 内容 | 涉及仓库 | 预估 |
| :--- | :--- | :--- | :--- |
| **P0 核实** | ~~P0-V1 `person_status` 抽样对照~~（已完成，v1.2）；P0-V2 `org_manager_number` 空值语义；影响 M-3 的存量部门名称比对清单 | - | 0.5 天 |
| **P1 模型** | code-common 加列 + 索引迁移脚本 M-2 + bench AutoMigrate 验证 | code-common, code-bench | 1 天 |
| **P2 同步** | 4.2 登录同步引擎（四级链路 upsert + 负责人解析 + 离职过滤钩子）+ 单用户同步接口 + 单测（httptest 模拟 iData） | code-bench | 1.5 天 |
| **P3 迁移** | M-3 对齐+删除脚本、清理报告 CSV、受影响用户置 NULL（M-4）+ M-6 验证 | code-bench | 1 天 |
| **P4 消费** | 子树筛选 API + CSV 格式升级 + 前端级联树/面包屑 + （可选）仓库归属补救 | code-bench | 2~3 天 |
| **P5 灰度** | `sync_on_login` 灰度开启 → 观察审计与失败率 → 全量 | - | 0.5 天 |

**回滚策略**：全部变更加列可空，同步引擎由 `org_auth.enabled` / `sync_on_login` 开关控制；关闭开关即回退到「手动选部门」现状，无需回滚 schema。M-3 删除动作前先落清理报告存档，部门数据可由报告 CSV 反向重建（`ext_source` 为空的等价节点）。

# ADR-01: 架构元素四级层级演进（引入产品/系统层）与工程构建/职能域元数据扩展

- **文档编号**：`01-arch-element-product-tier-and-metadata-extension.md`
- **日期**：2026-12-01
- **状态**：`Accepted（已评审定稿 — v1.1）`
- **主责仓库**：`code-bench`（`architecture_elements` 唯一真实源 SSOT）、`code-common`（共享基础模型）
- **联动仓库**：`code-shield`、`code-archdoc`、`code-pipeline`（五仓协同，全平台落地「产品/系统 → 子系统」两级联动）
- **关联输入**：存量架构表 `archinfo.xlsx`（1100 行 × 9 列数据分析报告 [`archinfo.md`](file:///home/ubuntu/codes/archinfo.md)）

### 修订记录

| 版本 | 日期 | 修订说明 |
| :--- | :--- | :--- |
| **v1.0** | 2026-12-01 | 初稿提案（`Proposed`）：提出引入 `product` 第四层级、扩展 `build_dir`/`artifacts`/`fd_code` 三字段及 `archinfo.xlsx` 六阶段导入方案。 |
| **v1.1** | 2026-12-01 | **合入架构评审三项决议定稿（`Accepted`）**：1. 系统自动初始化「产品 A」收拢全部存量子系统（取消无父级过渡态）；2. 确立子系统**分产品唯一、跨产品允许重名**契约，在共享表 `repositories` 引入权威外键 `subsystem_id` 消除字符串消歧失效；3. 纳管 `code-shield` 进入本期联动范围，全平台统一实施「先选产品/系统、再级联选子系统」两级筛选增强。 |
| **v1.2** | 2026-12-03 | **现网字段对齐修订**：移除与既有 `subdirectory` 语义重复的冗余 `build_dir`（代码构建目录）字段（启动迁移自动将存量单路径 `build_dir` 回填至空 `subdirectory`）；并为 `ArchitectureElement` 补充 `related_developers`（相关开发人员）、`created_by`（创建人）、`updated_by`（更新人）及页面创建/更新日期展示。 |

---

## 1. 背景与问题陈述 (Context & Problem Statement)

### 1.1 现状实现基线与跨模块消费拓扑

当前平台在 `code-bench` 中通过单表自引用模型 `architecture_elements` 维护全平台“架构元素”主数据，并由多个下游子系统共享直读或通过 `repositories` 表间接消费。经全工作区代码基线核查，五仓联动拓扑如下：

```mermaid
flowchart LR
    Common["code-common（共享模型）<br/>Repository 公共定义"] --> Bench["code-bench（SSOT 主数据）<br/>architecture_elements + repositories.subsystem_id"]
    Bench -->|"共享库直读 + 两级筛选"| Shield["code-shield（代码扫描治理）<br/>仓库/任务/补扫/定时调度联动"]
    Bench -->|"共享库直读 + 6级 RefDocs"| Archdoc["code-archdoc（架构文档反推）<br/>/arch-tree 全景 + 上下文注入 + RBAC"]
    Bench -->|"共享库直读 + 两级下拉"| Pipeline["code-pipeline（流水线治理）<br/>GetSystemOptions + 托管仓筛选"]
    Contract["code-contract（活体契约治理）<br/>独立 contract_* 三级物理表"] -.-x|"物理隔离，未读取 architecture_elements"| Bench
```

| 仓库 | 数据源与核心文件 | 当前假设与依赖细节 |
| :--- | :--- | :--- |
| **`code-common`** | `backend/models/repository.go` | 共享 `Repository` 仅维护 `ServiceGroup string` (`size:30`)，无 `SubsystemID` 外键。 |
| **`code-bench`** | `models/models.go` (`ArchitectureElement`, `Repository`)、`handlers/arch.go`、`handlers/repo.go`、`frontend/src/pages/ArchitectureTab.tsx`、`Repositories.tsx` | 采用 `ParentID *uint` 邻接表，但 `CreateArchElement` / `UpdateArchElement` 硬编码 `Type ∈ {"subsystem", "group", "module"}`；`resolveSubsystem` 仅按 `type = "subsystem"` 匹配代码仓 `ServiceGroup` 并反写 `RepoID`；前端将 `subsystem` 强制锁定为顶层根节点（`parent_id = NULL`）。 |
| **`code-shield`** | `models/models.go`、`handlers/repo.go` (`GetRepos`)、`handlers/task.go` (`GetTasks`, `GetTaskOverview`, `TriggerMissingTasks`)、`cron_jobs/jobs.go`、`frontend/src/pages/ReportsOverview.tsx`、`ScanManagement.tsx`、`components/ScheduleSidebar.tsx` | 尚未直读 `architecture_elements`；全部接口（`GetRepos`、`GetTasks`、`GetTaskOverview`、`TriggerMissingTasks`）与定时调度（`TargetMode == "service_group"`）均按 `repositories.service_group` 字符串过滤；前端直接从 `repos.map(r => r.service_group)` 提取扁平去重列表，无法按产品隔离或区分跨产品同名子系统。 |
| **`code-archdoc`** | `models/shared.go`、`models/enums.go`、`services/repo_service.go`、`services/ref_doc_service.go`、`services/rbac.go`、`frontend/src/pages/RepoCoveragePage.tsx`、`components/coverage/ArchTreeView.tsx`、`ArchElementBadge.tsx` | 树构建（`GetArchTree`）、统计汇总（`aggregateArchTreeStats`）、祖先链提取（`resolveHierarchy`）与 16 层权限回溯（`CheckArchScopeWritePermission`）均已实现通用递归；但架构参考文档（RefDocs）作用域 `RefDocScopeRank` 与前端类型/徽章/行样式/筛选器仅覆盖 `subsystem / group / module`，且 **`"system"` 已被占用为全平台全局作用域**。 |
| **`code-pipeline`** | `models/models.go` (`Subsystem`)、`handlers/system_options.go` (`GetSystemOptions`)、`frontend/src/pages/Repos.tsx`、`ManagedRepos.tsx`、`ManagedCompliance.tsx` | `Subsystem.TableName()` 映射 `architecture_elements`；`GetSystemOptions` 使用 `Where("parent_id IS NULL OR type = ?", "subsystem")` 拉取子系统下拉候选项。 |
| **`code-contract`** | `internal/server/topology/tree.go`、自有 `contract_subsystems` / `contract_functional_groups` / `contract_modules` | 独立维护运行时/契约三级物理表，与 `architecture_elements` 物理隔离，无直接耦合。 |

### 1.2 核心痛点与根因剖析 (`P-1` ~ `P-6`)

| 编号 | 问题现象 | 严重度 | 根因分析 |
| :---: | :--- | :---: | :--- |
| **P-1** | **缺少顶层“产品/系统”聚合层级** | 🔴 | 仅单份 `archinfo.xlsx` 即包含 33 个子系统（SS）、336 个功能组（FG）、1100 个功能模块（FM）。随着多产品线并入，顶层 `subsystem` 扁平膨胀，缺少“产品/系统”级顶层归口、筛选联动与跨子系统参考文档继承能力。 |
| **P-2** | **跨产品同名子系统导致 `service_group` 字符串消歧失效** | 🔴 | 评审已明确**子系统在所属产品内唯一、跨产品允许同名**。若 `repositories` 仅存 `service_group` 字符串，在存在“产品 A/AUTH”与“产品 B/AUTH”时，`code-bench` 代码仓归属、`code-shield` 扫描过滤与定时调度、`code-archdoc` 兜底匹配均无法分辨代码仓归属于哪一个产品下的 `AUTH` 子系统。 |
| **P-3** | **工程构建与职能域关键元数据缺失** | 🔴 | `archinfo.xlsx` 中包含但现有 `ArchitectureElement` 缺失 3 项关键属性：**代码目录**（`build_dir`，77% 填充，最长 127 字符，含 14 行分号多路径）、**构建产物**（`artifacts`，69% 填充，最长 870 字符，含 `SCH/LCH/MCH/DHH` 后缀及 20 行 `SCH,LCH` 复合写法）、**所属 FD**（`fd_code`，22 个唯一值如 `FD0102`）。 |
| **P-4** | **跨模块保留字冲突与静默数据污染隐患** | 🔴 | 1) `code-archdoc` 的 `models/enums.go` 已将 `RefDocScopeSystem = "system"` 定义为“无 `arch_element_id` 的全平台全局级作用域（仅管理员可写）”，新顶层类型不可取名 `"system"`；<br>2) `code-pipeline` 在 `handlers/system_options.go` 中使用 `parent_id IS NULL OR type = 'subsystem'`，一旦新增 `parent_id IS NULL` 的顶层产品节点，产品节点会混入“归属子系统”下拉框。 |
| **P-5** | **批量导入顺序死锁与单仓多模块 `Subdirectory` 割裂** | 🟠 | 1) `code-bench/handlers/repo.go` 要求子系统先于仓库存在，先导仓库后建子系统会触发 `400` 死锁；且 1 个子系统平均对应 8.1 个仓库，反写 `matchedArchElem.RepoID = &repo.ID` 会导致同子系统多仓互相覆盖；<br>2) 267 个仓库承载 1100 个模块（平均 4.1 个模块/仓），导入时需同步将单路径 `build_dir` 回填至 `subdirectory` 供 `code-archdoc` 精准切分源码范围。 |
| **P-6** | **存量表格脏数据与 CRUD 治理缺口** | 🟠 | `archinfo.xlsx` 存在首尾空格（31 行）、`./` 或 `/` 路径前缀（232 行）、`tbd`/`xx` 占位符（23 行，含 4 行 FM 含小写 `xx`）；`code-bench/handlers/arch.go` 尚未接入 `code-common/backend/audit` 审计日志与父子层级强校验，且缺失 `arch_test.go` 单测。 |

---

## 2. 方案选型评估 (Options Considered)

### 2.1 顶层“产品/系统”建模方案选型

| 候选方案 | 核心做法 | 优点 | 缺点与风险 | 结论 |
| :--- | :--- | :--- | :--- | :---: |
| **方案 A：单表自引用扩展严格四级（枚举 `"product"` + 自动创建“产品 A”）** | 复用 `architecture_elements` `parent_id` 邻接表，新增 `"product"`（UI 展示“产品/系统”）；系统初始化幂等创建「产品 A」并自动收拢全部存量子系统；保持 `code-contract` 物理隔离。 | **零破坏性 DDL**；完整保留 `code-archdoc` 通用树聚合与 16 层祖先 RBAC 算法；彻底规避 `"system"` 保留字冲突；一步达成严格四级树，无孤儿过渡态。 | 需五仓联动发布；跨产品同名子系统需配合 `repositories.subsystem_id` 外键消歧。 | ✅ **提议采纳** |
| **方案 B：新建独立 `products` 物理表并增加外键** | 拆分出 `products` 表，在 `architecture_elements` 上增加 `product_id` 外键列。 | 产品维表字段独立。 | 破坏 `architecture_elements` 树节点同构性，导致 `code-bench` 前端树与 `code-archdoc` 全套递归聚合/参考文档继承/RBAC 必须重写。 | ❌ **放弃** |
| **方案 C：枚举取名 `"system"` 并同期改造 `code-contract`** | 新层级使用 `"system"`，同时重构 `code-contract` 三张独立物理表为四级。 | 字面直译“系统”。 | `"system"` 与 `code-archdoc` 全局作用域直接冲突；`code-contract` 强耦合 ELK 画布与物理进程映射，放大首期风险。 | ❌ **放弃** |

### 2.2 三项扩展元数据存储方案选型

| 候选方案 | 核心做法 | 优点 | 缺点与风险 | 结论 |
| :--- | :--- | :--- | :--- | :---: |
| **方案 A：`architecture_elements` 直接扩展强类型列** | 新增 `build_dir` (`varchar(255)`)、`artifacts` (`text`)、`fd_code` (`varchar(10)`) 三列，随 `AutoMigrate` 自动加列。 | **零 JOIN 开销**，前后端契约清晰；GORM 忽略未知列，对只读消费方平滑兼容。 | 若未来单个产物需与 CI 流水线外键绑定，需再拆维表。 | ✅ **提议采纳** |
| **方案 B：拆分 `arch_artifacts` / `fd_domains` 子表或存入 `JSONB`** | 立即拆表或存非结构化 JSON。 | 范式化或无需加列。 | 当前无 CI 产物外键诉求，拆表过度设计；`JSONB` 丧失列级长度与类型显式约束。 | ❌ **放弃** |

### 2.3 跨产品同名子系统下的代码仓归属关联方案选型

| 候选方案 | 核心做法 | 优点 | 缺点与风险 | 结论 |
| :--- | :--- | :--- | :--- | :---: |
| **方案 A：共享主表 `repositories` 新增 `subsystem_id *uint` 权威外键 + 保留 `service_group` 快照** | `Repository` 增加 `SubsystemID *uint`（关联 `architecture_elements.id`），通过 `subsystem_id` 及 `parent_id` 反查所属 `product`，保留 `service_group` 同步写入子系统 `Identifier` 供展示兼容。 | **100% 消歧**；支持管理员随时修改「产品 A」或任意子系统的中英文名称及 `Identifier`（主键不变，全链路零断链）。 | 需同步在 `code-common`/`code-bench`/`code-shield`/`code-pipeline` 声明列并回填存量数据。 | ✅ **提议采纳** |
| **方案 B：将 `service_group` 拼接为 `"PRODUCT_A/AUTH"` 复合字符串** | 不加外键列，把产品标识拼入现有 `service_group` (`size:30`)。 | 看似免改表结构。 | 产品或子系统重命名/改编码时需全表字符串替换；受 `size:30` 长度截断限制，且与既有 `resolveSubsystem` 冲突。 | ❌ **放弃** |

---

## 3. 核心架构决策详解 (`D-1` ~ `D-8`)

### 3.1 决策 D-1：严格四级层级矩阵、「产品 A」自动收拢与分产品唯一性契约

1. **严格四级节点类型枚举**：
   `ArchitectureElement.Type` 扩展为 4 类：`product`（产品/系统） | `subsystem`（子系统） | `group`（功能组） | `module`（功能模块）。

```mermaid
flowchart TB
    P["产品/系统 (product)<br/>parent_id = NULL（默认自动初始化「产品 A」）"] -->|"1 : N"| S["子系统 (subsystem)<br/>parent_id 必填 -> product.ID"]
    S -->|"1 : N"| G["功能组 (group)<br/>支持 group 自嵌套"]
    G -->|"1 : N"| G
    G -->|"1 : N"| M["功能模块 (module)<br/>叶节点，挂载代码仓与构建元数据"]
    S -.->|"允许跨级直挂"| M
```

2. **后端父子层级强校验矩阵**（在 `code-bench/handlers/arch.go` `CreateArchElement` / `UpdateArchElement` 统一落地，取消无父级子系统过渡态）：

| 当前节点 `type` | `parent_id` 约束 | 允许的父节点 `type` | 子节点约束与改型保护 |
| :--- | :--- | :--- | :--- |
| **`product`** | **必须为 `NULL`** | 无（强制顶层根节点） | 仅允许挂载 `subsystem` 子节点；支持随时在 UI 修改中英文名与 `identifier`。 |
| **`subsystem`** | **必填（不可为 `NULL`）** | **仅允许 `product`** | 若已存在下级节点，禁止改型为 `module`。 |
| **`group`** | **必填（不可为 `NULL`）** | `subsystem` 或 `group` | 支持功能组自嵌套（防环检测复用 `isDescendantOf`）。 |
| **`module`** | **必填（不可为 `NULL`）** | `group` 或 `subsystem` | **严格叶节点**：禁止在其下创建子节点；编辑节点改型为 `module` 时若已有子节点返回 `400 Bad Request`。 |

3. **系统启动幂等创建「产品 A」与存量自动收拢（`code-bench/database/db.go`）**：
   - 在 `InitDB()` 完成 `AutoMigrate` 后，于单个数据库事务内执行幂等迁移收拢：
     1. 检查是否存在 `type = 'subsystem' AND parent_id IS NULL` 的存量子系统（或表内尚无任何 `product` 节点）；
     2. 若存在需要收拢的记录，幂等查找或创建顶层产品节点：`ArchitectureElement{ Identifier: "PRODUCT_A", NameCn: "产品 A", NameEn: "Product A", Type: "product", Description: "系统初始化默认产品，支持在架构管理中随时重命名" }`；
     3. 批量将所有 `type = 'subsystem' AND parent_id IS NULL` 的节点更新 `parent_id = productA.ID`；
     4. 批量回填存量 `repositories` 中 `subsystem_id IS NULL AND service_group != ''` 的记录：在「产品 A」子树下按 `LOWER(identifier) = LOWER(service_group)`（或 `name_cn` / `name_en`）匹配对应子系统并写入 `subsystem_id`。
   - 因全部关联均基于数据库整数主键 `id`，用户后续在界面将「产品 A」改名或改 `identifier` 时，所有子系统归属与代码仓关联自动跟随生效。

4. **`identifier` 格式与分产品唯一性契约**：
   - **格式约束**：统一 `strings.ToUpper(strings.TrimSpace(identifier))` 并校验匹配 `^[A-Z0-9_-]+$`（`archinfo.xlsx` 中 4 行含小写 `xx` 的占位符由导入脚本分流至待补录清单，不入脏数据）。
   - **唯一性作用域（按评审决议调整）**：
     - `product`：`type = 'product'` 下 `UPPER(identifier)` 全平台唯一；
     - `subsystem`：**同一产品（`parent_id`）下 `UPPER(identifier)` 唯一**，不同产品下允许存在同名或同 `identifier` 的子系统；
     - `group`：同一父节点（`parent_id`）下 `UPPER(identifier)` 唯一；
     - `module`：**同一产品子树内 `UPPER(identifier)` 唯一**（跨不同产品允许同名模块标识）。

### 3.2 决策 D-2：三项扩展字段定义、规范化校验规则与 `Subdirectory` 协同契约

1. **模型扩展定义（`code-bench/models/models.go`）**：

```go
const (
	ArchTypeProduct   = "product"
	ArchTypeSubsystem = "subsystem"
	ArchTypeGroup     = "group"
	ArchTypeModule    = "module"

	ArtifactArchSCH = "SCH"
	ArtifactArchLCH = "LCH"
	ArtifactArchMCH = "MCH"
	ArtifactArchDHH = "DHH"
)

type ArchitectureElement struct {
	ID           uint                 `gorm:"primaryKey" json:"id"`
	Identifier   string               `gorm:"not null" json:"identifier"`
	NameCn       string               `gorm:"not null" json:"name_cn"`
	NameEn       string               `gorm:"not null" json:"name_en"`
	Type         string               `gorm:"not null" json:"type"` // "product" | "subsystem" | "group" | "module"
	ParentID     *uint                `json:"parent_id"`
	Parent       *ArchitectureElement `gorm:"foreignKey:ParentID" json:"parent,omitempty"`
	OwnerID      *uint                `json:"owner_id"`
	Owner        *User                `gorm:"foreignKey:OwnerID" json:"owner,omitempty"`
	RepoID       *uint                `json:"repo_id"`
	Repo         *Repository          `gorm:"foreignKey:RepoID" json:"repo,omitempty"`
	BuildDir     string               `gorm:"size:255;default:''" json:"build_dir"`    // 代码构建目录（已清洗 ./ 与 / 前缀）
	Artifacts    string               `gorm:"type:text;default:''" json:"artifacts"`   // 构建产物列表（分号分隔 name:ARCH）
	FDCode       string               `gorm:"size:10;default:''" json:"fd_code"`       // 所属职能域编码（如 FD0102）
	Subdirectory string               `gorm:"default:''" json:"subdirectory"`          // 源码分析单子目录（供 code-archdoc 使用）
	Description  string               `gorm:"default:''" json:"description"`
	CreatedAt    time.Time            `json:"created_at"`
	UpdatedAt    time.Time            `json:"updated_at"`
}
```

2. **统一清洗与校验规则（API 写入与导入脚本共用同一语义）**：

| 字段 | 规范化清洗规则 | 校验规则与错误拦截 |
| :--- | :--- | :--- |
| **`build_dir`** | 按 `;` 分段 → 逐段 `TrimSpace` → 循环剥离前缀 `./` 与 `/` → 过滤空段并按 `;` 重组。 | 任一段禁止包含 `..` 路径穿越；重组后总长 `<= 255` 字符。 |
| **`artifacts`** | 按 `;` 分段 → 逐段 `TrimSpace` → 去除尾部分号与内部多余空格 → 过滤空段重组。 | 允许空串；非空时每段必须匹配 **`^[A-Za-z0-9_.\-]+:(SCH|LCH|MCH|DHH)(,(SCH|LCH|MCH|DHH))*$`** 且逗号后缀不重复（兼容 `archinfo.xlsx` 中 20 行 `SCH,LCH`、`SCH,MCH` 复合写法）。 |
| **`fd_code`** | `strings.ToUpper(strings.TrimSpace(val))`。 | 允许空串（兼容存量 725 行待补齐数据）；非空时必须匹配 **`^FD\d{4}$`**。 |

3. **`build_dir` 与 `subdirectory` 双字段协同规则**：
   - `Subdirectory` 保留作为**单路径规范化源码目录**，支撑 `code-archdoc` 的沙箱代码提取与 `SC-12` 子目录级写权限鉴权；`BuildDir` 保留完整工程构建目录（允许分号多值，如 14 行复合路径数据）。
   - **自动回填约定**：创建、更新或导入 `module` 时，若 `subdirectory` 显式传入为空，且清洗后的 `build_dir` 非空、**不包含分号 `;`（单一路径）** 且非 `.`，系统自动将 `subdirectory` 同步填充为清洗后的 `build_dir`；若 `build_dir` 含 `;` 多路径，则 `subdirectory` 保持空串（或由管理员手工指定主源码目录），避免污染 `sandbox.NormalizeSubdir`。

### 3.3 决策 D-3：共享表 `repositories.subsystem_id` 外键升级与 `code-bench` 消歧改造

1. **共享 `Repository` 模型同步增加 `SubsystemID *uint`**：
   - 在 `code-common/backend/models/repository.go`、`code-bench/models/models.go`、`code-shield/models/models.go`、`code-pipeline/models/models.go` 同步新增：
     ```go
     SubsystemID  *uint  `gorm:"index" json:"subsystem_id"`      // 归属子系统 architecture_elements.id（跨产品消歧唯一依据）
     ServiceGroup string `gorm:"size:30" json:"service_group"`   // 归属子系统 Identifier 快照（向后兼容展示）
     ```
   - 写操作契约：任何代码仓创建或修改子系统归属时，必须以 `subsystem_id` 为权威基准，同步刷新 `service_group = elem.Identifier` 保持向后兼容展示。
2. **`code-bench/handlers/repo.go` 消歧与接口升级**：
   - **入参支持**：`CreateRepo` / `UpdateRepo` 优先接受明确的 `subsystem_id`（前端「产品/系统 → 子系统」级联选择器传入）；亦兼容传入 `product_id` + `service_group` 组合解析。
   - **升级 `resolveSubsystem(productID *uint, subsystemID *uint, subsystemStr string, repoURL string)`**：
     - 若传入 `subsystemID != nil`：直接校验 `id = *subsystemID AND type = 'subsystem'` 存在；
     - 若未传 `subsystemID` 但传入 `productID != nil`：限定 `WHERE parent_id = ? AND type = 'subsystem'` 解析；
     - 若两者均未传（如兼容旧接口或 URL 推导）：全表查询匹配的 `type = 'subsystem'` 列表，**若命中条数 > 1（跨产品重名），严禁盲取第一条，直接返回 `400 存在多个同名子系统，请明确指定归属产品/系统`**。
   - **CSV 批量导入/导出**：`ImportRepos` 增加可选 `产品` 列（当子系统跨产品重名时必填 `产品` 列用于消歧；全局唯一时免填兼容）；`ExportRepos` 增加 `归属产品` 列。
   - **查询筛选**：`GET /api/repos` 新增 `product_id` 与 `subsystem_id` 查询参数（传入 `product_id` 未传 `subsystem_id` 时，查询 `subsystem_id IN (该产品下所有子系统 ID)`）。
   - **移除历史覆写副作用**：移除 `CreateRepo`（line 525）、`UpdateRepo`（line 677）与 `ImportRepos`（line 1006）中强行执行 `matchedArchElem.RepoID = &repo.ID` 的副作用，使 `ArchitectureElement.RepoID` 专用于 `module` 叶节点绑仓。
3. **`code-bench` 后端审计/单测与前端改造**：
   - `handlers/arch.go` 接入 `code-common/backend/audit`（模块 `"arch"`，`AuditLevelP1`），补充 `handlers/arch_test.go` 与 `handlers/repo_test.go` 跨产品重名消歧测试用例；
   - `ArchitectureTab.tsx`：顶层支持新建与重命名「产品/系统」，修复 `openAdd` 与 `getPotentialParents` 四级防呆，新增 `build_dir` / `artifacts` / `fd_code` 表单项与展示；
   - `Repositories.tsx`：顶栏筛选与新增/编辑抽屉均升级为「产品/系统 → 子系统」两级级联选择器。

### 3.4 决策 D-4：`archinfo.xlsx` 六阶段无死锁幂等导入流水线（默认归属「产品 A」）

针对 `archinfo.md` 原方案的顺序死锁问题，`code-bench/scripts/import_archinfo.py` 按拓扑依赖分六阶段执行，默认开启 `--dry-run` 预览差异，确认后 `--apply` 落库：

```mermaid
flowchart LR
    S1["1. 数据清洗与分流<br/>strip / TrimPrefix / 占位符转 pending_review.csv"] --> S2["2. 锚定顶层 product<br/>默认「产品 A」，支持 --product-code 覆盖"]
    S2 --> S3["3. 导入 33 个 SS<br/>按 product_id + identifier upsert subsystem"]
    S3 --> S4["4. 导入 267 个 Repo<br/>显式传 product_id 与 subsystem_id<br/>防重 + URL 规范化"]
    S4 --> S5["5. 导入 336 个 FG<br/>按 subsystem_id + FG upsert group"]
    S5 --> S6["6. 导入 1100 个 FM<br/>在产品子树内 upsert module + 写 3 列扩展属性"]
```

- **默认归属与多产品扩展能力**：脚本默认锚定「产品 A」（`PRODUCT_A`），同时开放 `--product-code` / `--product-name-cn` 参数；未来接入「产品 B」的架构表时，只需指定产品参数即可独立导入，绝不与「产品 A」的同名子系统或模块冲突。
- **异常行分流**：含 `tbd` / 小写 `xx` 占位符的 23 行（含 4 行 FM 含小写 `xx`）自动输出至 `pending_review.csv` 供人工补录，不阻塞主流程。

### 3.5 决策 D-5：全平台统一「先选产品/系统 → 级联选子系统」规范与 `code-shield` 深度改造

1. **全平台统一两级级联交互规范（适用于 `code-bench` / `code-shield` / `code-archdoc` / `code-pipeline`）**：
   - **双下拉联动**：筛选栏统一前置「全部产品/系统（`product_id`）」下拉框、后置「全部子系统（`subsystem_id`）」下拉框；
   - **动态收敛与越界重置**：选定某产品后，子系统下拉框仅渲染 `parent_id == productId` 的子系统；切换产品时若当前选中的子系统不属于新产品，立即清空 `subsystem_id` 并重置页码至第 1 页；
   - **未选产品时消歧展示**：未选定产品时，子系统下拉框可按 `<optgroup label="产品名">` 分组或展示为 `产品名 / 子系统名`，避免同名子系统难以分辨；
   - **仅选产品时整产品聚合**：用户仅选定产品、不选具体子系统时，后端返回该产品下全部子系统关联的数据；
   - **表单录入强制级联**：新建/编辑代码仓、扫描任务等表单录入场景，必须先选产品再选子系统，提交整数 `subsystem_id`。

2. **`code-shield` 全链路两级级联改造方案**：
   - **新增共享架构读取能力**：在 `code-shield/models/models.go` 新增只读 `ArchitectureElement` 模型（`TableName() = "architecture_elements"`），并在后端新增 `GET /api/arch-options` 接口，返回活跃 `products[]` 与带 `parent_id` 的 `subsystems[]`（彻底替代目前前端从 `/api/repos` 抽取 `r.service_group` 的扁平做法）。
   - **后端查询与触发接口升级**：
     - `handlers/repo.go` (`GetRepos`)、`handlers/task.go` (`GetTasks`、`GetTaskOverview`、`TriggerMissingTasks`) 全部新增 `product_id` 与 `subsystem_id` 过滤参数（同时向后兼容旧 `service_group` 参数）：
       - 传入 `subsystem_id` → 精确 `Where("repositories.subsystem_id = ?", subsystemID)`；
       - 仅传 `product_id` → 子查询过滤 `repositories.subsystem_id IN (SELECT id FROM architecture_elements WHERE type = 'subsystem' AND parent_id = ?)`。
     - `TriggerMissingTasks` 审计摘要 `TargetSummary` 与 `FilterParams` 同步记录 `product_id` 与 `subsystem_id` 名称。
   - **定时扫描调度升级（`ScheduleSidebar.tsx` + `cron_jobs/jobs.go`）**：
     - `ScheduleSidebar.tsx` 选择 `target_mode = 'service_group'`（UI 展示为「按产品 / 子系统」）时，提供「按产品筛选 → 勾选子系统（或全选产品下子系统）」交互，优先保存结构化 `subsystem_id` 列表；
     - `cron_jobs/jobs.go` 执行调度时识别数字 ID（按 `subsystem_id IN ?` 查询），同时对历史遗留的字符串型 `TargetValues`（如旧规则里的 `"AUTH"`）兼容按 `service_group IN ?`（或映射至「产品 A」下对应子系统）平滑执行。
   - **前端页面联动升级**：`ReportsOverview.tsx`、`ScanManagement.tsx`（含「手动触发」与「未扫代码仓快速补扫」）、`ScheduleSidebar.tsx` 统一接入 `/api/arch-options` 与 URL 查询参数 `product_id` / `subsystem_id`。

### 3.6 决策 D-6：`code-archdoc` 六级参考文档作用域与全景两级级联筛选

1. **共享模型与 RefDocs 6 级作用域**：
   - `code-archdoc/models/shared.go` 同步补齐 `BuildDir`、`Artifacts`、`FDCode` 只读字段映射（零 DDL 变更）；
   - `models/enums.go`、`services/ref_doc_service.go`、`services/rbac.go` 新增 `RefDocScopeProduct = "product"`，`RefDocScopeRank` 演进为 6 级有序链：`system(1)` → **`product(2)`** → `subsystem(3)` → `group(4)` → `repo(5)` → `module(6)`；支持在 `product` 节点绑定跨子系统架构规范并向全产品子树继承。
2. **两级级联筛选与树表 UI 适配**：
   - `services/repo_service.go`：`RepoCoverageFilter` 新增 `ProductID *uint`，`ArchTreeResponse` / `RepoCoverageListResponse` 新增 `Products []ArchProductOptionVO` 且 `ArchSubsystemOptionVO` 新增 `ProductID *uint`；`resolveHierarchy` 同步解析 `ProductID` / `ProductName`；`pruneArchTreeNode` 与 `filterCoverageRowsWithArchModules` 支持按 `product_id` 级联剪枝/过滤；
   - `resolveRepoElement` 优先匹配 `repo.SubsystemID`（再兜底 `service_group`），避免跨产品重名子系统错配；
   - 前端 `RepoCoveragePage.tsx`（含 `/arch-tree` 与 `/repos` 双视图）、`urlQuery.ts`、`ArchTreeView.tsx`、`ArchElementBadge.tsx`、`docTypeUtils.ts` 补齐 `'product'` 类型样式与「产品/系统 → 子系统」两级联动筛选。

### 3.7 决策 D-7：`code-pipeline` 查询修复与两级级联适配

- `handlers/system_options.go`：修复 `Where("parent_id IS NULL OR type = ?", "subsystem")` 污染 Bug 为 `Where("type = ?", "subsystem")`，并新增返回 `products[]` 及带 `parent_id` 的 `subsystems[]`（同时升级 `GET /api/repos` 与 `GET /api/managed-repos` 支持 `product_id` / `subsystem_id`）；
- `models/models.go`：同步为 `Repository` 增加 `SubsystemID *uint` 并修正 `Subsystem` 注释；
- 前端 `Repos.tsx`、`ManagedRepos.tsx`、`ManagedCompliance.tsx` 升级为「产品/系统 → 子系统」两级级联选择与筛选。

### 3.8 决策 D-8：明确的非目标边界 (Non-Goals)

1. **本期不改造 `code-contract`**：`code-contract` 维护独立物理表 `contract_subsystems` / `contract_functional_groups` / `contract_modules`，与 `architecture_elements` 无共享读取关系；若二期需对齐产品视角，另立专项 ADR 评估。
2. **本期不拆分 `arch_artifacts` 与 `fd_domains` 独立维表**：待职能域参与 RBAC 或构建产物直连 CI 流水线时再行拆表。

---

## 4. 工作量评估与四阶段实施路线图 (Effort & Milestones)

合入「产品 A」自动初始化、`repositories.subsystem_id` 权威外键升级、`code-shield` 全面改造及四仓两级级联筛选后，总工作量评估为 **`7.5 ~ 10.0 人日`**：

| 阶段 | 涉及仓库与核心交付物 | 关键工作内容 | 预估工作量 |
| :--- | :--- | :--- | :---: |
| **M1** | **`code-common` + `code-bench`**<br/>共享模型 / 主数据底座 / 两级联动 UI | `Repository.SubsystemID` 扩展；`ArchitectureElement` 严格四级与 3 列属性；`InitDB` 自动创建「产品 A」并回填存量；`arch.go` 分产品唯一/层级校验与审计；`repo.go` 消歧改造；`ArchitectureTab.tsx` 与 `Repositories.tsx` 两级联动 + 单测。 | **2.5 ~ 3.0 人日** |
| **M2** | **`code-shield`**<br/>全链路「产品 → 子系统」两级联动 | 新增只读 `ArchitectureElement` 与 `GET /api/arch-options`；`GetRepos`/`GetTasks`/`GetTaskOverview`/`TriggerMissingTasks` 支持 `product_id`/`subsystem_id`；`cron_jobs` 调度与兼容解析；`ReportsOverview`/`ScanManagement`/`ScheduleSidebar` 两级联动 + 单测。 | **2.0 ~ 2.5 人日** |
| **M3** | **`code-archdoc` + `code-pipeline`**<br/>RefDocs 联动 + 全平台级联筛选 | `code-archdoc` 同步只读字段、RefDocs 6 级作用域/RBAC、`product_id` 树剪枝、`resolveRepoElement` 按 `SubsystemID` 消歧与前端级联筛选；`code-pipeline` 修复 `system_options` 污染及前端三页两级联动 + 单测。 | **2.0 ~ 2.5 人日** |
| **M4** | **`code-bench/scripts/import_archinfo.py`**<br/>六阶段导入 + 全量核验 | 开发幂等导入脚本与 `pending_review.csv` 分流；将 `archinfo.xlsx`（1100 行）干跑清洗并落库归属「产品 A」；五仓端到端联调与验收。 | **1.0 ~ 2.0 人日** |

---

## 5. 风险矩阵与验收标准 (Risks & Verification)

### 5.1 核心风险与缓解措施

| 风险项 | 风险等级 | 触发场景 | 缓解措施 |
| :--- | :---: | :--- | :--- |
| **跨产品同名子系统消歧遗漏** | 🔴 高 | 未传 `product_id`/`subsystem_id` 的旧调用或旧定时任务遇到跨产品同名子系统。 | 共享表引入 `repositories.subsystem_id`；`resolveSubsystem` 多命中直接报 `400` 阻断；`code-shield` 存量字符串调度默认兼容映射，新调度强制存储 `subsystem_id`。 |
| **`"system"` 枚举命名冲突** | 🔴 高 | 若新层级直接命名 `"system"`，将破坏 `code-archdoc` 全局参考文档作用域语义。 | 强制后端枚举统一采用 `"product"`，前端界面文案展示为“产品/系统”。 |
| **`code-pipeline` 下拉框污染** | 🔴 高 | 未改 `system_options.go` 即落库 `product` 节点，导致产品节点混入子系统下拉框。 | M3 将 `system_options.go` 查询条件收敛为 `Where("type = ?", "subsystem")` 并输出 `products[]`。 |
| **M1~M3 跨仓发布时序错配** | 🟠 中 | 五仓共享同一 PostgreSQL 库，若 `code-bench` 先删除兼容逻辑而 `code-shield`/`code-pipeline` 未上线会引发短暂报错。 | 先随 M1 部署 `repositories.subsystem_id` 加列与「产品 A」回填，并保持 `service_group` 同步双写兼容；随后 M2/M3 切换筛选接口并全量启用两级联动。 |
| **多路径 `build_dir` 污染 `Subdirectory`** | 🟡 低 | 14 行含 `;` 多路径的 `build_dir` 直接写入 `subdirectory` 导致 `code-archdoc` 校验失败。 | 严格执行 D-2 规则：仅不含 `;` 的单一合法相对路径才自动回填 `subdirectory`。 |

### 5.2 验收标准

1. **工程门禁验收**：`code-common`、`code-bench`、`code-shield`、`code-archdoc`、`code-pipeline` 五仓均通过 `make test`、`make lint`、`make build` 全绿零警告。
2. **数据库完整性验收**：
   ```sql
   -- 1. 严格四级层级：不存在无父节点的 subsystem / group / module
   SELECT type, COUNT(*) FROM architecture_elements
   WHERE type IN ('subsystem', 'group', 'module') AND parent_id IS NULL
   GROUP BY type;
   -- 期望：0 行

   -- 2. 分产品唯一性：同一父节点下不存在重名 subsystem，同一产品内无重名 module
   SELECT parent_id, UPPER(identifier), COUNT(*) FROM architecture_elements
   WHERE type = 'subsystem'
   GROUP BY parent_id, UPPER(identifier) HAVING COUNT(*) > 1;
   -- 期望：0 行

   -- 3. 存量与导入代码仓 subsystem_id 外键回填完整性
   SELECT COUNT(*) FROM repositories
   WHERE service_group != '' AND subsystem_id IS NULL;
   -- 期望：0

   -- 4. 孤儿父节点核对
   SELECT COUNT(*) FROM architecture_elements e
   WHERE e.parent_id IS NOT NULL
     AND NOT EXISTS (SELECT 1 FROM architecture_elements p WHERE p.id = e.parent_id);
   -- 期望：0
   ```
3. **跨模块联调验收**：
   - **「产品 A」可重命名验证**：在 `code-bench` 将自动创建的「产品 A」改名/改标识后，`code-bench`、`code-shield`、`code-archdoc`、`code-pipeline` 下所有原归属子系统与代码仓筛选结果保持 100% 关联不断链；
   - **全平台两级联动验证**：`code-bench`、`code-shield`（报告概览/手动触发/快速补扫/定时调度）、`code-archdoc`（全景树/未关联仓）与 `code-pipeline` 均支持「先选产品/系统 → 级联选子系统」，且切换产品自动重置子系统。

---

## 6. 架构评审决议记录 (Architecture Review Resolutions)

以下三项核心决议已于 **2026-12-01** 评审确认并正式合入本 ADR（v1.1）：

1. **存量归拢策略**：系统启动自动创建默认顶层节点「产品 A」（`PRODUCT_A`）并将现有子系统统一挂载其下，后续允许管理员在界面自由重命名及修改标识，不再保留无父级子系统过渡态。
2. **唯一性边界**：子系统在各自所属产品内保持 `Identifier` 唯一，允许跨产品重名；共享表 `repositories` 同步升级引入 `subsystem_id` 权威外键以彻底替代纯字符串消歧。
3. **全平台顶层筛选联动**：将 `code-shield` 正式纳入本期联动范围，连同 `code-bench`、`code-archdoc`、`code-pipeline` 统一实施「先选产品/系统、再选子系统」两级级联筛选与录入增强。

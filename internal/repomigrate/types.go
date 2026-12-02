package repomigrate

import (
	"time"

	"gorm.io/datatypes"
)

// Mode 表示存量代码仓基线回迁 CLI 支持的运行模式。
type Mode string

const (
	ModePrecheck Mode = "precheck"
	ModeExecute  Mode = "execute"
	ModeRollback Mode = "rollback"
)

// PreferSource 表示两边均存在非空值冲突时的胜出方。
type PreferSource string

const (
	PreferBench   PreferSource = "bench"
	PreferManaged PreferSource = "managed"
)

// managedGroupRow 私有轻量映射 code-pipeline 维护的 managed_groups 表（仅离线工具内部使用）。
type managedGroupRow struct {
	ID       uint   `gorm:"primaryKey"`
	Name     string `gorm:"size:100"`
	FullPath string `gorm:"size:255"`
}

func (managedGroupRow) TableName() string {
	return "managed_groups"
}

// managedRepoRow 私有轻量映射 code-pipeline 维护的 managed_repositories 表（仅离线工具内部使用）。
type managedRepoRow struct {
	ID              uint           `gorm:"primaryKey"`
	ManagedGroupID  uint           `gorm:"column:managed_group_id"`
	Name            string         `gorm:"column:name"`
	SSHURL          string         `gorm:"column:ssh_url"`
	HTTPURL         string         `gorm:"column:http_url"`
	OwnerID         uint           `gorm:"column:owner_id"`
	DepartmentID    *uint          `gorm:"column:department_id"`
	SubsystemID     *uint          `gorm:"column:subsystem_id"`
	DefaultBranch   string         `gorm:"column:default_branch"`
	IsActive        bool           `gorm:"column:is_active"`
	IsArchived      bool           `gorm:"column:is_archived"`
	RelatedMembers  datatypes.JSON `gorm:"column:related_members"`
	SyncToBench     bool           `gorm:"column:sync_to_bench"`
	BenchSyncStatus string         `gorm:"column:bench_sync_status"`
	BenchSyncError  string         `gorm:"column:bench_sync_error"`
	BenchSyncedAt   *time.Time     `gorm:"column:bench_synced_at"`
}

func (managedRepoRow) TableName() string {
	return "managed_repositories"
}

// MatchedBackfillRow 描述一条对齐成功的仓库及其回填情况。
type MatchedBackfillRow struct {
	BenchRepoID      uint   `json:"bench_repo_id"`
	ManagedRepoID    uint   `json:"managed_repo_id"`
	MatchType        string `json:"match_type"` // "project_id" | "url_path"
	BenchName        string `json:"bench_name"`
	ManagedName      string `json:"managed_name"`
	ManagedGroupPath string `json:"managed_group_path"`
	BackfilledFields string `json:"backfilled_fields"`
}

// FieldConflictRow 描述两边均有非空值且不一致的字段冲突记录。
type FieldConflictRow struct {
	BenchRepoID   uint   `json:"bench_repo_id"`
	ManagedRepoID uint   `json:"managed_repo_id"`
	RepoName      string `json:"repo_name"`
	Field         string `json:"field"`
	BenchValue    string `json:"bench_value"`
	ManagedValue  string `json:"managed_value"`
	Winner        string `json:"winner"`
}

// BenchOrphanRow 描述在 Bench 中存在但未匹配到任何托管仓的记录。
type BenchOrphanRow struct {
	BenchRepoID uint   `json:"bench_repo_id"`
	Name        string `json:"name"`
	ProjectID   string `json:"project_id"`
	URL         string `json:"url"`
	Reason      string `json:"reason"`
}

// SnapshotBenchRepo 保存执行前 repositories 原始字段用于一键回滚。
type SnapshotBenchRepo struct {
	ID               uint           `json:"id"`
	Name             string         `json:"name"`
	ProjectID        string         `json:"project_id"`
	URL              string         `json:"url"`
	HTTPURL          string         `json:"http_url"`
	OwnerID          uint           `json:"owner_id"`
	DepartmentID     *uint          `json:"department_id,omitempty"`
	SubsystemID      *uint          `json:"subsystem_id,omitempty"`
	ServiceGroup     string         `json:"service_group"`
	Branch           string         `json:"branch"`
	RelatedMembers   datatypes.JSON `json:"related_members"`
	IsActive         bool           `json:"is_active"`
	SourceType       string         `json:"source_type"`
	ManagedGroupPath string         `json:"managed_group_path"`
	IsArchived       bool           `json:"is_archived"`
	SourceSyncedAt   *time.Time     `json:"source_synced_at,omitempty"`
}

// SnapshotManagedRepo 保存执行前 managed_repositories 原始字段用于一键回滚。
type SnapshotManagedRepo struct {
	ID              uint           `json:"id"`
	OwnerID         uint           `json:"owner_id"`
	DepartmentID    *uint          `json:"department_id,omitempty"`
	SubsystemID     *uint          `json:"subsystem_id,omitempty"`
	DefaultBranch   string         `json:"default_branch"`
	RelatedMembers  datatypes.JSON `json:"related_members"`
	SyncToBench     bool           `json:"sync_to_bench"`
	BenchSyncStatus string         `json:"bench_sync_status"`
	BenchSyncError  string         `json:"bench_sync_error"`
	BenchSyncedAt   *time.Time     `json:"bench_synced_at,omitempty"`
}

// Snapshot 保存一次回迁操作前的完整变更前快照。
type Snapshot struct {
	CreatedAt    string                `json:"created_at"`
	BenchRepos   []SnapshotBenchRepo   `json:"bench_repos"`
	ManagedRepos []SnapshotManagedRepo `json:"managed_repos"`
}

// PrecheckResult 汇总只读预检结果与 3 份报告路径。
type PrecheckResult struct {
	ReportDir           string               `json:"report_dir"`
	MatchedCSVPath      string               `json:"matched_csv_path"`
	ConflictsCSVPath    string               `json:"conflicts_csv_path"`
	OrphansCSVPath      string               `json:"orphans_csv_path"`
	MatchedCount        int                  `json:"matched_count"`
	ConflictCount       int                  `json:"conflict_count"`
	OrphanCount         int                  `json:"orphan_count"`
	DuplicateProjectIDs []string             `json:"duplicate_project_ids"`
	MatchedRows         []MatchedBackfillRow `json:"matched_rows"`
	ConflictRows        []FieldConflictRow   `json:"conflict_rows"`
	OrphanRows          []BenchOrphanRow     `json:"orphan_rows"`
}

// ExecuteOptions 控制 M-0 基线回迁执行参数。
type ExecuteOptions struct {
	ReportDir   string
	Prefer      PreferSource
	DryRun      bool
	SkipIndexes bool
}

// ExecuteResult 汇总基线回迁执行结果与产物路径。
type ExecuteResult struct {
	DryRun                 bool         `json:"dry_run"`
	Prefer                 PreferSource `json:"prefer"`
	SnapshotPath           string       `json:"snapshot_path"`
	MatchedCSVPath         string       `json:"matched_csv_path"`
	ConflictsCSVPath       string       `json:"conflicts_csv_path"`
	OrphansCSVPath         string       `json:"orphans_csv_path"`
	MatchedCount           int          `json:"matched_count"`
	ConflictCount          int          `json:"conflict_count"`
	OrphanCount            int          `json:"orphan_count"`
	BackfilledManagedCount int          `json:"backfilled_managed_count"`
	UpdatedBenchCount      int          `json:"updated_bench_count"`
	ManualOrphanCount      int          `json:"manual_orphan_count"`
}

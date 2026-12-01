package deptmigrate

import (
	"context"

	commonModels "code-common/backend/models"

	"gorm.io/gorm"
)

// Mode 表示迁移脚本支持的运行模式。
type Mode string

const (
	ModeM2       Mode = "m2"
	ModePrecheck Mode = "precheck"
	ModeM3       Mode = "m3"
	ModeRebuild  Mode = "rebuild"
	ModeVerify   Mode = "verify"
	ModeRollback Mode = "rollback"
)

// ChainNode 描述组织链上的单个部门层级节点（1-based level）。
type ChainNode struct {
	Level    int    `json:"level"`
	DeptCode string `json:"dept_code"`
	Name     string `json:"name"`
}

// PersonLookupFunc 只读查询单个用户所属的 iData 组织链（便于真实环境与单测注入）。
type PersonLookupFunc func(ctx context.Context, user commonModels.User) ([]ChainNode, error)

// MappingRow 表示 precheck 产出、经人工复核后输入 M-3 的映射行。
type MappingRow struct {
	OldDepartmentID   uint        `json:"old_department_id"`
	OldDepartmentName string      `json:"old_department_name"`
	MatchStatus       string      `json:"match_status"` // unique | ambiguous | unmatched
	TargetDeptCode    string      `json:"target_dept_code"`
	TargetDeptPath    string      `json:"target_dept_path"`
	TargetChain       []ChainNode `json:"target_chain"`
	Action            string      `json:"action"` // merge | delete
}

// CleanupReportRow 对应 ADR-02 要求的 M-3 五表清理报告行。
type CleanupReportRow struct {
	SourceTable       string `json:"source_table"`
	RecordID          uint   `json:"record_id"`
	RecordName        string `json:"record_name"`
	OldDepartmentID   string `json:"old_department_id"`
	OldDepartmentName string `json:"old_department_name"`
	Status            string `json:"status"`
	Action            string `json:"action"`
}

// M3Options 控制 M-3 执行与产物落盘。
type M3Options struct {
	MappingCSV string
	ReportDir  string
	DryRun     bool
}

// M3Result 汇总 M-3 执行（或 dry-run）的产物与统计计数。
type M3Result struct {
	DryRun        bool
	SnapshotPath  string
	ReportCSVPath string
	MergedCount   int
	DeletedCount  int
	ReportRows    []CleanupReportRow
}

// VerifyReport 描述 M-6 自动对账校验结果。
type VerifyReport struct {
	Passed          bool     `json:"passed"`
	Issues          []string `json:"issues"`
	DeptCount       int64    `json:"dept_count"`
	MaxLevel        int      `json:"max_level"`
	UnassignedUsers int64    `json:"unassigned_users"`
	UnassignedRepos int64    `json:"unassigned_repos"`
}

// Snapshot 保存 M-3 / Rebuild 修改前涉及的全量状态，用于一键 rollback。
type Snapshot struct {
	CreatedAt           string                    `json:"created_at"`
	FullReplace         bool                      `json:"full_replace,omitempty"`
	CreatedAncestors    []uint                    `json:"created_ancestors"`
	Departments         []commonModels.Department `json:"departments"`
	Users               []SnapshotUser            `json:"users"`
	Repositories        []SnapshotRepo            `json:"repositories"`
	ManagedRepositories []SnapshotManagedRepo     `json:"managed_repositories"`
	ManagedApprovals    []SnapshotApproval        `json:"managed_repo_approvals"`
	ScheduleConfigs     []SnapshotSchedule        `json:"schedule_configs"`
}

// UserSyncOutcome 描述全量重建中单用户调 iData 同步的结果。
type UserSyncOutcome struct {
	Synced        bool
	SkippedReason string
	NewDeptPath   string
	DepartmentID  *uint
}

// UserSyncFunc 注入单个用户的同步执行函数（CLI 接入 handlers.SyncUserDepartmentWithDB）。
type UserSyncFunc func(ctx context.Context, db *gorm.DB, user commonModels.User) (UserSyncOutcome, error)

// RebuildOptions 控制 rebuild 一站式重建模式。
type RebuildOptions struct {
	ReportDir   string
	DryRun      bool
	Concurrency int
	QPS         float64
}

// RebuildResult 汇总 rebuild 模式的产物、同步统计与对账结果。
type RebuildResult struct {
	DryRun                 bool
	SnapshotPath           string
	ReportCSVPath          string
	TotalUsers             int
	SyncedUsers            int
	SkippedUsers           int
	FailedUsers            int
	ReboundRepos           int
	UnassignedRepos        int
	ReboundManagedRepos    int
	UnassignedManagedRepos int
	ClearedSchedules       int
	Verify                 *VerifyReport
}

type SnapshotUser struct {
	ID           uint   `json:"id"`
	DepartmentID *uint  `json:"department_id"`
	IDPath       string `json:"id_path"`
	DeptPath     string `json:"dept_path"`
}

type SnapshotRepo struct {
	ID           uint  `json:"id"`
	DepartmentID *uint `json:"department_id"`
}

type SnapshotManagedRepo struct {
	ID           uint  `json:"id"`
	DepartmentID *uint `json:"department_id"`
}

type SnapshotApproval struct {
	ID           uint  `json:"id"`
	DepartmentID *uint `json:"department_id"`
}

type SnapshotSchedule struct {
	ID           uint   `json:"id"`
	TargetValues string `json:"target_values"`
}

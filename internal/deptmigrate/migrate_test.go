package deptmigrate

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	commonModels "code-common/backend/models"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

type testManagedRepo struct {
	ID           uint   `gorm:"primaryKey"`
	Name         string `gorm:"not null;default:''"`
	DepartmentID *uint  `gorm:"index"`
}

func (testManagedRepo) TableName() string { return "managed_repositories" }

type testManagedApproval struct {
	ID           uint   `gorm:"primaryKey"`
	RepoName     string `gorm:"not null;default:''"`
	Status       string `gorm:"not null;default:'pending'"`
	DepartmentID *uint  `gorm:"index"`
}

func (testManagedApproval) TableName() string { return "managed_repo_approvals" }

type testScheduleConfig struct {
	ID           uint   `gorm:"primaryKey"`
	Name         string `gorm:"not null;default:''"`
	TargetMode   string `gorm:"not null;default:'all'"`
	TargetValues string `gorm:"type:text"`
}

func (testScheduleConfig) TableName() string { return "schedule_configs" }

func setupMigrateTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(
		&commonModels.Department{},
		&commonModels.User{},
		&commonModels.Repository{},
		&testManagedRepo{},
		&testManagedApproval{},
		&testScheduleConfig{},
	))
	return db
}

func uintPtr(v uint) *uint { return &v }

func TestPrecheck_ExportsDraftWithoutDBMutation(t *testing.T) {
	db := setupMigrateTestDB(t)
	ctx := context.Background()

	deptMatch := commonModels.Department{ID: 10, Name: "基础平台组"}
	deptAmb := commonModels.Department{ID: 11, Name: "同名测试部"}
	deptMiss := commonModels.Department{ID: 12, Name: "已撤销部门"}
	require.NoError(t, db.Create(&deptMatch).Error)
	require.NoError(t, db.Create(&deptAmb).Error)
	require.NoError(t, db.Create(&deptMiss).Error)

	u1 := commonModels.User{Username: "u1", Email: "u1@example.com", EmployeeID: "001", Name: "张三", DepartmentID: &deptMatch.ID}
	u2 := commonModels.User{Username: "u2", Email: "u2@example.com", EmployeeID: "002", Name: "李四", DepartmentID: &deptAmb.ID}
	u3 := commonModels.User{Username: "u3", Email: "u3@example.com", EmployeeID: "003", Name: "王五", DepartmentID: &deptAmb.ID}
	u4 := commonModels.User{Username: "u4", Email: "u4@example.com", EmployeeID: "004", Name: "赵六", DepartmentID: &deptMiss.ID}
	require.NoError(t, db.Create(&u1).Error)
	require.NoError(t, db.Create(&u2).Error)
	require.NoError(t, db.Create(&u3).Error)
	require.NoError(t, db.Create(&u4).Error)

	outCSV := filepath.Join(t.TempDir(), "precheck_mapping.csv")
	rows, err := RunPrecheck(ctx, db, outCSV, func(_ context.Context, u commonModels.User) ([]ChainNode, error) {
		switch u.EmployeeID {
		case "001":
			return []ChainNode{
				{Level: 1, DeptCode: "D001", Name: "研发中心"},
				{Level: 2, DeptCode: "D010", Name: "基础平台组"},
			}, nil
		case "002":
			return []ChainNode{{Level: 1, DeptCode: "D021", Name: "同名测试部"}}, nil
		case "003":
			return []ChainNode{{Level: 1, DeptCode: "D022", Name: "同名测试部"}}, nil
		default:
			return nil, nil
		}
	})
	require.NoError(t, err)
	require.Len(t, rows, 3)

	byID := make(map[uint]MappingRow, len(rows))
	for _, r := range rows {
		byID[r.OldDepartmentID] = r
	}
	assert.Equal(t, "unique", byID[10].MatchStatus)
	assert.Equal(t, "merge", byID[10].Action)
	assert.Equal(t, "D010", byID[10].TargetDeptCode)
	assert.Equal(t, "研发中心/基础平台组", byID[10].TargetDeptPath)

	assert.Equal(t, "ambiguous", byID[11].MatchStatus)
	assert.Equal(t, "delete", byID[11].Action)

	assert.Equal(t, "unmatched", byID[12].MatchStatus)
	assert.Equal(t, "delete", byID[12].Action)

	// 验证 precheck 严格只读，未落库任何祖先节点或 dept_code
	var totalDepts int64
	require.NoError(t, db.Model(&commonModels.Department{}).Count(&totalDepts).Error)
	assert.Equal(t, int64(3), totalDepts)

	var reloaded commonModels.Department
	require.NoError(t, db.First(&reloaded, 10).Error)
	assert.Equal(t, "", reloaded.DeptCode)
	assert.FileExists(t, outCSV)
}

func TestM3_DryRunDoesNotMutateDBAndWritesReport(t *testing.T) {
	db := setupMigrateTestDB(t)
	ctx := context.Background()

	d1 := commonModels.Department{ID: 1, Name: "平台部"}
	d2 := commonModels.Department{ID: 2, Name: "废弃部门"}
	require.NoError(t, db.Create(&d1).Error)
	require.NoError(t, db.Create(&d2).Error)
	u := commonModels.User{Username: "u_old", Email: "u_old@example.com", Name: "旧成员", DepartmentID: &d2.ID}
	r := commonModels.Repository{Name: "old-repo", URL: "git@example.com:old.git", DepartmentID: &d2.ID}
	require.NoError(t, db.Create(&u).Error)
	require.NoError(t, db.Create(&r).Error)

	mapCSV := filepath.Join(t.TempDir(), "mapping.csv")
	require.NoError(t, WriteMappingCSV(mapCSV, []MappingRow{
		{
			OldDepartmentID:   1,
			OldDepartmentName: "平台部",
			MatchStatus:       "unique",
			TargetDeptCode:    "C_PLAT",
			TargetDeptPath:    "研发总院/平台部",
			TargetChain: []ChainNode{
				{Level: 1, DeptCode: "C_ROOT", Name: "研发总院"},
				{Level: 2, DeptCode: "C_PLAT", Name: "平台部"},
			},
			Action: "merge",
		},
		{
			OldDepartmentID:   2,
			OldDepartmentName: "废弃部门",
			MatchStatus:       "unmatched",
			Action:            "delete",
		},
	}))

	reportDir := filepath.Join(t.TempDir(), "artifacts")
	res, err := RunM3(ctx, db, M3Options{
		MappingCSV: mapCSV,
		ReportDir:  reportDir,
		DryRun:     true,
	})
	require.NoError(t, err)
	assert.True(t, res.DryRun)
	assert.Equal(t, 1, res.MergedCount)
	assert.Equal(t, 1, res.DeletedCount)
	assert.FileExists(t, res.ReportCSVPath)
	assert.FileExists(t, res.SnapshotPath)

	// DB 数据必须原封不动
	var cnt int64
	require.NoError(t, db.Model(&commonModels.Department{}).Count(&cnt).Error)
	assert.Equal(t, int64(2), cnt)
	var repoCheck commonModels.Repository
	require.NoError(t, db.First(&repoCheck, r.ID).Error)
	require.NotNil(t, repoCheck.DepartmentID)
	assert.Equal(t, uint(2), *repoCheck.DepartmentID)
}

func TestM3_MergeAndDeleteFiveTables_ThenVerifyAndRollback(t *testing.T) {
	db := setupMigrateTestDB(t)
	ctx := context.Background()

	dMerge := commonModels.Department{ID: 10, Name: "平台组"}
	dDelete := commonModels.Department{ID: 20, Name: "老业务一部"}
	require.NoError(t, db.Create(&dMerge).Error)
	require.NoError(t, db.Create(&dDelete).Error)

	uMerge := commonModels.User{Username: "u_merge", Email: "u_merge@example.com", Name: "并入成员", DepartmentID: uintPtr(10)}
	uDel := commonModels.User{Username: "u_del", Email: "u_del@example.com", Name: "待清成员", DepartmentID: uintPtr(20), IDPath: "/20/", DeptPath: "老业务一部"}
	require.NoError(t, db.Create(&uMerge).Error)
	require.NoError(t, db.Create(&uDel).Error)

	repoMerge := commonModels.Repository{ID: 100, Name: "merge-repo", URL: "git@example.com:m.git", DepartmentID: uintPtr(10)}
	repoDel := commonModels.Repository{ID: 101, Name: "del-repo", URL: "git@example.com:d.git", DepartmentID: uintPtr(20)}
	require.NoError(t, db.Create(&repoMerge).Error)
	require.NoError(t, db.Create(&repoDel).Error)

	mgRepo := testManagedRepo{ID: 201, Name: "mg-del-repo", DepartmentID: uintPtr(20)}
	mgAppr := testManagedApproval{ID: 301, RepoName: "pending-appr-repo", Status: "pending", DepartmentID: uintPtr(20)}
	schedTeam := testScheduleConfig{ID: 401, Name: "nightly-team-scan", TargetMode: "team", TargetValues: "[10, 20]"}
	require.NoError(t, db.Create(&mgRepo).Error)
	require.NoError(t, db.Create(&mgAppr).Error)
	require.NoError(t, db.Create(&schedTeam).Error)

	mapCSV := filepath.Join(t.TempDir(), "mapping_reviewed.csv")
	require.NoError(t, WriteMappingCSV(mapCSV, []MappingRow{
		{
			OldDepartmentID:   10,
			OldDepartmentName: "平台组",
			MatchStatus:       "unique",
			TargetDeptCode:    "CODE_LEAF",
			TargetDeptPath:    "总部研发/平台组",
			TargetChain: []ChainNode{
				{Level: 1, DeptCode: "CODE_ROOT", Name: "总部研发"},
				{Level: 2, DeptCode: "CODE_LEAF", Name: "平台组"},
			},
			Action: "merge",
		},
		{
			OldDepartmentID:   20,
			OldDepartmentName: "老业务一部",
			MatchStatus:       "unmatched",
			Action:            "delete",
		},
	}))

	reportDir := filepath.Join(t.TempDir(), "m3_run")
	res, err := RunM3(ctx, db, M3Options{
		MappingCSV: mapCSV,
		ReportDir:  reportDir,
		DryRun:     false,
	})
	require.NoError(t, err)
	assert.Equal(t, 1, res.MergedCount)
	assert.Equal(t, 1, res.DeletedCount)

	// 1. 验证 merge 结果：新祖先被创建，10 号节点并入树并更新用户路径
	var mergedDept commonModels.Department
	require.NoError(t, db.First(&mergedDept, 10).Error)
	assert.Equal(t, "CODE_LEAF", mergedDept.DeptCode)
	assert.Equal(t, "总部研发/平台组", mergedDept.DeptPath)
	assert.Equal(t, 1, mergedDept.Level)
	require.NotNil(t, mergedDept.ParentID)
	assert.Equal(t, "idata", mergedDept.ExtSource)

	var uMergeAfter commonModels.User
	require.NoError(t, db.First(&uMergeAfter, uMerge.ID).Error)
	assert.Equal(t, mergedDept.IDPath, uMergeAfter.IDPath)
	assert.Equal(t, "总部研发/平台组", uMergeAfter.DeptPath)

	// 2. 验证 5 表清理与 20 号部门删除
	var delDeptCount int64
	require.NoError(t, db.Model(&commonModels.Department{}).Where("id = ?", 20).Count(&delDeptCount).Error)
	assert.Equal(t, int64(0), delDeptCount)

	var uDelAfter commonModels.User
	require.NoError(t, db.First(&uDelAfter, uDel.ID).Error)
	assert.Nil(t, uDelAfter.DepartmentID)
	assert.Equal(t, "", uDelAfter.IDPath)
	assert.Equal(t, "", uDelAfter.DeptPath)

	var repoDelAfter commonModels.Repository
	require.NoError(t, db.First(&repoDelAfter, 101).Error)
	assert.Nil(t, repoDelAfter.DepartmentID)

	var mgRepoAfter testManagedRepo
	require.NoError(t, db.First(&mgRepoAfter, 201).Error)
	assert.Nil(t, mgRepoAfter.DepartmentID)

	var mgApprAfter testManagedApproval
	require.NoError(t, db.First(&mgApprAfter, 301).Error)
	assert.Nil(t, mgApprAfter.DepartmentID)

	var schedAfter testScheduleConfig
	require.NoError(t, db.First(&schedAfter, 401).Error)
	var remainingIDs []uint
	require.NoError(t, json.Unmarshal([]byte(schedAfter.TargetValues), &remainingIDs))
	assert.Equal(t, []uint{10}, remainingIDs)

	// 3. 验证清理报告 CSV 包含所有 5 张受影响表及状态字段
	rawCSV, err := os.ReadFile(res.ReportCSVPath)
	require.NoError(t, err)
	csvStr := strings.TrimPrefix(string(rawCSV), "\xef\xbb\xbf")
	csvRecords, err := csv.NewReader(strings.NewReader(csvStr)).ReadAll()
	require.NoError(t, err)
	require.GreaterOrEqual(t, len(csvRecords), 7)
	assert.Contains(t, csvStr, "managed_repositories")
	assert.Contains(t, csvStr, "impact:has_department")
	assert.Contains(t, csvStr, "managed_repo_approvals")
	assert.Contains(t, csvStr, "pending")
	assert.Contains(t, csvStr, "schedule_configs")
	assert.Contains(t, csvStr, "high_priority_reconfig")

	// 4. Verify 模式全绿
	verifyRep, err := RunVerify(db)
	require.NoError(t, err)
	assert.True(t, verifyRep.Passed, "verify issues: %v", verifyRep.Issues)
	assert.Equal(t, int64(2), verifyRep.DeptCount)
	assert.Equal(t, int64(1), verifyRep.UnassignedUsers)
	assert.Equal(t, int64(1), verifyRep.UnassignedRepos)

	// 5. Rollback 一键回滚完整恢复 6 张表状态
	require.NoError(t, RunRollback(db, res.SnapshotPath))

	var restoredDeptCount int64
	require.NoError(t, db.Model(&commonModels.Department{}).Count(&restoredDeptCount).Error)
	assert.Equal(t, int64(2), restoredDeptCount)

	var restoredDelDept commonModels.Department
	require.NoError(t, db.First(&restoredDelDept, 20).Error)
	assert.Equal(t, "老业务一部", restoredDelDept.Name)

	require.NoError(t, db.First(&uDelAfter, uDel.ID).Error)
	require.NotNil(t, uDelAfter.DepartmentID)
	assert.Equal(t, uint(20), *uDelAfter.DepartmentID)
	assert.Equal(t, "/20/", uDelAfter.IDPath)

	require.NoError(t, db.First(&repoDelAfter, 101).Error)
	require.NotNil(t, repoDelAfter.DepartmentID)
	assert.Equal(t, uint(20), *repoDelAfter.DepartmentID)

	require.NoError(t, db.First(&mgRepoAfter, 201).Error)
	require.NotNil(t, mgRepoAfter.DepartmentID)
	assert.Equal(t, uint(20), *mgRepoAfter.DepartmentID)

	require.NoError(t, db.First(&mgApprAfter, 301).Error)
	require.NotNil(t, mgApprAfter.DepartmentID)
	assert.Equal(t, uint(20), *mgApprAfter.DepartmentID)

	require.NoError(t, db.First(&schedAfter, 401).Error)
	assert.Equal(t, "[10, 20]", schedAfter.TargetValues)
}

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
	OwnerID      uint   `gorm:"index"`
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

func TestRebuild_DryRunDoesNotMutateDB(t *testing.T) {
	db := setupMigrateTestDB(t)
	ctx := context.Background()

	require.NoError(t, db.Create(&commonModels.Department{ID: 1, Name: "旧部门"}).Error)
	u := commonModels.User{Username: "u_dry", Email: "u_dry@example.com", Name: "干跑用户", DepartmentID: uintPtr(1)}
	require.NoError(t, db.Create(&u).Error)
	r := commonModels.Repository{ID: 10, Name: "repo-dry", URL: "git@example.com:dry.git", OwnerID: u.ID, DepartmentID: uintPtr(1)}
	require.NoError(t, db.Create(&r).Error)

	called := false
	res, err := RunRebuild(ctx, db, RebuildOptions{
		ReportDir: filepath.Join(t.TempDir(), "rebuild_dry"),
		DryRun:    true,
	}, func(_ context.Context, _ *gorm.DB, _ commonModels.User) (UserSyncOutcome, error) {
		called = true
		return UserSyncOutcome{}, nil
	})
	require.NoError(t, err)
	assert.False(t, called)
	assert.True(t, res.DryRun)
	assert.FileExists(t, res.SnapshotPath)
	assert.FileExists(t, res.ReportCSVPath)

	var deptCnt int64
	require.NoError(t, db.Model(&commonModels.Department{}).Count(&deptCnt).Error)
	assert.Equal(t, int64(1), deptCnt)
}

func TestRebuild_FullLifecycle_RebindByOwner_VerifyAndRollback(t *testing.T) {
	db := setupMigrateTestDB(t)
	ctx := context.Background()

	// 旧部门与 6 张表原始数据
	require.NoError(t, db.Create(&commonModels.Department{ID: 5, Name: "老平台部"}).Error)
	require.NoError(t, db.Create(&commonModels.Department{ID: 6, Name: "已撤销部"}).Error)

	uOwnerMatched := commonModels.User{ID: 101, Username: "owner_ok", Email: "ok@example.com", EmployeeID: "001", Name: "研发负责人", DepartmentID: uintPtr(5)}
	uSkipped := commonModels.User{ID: 102, Username: "owner_skip", Email: "skip@example.com", EmployeeID: "002", Name: "外部协作者", DepartmentID: uintPtr(6)}
	uFailed := commonModels.User{ID: 103, Username: "owner_err", Email: "err@example.com", EmployeeID: "003", Name: "异常用户", DepartmentID: uintPtr(6)}
	require.NoError(t, db.Create(&uOwnerMatched).Error)
	require.NoError(t, db.Create(&uSkipped).Error)
	require.NoError(t, db.Create(&uFailed).Error)

	rMatched := commonModels.Repository{ID: 201, Name: "core-service", URL: "git@example.com:core.git", OwnerID: 101, DepartmentID: uintPtr(5)}
	rUnassigned := commonModels.Repository{ID: 202, Name: "orphan-service", URL: "git@example.com:orphan.git", OwnerID: 102, DepartmentID: uintPtr(6)}
	require.NoError(t, db.Create(&rMatched).Error)
	require.NoError(t, db.Create(&rUnassigned).Error)

	mgMatched := testManagedRepo{ID: 301, Name: "mg-core", OwnerID: 101, DepartmentID: uintPtr(5)}
	mgUnassigned := testManagedRepo{ID: 302, Name: "mg-orphan", OwnerID: 102, DepartmentID: uintPtr(6)}
	require.NoError(t, db.Create(&mgMatched).Error)
	require.NoError(t, db.Create(&mgUnassigned).Error)

	mgAppr := testManagedApproval{ID: 401, RepoName: "pending-repo", Status: "pending", DepartmentID: uintPtr(5)}
	require.NoError(t, db.Create(&mgAppr).Error)

	sched := testScheduleConfig{ID: 501, Name: "team-scan", TargetMode: "team", TargetValues: "[5, 6]"}
	require.NoError(t, db.Create(&sched).Error)

	res, err := RunRebuild(ctx, db, RebuildOptions{
		ReportDir:   filepath.Join(t.TempDir(), "rebuild_run"),
		DryRun:      false,
		Concurrency: 2,
		QPS:         0,
	}, func(_ context.Context, targetDB *gorm.DB, u commonModels.User) (UserSyncOutcome, error) {
		switch u.ID {
		case 101:
			root := commonModels.Department{Name: "新研发中心", DeptCode: "NEW_ROOT", Level: 0, DeptPath: "新研发中心", ExtSource: "idata"}
			if err := targetDB.Create(&root).Error; err != nil {
				return UserSyncOutcome{}, err
			}
			root.IDPath = "/" + stringUint(root.ID) + "/"
			_ = targetDB.Save(&root).Error

			leaf := commonModels.Department{Name: "核心平台组", DeptCode: "NEW_LEAF", ParentID: &root.ID, Level: 1, DeptPath: "新研发中心/核心平台组", ExtSource: "idata"}
			if err := targetDB.Create(&leaf).Error; err != nil {
				return UserSyncOutcome{}, err
			}
			leaf.IDPath = root.IDPath + stringUint(leaf.ID) + "/"
			_ = targetDB.Save(&leaf).Error

			if err := targetDB.Model(&commonModels.User{}).Where("id = ?", u.ID).Updates(map[string]any{
				"department_id": leaf.ID,
				"id_path":       leaf.IDPath,
				"dept_path":     leaf.DeptPath,
			}).Error; err != nil {
				return UserSyncOutcome{}, err
			}
			return UserSyncOutcome{Synced: true, NewDeptPath: leaf.DeptPath, DepartmentID: &leaf.ID}, nil
		case 102:
			return UserSyncOutcome{Synced: false, SkippedReason: "idata returned 0 records"}, nil
		default:
			return UserSyncOutcome{}, assert.AnError
		}
	})
	require.NoError(t, err)
	assert.False(t, res.DryRun)
	assert.Equal(t, 3, res.TotalUsers)
	assert.Equal(t, 1, res.SyncedUsers)
	assert.Equal(t, 1, res.SkippedUsers)
	assert.Equal(t, 1, res.FailedUsers)
	assert.Equal(t, 1, res.ReboundRepos)
	assert.Equal(t, 1, res.UnassignedRepos)
	assert.Equal(t, 1, res.ReboundManagedRepos)
	assert.Equal(t, 1, res.UnassignedManagedRepos)
	assert.Equal(t, 1, res.ClearedSchedules)
	require.NotNil(t, res.Verify)
	assert.True(t, res.Verify.Passed, "verify issues: %v", res.Verify.Issues)

	// 验证 old dept 5 / 6 已被清除，新叶部门绑定给 owner 101 及其名下仓库
	var u101 commonModels.User
	require.NoError(t, db.First(&u101, 101).Error)
	require.NotNil(t, u101.DepartmentID)
	assert.Equal(t, "新研发中心/核心平台组", u101.DeptPath)

	var r201, r202 commonModels.Repository
	require.NoError(t, db.First(&r201, 201).Error)
	require.NoError(t, db.First(&r202, 202).Error)
	require.NotNil(t, r201.DepartmentID)
	assert.Equal(t, *u101.DepartmentID, *r201.DepartmentID)
	assert.Nil(t, r202.DepartmentID)

	var mr301, mr302 testManagedRepo
	require.NoError(t, db.First(&mr301, 301).Error)
	require.NoError(t, db.First(&mr302, 302).Error)
	require.NotNil(t, mr301.DepartmentID)
	assert.Equal(t, *u101.DepartmentID, *mr301.DepartmentID)
	assert.Nil(t, mr302.DepartmentID)

	var ap401 testManagedApproval
	require.NoError(t, db.First(&ap401, 401).Error)
	assert.Nil(t, ap401.DepartmentID)

	var sc501 testScheduleConfig
	require.NoError(t, db.First(&sc501, 501).Error)
	assert.Equal(t, "[]", sc501.TargetValues)

	// 验证清理报告包含未重建用户、无归属仓库与高优定时任务提醒
	csvBytes, err := os.ReadFile(res.ReportCSVPath)
	require.NoError(t, err)
	csvStr := string(csvBytes)
	assert.Contains(t, csvStr, "owner_unassigned")
	assert.Contains(t, csvStr, "idata returned 0 records")
	assert.Contains(t, csvStr, "sync_error")
	assert.Contains(t, csvStr, "high_priority_reconfig")

	// 验证一键 Rollback 完整恢复 6 张表原始状态
	require.NoError(t, RunRollback(db, res.SnapshotPath))

	var oldDepts []commonModels.Department
	require.NoError(t, db.Order("id ASC").Find(&oldDepts).Error)
	require.Len(t, oldDepts, 2)
	assert.Equal(t, uint(5), oldDepts[0].ID)
	assert.Equal(t, "老平台部", oldDepts[0].Name)
	assert.Equal(t, uint(6), oldDepts[1].ID)

	require.NoError(t, db.First(&r202, 202).Error)
	require.NotNil(t, r202.DepartmentID)
	assert.Equal(t, uint(6), *r202.DepartmentID)

	require.NoError(t, db.First(&mr302, 302).Error)
	require.NotNil(t, mr302.DepartmentID)
	assert.Equal(t, uint(6), *mr302.DepartmentID)

	require.NoError(t, db.First(&ap401, 401).Error)
	require.NotNil(t, ap401.DepartmentID)
	assert.Equal(t, uint(5), *ap401.DepartmentID)

	require.NoError(t, db.First(&sc501, 501).Error)
	assert.Equal(t, "[5, 6]", sc501.TargetValues)
}

func stringUint(v uint) string {
	return jsonNumber(v)
}

func jsonNumber(v uint) string {
	b, _ := json.Marshal(v)
	return string(b)
}

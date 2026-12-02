package repomigrate

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"code-bench/models"
	"code-common/backend/testdb"

	"gorm.io/datatypes"
	"gorm.io/gorm"
)

func setupRepoMigrateTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	db := testdb.SetupIsolatedDB(t, "bench_repomigrate",
		&models.User{},
		&models.Department{},
		&models.ArchitectureElement{},
		&models.Repository{},
		&managedGroupRow{},
		&managedRepoRow{},
	)
	if db == nil {
		return nil
	}
	return db
}

type migrateFixture struct {
	dept1   models.Department
	dept2   models.Department
	owner1  models.User
	owner2  models.User
	sub1    models.ArchitectureElement
	sub2    models.ArchitectureElement
	brExact models.Repository
	brPath  models.Repository
	brOrph  models.Repository
	mgExact managedRepoRow
	mgPath  managedRepoRow
}

func seedMigrateFixture(t *testing.T, db *gorm.DB) migrateFixture {
	t.Helper()

	dept1 := models.Department{Name: "一部"}
	dept2 := models.Department{Name: "二部"}
	db.Create(&dept1)
	db.Create(&dept2)

	owner1 := models.User{EmployeeID: "E001", Username: "u1", Email: "u1@example.com", Name: "张三", IsActive: true}
	owner2 := models.User{EmployeeID: "E002", Username: "u2", Email: "u2@example.com", Name: "李四", IsActive: true}
	db.Create(&owner1)
	db.Create(&owner2)

	prod := models.ArchitectureElement{Identifier: "PROD", NameCn: "产品A", NameEn: "ProdA", Type: models.ArchTypeProduct}
	db.Create(&prod)
	sub1 := models.ArchitectureElement{Identifier: "SUB_ONE", NameCn: "子系统一", NameEn: "Sub1", Type: models.ArchTypeSubsystem, ParentID: &prod.ID}
	sub2 := models.ArchitectureElement{Identifier: "SUB_TWO", NameCn: "子系统二", NameEn: "Sub2", Type: models.ArchTypeSubsystem, ParentID: &prod.ID}
	db.Create(&sub1)
	db.Create(&sub2)

	grp := managedGroupRow{ID: 10, Name: "infra", FullPath: "tech/infra"}
	db.Create(&grp)

	// 1. 精确 project_id 匹配，且 subsystem_id 双方非空冲突（sub1 vs sub2），managed 缺少 dept 与 related_members
	brExact := models.Repository{
		Name:           "exact-repo",
		ProjectID:      "501",
		URL:            "git@example.com:tech/infra/exact-repo.git",
		HTTPURL:        "https://example.com/tech/infra/exact-repo.git",
		OwnerID:        owner1.ID,
		DepartmentID:   &dept1.ID,
		SubsystemID:    &sub1.ID,
		ServiceGroup:   "SUB_ONE",
		Branch:         "main",
		RelatedMembers: datatypes.JSON([]byte(`["u1","u2"]`)),
		IsActive:       true,
	}
	// 2. 历史无 project_id，仅靠标准化 URL 路径匹配，managed 已归档
	brPath := models.Repository{
		Name:         "legacy-path-repo",
		ProjectID:    "",
		URL:          "ssh://git@example.com/tech/infra/legacy-path-repo.git",
		OwnerID:      owner2.ID,
		DepartmentID: &dept2.ID,
		SubsystemID:  &sub2.ID,
		ServiceGroup: "SUB_TWO",
		Branch:       "master",
		IsActive:     true,
	}
	// 3. Bench 孤立仓（无对应托管仓）
	brOrph := models.Repository{
		Name:      "orphan-external",
		ProjectID: "",
		URL:       "git@external.com:thirdparty/orphan.git",
		OwnerID:   owner1.ID,
		Branch:    "master",
		IsActive:  true,
	}
	db.Create(&brExact)
	db.Create(&brPath)
	db.Create(&brOrph)

	mgExact := managedRepoRow{
		ID:             501,
		ManagedGroupID: grp.ID,
		Name:           "exact-repo",
		SSHURL:         "git@example.com:tech/infra/exact-repo.git",
		HTTPURL:        "https://example.com/tech/infra/exact-repo.git",
		OwnerID:        0,
		DepartmentID:   nil,
		SubsystemID:    &sub2.ID, // 与 Bench 的 sub1 冲突
		DefaultBranch:  "master", // 与 Bench 的 main 冲突
		IsActive:       true,
		IsArchived:     false,
	}
	mgPath := managedRepoRow{
		ID:             502,
		ManagedGroupID: grp.ID,
		Name:           "legacy-path-repo",
		SSHURL:         "git@example.com:tech/infra/legacy-path-repo.git",
		HTTPURL:        "https://example.com/tech/infra/legacy-path-repo",
		OwnerID:        0,
		DepartmentID:   nil,
		SubsystemID:    nil,
		DefaultBranch:  "master",
		IsActive:       false,
		IsArchived:     true,
	}
	db.Create(&mgExact)
	db.Create(&mgPath)

	return migrateFixture{
		dept1: dept1, dept2: dept2,
		owner1: owner1, owner2: owner2,
		sub1: sub1, sub2: sub2,
		brExact: brExact, brPath: brPath, brOrph: brOrph,
		mgExact: mgExact, mgPath: mgPath,
	}
}

func TestRunPrecheck_ReportsAndZeroMutation(t *testing.T) {
	db := setupRepoMigrateTestDB(t)
	if db == nil {
		return
	}
	fx := seedMigrateFixture(t, db)

	// 插入一对重复的非空 project_id 测试重复检测
	db.Create(&models.Repository{Name: "dup-1", ProjectID: "8888", URL: "git@example.com:d/1.git", OwnerID: fx.owner1.ID})
	db.Create(&models.Repository{Name: "dup-2", ProjectID: "8888", URL: "git@example.com:d/2.git", OwnerID: fx.owner1.ID})

	dir := t.TempDir()
	res, err := RunPrecheck(context.Background(), db, dir, PreferBench)
	if err != nil {
		t.Fatalf("RunPrecheck failed: %v", err)
	}

	if res.MatchedCount != 2 || res.OrphanCount != 3 || res.ConflictCount != 2 {
		t.Fatalf("unexpected precheck counts: matched=%d conflict=%d orphan=%d", res.MatchedCount, res.ConflictCount, res.OrphanCount)
	}
	if len(res.DuplicateProjectIDs) != 1 || res.DuplicateProjectIDs[0] != "8888" {
		t.Fatalf("expected duplicate project_id [8888], got %+v", res.DuplicateProjectIDs)
	}

	for _, p := range []string{res.MatchedCSVPath, res.ConflictsCSVPath, res.OrphansCSVPath} {
		if _, statErr := os.Stat(p); statErr != nil {
			t.Fatalf("expected report CSV %s to exist: %v", p, statErr)
		}
	}

	// 验证零写入数据库
	var mg501 managedRepoRow
	db.First(&mg501, 501)
	if mg501.SyncToBench || mg501.DepartmentID != nil {
		t.Fatalf("precheck must not mutate DB, got %+v", mg501)
	}
	var brPath models.Repository
	db.First(&brPath, fx.brPath.ID)
	if brPath.ProjectID != "" {
		t.Fatalf("precheck must not backfill brPath.ProjectID, got %q", brPath.ProjectID)
	}
}

func TestRunExecuteAndRollback_IsolatedPG(t *testing.T) {
	db := setupRepoMigrateTestDB(t)
	if db == nil {
		return
	}
	fx := seedMigrateFixture(t, db)

	dir := filepath.Join(t.TempDir(), "artifacts")

	// 1. 执行 --prefer=bench（默认）
	res, err := RunExecute(context.Background(), db, ExecuteOptions{
		ReportDir: dir,
		Prefer:    PreferBench,
	})
	if err != nil {
		t.Fatalf("RunExecute failed: %v", err)
	}
	if res.MatchedCount != 2 || res.ManualOrphanCount != 1 || res.UpdatedBenchCount != 2 || res.BackfilledManagedCount != 2 {
		t.Fatalf("unexpected execute result: %+v", res)
	}

	// 校验 PG 部分唯一索引已生效
	if dupErr := db.Create(&models.Repository{Name: "dup-after-idx", ProjectID: "501", URL: "git@example.com:x/y.git", OwnerID: fx.owner1.ID}).Error; dupErr == nil {
		t.Fatalf("expected idx_repositories_project_id to reject duplicate project_id 501")
	}

	// 校验 brExact & mgExact（bench 胜出冲突）
	var brExact models.Repository
	db.First(&brExact, fx.brExact.ID)
	if brExact.SourceType != "managed" || brExact.ManagedGroupPath != "tech/infra" || brExact.SourceSyncedAt == nil ||
		brExact.SubsystemID == nil || *brExact.SubsystemID != fx.sub1.ID {
		t.Fatalf("unexpected brExact after execute: %+v", brExact)
	}
	var mgExact managedRepoRow
	db.First(&mgExact, 501)
	if !mgExact.SyncToBench || mgExact.BenchSyncStatus != "synced" || mgExact.OwnerID != fx.owner1.ID ||
		mgExact.DepartmentID == nil || *mgExact.DepartmentID != fx.dept1.ID ||
		mgExact.SubsystemID == nil || *mgExact.SubsystemID != fx.sub1.ID ||
		mgExact.DefaultBranch != "main" || !strings.Contains(string(mgExact.RelatedMembers), "u1") {
		t.Fatalf("unexpected mgExact after execute: %+v", mgExact)
	}

	// 校验 brPath & mgPath（路径命中回填 project_id 且同步归档停用）
	var brPath models.Repository
	db.First(&brPath, fx.brPath.ID)
	if brPath.ProjectID != "502" || brPath.SourceType != "managed" || !brPath.IsArchived || brPath.IsActive {
		t.Fatalf("unexpected brPath after execute: %+v", brPath)
	}
	var mgPath managedRepoRow
	db.First(&mgPath, 502)
	if !mgPath.SyncToBench || mgPath.OwnerID != fx.owner2.ID || mgPath.DepartmentID == nil || *mgPath.DepartmentID != fx.dept2.ID {
		t.Fatalf("unexpected mgPath after execute: %+v", mgPath)
	}

	// 校验孤立仓保持存在且标为 manual
	var brOrph models.Repository
	if err := db.First(&brOrph, fx.brOrph.ID).Error; err != nil {
		t.Fatalf("orphan repo should remain: %v", err)
	}
	if brOrph.SourceType != "manual" {
		t.Fatalf("expected orphan SourceType=manual, got %q", brOrph.SourceType)
	}

	// 2. 重复执行 RunExecute 验证幂等性（使用独立报告目录以免覆盖首轮快照）
	idempotentDir := filepath.Join(t.TempDir(), "artifacts-idempotent")
	if _, err := RunExecute(context.Background(), db, ExecuteOptions{
		ReportDir: idempotentDir,
		Prefer:    PreferBench,
	}); err != nil {
		t.Fatalf("second RunExecute should be idempotent, got: %v", err)
	}

	// 3. 回滚验证
	if err := RunRollback(context.Background(), db, res.SnapshotPath); err != nil {
		t.Fatalf("RunRollback failed: %v", err)
	}

	db.First(&brPath, fx.brPath.ID)
	if brPath.ProjectID != "" || brPath.IsArchived || !brPath.IsActive {
		t.Fatalf("expected brPath restored after rollback, got %+v", brPath)
	}
	db.First(&mgExact, 501)
	if mgExact.SyncToBench || mgExact.DepartmentID != nil || mgExact.SubsystemID == nil || *mgExact.SubsystemID != fx.sub2.ID || mgExact.DefaultBranch != "master" {
		t.Fatalf("expected mgExact restored after rollback, got %+v", mgExact)
	}

	// 4. 验证 --prefer=managed 时冲突由 managed 胜出
	if _, err := RunExecute(context.Background(), db, ExecuteOptions{
		ReportDir: dir,
		Prefer:    PreferManaged,
	}); err != nil {
		t.Fatalf("RunExecute(PreferManaged) failed: %v", err)
	}
	db.First(&brExact, fx.brExact.ID)
	if brExact.SubsystemID == nil || *brExact.SubsystemID != fx.sub2.ID || brExact.ServiceGroup != "SUB_TWO" || brExact.Branch != "master" {
		t.Fatalf("expected managed to win conflicts in PreferManaged mode, got %+v", brExact)
	}
}

package database

import (
	"strings"
	"testing"

	"code-bench/models"
	"code-common/backend/testdb"
)

func TestRepoSyncIndexStatements(t *testing.T) {
	stmts := RepoSyncIndexStatements()
	if len(stmts) != 2 {
		t.Fatalf("expected 2 repo sync index statements, got %d", len(stmts))
	}
	if !strings.Contains(stmts[0], "idx_repositories_project_id") || !strings.Contains(stmts[0], "WHERE project_id <> ''") {
		t.Fatalf("unexpected repositories project_id partial unique index: %q", stmts[0])
	}
	if !strings.Contains(stmts[1], "idx_architecture_elements_repo_id") || !strings.Contains(stmts[1], "architecture_elements (repo_id)") {
		t.Fatalf("unexpected architecture_elements repo_id index: %q", stmts[1])
	}
}

func TestEnsureRepoSyncIndexes_IsolatedPG(t *testing.T) {
	if err := EnsureRepoSyncIndexes(nil); err != nil {
		t.Fatalf("EnsureRepoSyncIndexes(nil) expected nil, got %v", err)
	}

	db := testdb.SetupIsolatedDB(t, "bench_repo_sync_idx",
		&models.User{},
		&models.Department{},
		&models.Repository{},
		&models.ArchitectureElement{},
	)
	if db == nil {
		return
	}

	if err := EnsureRepoSyncIndexes(db); err != nil {
		t.Fatalf("EnsureRepoSyncIndexes failed: %v", err)
	}
	// 幂等重复执行
	if err := EnsureRepoSyncIndexes(db); err != nil {
		t.Fatalf("second EnsureRepoSyncIndexes failed: %v", err)
	}

	// 允许多个手工仓库 project_id=''（部分唯一索引排除空串）
	if err := db.Create(&models.Repository{
		Name:      "manual-repo-1",
		ProjectID: "",
		URL:       "git@example.com:manual/repo1.git",
	}).Error; err != nil {
		t.Fatalf("create manual repo 1: %v", err)
	}
	if err := db.Create(&models.Repository{
		Name:      "manual-repo-2",
		ProjectID: "",
		URL:       "git@example.com:manual/repo2.git",
	}).Error; err != nil {
		t.Fatalf("create manual repo 2: %v", err)
	}

	// 相同非空 project_id 触发部分唯一索引冲突
	if err := db.Create(&models.Repository{
		Name:      "managed-repo-1",
		ProjectID: "90001",
		URL:       "git@example.com:managed/repo1.git",
	}).Error; err != nil {
		t.Fatalf("create managed repo 1: %v", err)
	}
	if err := db.Create(&models.Repository{
		Name:      "managed-repo-dup",
		ProjectID: "90001",
		URL:       "git@example.com:managed/repo2.git",
	}).Error; err == nil {
		t.Fatalf("expected duplicate non-empty project_id to fail")
	}
}

func TestDropLegacyUniqueRepoNameIndex_IsolatedPG(t *testing.T) {
	if err := DropLegacyUniqueRepoNameIndex(nil); err != nil {
		t.Fatalf("DropLegacyUniqueRepoNameIndex(nil) expected nil, got %v", err)
	}

	db := testdb.SetupIsolatedDB(t, "bench_drop_unique_repo_name",
		&models.User{},
		&models.Department{},
		&models.Repository{},
		&models.ArchitectureElement{},
	)
	if db == nil {
		return
	}

	// 场景 1：模拟老库 GORM uniqueIndex 生成的单列唯一索引 idx_repositories_name
	if err := db.Exec(`DROP INDEX IF EXISTS idx_repositories_name`).Error; err != nil {
		t.Fatalf("drop index: %v", err)
	}
	if err := db.Exec(`CREATE UNIQUE INDEX idx_repositories_name ON repositories (name)`).Error; err != nil {
		t.Fatalf("create legacy unique index: %v", err)
	}

	r1 := models.Repository{
		Name:             "manifest",
		ProjectID:        "3556030",
		URL:              "git@example.com:LT-XY/SW/RSPM/manifest.git",
		ManagedGroupPath: "LT-XY/SW/RSPM",
	}
	r2 := models.Repository{
		Name:             "manifest",
		ProjectID:        "3540343",
		URL:              "git@example.com:LT-XY/SW/WSPM/manifest.git",
		ManagedGroupPath: "LT-XY/SW/WSPM",
	}
	if err := db.Create(&r1).Error; err != nil {
		t.Fatalf("create r1: %v", err)
	}
	if err := db.Create(&r2).Error; err == nil {
		t.Fatalf("expected legacy unique index to reject duplicate name 'manifest'")
	}

	// 降级迁移 + AutoMigrate + 幂等重入
	if err := DropLegacyUniqueRepoNameIndex(db); err != nil {
		t.Fatalf("DropLegacyUniqueRepoNameIndex failed: %v", err)
	}
	if err := db.AutoMigrate(&models.Repository{}); err != nil {
		t.Fatalf("AutoMigrate after drop failed: %v", err)
	}
	if err := DropLegacyUniqueRepoNameIndex(db); err != nil {
		t.Fatalf("second DropLegacyUniqueRepoNameIndex failed: %v", err)
	}

	// 验证 idx_repositories_name 存在且不再是唯一索引
	var idxRow struct {
		IndIsUnique bool `gorm:"column:indisunique"`
	}
	if err := db.Raw(`
SELECT i.indisunique
FROM pg_index i
JOIN pg_class c ON c.oid = i.indexrelid
JOIN pg_class t ON t.oid = i.indrelid
JOIN pg_namespace n ON n.oid = t.relnamespace
WHERE n.nspname = current_schema()
  AND t.relname = 'repositories'
  AND c.relname = 'idx_repositories_name'
`).Scan(&idxRow).Error; err != nil {
		t.Fatalf("query idx_repositories_name: %v", err)
	}
	if idxRow.IndIsUnique {
		t.Fatalf("expected idx_repositories_name to be non-unique after migration")
	}

	// 跨组同名仓可以正常写入
	if err := db.Create(&r2).Error; err != nil {
		t.Fatalf("expected r2 with same name in another group to succeed after migration, got %v", err)
	}

	// 场景 2：模拟历史上通过 ALTER TABLE ADD CONSTRAINT UNIQUE 创建的单列唯一约束
	if err := db.Exec(`DELETE FROM repositories WHERE id = ?`, r2.ID).Error; err != nil {
		t.Fatalf("cleanup r2: %v", err)
	}
	if err := db.Exec(`ALTER TABLE repositories ADD CONSTRAINT uni_repositories_name_legacy UNIQUE (name)`).Error; err != nil {
		t.Fatalf("add legacy unique constraint: %v", err)
	}
	if err := DropLegacyUniqueRepoNameIndex(db); err != nil {
		t.Fatalf("DropLegacyUniqueRepoNameIndex constraint failed: %v", err)
	}
	if err := db.Create(&models.Repository{
		Name:             "manifest",
		ProjectID:        "3540343",
		URL:              "git@example.com:LT-XY/SW/WSPM/manifest.git",
		ManagedGroupPath: "LT-XY/SW/WSPM",
	}).Error; err != nil {
		t.Fatalf("expected insert after dropping unique constraint to succeed, got %v", err)
	}
}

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

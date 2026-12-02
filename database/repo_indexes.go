package database

import (
	"fmt"

	"gorm.io/gorm"
)

// RepoSyncIndexStatements 返回 ADR-03 代码仓单向同步与架构反查所需的 PostgreSQL 幂等索引 DDL。
func RepoSyncIndexStatements() []string {
	return []string{
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_repositories_project_id ON repositories (project_id) WHERE project_id <> '';`,
		`CREATE INDEX IF NOT EXISTS idx_architecture_elements_repo_id ON architecture_elements (repo_id);`,
	}
}

// EnsureRepoSyncIndexes 在 PostgreSQL 数据库上幂等创建 ADR-03 所需索引；非 postgres 方言自动跳过。
func EnsureRepoSyncIndexes(db *gorm.DB) error {
	if db == nil || db.Dialector.Name() != "postgres" {
		return nil
	}
	for _, stmt := range RepoSyncIndexStatements() {
		if err := db.Exec(stmt).Error; err != nil {
			return fmt.Errorf("execute repo sync index ddl (%s): %w", stmt, err)
		}
	}
	return nil
}

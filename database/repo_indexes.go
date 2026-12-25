package database

import (
	"fmt"
	"regexp"

	"code-bench/models"

	"gorm.io/gorm"
)

var safePGIdentRegex = regexp.MustCompile(`^[a-zA-Z0-9_]+$`)

// RepoSyncIndexStatements 返回 ADR-03 代码仓单向同步与架构反查所需的 PostgreSQL 幂等索引 DDL。
func RepoSyncIndexStatements() []string {
	return []string{
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_repositories_project_id ON repositories (project_id) WHERE project_id <> '';`,
		`CREATE INDEX IF NOT EXISTS idx_architecture_elements_repo_id ON architecture_elements (repo_id);`,
	}
}

// DropLegacyUniqueRepoNameIndex 幂等移除 PostgreSQL 老库中 repositories(name) 上的非主键单列唯一索引或唯一约束。
// 因 GORM AutoMigrate 遇到同名索引 idx_repositories_name 不会主动从 UNIQUE 降级为普通索引，需在 AutoMigrate 前显式执行。
func DropLegacyUniqueRepoNameIndex(db *gorm.DB) error {
	if db == nil || db.Dialector.Name() != "postgres" || !db.Migrator().HasTable(&models.Repository{}) {
		return nil
	}

	type legacyUniqueIndex struct {
		IndexName      string `gorm:"column:index_name"`
		ConstraintName string `gorm:"column:constraint_name"`
	}

	var legacy []legacyUniqueIndex
	query := `
SELECT c.relname AS index_name, COALESCE(con.conname, '') AS constraint_name
FROM pg_index i
JOIN pg_class c ON c.oid = i.indexrelid
JOIN pg_class t ON t.oid = i.indrelid
JOIN pg_namespace n ON n.oid = t.relnamespace
LEFT JOIN pg_constraint con ON con.conindid = i.indexrelid
WHERE n.nspname = current_schema()
  AND t.relname = 'repositories'
  AND i.indisunique = true
  AND i.indisprimary = false
  AND i.indnatts = 1
  AND (
    SELECT a.attname
    FROM pg_attribute a
    WHERE a.attrelid = t.oid AND a.attnum = i.indkey[0]
  ) = 'name'
`
	if err := db.Raw(query).Scan(&legacy).Error; err != nil {
		return fmt.Errorf("query legacy unique repositories.name indexes: %w", err)
	}
	if len(legacy) == 0 {
		return nil
	}

	for _, item := range legacy {
		if item.ConstraintName != "" {
			if !safePGIdentRegex.MatchString(item.ConstraintName) {
				return fmt.Errorf("unsafe constraint identifier on repositories.name: %q", item.ConstraintName)
			}
			stmt := fmt.Sprintf(`ALTER TABLE repositories DROP CONSTRAINT IF EXISTS "%s";`, item.ConstraintName)
			if err := db.Exec(stmt).Error; err != nil {
				return fmt.Errorf("drop legacy unique constraint (%s): %w", stmt, err)
			}
			continue
		}
		if !safePGIdentRegex.MatchString(item.IndexName) {
			return fmt.Errorf("unsafe index identifier on repositories.name: %q", item.IndexName)
		}
		stmt := fmt.Sprintf(`DROP INDEX IF EXISTS "%s";`, item.IndexName)
		if err := db.Exec(stmt).Error; err != nil {
			return fmt.Errorf("drop legacy unique index (%s): %w", stmt, err)
		}
	}
	return nil
}

// EnsureRepoSyncIndexes 在 PostgreSQL 数据库上幂等创建 ADR-03 所需索引并降级历史 name 唯一索引；非 postgres 方言自动跳过。
func EnsureRepoSyncIndexes(db *gorm.DB) error {
	if db == nil || db.Dialector.Name() != "postgres" {
		return nil
	}
	if err := DropLegacyUniqueRepoNameIndex(db); err != nil {
		return err
	}
	if err := db.Exec(`CREATE INDEX IF NOT EXISTS idx_repositories_name ON repositories (name);`).Error; err != nil {
		return fmt.Errorf("execute repo name index ddl: %w", err)
	}
	for _, stmt := range RepoSyncIndexStatements() {
		if err := db.Exec(stmt).Error; err != nil {
			return fmt.Errorf("execute repo sync index ddl (%s): %w", stmt, err)
		}
	}
	return nil
}

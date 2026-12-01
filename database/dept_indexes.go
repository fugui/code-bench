package database

import (
	"fmt"

	"gorm.io/gorm"
)

// DepartmentTreeIndexStatements 返回 ADR-02 M-2 部门树化所需的全部 PostgreSQL 索引 DDL（严格幂等）。
func DepartmentTreeIndexStatements() []string {
	return []string{
		`DROP INDEX IF EXISTS idx_departments_name;`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_departments_dept_code ON departments (dept_code) WHERE dept_code <> '';`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_departments_parent_name ON departments (COALESCE(parent_id, 0), name);`,
		`CREATE INDEX IF NOT EXISTS idx_departments_id_path ON departments (id_path text_pattern_ops);`,
		`CREATE INDEX IF NOT EXISTS idx_users_id_path ON users (id_path text_pattern_ops);`,
	}
}

// EnsureDepartmentTreeIndexes 在 PostgreSQL 数据库上幂等执行 M-2 索引改造；非 postgres 方言自动跳过。
func EnsureDepartmentTreeIndexes(db *gorm.DB) error {
	if db == nil || db.Dialector.Name() != "postgres" {
		return nil
	}
	for _, stmt := range DepartmentTreeIndexStatements() {
		if err := db.Exec(stmt).Error; err != nil {
			return fmt.Errorf("execute department index ddl (%s): %w", stmt, err)
		}
	}
	return nil
}

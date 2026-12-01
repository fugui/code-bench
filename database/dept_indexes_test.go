package database

import (
	"strings"
	"testing"

	"code-bench/models"
	"code-common/backend/testdb"
)

func TestDepartmentTreeIndexStatements(t *testing.T) {
	stmts := DepartmentTreeIndexStatements()
	if len(stmts) != 5 {
		t.Fatalf("expected 5 M-2 index statements, got %d", len(stmts))
	}
	if !strings.Contains(stmts[0], "DROP INDEX IF EXISTS idx_departments_name") {
		t.Fatalf("expected first statement to drop idx_departments_name, got %q", stmts[0])
	}
	if !strings.Contains(stmts[1], "idx_departments_dept_code") || !strings.Contains(stmts[1], "WHERE dept_code <> ''") {
		t.Fatalf("unexpected dept_code partial unique index: %q", stmts[1])
	}
	if !strings.Contains(stmts[2], "COALESCE(parent_id, 0), name") {
		t.Fatalf("unexpected parent_name unique index: %q", stmts[2])
	}
	if !strings.Contains(stmts[3], "idx_departments_id_path") || !strings.Contains(stmts[3], "text_pattern_ops") {
		t.Fatalf("unexpected departments id_path index: %q", stmts[3])
	}
	if !strings.Contains(stmts[4], "idx_users_id_path") || !strings.Contains(stmts[4], "text_pattern_ops") {
		t.Fatalf("unexpected users id_path index: %q", stmts[4])
	}
}

func TestEnsureDepartmentTreeIndexes_IsolatedPG(t *testing.T) {
	db := testdb.SetupIsolatedDB(t, "bench_m2_idx", &models.User{}, &models.Department{})
	if db == nil {
		return
	}

	if err := EnsureDepartmentTreeIndexes(db); err != nil {
		t.Fatalf("EnsureDepartmentTreeIndexes failed: %v", err)
	}
	// 幂等重复执行
	if err := EnsureDepartmentTreeIndexes(db); err != nil {
		t.Fatalf("second EnsureDepartmentTreeIndexes failed: %v", err)
	}

	// 允许多个本地手工部门 dept_code=''（部分唯一索引排除空串）
	if err := db.Create(&models.Department{Name: "本地部门A", DeptCode: ""}).Error; err != nil {
		t.Fatalf("create local dept A: %v", err)
	}
	if err := db.Create(&models.Department{Name: "本地部门B", DeptCode: ""}).Error; err != nil {
		t.Fatalf("create local dept B: %v", err)
	}

	// 顶层 parent_id IS NULL 同名拦截
	if err := db.Create(&models.Department{Name: "本地部门A", DeptCode: ""}).Error; err == nil {
		t.Fatalf("expected duplicate root department name to fail")
	}

	// 跨父级同名放行
	p1 := models.Department{Name: "事业部一", DeptCode: "D01"}
	p2 := models.Department{Name: "事业部二", DeptCode: "D02"}
	if err := db.Create(&p1).Error; err != nil {
		t.Fatalf("create p1: %v", err)
	}
	if err := db.Create(&p2).Error; err != nil {
		t.Fatalf("create p2: %v", err)
	}
	if err := db.Create(&models.Department{Name: "软件系统组", ParentID: &p1.ID, DeptCode: "D101"}).Error; err != nil {
		t.Fatalf("create child under p1: %v", err)
	}
	if err := db.Create(&models.Department{Name: "软件系统组", ParentID: &p2.ID, DeptCode: "D201"}).Error; err != nil {
		t.Fatalf("create same-name child under p2: %v", err)
	}
}

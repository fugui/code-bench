package deptmigrate

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"code-bench/database"
	"code-common/backend/depttree"
	commonModels "code-common/backend/models"

	"gorm.io/gorm"
)

// RunM2 执行 M-2 数据库索引幂等迁移。
func RunM2(db *gorm.DB) error {
	if db == nil {
		return fmt.Errorf("db is nil")
	}
	return database.EnsureDepartmentTreeIndexes(db)
}

// RunPrecheck 只读扫描存量部门与关联用户，调用 lookup 产出 75 部门映射草案 CSV（不修改任何数据库记录）。
func RunPrecheck(ctx context.Context, db *gorm.DB, outCSVPath string, lookup PersonLookupFunc) ([]MappingRow, error) {
	if db == nil {
		return nil, fmt.Errorf("db is nil")
	}
	var depts []commonModels.Department
	if err := db.WithContext(ctx).Order("id ASC").Find(&depts).Error; err != nil {
		return nil, fmt.Errorf("load departments: %w", err)
	}

	var users []commonModels.User
	if err := db.WithContext(ctx).Where("department_id IS NOT NULL").Order("id ASC").Find(&users).Error; err != nil {
		return nil, fmt.Errorf("load users: %w", err)
	}

	usersByDept := make(map[uint][]commonModels.User)
	for _, u := range users {
		if u.DepartmentID != nil {
			usersByDept[*u.DepartmentID] = append(usersByDept[*u.DepartmentID], u)
		}
	}

	rows := make([]MappingRow, 0, len(depts))
	for _, d := range depts {
		row := MappingRow{
			OldDepartmentID:   d.ID,
			OldDepartmentName: d.Name,
			MatchStatus:       "unmatched",
			Action:            "delete",
		}

		// 若已具备 ext_source='idata' 与 dept_code，则直接视作唯一已对齐节点
		if d.ExtSource == "idata" && strings.TrimSpace(d.DeptCode) != "" {
			row.MatchStatus = "unique"
			row.TargetDeptCode = d.DeptCode
			row.TargetDeptPath = d.DeptPath
			if row.TargetDeptPath == "" {
				row.TargetDeptPath = d.Name
			}
			row.TargetChain = []ChainNode{{Level: d.Level + 1, DeptCode: d.DeptCode, Name: d.Name}}
			row.Action = "merge"
			rows = append(rows, row)
			continue
		}

		if lookup != nil {
			type chainCand struct {
				code  string
				path  string
				chain []ChainNode
			}
			cands := make(map[string]chainCand)
			for _, u := range usersByDept[d.ID] {
				chain, err := lookup(ctx, u)
				if err != nil || len(chain) == 0 {
					continue
				}
				leaf := chain[len(chain)-1]
				if strings.TrimSpace(leaf.DeptCode) == "" {
					continue
				}
				parts := make([]string, 0, len(chain))
				for _, node := range chain {
					if strings.TrimSpace(node.Name) != "" {
						parts = append(parts, strings.TrimSpace(node.Name))
					}
				}
				path := strings.Join(parts, "/")
				key := leaf.DeptCode + "|" + path
				if _, exists := cands[key]; !exists {
					cands[key] = chainCand{
						code:  strings.TrimSpace(leaf.DeptCode),
						path:  path,
						chain: chain,
					}
				}
			}

			if len(cands) == 1 {
				for _, only := range cands {
					row.MatchStatus = "unique"
					row.TargetDeptCode = only.code
					row.TargetDeptPath = only.path
					row.TargetChain = only.chain
					row.Action = "merge"
				}
			} else if len(cands) > 1 {
				row.MatchStatus = "ambiguous"
				row.Action = "delete"
			}
		}
		rows = append(rows, row)
	}

	if outCSVPath != "" {
		if err := WriteMappingCSV(outCSVPath, rows); err != nil {
			return nil, err
		}
	}
	return rows, nil
}

// WriteMappingCSV 将 precheck 映射草案写入带 UTF-8 BOM 的 CSV 文件。
func WriteMappingCSV(path string, rows []MappingRow) error {
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	var buf bytes.Buffer
	buf.Write([]byte{0xEF, 0xBB, 0xBF})
	w := csv.NewWriter(&buf)
	if err := w.Write([]string{
		"old_department_id",
		"old_department_name",
		"match_status",
		"target_dept_code",
		"target_dept_path",
		"target_chain_json",
		"action",
	}); err != nil {
		return err
	}
	for _, r := range rows {
		chainBytes, err := json.Marshal(r.TargetChain)
		if err != nil {
			return err
		}
		if err := w.Write([]string{
			strconv.FormatUint(uint64(r.OldDepartmentID), 10),
			r.OldDepartmentName,
			r.MatchStatus,
			r.TargetDeptCode,
			r.TargetDeptPath,
			string(chainBytes),
			r.Action,
		}); err != nil {
			return err
		}
	}
	w.Flush()
	if err := w.Error(); err != nil {
		return err
	}
	return os.WriteFile(path, buf.Bytes(), 0644)
}

// ReadMappingCSV 读取经人工复核后的映射 CSV 文件。
func ReadMappingCSV(path string) ([]MappingRow, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read mapping csv: %w", err)
	}
	raw = bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF})
	reader := csv.NewReader(bytes.NewReader(raw))
	reader.FieldsPerRecord = -1
	records, err := reader.ReadAll()
	if err != nil {
		return nil, fmt.Errorf("parse mapping csv: %w", err)
	}
	if len(records) == 0 {
		return nil, fmt.Errorf("mapping csv is empty")
	}

	colIdx := make(map[string]int, len(records[0]))
	for i, col := range records[0] {
		colIdx[strings.TrimSpace(col)] = i
	}
	for _, required := range []string{"old_department_id", "action"} {
		if _, ok := colIdx[required]; !ok {
			return nil, fmt.Errorf("mapping csv missing required column %q", required)
		}
	}

	seen := make(map[uint]bool)
	rows := make([]MappingRow, 0, len(records)-1)
	for lineIdx, rec := range records[1:] {
		get := func(col string) string {
			idx, ok := colIdx[col]
			if ok && idx < len(rec) {
				return strings.TrimSpace(rec[idx])
			}
			return ""
		}
		idStr := get("old_department_id")
		if idStr == "" {
			continue
		}
		id64, err := strconv.ParseUint(idStr, 10, 64)
		if err != nil || id64 == 0 {
			return nil, fmt.Errorf("mapping csv line %d invalid old_department_id %q", lineIdx+2, idStr)
		}
		deptID := uint(id64)
		if seen[deptID] {
			return nil, fmt.Errorf("duplicate old_department_id %d in mapping csv", deptID)
		}
		seen[deptID] = true

		action := strings.ToLower(get("action"))
		if action != "merge" && action != "delete" {
			return nil, fmt.Errorf("mapping csv line %d invalid action %q (want merge|delete)", lineIdx+2, action)
		}

		var chain []ChainNode
		if chainStr := get("target_chain_json"); chainStr != "" && chainStr != "null" {
			if err := json.Unmarshal([]byte(chainStr), &chain); err != nil {
				return nil, fmt.Errorf("mapping csv line %d invalid target_chain_json: %w", lineIdx+2, err)
			}
		}

		rows = append(rows, MappingRow{
			OldDepartmentID:   deptID,
			OldDepartmentName: get("old_department_name"),
			MatchStatus:       get("match_status"),
			TargetDeptCode:    get("target_dept_code"),
			TargetDeptPath:    get("target_dept_path"),
			TargetChain:       chain,
			Action:            action,
		})
	}
	return rows, nil
}

type managedRepoRow struct {
	ID           uint   `gorm:"column:id"`
	Name         string `gorm:"column:name"`
	DepartmentID *uint  `gorm:"column:department_id"`
}

type managedApprovalRow struct {
	ID           uint   `gorm:"column:id"`
	RepoName     string `gorm:"column:repo_name"`
	Status       string `gorm:"column:status"`
	DepartmentID *uint  `gorm:"column:department_id"`
}

type scheduleConfigRow struct {
	ID           uint   `gorm:"column:id"`
	Name         string `gorm:"column:name"`
	TargetMode   string `gorm:"column:target_mode"`
	TargetValues string `gorm:"column:target_values"`
}

// RunM3 按复核后的映射 CSV 执行存量部门合并与 5 表级联清理；执行任何修改前必先落盘快照与清理报告。
func RunM3(ctx context.Context, db *gorm.DB, opts M3Options) (*M3Result, error) {
	if db == nil {
		return nil, fmt.Errorf("db is nil")
	}
	if strings.TrimSpace(opts.MappingCSV) == "" {
		return nil, fmt.Errorf("mapping csv path is required")
	}
	if strings.TrimSpace(opts.ReportDir) == "" {
		opts.ReportDir = filepath.Join(".", "dept_migrate_artifacts", time.Now().Format("20060102-150405"))
	}

	mappings, err := ReadMappingCSV(opts.MappingCSV)
	if err != nil {
		return nil, err
	}

	var allDepts []commonModels.Department
	if err := db.WithContext(ctx).Order("id ASC").Find(&allDepts).Error; err != nil {
		return nil, fmt.Errorf("load departments: %w", err)
	}
	deptByID := make(map[uint]commonModels.Department, len(allDepts))
	for _, d := range allDepts {
		deptByID[d.ID] = d
	}

	mergeRows := make([]MappingRow, 0)
	deleteRows := make([]MappingRow, 0)
	deleteIDSet := make(map[uint]bool)
	deleteIDs := make([]uint, 0)
	affectedDeptSet := make(map[uint]bool)

	for _, m := range mappings {
		d, exists := deptByID[m.OldDepartmentID]
		if !exists {
			continue
		}
		if m.OldDepartmentName == "" {
			m.OldDepartmentName = d.Name
		}
		affectedDeptSet[m.OldDepartmentID] = true
		if m.Action == "merge" {
			mergeRows = append(mergeRows, m)
		} else {
			deleteRows = append(deleteRows, m)
			deleteIDSet[m.OldDepartmentID] = true
			deleteIDs = append(deleteIDs, m.OldDepartmentID)
		}
	}

	snap := Snapshot{
		CreatedAt:   time.Now().UTC().Format(time.RFC3339),
		Departments: allDepts,
	}
	reportRows := make([]CleanupReportRow, 0)

	// 1. 记录 merge 动作报告
	for _, m := range mergeRows {
		targetDesc := m.TargetDeptPath
		if targetDesc == "" {
			targetDesc = m.TargetDeptCode
		}
		reportRows = append(reportRows, CleanupReportRow{
			SourceTable:       "departments",
			RecordID:          m.OldDepartmentID,
			RecordName:        m.OldDepartmentName + " -> " + targetDesc,
			OldDepartmentID:   strconv.FormatUint(uint64(m.OldDepartmentID), 10),
			OldDepartmentName: m.OldDepartmentName,
			Status:            fallbackStr(m.MatchStatus, "unique"),
			Action:            "并入树",
		})
	}

	// 2. 扫描待删除部门影响的 5 张表并写入快照与报告
	var affectedUsers []commonModels.User
	if len(affectedDeptSet) > 0 {
		affIDs := mapKeysUint(affectedDeptSet)
		if err := db.WithContext(ctx).Where("department_id IN ?", affIDs).Order("id ASC").Find(&affectedUsers).Error; err != nil {
			return nil, fmt.Errorf("scan affected users: %w", err)
		}
		for _, u := range affectedUsers {
			snap.Users = append(snap.Users, SnapshotUser{
				ID:           u.ID,
				DepartmentID: u.DepartmentID,
				IDPath:       u.IDPath,
				DeptPath:     u.DeptPath,
			})
			if u.DepartmentID != nil && deleteIDSet[*u.DepartmentID] {
				oldDept := deptByID[*u.DepartmentID]
				recName := u.Name
				if u.Email != "" {
					recName = fmt.Sprintf("%s (%s)", u.Name, u.Email)
				}
				reportRows = append(reportRows, CleanupReportRow{
					SourceTable:       "users",
					RecordID:          u.ID,
					RecordName:        recName,
					OldDepartmentID:   strconv.FormatUint(uint64(*u.DepartmentID), 10),
					OldDepartmentName: oldDept.Name,
					Status:            boolStatus(u.IsActive, "active", "inactive"),
					Action:            "置NULL",
				})
			}
		}
	}

	type scheduleUpdate struct {
		ID         uint
		OldRaw     string
		NewRaw     string
		RemovedIDs []uint
		OldNames   []string
	}
	var scheduleUpdates []scheduleUpdate

	if len(deleteIDs) > 0 {
		var repos []commonModels.Repository
		if err := db.WithContext(ctx).Where("department_id IN ?", deleteIDs).Order("id ASC").Find(&repos).Error; err != nil {
			return nil, fmt.Errorf("scan repositories: %w", err)
		}
		for _, r := range repos {
			snap.Repositories = append(snap.Repositories, SnapshotRepo{ID: r.ID, DepartmentID: r.DepartmentID})
			oldDept := deptByID[*r.DepartmentID]
			reportRows = append(reportRows, CleanupReportRow{
				SourceTable:       "repositories",
				RecordID:          r.ID,
				RecordName:        r.Name,
				OldDepartmentID:   strconv.FormatUint(uint64(*r.DepartmentID), 10),
				OldDepartmentName: oldDept.Name,
				Status:            boolStatus(r.IsActive, "active", "inactive"),
				Action:            "置NULL",
			})
		}

		if db.Migrator().HasTable("managed_repositories") {
			var mgRepos []managedRepoRow
			if err := db.WithContext(ctx).Table("managed_repositories").
				Select("id, name, department_id").
				Where("department_id IN ?", deleteIDs).
				Order("id ASC").
				Scan(&mgRepos).Error; err != nil {
				return nil, fmt.Errorf("scan managed_repositories: %w", err)
			}
			for _, mr := range mgRepos {
				snap.ManagedRepositories = append(snap.ManagedRepositories, SnapshotManagedRepo{ID: mr.ID, DepartmentID: mr.DepartmentID})
				oldDept := deptByID[*mr.DepartmentID]
				reportRows = append(reportRows, CleanupReportRow{
					SourceTable:       "managed_repositories",
					RecordID:          mr.ID,
					RecordName:        mr.Name,
					OldDepartmentID:   strconv.FormatUint(uint64(*mr.DepartmentID), 10),
					OldDepartmentName: oldDept.Name,
					Status:            "impact:has_department",
					Action:            "置NULL",
				})
			}
		}

		if db.Migrator().HasTable("managed_repo_approvals") {
			var approvals []managedApprovalRow
			if err := db.WithContext(ctx).Table("managed_repo_approvals").
				Select("id, repo_name, status, department_id").
				Where("department_id IN ?", deleteIDs).
				Order("id ASC").
				Scan(&approvals).Error; err != nil {
				return nil, fmt.Errorf("scan managed_repo_approvals: %w", err)
			}
			for _, ap := range approvals {
				snap.ManagedApprovals = append(snap.ManagedApprovals, SnapshotApproval{ID: ap.ID, DepartmentID: ap.DepartmentID})
				oldDept := deptByID[*ap.DepartmentID]
				reportRows = append(reportRows, CleanupReportRow{
					SourceTable:       "managed_repo_approvals",
					RecordID:          ap.ID,
					RecordName:        ap.RepoName,
					OldDepartmentID:   strconv.FormatUint(uint64(*ap.DepartmentID), 10),
					OldDepartmentName: oldDept.Name,
					Status:            fallbackStr(ap.Status, "unknown"),
					Action:            "置NULL",
				})
			}
		}

		if db.Migrator().HasTable("schedule_configs") {
			var schedules []scheduleConfigRow
			if err := db.WithContext(ctx).Table("schedule_configs").
				Select("id, name, target_mode, target_values").
				Where("target_mode = ?", "team").
				Order("id ASC").
				Scan(&schedules).Error; err != nil {
				return nil, fmt.Errorf("scan schedule_configs: %w", err)
			}
			for _, sc := range schedules {
				ids, ok := parseUintJSONArray(sc.TargetValues)
				if !ok {
					continue
				}
				kept := make([]uint, 0, len(ids))
				removed := make([]uint, 0)
				oldNames := make([]string, 0)
				for _, tid := range ids {
					if deleteIDSet[tid] {
						removed = append(removed, tid)
						oldNames = append(oldNames, deptByID[tid].Name)
					} else {
						kept = append(kept, tid)
					}
				}
				if len(removed) > 0 {
					newBytes, _ := json.Marshal(kept)
					snap.ScheduleConfigs = append(snap.ScheduleConfigs, SnapshotSchedule{
						ID:           sc.ID,
						TargetValues: sc.TargetValues,
					})
					scheduleUpdates = append(scheduleUpdates, scheduleUpdate{
						ID:         sc.ID,
						OldRaw:     sc.TargetValues,
						NewRaw:     string(newBytes),
						RemovedIDs: removed,
						OldNames:   oldNames,
					})
					reportRows = append(reportRows, CleanupReportRow{
						SourceTable:       "schedule_configs",
						RecordID:          sc.ID,
						RecordName:        sc.Name,
						OldDepartmentID:   joinUints(removed),
						OldDepartmentName: strings.Join(oldNames, ";"),
						Status:            "high_priority_reconfig",
						Action:            "剔除失效ID",
					})
				}
			}
		}

		for _, del := range deleteRows {
			reportRows = append(reportRows, CleanupReportRow{
				SourceTable:       "departments",
				RecordID:          del.OldDepartmentID,
				RecordName:        del.OldDepartmentName,
				OldDepartmentID:   strconv.FormatUint(uint64(del.OldDepartmentID), 10),
				OldDepartmentName: del.OldDepartmentName,
				Status:            fallbackStr(del.MatchStatus, "unmatched"),
				Action:            "删除部门",
			})
		}
	}

	// 先落盘清理报告 CSV 与回滚快照 JSON（即使 DryRun 也写出，便于人工确认）
	if err := os.MkdirAll(opts.ReportDir, 0755); err != nil {
		return nil, fmt.Errorf("create report dir: %w", err)
	}
	reportPath := filepath.Join(opts.ReportDir, "cleanup_report.csv")
	if err := WriteCleanupReportCSV(reportPath, reportRows); err != nil {
		return nil, err
	}
	snapshotPath := filepath.Join(opts.ReportDir, "snapshot.json")
	if err := writeSnapshotJSON(snapshotPath, snap); err != nil {
		return nil, err
	}

	result := &M3Result{
		DryRun:        opts.DryRun,
		SnapshotPath:  snapshotPath,
		ReportCSVPath: reportPath,
		MergedCount:   len(mergeRows),
		DeletedCount:  len(deleteRows),
		ReportRows:    reportRows,
	}
	if opts.DryRun {
		return result, nil
	}

	// 事务执行数据库变更
	var createdAncestors []uint
	err = db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// Step A: merge 部门原地并入树并创建缺失祖先
		for _, m := range mergeRows {
			chain := m.TargetChain
			if len(chain) == 0 {
				if strings.TrimSpace(m.TargetDeptCode) == "" {
					return fmt.Errorf("merge department %d requires target_dept_code or target_chain_json", m.OldDepartmentID)
				}
				name := m.OldDepartmentName
				if parts := strings.Split(m.TargetDeptPath, "/"); len(parts) > 0 && strings.TrimSpace(parts[len(parts)-1]) != "" {
					name = strings.TrimSpace(parts[len(parts)-1])
				}
				chain = []ChainNode{{Level: 1, DeptCode: m.TargetDeptCode, Name: name}}
			}

			var parentNode *commonModels.Department
			for idx, cn := range chain {
				isLeaf := idx == len(chain)-1
				var parentID *uint
				parentIDPath := ""
				parentDeptPath := ""
				if parentNode != nil {
					pid := parentNode.ID
					parentID = &pid
					parentIDPath = parentNode.IDPath
					parentDeptPath = parentNode.DeptPath
				}

				if !isLeaf {
					existing, err := ensureAncestorNodeTx(tx, cn, idx, parentID, parentIDPath, parentDeptPath, &createdAncestors)
					if err != nil {
						return err
					}
					parentNode = existing
					continue
				}

				var oldDept commonModels.Department
				if err := tx.First(&oldDept, m.OldDepartmentID).Error; err != nil {
					return fmt.Errorf("load merge target dept %d: %w", m.OldDepartmentID, err)
				}
				leafCode := strings.TrimSpace(cn.DeptCode)
				if leafCode == "" {
					leafCode = strings.TrimSpace(m.TargetDeptCode)
				}
				leafName := strings.TrimSpace(cn.Name)
				if leafName == "" {
					leafName = oldDept.Name
				}
				oldDept.Name = leafName
				oldDept.DeptCode = leafCode
				oldDept.ParentID = parentID
				oldDept.Level = idx
				oldDept.IDPath = depttree.BuildIDPath(parentIDPath, oldDept.ID)
				oldDept.DeptPath = depttree.BuildDeptPath(parentDeptPath, leafName)
				oldDept.ExtSource = "idata"
				if err := tx.Save(&oldDept).Error; err != nil {
					return fmt.Errorf("update merged dept %d: %w", oldDept.ID, err)
				}

				if err := tx.Model(&commonModels.User{}).
					Where("department_id = ?", oldDept.ID).
					Updates(map[string]any{
						"id_path":   oldDept.IDPath,
						"dept_path": oldDept.DeptPath,
					}).Error; err != nil {
					return fmt.Errorf("refresh merged dept %d users: %w", oldDept.ID, err)
				}
			}
		}

		// Step B: 按顺序清理 5 张关联表再删除失效/多义部门
		if len(deleteIDs) > 0 {
			if err := tx.Model(&commonModels.User{}).
				Where("department_id IN ?", deleteIDs).
				Updates(map[string]any{
					"department_id": nil,
					"id_path":       "",
					"dept_path":     "",
				}).Error; err != nil {
				return fmt.Errorf("clear users.department_id: %w", err)
			}

			if err := tx.Model(&commonModels.Repository{}).
				Where("department_id IN ?", deleteIDs).
				Update("department_id", nil).Error; err != nil {
				return fmt.Errorf("clear repositories.department_id: %w", err)
			}

			if tx.Migrator().HasTable("managed_repositories") {
				if err := tx.Table("managed_repositories").
					Where("department_id IN ?", deleteIDs).
					Update("department_id", nil).Error; err != nil {
					return fmt.Errorf("clear managed_repositories.department_id: %w", err)
				}
			}

			if tx.Migrator().HasTable("managed_repo_approvals") {
				if err := tx.Table("managed_repo_approvals").
					Where("department_id IN ?", deleteIDs).
					Update("department_id", nil).Error; err != nil {
					return fmt.Errorf("clear managed_repo_approvals.department_id: %w", err)
				}
			}

			if tx.Migrator().HasTable("schedule_configs") {
				for _, su := range scheduleUpdates {
					if err := tx.Table("schedule_configs").
						Where("id = ?", su.ID).
						Update("target_values", su.NewRaw).Error; err != nil {
						return fmt.Errorf("update schedule_configs %d: %w", su.ID, err)
					}
				}
			}

			if err := tx.Where("id IN ?", deleteIDs).Delete(&commonModels.Department{}).Error; err != nil {
				return fmt.Errorf("delete departments: %w", err)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	// 若创建了缺失祖先节点，更新 snapshot.json 记录以便 rollback 一并清理
	if len(createdAncestors) > 0 {
		snap.CreatedAncestors = createdAncestors
		if err := writeSnapshotJSON(snapshotPath, snap); err != nil {
			return nil, err
		}
	}

	return result, nil
}

func ensureAncestorNodeTx(
	tx *gorm.DB,
	cn ChainNode,
	level int,
	parentID *uint,
	parentIDPath, parentDeptPath string,
	createdAncestors *[]uint,
) (*commonModels.Department, error) {
	code := strings.TrimSpace(cn.DeptCode)
	name := strings.TrimSpace(cn.Name)

	var existing commonModels.Department
	found := false
	if code != "" {
		if err := tx.Where("dept_code = ?", code).First(&existing).Error; err == nil {
			found = true
		}
	}
	if !found && name != "" {
		q := tx.Model(&commonModels.Department{}).Where("name = ?", name)
		if parentID == nil {
			q = q.Where("parent_id IS NULL")
		} else {
			q = q.Where("parent_id = ?", *parentID)
		}
		if err := q.First(&existing).Error; err == nil {
			found = true
		}
	}

	if found {
		if existing.DeptCode == "" && code != "" {
			existing.DeptCode = code
		}
		existing.ParentID = parentID
		existing.Level = level
		existing.IDPath = depttree.BuildIDPath(parentIDPath, existing.ID)
		existing.DeptPath = depttree.BuildDeptPath(parentDeptPath, existing.Name)
		existing.ExtSource = "idata"
		if err := tx.Save(&existing).Error; err != nil {
			return nil, fmt.Errorf("update ancestor dept %d: %w", existing.ID, err)
		}
		return &existing, nil
	}

	node := commonModels.Department{
		Name:      name,
		DeptCode:  code,
		ParentID:  parentID,
		Level:     level,
		DeptPath:  depttree.BuildDeptPath(parentDeptPath, name),
		ExtSource: "idata",
	}
	if err := tx.Create(&node).Error; err != nil {
		return nil, fmt.Errorf("create ancestor dept %q: %w", name, err)
	}
	node.IDPath = depttree.BuildIDPath(parentIDPath, node.ID)
	if err := tx.Model(&node).Update("id_path", node.IDPath).Error; err != nil {
		return nil, fmt.Errorf("update ancestor id_path %d: %w", node.ID, err)
	}
	*createdAncestors = append(*createdAncestors, node.ID)
	return &node, nil
}

// RunVerify 执行 M-6 自动对账与 5 表悬空引用检查。
func RunVerify(db *gorm.DB) (*VerifyReport, error) {
	if db == nil {
		return nil, fmt.Errorf("db is nil")
	}

	var depts []commonModels.Department
	if err := db.Order("level ASC, id ASC").Find(&depts).Error; err != nil {
		return nil, err
	}

	report := &VerifyReport{
		Passed:    true,
		DeptCount: int64(len(depts)),
	}
	addIssue := func(msg string) {
		report.Passed = false
		report.Issues = append(report.Issues, msg)
	}

	deptByID := make(map[uint]commonModels.Department, len(depts))
	seenCode := make(map[string]uint)
	for _, d := range depts {
		deptByID[d.ID] = d
		if d.Level > report.MaxLevel {
			report.MaxLevel = d.Level
		}
		if code := strings.TrimSpace(d.DeptCode); code != "" {
			if prevID, dup := seenCode[code]; dup {
				addIssue(fmt.Sprintf("duplicate dept_code %q on dept %d and %d", code, prevID, d.ID))
			} else {
				seenCode[code] = d.ID
			}
		}
	}

	for _, d := range depts {
		if d.ParentID != nil {
			parent, ok := deptByID[*d.ParentID]
			if !ok {
				addIssue(fmt.Sprintf("dept %d (%s) has missing parent_id %d", d.ID, d.Name, *d.ParentID))
				continue
			}
			// 检测环路
			visited := map[uint]bool{d.ID: true}
			cur := d.ParentID
			for cur != nil {
				if visited[*cur] {
					addIssue(fmt.Sprintf("cycle detected at dept %d", d.ID))
					break
				}
				visited[*cur] = true
				p, ok := deptByID[*cur]
				if !ok {
					break
				}
				cur = p.ParentID
			}
			if d.ExtSource == "idata" {
				expectedIDPath := depttree.BuildIDPath(parent.IDPath, d.ID)
				if d.IDPath != expectedIDPath {
					addIssue(fmt.Sprintf("dept %d id_path=%q != expected %q", d.ID, d.IDPath, expectedIDPath))
				}
				expectedDeptPath := depttree.BuildDeptPath(parent.DeptPath, d.Name)
				if d.DeptPath != expectedDeptPath {
					addIssue(fmt.Sprintf("dept %d dept_path=%q != expected %q", d.ID, d.DeptPath, expectedDeptPath))
				}
			}
		} else if d.ExtSource == "idata" {
			expectedIDPath := depttree.BuildIDPath("", d.ID)
			if d.IDPath != expectedIDPath {
				addIssue(fmt.Sprintf("root dept %d id_path=%q != expected %q", d.ID, d.IDPath, expectedIDPath))
			}
			if d.DeptPath != d.Name {
				addIssue(fmt.Sprintf("root dept %d dept_path=%q != name %q", d.ID, d.DeptPath, d.Name))
			}
		}
	}

	if db.Dialector.Name() == "postgres" {
		var oldIdxCount int64
		if err := db.Raw(`SELECT COUNT(*) FROM pg_indexes WHERE tablename = 'departments' AND indexname = 'idx_departments_name'`).Scan(&oldIdxCount).Error; err == nil && oldIdxCount > 0 {
			addIssue("legacy unique index idx_departments_name still exists on departments")
		}
	}

	var users []commonModels.User
	if err := db.Find(&users).Error; err != nil {
		return nil, err
	}
	for _, u := range users {
		if u.DepartmentID == nil {
			report.UnassignedUsers++
			continue
		}
		d, ok := deptByID[*u.DepartmentID]
		if !ok {
			addIssue(fmt.Sprintf("user %d (%s) has dangling department_id %d", u.ID, u.Username, *u.DepartmentID))
			continue
		}
		if d.IDPath != "" && u.IDPath != d.IDPath {
			addIssue(fmt.Sprintf("user %d id_path=%q != dept %d id_path=%q", u.ID, u.IDPath, d.ID, d.IDPath))
		}
		if d.DeptPath != "" && u.DeptPath != d.DeptPath {
			addIssue(fmt.Sprintf("user %d dept_path=%q != dept %d dept_path=%q", u.ID, u.DeptPath, d.ID, d.DeptPath))
		}
	}

	var repos []commonModels.Repository
	if err := db.Find(&repos).Error; err != nil {
		return nil, err
	}
	for _, r := range repos {
		if r.DepartmentID == nil {
			report.UnassignedRepos++
			continue
		}
		if _, ok := deptByID[*r.DepartmentID]; !ok {
			addIssue(fmt.Sprintf("repository %d (%s) has dangling department_id %d", r.ID, r.Name, *r.DepartmentID))
		}
	}

	checkDanglingTable := func(table string) {
		if !db.Migrator().HasTable(table) {
			return
		}
		type idPair struct {
			ID           uint  `gorm:"column:id"`
			DepartmentID *uint `gorm:"column:department_id"`
		}
		var rows []idPair
		if err := db.Table(table).Select("id, department_id").Where("department_id IS NOT NULL").Scan(&rows).Error; err == nil {
			for _, row := range rows {
				if row.DepartmentID != nil {
					if _, ok := deptByID[*row.DepartmentID]; !ok {
						addIssue(fmt.Sprintf("%s id=%d has dangling department_id %d", table, row.ID, *row.DepartmentID))
					}
				}
			}
		}
	}
	checkDanglingTable("managed_repositories")
	checkDanglingTable("managed_repo_approvals")

	if db.Migrator().HasTable("schedule_configs") {
		var schedules []scheduleConfigRow
		if err := db.Table("schedule_configs").
			Select("id, name, target_mode, target_values").
			Where("target_mode = ?", "team").
			Scan(&schedules).Error; err == nil {
			for _, sc := range schedules {
				ids, ok := parseUintJSONArray(sc.TargetValues)
				if !ok {
					continue
				}
				for _, tid := range ids {
					if _, exists := deptByID[tid]; !exists {
						addIssue(fmt.Sprintf("schedule_configs id=%d (%s) references dangling department_id %d", sc.ID, sc.Name, tid))
					}
				}
			}
		}
	}

	return report, nil
}

type managedRepoOwnerRow struct {
	ID           uint   `gorm:"column:id"`
	Name         string `gorm:"column:name"`
	OwnerID      uint   `gorm:"column:owner_id"`
	DepartmentID *uint  `gorm:"column:department_id"`
}

// RunRebuild 一站式重建模式：备份快照 -> 索引重建(M-2) -> 清空5表旧部门与departments -> 全量用户调iData重建 -> 按owner_id回填仓库 -> 自动Verify。
func RunRebuild(ctx context.Context, db *gorm.DB, opts RebuildOptions, syncFn UserSyncFunc) (*RebuildResult, error) {
	if db == nil {
		return nil, fmt.Errorf("db is nil")
	}
	if syncFn == nil {
		return nil, fmt.Errorf("syncFn is nil")
	}
	if strings.TrimSpace(opts.ReportDir) == "" {
		opts.ReportDir = filepath.Join(".", "dept_migrate_artifacts", "rebuild-"+time.Now().Format("20060102-150405"))
	}

	// 1. 采集全量快照（供一键回滚）
	var allDepts []commonModels.Department
	if err := db.WithContext(ctx).Order("id ASC").Find(&allDepts).Error; err != nil {
		return nil, fmt.Errorf("load departments: %w", err)
	}
	deptNameByID := make(map[uint]string, len(allDepts))
	for _, d := range allDepts {
		deptNameByID[d.ID] = d.Name
	}

	var allUsers []commonModels.User
	if err := db.WithContext(ctx).Order("id ASC").Find(&allUsers).Error; err != nil {
		return nil, fmt.Errorf("load users: %w", err)
	}

	var allRepos []commonModels.Repository
	if err := db.WithContext(ctx).Order("id ASC").Find(&allRepos).Error; err != nil {
		return nil, fmt.Errorf("load repositories: %w", err)
	}

	snap := Snapshot{
		CreatedAt:   time.Now().UTC().Format(time.RFC3339),
		FullReplace: true,
		Departments: allDepts,
	}
	for _, u := range allUsers {
		snap.Users = append(snap.Users, SnapshotUser{
			ID:           u.ID,
			DepartmentID: u.DepartmentID,
			IDPath:       u.IDPath,
			DeptPath:     u.DeptPath,
		})
	}
	for _, r := range allRepos {
		snap.Repositories = append(snap.Repositories, SnapshotRepo{
			ID:           r.ID,
			DepartmentID: r.DepartmentID,
		})
	}

	var mgRepos []managedRepoOwnerRow
	hasManagedRepos := db.Migrator().HasTable("managed_repositories")
	hasManagedRepoOwner := hasManagedRepos && db.Migrator().HasColumn("managed_repositories", "owner_id")
	if hasManagedRepos {
		cols := "id, name, department_id"
		if hasManagedRepoOwner {
			cols = "id, name, owner_id, department_id"
		}
		if err := db.WithContext(ctx).Table("managed_repositories").Select(cols).Order("id ASC").Scan(&mgRepos).Error; err != nil {
			return nil, fmt.Errorf("load managed_repositories: %w", err)
		}
		for _, mr := range mgRepos {
			snap.ManagedRepositories = append(snap.ManagedRepositories, SnapshotManagedRepo{
				ID:           mr.ID,
				DepartmentID: mr.DepartmentID,
			})
		}
	}

	var approvals []managedApprovalRow
	hasApprovals := db.Migrator().HasTable("managed_repo_approvals")
	if hasApprovals {
		if err := db.WithContext(ctx).Table("managed_repo_approvals").
			Select("id, repo_name, status, department_id").
			Order("id ASC").
			Scan(&approvals).Error; err != nil {
			return nil, fmt.Errorf("load managed_repo_approvals: %w", err)
		}
		for _, ap := range approvals {
			snap.ManagedApprovals = append(snap.ManagedApprovals, SnapshotApproval{
				ID:           ap.ID,
				DepartmentID: ap.DepartmentID,
			})
		}
	}

	var schedules []scheduleConfigRow
	hasSchedules := db.Migrator().HasTable("schedule_configs")
	if hasSchedules {
		if err := db.WithContext(ctx).Table("schedule_configs").
			Select("id, name, target_mode, target_values").
			Where("target_mode = ?", "team").
			Order("id ASC").
			Scan(&schedules).Error; err != nil {
			return nil, fmt.Errorf("load schedule_configs: %w", err)
		}
		for _, sc := range schedules {
			snap.ScheduleConfigs = append(snap.ScheduleConfigs, SnapshotSchedule{
				ID:           sc.ID,
				TargetValues: sc.TargetValues,
			})
		}
	}

	if err := os.MkdirAll(opts.ReportDir, 0755); err != nil {
		return nil, fmt.Errorf("create report dir: %w", err)
	}
	snapshotPath := filepath.Join(opts.ReportDir, "snapshot.json")
	if err := writeSnapshotJSON(snapshotPath, snap); err != nil {
		return nil, err
	}

	reportRows := make([]CleanupReportRow, 0)
	reportPath := filepath.Join(opts.ReportDir, "cleanup_report.csv")

	if opts.DryRun {
		for _, d := range allDepts {
			reportRows = append(reportRows, CleanupReportRow{
				SourceTable:       "departments",
				RecordID:          d.ID,
				RecordName:        d.Name,
				OldDepartmentID:   strconv.FormatUint(uint64(d.ID), 10),
				OldDepartmentName: d.Name,
				Status:            "planned",
				Action:            "待清空并由iData重建",
			})
		}
		for _, u := range allUsers {
			reportRows = append(reportRows, CleanupReportRow{
				SourceTable:       "users",
				RecordID:          u.ID,
				RecordName:        formatUserDisplayName(u),
				OldDepartmentID:   optUintStr(u.DepartmentID),
				OldDepartmentName: deptNameByIDPtr(deptNameByID, u.DepartmentID),
				Status:            "planned",
				Action:            "待调用iData重写部门",
			})
		}
		for _, r := range allRepos {
			reportRows = append(reportRows, CleanupReportRow{
				SourceTable:       "repositories",
				RecordID:          r.ID,
				RecordName:        r.Name,
				OldDepartmentID:   optUintStr(r.DepartmentID),
				OldDepartmentName: deptNameByIDPtr(deptNameByID, r.DepartmentID),
				Status:            "planned",
				Action:            "待按owner_id回填",
			})
		}
		for _, mr := range mgRepos {
			reportRows = append(reportRows, CleanupReportRow{
				SourceTable:       "managed_repositories",
				RecordID:          mr.ID,
				RecordName:        mr.Name,
				OldDepartmentID:   optUintStr(mr.DepartmentID),
				OldDepartmentName: deptNameByIDPtr(deptNameByID, mr.DepartmentID),
				Status:            "planned",
				Action:            "待按owner_id回填",
			})
		}
		for _, ap := range approvals {
			if ap.DepartmentID != nil {
				reportRows = append(reportRows, CleanupReportRow{
					SourceTable:       "managed_repo_approvals",
					RecordID:          ap.ID,
					RecordName:        ap.RepoName,
					OldDepartmentID:   optUintStr(ap.DepartmentID),
					OldDepartmentName: deptNameByIDPtr(deptNameByID, ap.DepartmentID),
					Status:            fallbackStr(ap.Status, "unknown"),
					Action:            "待置NULL",
				})
			}
		}
		for _, sc := range schedules {
			if ids, ok := parseUintJSONArray(sc.TargetValues); ok && len(ids) > 0 {
				reportRows = append(reportRows, CleanupReportRow{
					SourceTable:       "schedule_configs",
					RecordID:          sc.ID,
					RecordName:        sc.Name,
					OldDepartmentID:   joinUints(ids),
					OldDepartmentName: joinDeptNames(deptNameByID, ids),
					Status:            "high_priority_reconfig",
					Action:            "待清空失效部门ID",
				})
			}
		}
		if err := WriteCleanupReportCSV(reportPath, reportRows); err != nil {
			return nil, err
		}
		return &RebuildResult{
			DryRun:        true,
			SnapshotPath:  snapshotPath,
			ReportCSVPath: reportPath,
			TotalUsers:    len(allUsers),
		}, nil
	}

	// 2. 执行 M-2 索引清理与树形索引重建
	if err := RunM2(db); err != nil {
		return nil, err
	}

	// 3. 在单事务内清空 5 张关联表的旧部门引用及全部存量部门
	clearedSchedules := 0
	if err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&commonModels.User{}).Where("1 = 1").Updates(map[string]any{
			"department_id": nil,
			"id_path":       "",
			"dept_path":     "",
		}).Error; err != nil {
			return fmt.Errorf("clear users.department_id: %w", err)
		}

		if err := tx.Model(&commonModels.Repository{}).Where("1 = 1").Update("department_id", nil).Error; err != nil {
			return fmt.Errorf("clear repositories.department_id: %w", err)
		}

		if hasManagedRepos {
			if err := tx.Table("managed_repositories").Where("1 = 1").Update("department_id", nil).Error; err != nil {
				return fmt.Errorf("clear managed_repositories.department_id: %w", err)
			}
		}

		if hasApprovals {
			if err := tx.Table("managed_repo_approvals").Where("1 = 1").Update("department_id", nil).Error; err != nil {
				return fmt.Errorf("clear managed_repo_approvals.department_id: %w", err)
			}
			for _, ap := range approvals {
				if ap.DepartmentID != nil {
					reportRows = append(reportRows, CleanupReportRow{
						SourceTable:       "managed_repo_approvals",
						RecordID:          ap.ID,
						RecordName:        ap.RepoName,
						OldDepartmentID:   optUintStr(ap.DepartmentID),
						OldDepartmentName: deptNameByIDPtr(deptNameByID, ap.DepartmentID),
						Status:            fallbackStr(ap.Status, "unknown"),
						Action:            "置NULL",
					})
				}
			}
		}

		if hasSchedules {
			for _, sc := range schedules {
				ids, ok := parseUintJSONArray(sc.TargetValues)
				if !ok || len(ids) == 0 {
					continue
				}
				if err := tx.Table("schedule_configs").Where("id = ?", sc.ID).Update("target_values", "[]").Error; err != nil {
					return fmt.Errorf("clear schedule_configs %d: %w", sc.ID, err)
				}
				clearedSchedules++
				reportRows = append(reportRows, CleanupReportRow{
					SourceTable:       "schedule_configs",
					RecordID:          sc.ID,
					RecordName:        sc.Name,
					OldDepartmentID:   joinUints(ids),
					OldDepartmentName: joinDeptNames(deptNameByID, ids),
					Status:            "high_priority_reconfig",
					Action:            "清空失效部门ID",
				})
			}
		}

		if err := tx.Where("1 = 1").Delete(&commonModels.Department{}).Error; err != nil {
			return fmt.Errorf("clear departments: %w", err)
		}
		for _, d := range allDepts {
			reportRows = append(reportRows, CleanupReportRow{
				SourceTable:       "departments",
				RecordID:          d.ID,
				RecordName:        d.Name,
				OldDepartmentID:   strconv.FormatUint(uint64(d.ID), 10),
				OldDepartmentName: d.Name,
				Status:            "cleared",
				Action:            "清理旧部门",
			})
		}
		return nil
	}); err != nil {
		return nil, err
	}

	// 4. 全量用户并发（限流）调用 iData API 重建部门树与用户归属
	workers := opts.Concurrency
	if workers <= 0 {
		workers = 5
	}
	if db.Dialector.Name() == "sqlite" && workers > 1 {
		// SQLite 内存库并发写锁易冲突，单协程串行执行
		workers = 1
	}

	var rateCh <-chan time.Time
	var ticker *time.Ticker
	if opts.QPS > 0 {
		interval := time.Duration(float64(time.Second) / opts.QPS)
		if interval > 0 {
			ticker = time.NewTicker(interval)
			defer ticker.Stop()
			rateCh = ticker.C
		}
	}

	jobs := make(chan commonModels.User)
	var (
		wg           sync.WaitGroup
		mu           sync.Mutex
		syncedUsers  int
		skippedUsers int
		failedUsers  int
	)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for u := range jobs {
				if rateCh != nil {
					select {
					case <-ctx.Done():
						return
					case <-rateCh:
					}
				}
				out, err := syncFn(ctx, db, u)
				mu.Lock()
				if err != nil {
					failedUsers++
					reportRows = append(reportRows, CleanupReportRow{
						SourceTable:       "users",
						RecordID:          u.ID,
						RecordName:        formatUserDisplayName(u),
						OldDepartmentID:   optUintStr(u.DepartmentID),
						OldDepartmentName: deptNameByIDPtr(deptNameByID, u.DepartmentID),
						Status:            "sync_error",
						Action:            err.Error(),
					})
				} else if !out.Synced {
					skippedUsers++
					reportRows = append(reportRows, CleanupReportRow{
						SourceTable:       "users",
						RecordID:          u.ID,
						RecordName:        formatUserDisplayName(u),
						OldDepartmentID:   optUintStr(u.DepartmentID),
						OldDepartmentName: deptNameByIDPtr(deptNameByID, u.DepartmentID),
						Status:            fallbackStr(out.SkippedReason, "skipped"),
						Action:            "未重建归属(留空)",
					})
				} else {
					syncedUsers++
				}
				mu.Unlock()
			}
		}()
	}

	for _, u := range allUsers {
		select {
		case <-ctx.Done():
			close(jobs)
			wg.Wait()
			return nil, ctx.Err()
		case jobs <- u:
		}
	}
	close(jobs)
	wg.Wait()

	// 5. 按责任人 owner_id 同步后的新部门自动回填 repositories 与 managed_repositories
	var refreshedUsers []commonModels.User
	if err := db.WithContext(ctx).Select("id, department_id").Find(&refreshedUsers).Error; err != nil {
		return nil, fmt.Errorf("reload users for repo rebind: %w", err)
	}
	ownerDept := make(map[uint]*uint, len(refreshedUsers))
	for _, u := range refreshedUsers {
		if u.DepartmentID != nil && *u.DepartmentID > 0 {
			id := *u.DepartmentID
			ownerDept[u.ID] = &id
		}
	}

	var reboundRepos, unassignedRepos int
	var reboundManagedRepos, unassignedManagedRepos int
	if err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		for _, r := range allRepos {
			if newDeptID := ownerDept[r.OwnerID]; newDeptID != nil {
				if err := tx.Model(&commonModels.Repository{}).Where("id = ?", r.ID).
					Update("department_id", *newDeptID).Error; err != nil {
					return fmt.Errorf("rebind repository %d: %w", r.ID, err)
				}
				reboundRepos++
			} else {
				unassignedRepos++
				reportRows = append(reportRows, CleanupReportRow{
					SourceTable:       "repositories",
					RecordID:          r.ID,
					RecordName:        r.Name,
					OldDepartmentID:   optUintStr(r.DepartmentID),
					OldDepartmentName: deptNameByIDPtr(deptNameByID, r.DepartmentID),
					Status:            "owner_unassigned",
					Action:            "留空待人工指派",
				})
			}
		}

		if hasManagedRepos {
			for _, mr := range mgRepos {
				var newDeptID *uint
				if hasManagedRepoOwner {
					newDeptID = ownerDept[mr.OwnerID]
				}
				if newDeptID != nil {
					if err := tx.Table("managed_repositories").Where("id = ?", mr.ID).
						Update("department_id", *newDeptID).Error; err != nil {
						return fmt.Errorf("rebind managed_repository %d: %w", mr.ID, err)
					}
					reboundManagedRepos++
				} else {
					unassignedManagedRepos++
					reportRows = append(reportRows, CleanupReportRow{
						SourceTable:       "managed_repositories",
						RecordID:          mr.ID,
						RecordName:        mr.Name,
						OldDepartmentID:   optUintStr(mr.DepartmentID),
						OldDepartmentName: deptNameByIDPtr(deptNameByID, mr.DepartmentID),
						Status:            "impact:has_department",
						Action:            "留空待人工指派",
					})
				}
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}

	if err := WriteCleanupReportCSV(reportPath, reportRows); err != nil {
		return nil, err
	}

	verifyRep, err := RunVerify(db)
	if err != nil {
		return nil, err
	}

	return &RebuildResult{
		DryRun:                 false,
		SnapshotPath:           snapshotPath,
		ReportCSVPath:          reportPath,
		TotalUsers:             len(allUsers),
		SyncedUsers:            syncedUsers,
		SkippedUsers:           skippedUsers,
		FailedUsers:            failedUsers,
		ReboundRepos:           reboundRepos,
		UnassignedRepos:        unassignedRepos,
		ReboundManagedRepos:    reboundManagedRepos,
		UnassignedManagedRepos: unassignedManagedRepos,
		ClearedSchedules:       clearedSchedules,
		Verify:                 verifyRep,
	}, nil
}

// RunRollback 从 M-3 / Rebuild 备份快照文件恢复部门记录与 5 张关联表的原始引用。
func RunRollback(db *gorm.DB, snapshotPath string) error {
	if db == nil {
		return fmt.Errorf("db is nil")
	}
	raw, err := os.ReadFile(snapshotPath)
	if err != nil {
		return fmt.Errorf("read snapshot: %w", err)
	}
	var snap Snapshot
	if err := json.Unmarshal(raw, &snap); err != nil {
		return fmt.Errorf("parse snapshot: %w", err)
	}

	return db.Transaction(func(tx *gorm.DB) error {
		if snap.FullReplace {
			if err := tx.Model(&commonModels.User{}).Where("1 = 1").Updates(map[string]any{
				"department_id": nil,
				"id_path":       "",
				"dept_path":     "",
			}).Error; err != nil {
				return fmt.Errorf("reset users before full rollback: %w", err)
			}
			if err := tx.Model(&commonModels.Repository{}).Where("1 = 1").Update("department_id", nil).Error; err != nil {
				return fmt.Errorf("reset repositories before full rollback: %w", err)
			}
			if tx.Migrator().HasTable("managed_repositories") {
				if err := tx.Table("managed_repositories").Where("1 = 1").Update("department_id", nil).Error; err != nil {
					return fmt.Errorf("reset managed_repositories before full rollback: %w", err)
				}
			}
			if tx.Migrator().HasTable("managed_repo_approvals") {
				if err := tx.Table("managed_repo_approvals").Where("1 = 1").Update("department_id", nil).Error; err != nil {
					return fmt.Errorf("reset managed_repo_approvals before full rollback: %w", err)
				}
			}
			if err := tx.Where("1 = 1").Delete(&commonModels.Department{}).Error; err != nil {
				return fmt.Errorf("clear rebuilt departments: %w", err)
			}
		} else if len(snap.CreatedAncestors) > 0 {
			// 删除 M-3 新创建的祖先节点（若存在）
			if err := tx.Where("id IN ?", snap.CreatedAncestors).Delete(&commonModels.Department{}).Error; err != nil {
				return fmt.Errorf("remove created ancestors: %w", err)
			}
		}

		// 2. 按 ID 恢复所有快照部门（先插缺失记录再同步字段）
		sort.Slice(snap.Departments, func(i, j int) bool {
			return snap.Departments[i].Level < snap.Departments[j].Level
		})
		for _, d := range snap.Departments {
			var count int64
			if err := tx.Model(&commonModels.Department{}).Where("id = ?", d.ID).Count(&count).Error; err != nil {
				return err
			}
			dCopy := d
			if count == 0 {
				if err := tx.Create(&dCopy).Error; err != nil {
					return fmt.Errorf("restore deleted dept %d: %w", d.ID, err)
				}
			} else {
				if err := tx.Save(&dCopy).Error; err != nil {
					return fmt.Errorf("restore updated dept %d: %w", d.ID, err)
				}
			}
		}
		if tx.Dialector.Name() == "postgres" {
			_ = tx.Exec(`SELECT setval(pg_get_serial_sequence('departments', 'id'), COALESCE((SELECT MAX(id) FROM departments), 1))`).Error
		}

		// 3. 恢复 users / repositories / managed_repositories / managed_repo_approvals / schedule_configs
		for _, u := range snap.Users {
			if err := tx.Model(&commonModels.User{}).Where("id = ?", u.ID).Updates(map[string]any{
				"department_id": u.DepartmentID,
				"id_path":       u.IDPath,
				"dept_path":     u.DeptPath,
			}).Error; err != nil {
				return fmt.Errorf("restore user %d: %w", u.ID, err)
			}
		}
		for _, r := range snap.Repositories {
			if err := tx.Model(&commonModels.Repository{}).Where("id = ?", r.ID).
				Update("department_id", r.DepartmentID).Error; err != nil {
				return fmt.Errorf("restore repository %d: %w", r.ID, err)
			}
		}
		if tx.Migrator().HasTable("managed_repositories") {
			for _, mr := range snap.ManagedRepositories {
				if err := tx.Table("managed_repositories").Where("id = ?", mr.ID).
					Update("department_id", mr.DepartmentID).Error; err != nil {
					return fmt.Errorf("restore managed_repository %d: %w", mr.ID, err)
				}
			}
		}
		if tx.Migrator().HasTable("managed_repo_approvals") {
			for _, ap := range snap.ManagedApprovals {
				if err := tx.Table("managed_repo_approvals").Where("id = ?", ap.ID).
					Update("department_id", ap.DepartmentID).Error; err != nil {
					return fmt.Errorf("restore managed_repo_approval %d: %w", ap.ID, err)
				}
			}
		}
		if tx.Migrator().HasTable("schedule_configs") {
			for _, sc := range snap.ScheduleConfigs {
				if err := tx.Table("schedule_configs").Where("id = ?", sc.ID).
					Update("target_values", sc.TargetValues).Error; err != nil {
					return fmt.Errorf("restore schedule_config %d: %w", sc.ID, err)
				}
			}
		}
		return nil
	})
}

// WriteCleanupReportCSV 将 5 表清理报告写入 UTF-8 BOM CSV。
func WriteCleanupReportCSV(path string, rows []CleanupReportRow) error {
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	var buf bytes.Buffer
	buf.Write([]byte{0xEF, 0xBB, 0xBF})
	w := csv.NewWriter(&buf)
	if err := w.Write([]string{
		"source_table",
		"record_id",
		"record_name",
		"old_department_id",
		"old_department_name",
		"status",
		"action",
	}); err != nil {
		return err
	}
	for _, r := range rows {
		if err := w.Write([]string{
			r.SourceTable,
			strconv.FormatUint(uint64(r.RecordID), 10),
			r.RecordName,
			r.OldDepartmentID,
			r.OldDepartmentName,
			r.Status,
			r.Action,
		}); err != nil {
			return err
		}
	}
	w.Flush()
	if err := w.Error(); err != nil {
		return err
	}
	return os.WriteFile(path, buf.Bytes(), 0644)
}

func writeSnapshotJSON(path string, snap Snapshot) error {
	b, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0644)
}

func parseUintJSONArray(raw string) ([]uint, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "null" {
		return nil, false
	}
	var ids []uint
	if err := json.Unmarshal([]byte(trimmed), &ids); err != nil {
		return nil, false
	}
	return ids, true
}

func mapKeysUint(m map[uint]bool) []uint {
	out := make([]uint, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

func joinUints(ids []uint) string {
	parts := make([]string, 0, len(ids))
	for _, id := range ids {
		parts = append(parts, strconv.FormatUint(uint64(id), 10))
	}
	return strings.Join(parts, ";")
}

func fallbackStr(v, fb string) string {
	if strings.TrimSpace(v) == "" {
		return fb
	}
	return v
}

func boolStatus(ok bool, yes, no string) string {
	if ok {
		return yes
	}
	return no
}

func formatUserDisplayName(u commonModels.User) string {
	if strings.TrimSpace(u.Email) != "" && strings.TrimSpace(u.Name) != "" {
		return fmt.Sprintf("%s (%s)", u.Name, u.Email)
	}
	if strings.TrimSpace(u.Name) != "" {
		return u.Name
	}
	if strings.TrimSpace(u.Email) != "" {
		return u.Email
	}
	return u.Username
}

func optUintStr(v *uint) string {
	if v == nil {
		return ""
	}
	return strconv.FormatUint(uint64(*v), 10)
}

func deptNameByIDPtr(names map[uint]string, id *uint) string {
	if id == nil {
		return ""
	}
	return names[*id]
}

func joinDeptNames(names map[uint]string, ids []uint) string {
	parts := make([]string, 0, len(ids))
	for _, id := range ids {
		if n := names[id]; n != "" {
			parts = append(parts, n)
		} else {
			parts = append(parts, strconv.FormatUint(uint64(id), 10))
		}
	}
	return strings.Join(parts, ";")
}

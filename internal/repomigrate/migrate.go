package repomigrate

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"code-bench/database"
	"code-bench/models"
	commonUtils "code-common/backend/utils"

	"gorm.io/datatypes"
	"gorm.io/gorm"
)

type baselinePlan struct {
	Precheck          PrecheckResult
	Snapshot          Snapshot
	BenchUpdates      []benchRepoUpdatePlan
	ManagedUpdates    []managedRepoUpdatePlan
	OrphanManualIDs   []uint
	SubsystemIdentMap map[uint]string
}

type benchRepoUpdatePlan struct {
	ID         uint
	Updates    map[string]interface{}
	NeedUpdate bool
}

type managedRepoUpdatePlan struct {
	ID         uint
	Updates    map[string]interface{}
	NeedUpdate bool
}

// RunPrecheck 只读扫描 repositories 与 managed_repositories，产出 3 份对账/冲突/孤立仓 CSV 报告（零写入）。
func RunPrecheck(ctx context.Context, db *gorm.DB, reportDir string, prefer PreferSource) (*PrecheckResult, error) {
	if db == nil {
		return nil, fmt.Errorf("db is nil")
	}
	if prefer == "" {
		prefer = PreferBench
	}
	if prefer != PreferBench && prefer != PreferManaged {
		return nil, fmt.Errorf("invalid prefer mode: %q (must be bench or managed)", prefer)
	}
	if strings.TrimSpace(reportDir) == "" {
		reportDir = "."
	}

	plan, err := buildBaselinePlan(ctx, db, prefer, time.Now())
	if err != nil {
		return nil, err
	}

	if err := writePrecheckCSVs(reportDir, &plan.Precheck); err != nil {
		return nil, err
	}
	return &plan.Precheck, nil
}

// RunExecute 执行存量代码仓基线回迁：预检 -> 落盘快照与报告 -> 单事务双向基线对齐 -> 建 PG 幂等索引。
func RunExecute(ctx context.Context, db *gorm.DB, opts ExecuteOptions) (*ExecuteResult, error) {
	if db == nil {
		return nil, fmt.Errorf("db is nil")
	}
	prefer := opts.Prefer
	if prefer == "" {
		prefer = PreferBench
	}
	if prefer != PreferBench && prefer != PreferManaged {
		return nil, fmt.Errorf("invalid prefer mode: %q", prefer)
	}
	reportDir := strings.TrimSpace(opts.ReportDir)
	if reportDir == "" {
		reportDir = "./repo_migrate_artifacts"
	}

	now := time.Now()
	plan, err := buildBaselinePlan(ctx, db, prefer, now)
	if err != nil {
		return nil, err
	}

	if !opts.DryRun && len(plan.Precheck.DuplicateProjectIDs) > 0 {
		return nil, fmt.Errorf("repositories 表存在重复非空 project_id %v，请先清理后再执行回迁与建索引", plan.Precheck.DuplicateProjectIDs)
	}

	if err := writePrecheckCSVs(reportDir, &plan.Precheck); err != nil {
		return nil, err
	}

	snapshotPath := filepath.Join(reportDir, "snapshot.json")
	if err := writeSnapshotJSON(snapshotPath, &plan.Snapshot); err != nil {
		return nil, err
	}

	result := &ExecuteResult{
		DryRun:           opts.DryRun,
		Prefer:           prefer,
		SnapshotPath:     snapshotPath,
		MatchedCSVPath:   plan.Precheck.MatchedCSVPath,
		ConflictsCSVPath: plan.Precheck.ConflictsCSVPath,
		OrphansCSVPath:   plan.Precheck.OrphansCSVPath,
		MatchedCount:     plan.Precheck.MatchedCount,
		ConflictCount:    plan.Precheck.ConflictCount,
		OrphanCount:      plan.Precheck.OrphanCount,
	}

	if opts.DryRun {
		result.BackfilledManagedCount = len(plan.ManagedUpdates)
		result.UpdatedBenchCount = len(plan.BenchUpdates)
		result.ManualOrphanCount = len(plan.OrphanManualIDs)
		return result, nil
	}

	err = db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		for _, bu := range plan.BenchUpdates {
			if err := tx.Model(&models.Repository{}).Where("id = ?", bu.ID).Updates(bu.Updates).Error; err != nil {
				return fmt.Errorf("update bench repo %d: %w", bu.ID, err)
			}
			result.UpdatedBenchCount++
		}
		for _, mu := range plan.ManagedUpdates {
			if err := tx.Model(&managedRepoRow{}).Where("id = ?", mu.ID).Updates(mu.Updates).Error; err != nil {
				return fmt.Errorf("update managed repo %d: %w", mu.ID, err)
			}
			result.BackfilledManagedCount++
		}
		if len(plan.OrphanManualIDs) > 0 {
			if err := tx.Model(&models.Repository{}).
				Where("id IN ?", plan.OrphanManualIDs).
				Update("source_type", "manual").Error; err != nil {
				return fmt.Errorf("mark orphan repos manual: %w", err)
			}
			result.ManualOrphanCount = len(plan.OrphanManualIDs)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	if !opts.SkipIndexes {
		if err := database.EnsureRepoSyncIndexes(db); err != nil {
			return nil, err
		}
	}

	return result, nil
}

// RunRollback 从 snapshot.json 在单事务内精确还原 repositories 与 managed_repositories。
func RunRollback(ctx context.Context, db *gorm.DB, snapshotPath string) error {
	if db == nil {
		return fmt.Errorf("db is nil")
	}
	if strings.TrimSpace(snapshotPath) == "" {
		return fmt.Errorf("snapshot path is required")
	}

	raw, err := os.ReadFile(snapshotPath)
	if err != nil {
		return fmt.Errorf("read snapshot %s: %w", snapshotPath, err)
	}
	var snap Snapshot
	if err := json.Unmarshal(raw, &snap); err != nil {
		return fmt.Errorf("parse snapshot %s: %w", snapshotPath, err)
	}

	return db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		for _, br := range snap.BenchRepos {
			var rel interface{}
			if len(br.RelatedMembers) > 0 && string(br.RelatedMembers) != "null" {
				rel = br.RelatedMembers
			}
			updates := map[string]interface{}{
				"name":               br.Name,
				"project_id":         br.ProjectID,
				"url":                br.URL,
				"http_url":           br.HTTPURL,
				"owner_id":           br.OwnerID,
				"department_id":      br.DepartmentID,
				"subsystem_id":       br.SubsystemID,
				"service_group":      br.ServiceGroup,
				"branch":             br.Branch,
				"related_members":    rel,
				"is_active":          br.IsActive,
				"source_type":        br.SourceType,
				"managed_group_path": br.ManagedGroupPath,
				"is_archived":        br.IsArchived,
				"source_synced_at":   br.SourceSyncedAt,
			}
			if err := tx.Model(&models.Repository{}).Where("id = ?", br.ID).Updates(updates).Error; err != nil {
				return fmt.Errorf("rollback bench repo %d: %w", br.ID, err)
			}
		}

		for _, mg := range snap.ManagedRepos {
			var rel interface{}
			if len(mg.RelatedMembers) > 0 && string(mg.RelatedMembers) != "null" {
				rel = mg.RelatedMembers
			}
			updates := map[string]interface{}{
				"owner_id":          mg.OwnerID,
				"department_id":     mg.DepartmentID,
				"subsystem_id":      mg.SubsystemID,
				"default_branch":    mg.DefaultBranch,
				"related_members":   rel,
				"sync_to_bench":     mg.SyncToBench,
				"bench_sync_status": mg.BenchSyncStatus,
				"bench_sync_error":  mg.BenchSyncError,
				"bench_synced_at":   mg.BenchSyncedAt,
			}
			if err := tx.Model(&managedRepoRow{}).Where("id = ?", mg.ID).Updates(updates).Error; err != nil {
				return fmt.Errorf("rollback managed repo %d: %w", mg.ID, err)
			}
		}
		return nil
	})
}

func buildBaselinePlan(ctx context.Context, db *gorm.DB, prefer PreferSource, now time.Time) (*baselinePlan, error) {
	if !db.Migrator().HasTable(&managedRepoRow{}) {
		return nil, fmt.Errorf("managed_repositories table does not exist")
	}

	var benchRepos []models.Repository
	if err := db.WithContext(ctx).Order("id ASC").Find(&benchRepos).Error; err != nil {
		return nil, fmt.Errorf("load repositories: %w", err)
	}

	var managedRepos []managedRepoRow
	if err := db.WithContext(ctx).Order("id ASC").Find(&managedRepos).Error; err != nil {
		return nil, fmt.Errorf("load managed_repositories: %w", err)
	}

	groupPathMap := make(map[uint]string)
	if db.Migrator().HasTable(&managedGroupRow{}) {
		var groups []managedGroupRow
		if err := db.WithContext(ctx).Select("id, name, full_path").Find(&groups).Error; err != nil {
			return nil, fmt.Errorf("load managed_groups: %w", err)
		}
		for _, g := range groups {
			groupPathMap[g.ID] = g.FullPath
		}
	}

	subIdentMap := make(map[uint]string)
	if db.Migrator().HasTable(&models.ArchitectureElement{}) {
		var subs []models.ArchitectureElement
		if err := db.WithContext(ctx).Select("id, identifier").Where("type = ?", models.ArchTypeSubsystem).Find(&subs).Error; err != nil {
			return nil, fmt.Errorf("load subsystems: %w", err)
		}
		for _, s := range subs {
			subIdentMap[s.ID] = s.Identifier
		}
	}

	// 检测重复 project_id
	pidCounts := make(map[string]int)
	for _, br := range benchRepos {
		if pid := strings.TrimSpace(br.ProjectID); pid != "" {
			pidCounts[pid]++
		}
	}
	var dupPIDs []string
	for pid, cnt := range pidCounts {
		if cnt > 1 {
			dupPIDs = append(dupPIDs, pid)
		}
	}
	sort.Strings(dupPIDs)

	managedByID := make(map[string]managedRepoRow, len(managedRepos))
	managedByNormPath := make(map[string]managedRepoRow, len(managedRepos)*2)
	for _, mg := range managedRepos {
		managedByID[strconv.FormatUint(uint64(mg.ID), 10)] = mg
		if p := commonUtils.ExtractRepoPath(mg.SSHURL); p != "" {
			if _, ok := managedByNormPath[p]; !ok {
				managedByNormPath[p] = mg
			}
		}
		if p := commonUtils.ExtractRepoPath(mg.HTTPURL); p != "" {
			if _, ok := managedByNormPath[p]; !ok {
				managedByNormPath[p] = mg
			}
		}
	}

	plan := &baselinePlan{
		Precheck: PrecheckResult{
			DuplicateProjectIDs: dupPIDs,
		},
		Snapshot: Snapshot{
			CreatedAt: now.Format(time.RFC3339),
		},
		SubsystemIdentMap: subIdentMap,
	}

	claimedManagedIDs := make(map[uint]bool)

	for _, br := range benchRepos {
		pid := strings.TrimSpace(br.ProjectID)
		var matched *managedRepoRow
		matchType := ""

		if pid != "" {
			if mg, ok := managedByID[pid]; ok {
				if !claimedManagedIDs[mg.ID] {
					copyMG := mg
					matched = &copyMG
					matchType = "project_id"
				} else {
					plan.Precheck.OrphanRows = append(plan.Precheck.OrphanRows, BenchOrphanRow{
						BenchRepoID: br.ID,
						Name:        br.Name,
						ProjectID:   br.ProjectID,
						URL:         br.URL,
						Reason:      "project_id 与另一条 Bench 记录重复",
					})
					plan.OrphanManualIDs = append(plan.OrphanManualIDs, br.ID)
					plan.Snapshot.BenchRepos = append(plan.Snapshot.BenchRepos, snapshotFromBench(br))
					continue
				}
			}
		} else {
			for _, candidate := range []string{br.URL, br.HTTPURL} {
				if norm := commonUtils.ExtractRepoPath(candidate); norm != "" {
					if mg, ok := managedByNormPath[norm]; ok {
						if !claimedManagedIDs[mg.ID] {
							copyMG := mg
							matched = &copyMG
							matchType = "url_path"
						} else {
							plan.Precheck.OrphanRows = append(plan.Precheck.OrphanRows, BenchOrphanRow{
								BenchRepoID: br.ID,
								Name:        br.Name,
								ProjectID:   br.ProjectID,
								URL:         br.URL,
								Reason:      "URL 路径对应托管仓已被另一条 Bench 记录占用",
							})
							plan.OrphanManualIDs = append(plan.OrphanManualIDs, br.ID)
							plan.Snapshot.BenchRepos = append(plan.Snapshot.BenchRepos, snapshotFromBench(br))
							matched = nil
							matchType = "claimed"
						}
						break
					}
				}
			}
			if matchType == "claimed" {
				continue
			}
		}

		if matched == nil {
			reason := "未匹配到任何托管仓"
			if pid != "" {
				reason = "project_id 未在 managed_repositories 中找到"
			}
			plan.Precheck.OrphanRows = append(plan.Precheck.OrphanRows, BenchOrphanRow{
				BenchRepoID: br.ID,
				Name:        br.Name,
				ProjectID:   br.ProjectID,
				URL:         br.URL,
				Reason:      reason,
			})
			plan.OrphanManualIDs = append(plan.OrphanManualIDs, br.ID)
			plan.Snapshot.BenchRepos = append(plan.Snapshot.BenchRepos, snapshotFromBench(br))
			continue
		}

		claimedManagedIDs[matched.ID] = true
		plan.Snapshot.BenchRepos = append(plan.Snapshot.BenchRepos, snapshotFromBench(br))
		plan.Snapshot.ManagedRepos = append(plan.Snapshot.ManagedRepos, snapshotFromManaged(*matched))

		groupPath := groupPathMap[matched.ManagedGroupID]
		mgUpdates := map[string]interface{}{
			"sync_to_bench":     true,
			"bench_sync_status": "synced",
			"bench_sync_error":  "",
			"bench_synced_at":   &now,
		}
		brUpdates := map[string]interface{}{
			"project_id":         strconv.FormatUint(uint64(matched.ID), 10),
			"source_type":        "managed",
			"managed_group_path": groupPath,
			"is_archived":        matched.IsArchived,
			"source_synced_at":   &now,
		}
		if matched.IsArchived {
			brUpdates["is_active"] = false
		}

		var backfilled []string

		// 1. owner_id
		if br.OwnerID > 0 && matched.OwnerID == 0 {
			mgUpdates["owner_id"] = br.OwnerID
			backfilled = append(backfilled, "owner_id")
		} else if br.OwnerID == 0 && matched.OwnerID > 0 {
			brUpdates["owner_id"] = matched.OwnerID
		} else if br.OwnerID > 0 && matched.OwnerID > 0 && br.OwnerID != matched.OwnerID {
			plan.Precheck.ConflictRows = append(plan.Precheck.ConflictRows, FieldConflictRow{
				BenchRepoID:   br.ID,
				ManagedRepoID: matched.ID,
				RepoName:      br.Name,
				Field:         "owner_id",
				BenchValue:    strconv.FormatUint(uint64(br.OwnerID), 10),
				ManagedValue:  strconv.FormatUint(uint64(matched.OwnerID), 10),
				Winner:        string(prefer),
			})
			if prefer == PreferBench {
				mgUpdates["owner_id"] = br.OwnerID
			} else {
				brUpdates["owner_id"] = matched.OwnerID
			}
		}

		// 2. department_id
		bDept := validUintPtr(br.DepartmentID)
		mDept := validUintPtr(matched.DepartmentID)
		if bDept != nil && mDept == nil {
			mgUpdates["department_id"] = *bDept
			backfilled = append(backfilled, "department_id")
		} else if bDept == nil && mDept != nil {
			brUpdates["department_id"] = *mDept
		} else if bDept != nil && mDept != nil && *bDept != *mDept {
			plan.Precheck.ConflictRows = append(plan.Precheck.ConflictRows, FieldConflictRow{
				BenchRepoID:   br.ID,
				ManagedRepoID: matched.ID,
				RepoName:      br.Name,
				Field:         "department_id",
				BenchValue:    strconv.FormatUint(uint64(*bDept), 10),
				ManagedValue:  strconv.FormatUint(uint64(*mDept), 10),
				Winner:        string(prefer),
			})
			if prefer == PreferBench {
				mgUpdates["department_id"] = *bDept
			} else {
				brUpdates["department_id"] = *mDept
			}
		}

		// 3. subsystem_id (+ service_group)
		bSub := validUintPtr(br.SubsystemID)
		mSub := validUintPtr(matched.SubsystemID)
		if bSub != nil && mSub == nil {
			mgUpdates["subsystem_id"] = *bSub
			backfilled = append(backfilled, "subsystem_id")
		} else if bSub == nil && mSub != nil {
			brUpdates["subsystem_id"] = *mSub
			if ident, ok := subIdentMap[*mSub]; ok {
				brUpdates["service_group"] = ident
			}
		} else if bSub != nil && mSub != nil && *bSub != *mSub {
			plan.Precheck.ConflictRows = append(plan.Precheck.ConflictRows, FieldConflictRow{
				BenchRepoID:   br.ID,
				ManagedRepoID: matched.ID,
				RepoName:      br.Name,
				Field:         "subsystem_id",
				BenchValue:    strconv.FormatUint(uint64(*bSub), 10),
				ManagedValue:  strconv.FormatUint(uint64(*mSub), 10),
				Winner:        string(prefer),
			})
			if prefer == PreferBench {
				mgUpdates["subsystem_id"] = *bSub
			} else {
				brUpdates["subsystem_id"] = *mSub
				if ident, ok := subIdentMap[*mSub]; ok {
					brUpdates["service_group"] = ident
				}
			}
		}

		// 4. related_members
		bMembers, bHasMembers := normalizeMembersJSON(br.RelatedMembers)
		mMembers, mHasMembers := normalizeMembersJSON(matched.RelatedMembers)
		if bHasMembers && !mHasMembers {
			mgUpdates["related_members"] = br.RelatedMembers
			backfilled = append(backfilled, "related_members")
		} else if !bHasMembers && mHasMembers {
			brUpdates["related_members"] = matched.RelatedMembers
		} else if bHasMembers && mHasMembers && bMembers != mMembers {
			plan.Precheck.ConflictRows = append(plan.Precheck.ConflictRows, FieldConflictRow{
				BenchRepoID:   br.ID,
				ManagedRepoID: matched.ID,
				RepoName:      br.Name,
				Field:         "related_members",
				BenchValue:    bMembers,
				ManagedValue:  mMembers,
				Winner:        string(prefer),
			})
			if prefer == PreferBench {
				mgUpdates["related_members"] = br.RelatedMembers
			} else {
				brUpdates["related_members"] = matched.RelatedMembers
			}
		}

		// 5. branch / default_branch
		bBranch := strings.TrimSpace(br.Branch)
		mBranch := strings.TrimSpace(matched.DefaultBranch)
		if bBranch != "" && mBranch == "" {
			mgUpdates["default_branch"] = bBranch
			backfilled = append(backfilled, "default_branch")
		} else if bBranch == "" && mBranch != "" {
			brUpdates["branch"] = mBranch
		} else if bBranch != "" && mBranch != "" && bBranch != mBranch {
			plan.Precheck.ConflictRows = append(plan.Precheck.ConflictRows, FieldConflictRow{
				BenchRepoID:   br.ID,
				ManagedRepoID: matched.ID,
				RepoName:      br.Name,
				Field:         "branch",
				BenchValue:    bBranch,
				ManagedValue:  mBranch,
				Winner:        string(prefer),
			})
			if prefer == PreferBench {
				mgUpdates["default_branch"] = bBranch
			} else {
				brUpdates["branch"] = mBranch
			}
		}

		plan.Precheck.MatchedRows = append(plan.Precheck.MatchedRows, MatchedBackfillRow{
			BenchRepoID:      br.ID,
			ManagedRepoID:    matched.ID,
			MatchType:        matchType,
			BenchName:        br.Name,
			ManagedName:      matched.Name,
			ManagedGroupPath: groupPath,
			BackfilledFields: strings.Join(backfilled, ","),
		})

		plan.BenchUpdates = append(plan.BenchUpdates, benchRepoUpdatePlan{ID: br.ID, Updates: brUpdates, NeedUpdate: true})
		plan.ManagedUpdates = append(plan.ManagedUpdates, managedRepoUpdatePlan{ID: matched.ID, Updates: mgUpdates, NeedUpdate: true})
	}

	plan.Precheck.MatchedCount = len(plan.Precheck.MatchedRows)
	plan.Precheck.ConflictCount = len(plan.Precheck.ConflictRows)
	plan.Precheck.OrphanCount = len(plan.Precheck.OrphanRows)

	return plan, nil
}

func validUintPtr(v *uint) *uint {
	if v == nil || *v == 0 {
		return nil
	}
	cp := *v
	return &cp
}

func normalizeMembersJSON(raw datatypes.JSON) (string, bool) {
	if len(raw) == 0 || string(raw) == "null" {
		return "", false
	}
	var items []string
	if err := json.Unmarshal(raw, &items); err != nil || len(items) == 0 {
		return "", false
	}
	cleaned := make([]string, 0, len(items))
	for _, s := range items {
		if t := strings.TrimSpace(s); t != "" {
			cleaned = append(cleaned, t)
		}
	}
	if len(cleaned) == 0 {
		return "", false
	}
	sort.Strings(cleaned)
	return strings.Join(cleaned, ","), true
}

func snapshotFromBench(br models.Repository) SnapshotBenchRepo {
	return SnapshotBenchRepo{
		ID:               br.ID,
		Name:             br.Name,
		ProjectID:        br.ProjectID,
		URL:              br.URL,
		HTTPURL:          br.HTTPURL,
		OwnerID:          br.OwnerID,
		DepartmentID:     br.DepartmentID,
		SubsystemID:      br.SubsystemID,
		ServiceGroup:     br.ServiceGroup,
		Branch:           br.Branch,
		RelatedMembers:   br.RelatedMembers,
		IsActive:         br.IsActive,
		SourceType:       br.SourceType,
		ManagedGroupPath: br.ManagedGroupPath,
		IsArchived:       br.IsArchived,
		SourceSyncedAt:   br.SourceSyncedAt,
	}
}

func snapshotFromManaged(mg managedRepoRow) SnapshotManagedRepo {
	return SnapshotManagedRepo{
		ID:              mg.ID,
		OwnerID:         mg.OwnerID,
		DepartmentID:    mg.DepartmentID,
		SubsystemID:     mg.SubsystemID,
		DefaultBranch:   mg.DefaultBranch,
		RelatedMembers:  mg.RelatedMembers,
		SyncToBench:     mg.SyncToBench,
		BenchSyncStatus: mg.BenchSyncStatus,
		BenchSyncError:  mg.BenchSyncError,
		BenchSyncedAt:   mg.BenchSyncedAt,
	}
}

func writePrecheckCSVs(reportDir string, res *PrecheckResult) error {
	if err := os.MkdirAll(reportDir, 0o755); err != nil {
		return fmt.Errorf("create report dir %s: %w", reportDir, err)
	}
	res.ReportDir = reportDir
	res.MatchedCSVPath = filepath.Join(reportDir, "matched_backfill.csv")
	res.ConflictsCSVPath = filepath.Join(reportDir, "field_conflicts.csv")
	res.OrphansCSVPath = filepath.Join(reportDir, "bench_orphans.csv")

	matchedRecords := make([][]string, 0, len(res.MatchedRows)+1)
	matchedRecords = append(matchedRecords, []string{"bench_repo_id", "managed_repo_id", "match_type", "bench_name", "managed_name", "managed_group_path", "backfilled_fields"})
	for _, r := range res.MatchedRows {
		matchedRecords = append(matchedRecords, []string{
			strconv.FormatUint(uint64(r.BenchRepoID), 10),
			strconv.FormatUint(uint64(r.ManagedRepoID), 10),
			r.MatchType,
			r.BenchName,
			r.ManagedName,
			r.ManagedGroupPath,
			r.BackfilledFields,
		})
	}
	if err := writeCSVWithBOM(res.MatchedCSVPath, matchedRecords); err != nil {
		return err
	}

	conflictRecords := make([][]string, 0, len(res.ConflictRows)+1)
	conflictRecords = append(conflictRecords, []string{"bench_repo_id", "managed_repo_id", "repo_name", "field", "bench_value", "managed_value", "winner"})
	for _, r := range res.ConflictRows {
		conflictRecords = append(conflictRecords, []string{
			strconv.FormatUint(uint64(r.BenchRepoID), 10),
			strconv.FormatUint(uint64(r.ManagedRepoID), 10),
			r.RepoName,
			r.Field,
			r.BenchValue,
			r.ManagedValue,
			r.Winner,
		})
	}
	if err := writeCSVWithBOM(res.ConflictsCSVPath, conflictRecords); err != nil {
		return err
	}

	orphanRecords := make([][]string, 0, len(res.OrphanRows)+1)
	orphanRecords = append(orphanRecords, []string{"bench_repo_id", "name", "project_id", "url", "reason"})
	for _, r := range res.OrphanRows {
		orphanRecords = append(orphanRecords, []string{
			strconv.FormatUint(uint64(r.BenchRepoID), 10),
			r.Name,
			r.ProjectID,
			r.URL,
			r.Reason,
		})
	}
	return writeCSVWithBOM(res.OrphansCSVPath, orphanRecords)
}

func writeCSVWithBOM(path string, rows [][]string) error {
	f, err := os.Create(path)
	if err != nil {
		return fmt.Errorf("create csv %s: %w", path, err)
	}
	if _, err := f.Write([]byte{0xEF, 0xBB, 0xBF}); err != nil {
		_ = f.Close()
		return fmt.Errorf("write csv bom %s: %w", path, err)
	}
	w := csv.NewWriter(f)
	if err := w.WriteAll(rows); err != nil {
		_ = f.Close()
		return fmt.Errorf("write csv rows %s: %w", path, err)
	}
	w.Flush()
	if err := w.Error(); err != nil {
		_ = f.Close()
		return fmt.Errorf("flush csv %s: %w", path, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close csv %s: %w", path, err)
	}
	return nil
}

func writeSnapshotJSON(path string, snap *Snapshot) error {
	raw, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal snapshot: %w", err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		return fmt.Errorf("write snapshot %s: %w", path, err)
	}
	return nil
}

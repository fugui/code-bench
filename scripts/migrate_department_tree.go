//go:build ignore

// 部门树化存量迁移 CLI 工具（ADR-02 M-2 / M-3 / M-6 / 回滚）：
//
// 使用示例：
//  1. M-2 索引改造：
//     go run scripts/migrate_department_tree.go --mode=m2 --config=config.yaml
//  2. 只读预检产出 75 部门映射草案（不落库未登录部门）：
//     go run scripts/migrate_department_tree.go --mode=precheck --config=config.yaml --out-csv=./precheck_mapping.csv
//  3. M-3 空跑预演（产出 5 表清理报告与快照，不改库）：
//     go run scripts/migrate_department_tree.go --mode=m3 --config=config.yaml --mapping-csv=./mapping_reviewed.csv --dry-run
//  4. M-3 正式执行：
//     go run scripts/migrate_department_tree.go --mode=m3 --config=config.yaml --mapping-csv=./mapping_reviewed.csv --report-dir=./dept_migrate_artifacts
//  5. M-6 全库一致性校验：
//     go run scripts/migrate_department_tree.go --mode=verify --config=config.yaml
//  6. 从快照一键回滚：
//     go run scripts/migrate_department_tree.go --mode=rollback --config=config.yaml --snapshot=./dept_migrate_artifacts/snapshot.json
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"strings"

	"code-bench/handlers"
	"code-bench/internal/deptmigrate"
	"code-bench/models"
	"code-common/backend/gormdb"
	commonModels "code-common/backend/models"

	"gorm.io/gorm"
)

func main() {
	mode := flag.String("mode", "", "运行模式: m2 | precheck | m3 | rebuild | verify | rollback")
	cfgPath := flag.String("config", "config.yaml", "CodeBench 配置文件路径")
	mappingCSV := flag.String("mapping-csv", "", "人工复核后的映射 CSV（m3 模式必填）")
	outCSV := flag.String("out-csv", "./precheck_mapping.csv", "预检映射草案输出路径（precheck 模式）")
	reportDir := flag.String("report-dir", "", "5 表清理报告与快照输出目录（m3 / rebuild 模式）")
	snapshotPath := flag.String("snapshot", "", "M-3 / Rebuild 生成的快照 JSON 路径（rollback 模式必填）")
	dryRun := flag.Bool("dry-run", false, "预演模式：仅产出报告与快照，不修改数据库（m3 / rebuild 模式）")
	concurrency := flag.Int("concurrency", 5, "全量重建模式并发调用 iData 协程数（rebuild 模式）")
	qps := flag.Float64("qps", 10, "全量重建模式 iData 接口每秒请求上限，<=0 表示不限流（rebuild 模式）")
	flag.Parse()

	if strings.TrimSpace(*mode) == "" {
		log.Fatalf("必须指定 --mode (m2 | precheck | m3 | rebuild | verify | rollback)")
	}
	if err := models.LoadConfig(*cfgPath); err != nil {
		log.Fatalf("加载配置 %s 失败: %v", *cfgPath, err)
	}

	db, err := gormdb.Connect(models.AppConfig.Database, gormdb.Options{
		ServiceName: "DeptMigrate",
	})
	if err != nil {
		log.Fatalf("连接数据库失败: %v", err)
	}

	ctx := context.Background()
	switch deptmigrate.Mode(strings.ToLower(strings.TrimSpace(*mode))) {
	case deptmigrate.ModeM2:
		if err := deptmigrate.RunM2(db); err != nil {
			log.Fatalf("[M-2] 执行失败: %v", err)
		}
		log.Println("[M-2] 索引迁移已完成。")

	case deptmigrate.ModePrecheck:
		var lookup deptmigrate.PersonLookupFunc
		if models.AppConfig.Auth.OrgAuth.Enabled {
			client := handlers.NewIdataClient(models.AppConfig.Auth.OrgAuth)
			uidSource := strings.TrimSpace(models.AppConfig.Auth.OrgAuth.UIDSource)
			lookup = func(ctx context.Context, u commonModels.User) ([]deptmigrate.ChainNode, error) {
				idField, val := pickLookupKey(u, uidSource)
				if val == "" {
					return nil, nil
				}
				res, err := client.QueryPerson(ctx, idField, val)
				if err != nil || res == nil || len(res.Records) == 0 {
					return nil, err
				}
				rawChain := res.Records[0].DepartmentChain()
				out := make([]deptmigrate.ChainNode, 0, len(rawChain))
				for _, node := range rawChain {
					out = append(out, deptmigrate.ChainNode{
						Level:    node.Level,
						DeptCode: node.DeptCode,
						Name:     node.Name,
					})
				}
				return out, nil
			}
		} else {
			log.Println("[Precheck] 警告：org_auth.enabled=false，将仅输出存量部门清单而不查询 iData")
		}
		rows, err := deptmigrate.RunPrecheck(ctx, db, *outCSV, lookup)
		if err != nil {
			log.Fatalf("[Precheck] 执行失败: %v", err)
		}
		log.Printf("[Precheck] 已扫描 %d 个存量部门，映射草案写入 %s", len(rows), *outCSV)

	case deptmigrate.ModeM3:
		res, err := deptmigrate.RunM3(ctx, db, deptmigrate.M3Options{
			MappingCSV: *mappingCSV,
			ReportDir:  *reportDir,
			DryRun:     *dryRun,
		})
		if err != nil {
			log.Fatalf("[M-3] 执行失败: %v", err)
		}
		log.Printf("[M-3] 完成 (dry_run=%v): 并入=%d, 删除=%d, 报告=%s, 快照=%s",
			res.DryRun, res.MergedCount, res.DeletedCount, res.ReportCSVPath, res.SnapshotPath)

	case deptmigrate.ModeRebuild:
		cfg := models.AppConfig.Auth.OrgAuth
		if !*dryRun && !cfg.Enabled {
			log.Fatalf("[Rebuild] 必须先启用 auth.org_auth.enabled=true（如仅测试影响范围可加 --dry-run）")
		}
		syncFn := func(_ context.Context, targetDB *gorm.DB, u commonModels.User) (deptmigrate.UserSyncOutcome, error) {
			res, err := handlers.SyncUserDepartmentWithDB(targetDB, cfg, u)
			if err != nil {
				return deptmigrate.UserSyncOutcome{}, err
			}
			if res == nil {
				return deptmigrate.UserSyncOutcome{Synced: false, SkippedReason: "nil result"}, nil
			}
			return deptmigrate.UserSyncOutcome{
				Synced:        res.Synced,
				SkippedReason: res.SkippedReason,
				NewDeptPath:   res.NewDeptPath,
				DepartmentID:  res.DepartmentID,
			}, nil
		}
		res, err := deptmigrate.RunRebuild(ctx, db, deptmigrate.RebuildOptions{
			ReportDir:   *reportDir,
			DryRun:      *dryRun,
			Concurrency: *concurrency,
			QPS:         *qps,
		}, syncFn)
		if err != nil {
			log.Fatalf("[Rebuild] 执行失败: %v", err)
		}
		b, _ := json.MarshalIndent(res, "", "  ")
		fmt.Println(string(b))
		if !res.DryRun && res.Verify != nil && !res.Verify.Passed {
			os.Exit(2)
		}

	case deptmigrate.ModeVerify:
		rep, err := deptmigrate.RunVerify(db)
		if err != nil {
			log.Fatalf("[Verify] 执行异常: %v", err)
		}
		b, _ := json.MarshalIndent(rep, "", "  ")
		fmt.Println(string(b))
		if !rep.Passed {
			os.Exit(2)
		}

	case deptmigrate.ModeRollback:
		if strings.TrimSpace(*snapshotPath) == "" {
			log.Fatalf("rollback 模式必须指定 --snapshot")
		}
		if err := deptmigrate.RunRollback(db, *snapshotPath); err != nil {
			log.Fatalf("[Rollback] 执行失败: %v", err)
		}
		log.Printf("[Rollback] 已从快照 %s 恢复全部数据", *snapshotPath)

	default:
		log.Fatalf("未知模式 %q", *mode)
	}
}

func pickLookupKey(u commonModels.User, uidSource string) (field, val string) {
	uniqueID := ""
	if u.UniqueID != nil {
		uniqueID = strings.TrimSpace(*u.UniqueID)
	}
	switch strings.ToLower(uidSource) {
	case "uuid", "unique_id":
		if uniqueID != "" {
			return "uuid", uniqueID
		}
	case "email":
		if strings.TrimSpace(u.Email) != "" {
			return "person_mail", strings.TrimSpace(u.Email)
		}
	case "employee_id":
		if strings.TrimSpace(u.EmployeeID) != "" {
			return "employee_number", strings.TrimSpace(u.EmployeeID)
		}
	}
	if uniqueID != "" {
		return "uuid", uniqueID
	}
	if strings.TrimSpace(u.EmployeeID) != "" {
		return "employee_number", strings.TrimSpace(u.EmployeeID)
	}
	if strings.TrimSpace(u.Email) != "" {
		return "person_mail", strings.TrimSpace(u.Email)
	}
	return "uid", strings.TrimSpace(u.Username)
}

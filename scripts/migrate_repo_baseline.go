//go:build ignore

// 存量代码仓基线回迁 CLI 工具（ADR-03 M-0）：
//
// 使用示例：
//  1. 只读预检产出匹配、字段冲突与孤立仓 3 份 CSV：
//     go run scripts/migrate_repo_baseline.go --mode=precheck --config=config.yaml --report-dir=./repo_migrate_artifacts
//  2. 空跑预演（产出报告与快照，不改库）：
//     go run scripts/migrate_repo_baseline.go --mode=execute --config=config.yaml --report-dir=./repo_migrate_artifacts --dry-run
//  3. 正式执行基线回迁并创建 PG 幂等索引（默认冲突以 Bench 为准，可切 --prefer=managed）：
//     go run scripts/migrate_repo_baseline.go --mode=execute --config=config.yaml --report-dir=./repo_migrate_artifacts --prefer=bench
//  4. 从快照一键回滚：
//     go run scripts/migrate_repo_baseline.go --mode=rollback --config=config.yaml --snapshot=./repo_migrate_artifacts/snapshot.json
package main

import (
	"context"
	"flag"
	"log"
	"strings"

	"code-bench/internal/repomigrate"
	"code-bench/models"
	"code-common/backend/gormdb"
)

func main() {
	mode := flag.String("mode", "", "运行模式: precheck | execute | rollback")
	cfgPath := flag.String("config", "config.yaml", "CodeBench 配置文件路径")
	reportDir := flag.String("report-dir", "./repo_migrate_artifacts", "报告与快照输出目录")
	prefer := flag.String("prefer", "bench", "冲突字段胜出策略: bench | managed")
	dryRun := flag.Bool("dry-run", false, "预演模式：仅产出报告与快照，不修改数据库（execute 模式）")
	snapshotPath := flag.String("snapshot", "", "execute 生成的快照 JSON 路径（rollback 模式必填）")
	flag.Parse()

	if strings.TrimSpace(*mode) == "" {
		log.Fatalf("必须指定 --mode (precheck | execute | rollback)")
	}
	if err := models.LoadConfig(*cfgPath); err != nil {
		log.Fatalf("加载配置 %s 失败: %v", *cfgPath, err)
	}

	db, err := gormdb.Connect(models.AppConfig.Database, gormdb.Options{
		ServiceName: "RepoBaselineMigrate",
	})
	if err != nil {
		log.Fatalf("连接数据库失败: %v", err)
	}

	ctx := context.Background()
	preferSrc := repomigrate.PreferSource(strings.ToLower(strings.TrimSpace(*prefer)))

	switch repomigrate.Mode(strings.ToLower(strings.TrimSpace(*mode))) {
	case repomigrate.ModePrecheck:
		res, err := repomigrate.RunPrecheck(ctx, db, *reportDir, preferSrc)
		if err != nil {
			log.Fatalf("[Precheck] 执行失败: %v", err)
		}
		log.Printf("[Precheck] 完成: 匹配=%d, 字段冲突=%d, Bench孤立仓=%d, 重复ProjectID=%v; 报告目录=%s",
			res.MatchedCount, res.ConflictCount, res.OrphanCount, res.DuplicateProjectIDs, res.ReportDir)

	case repomigrate.ModeExecute:
		res, err := repomigrate.RunExecute(ctx, db, repomigrate.ExecuteOptions{
			ReportDir: *reportDir,
			Prefer:    preferSrc,
			DryRun:    *dryRun,
		})
		if err != nil {
			log.Fatalf("[Execute] 执行失败: %v", err)
		}
		log.Printf("[Execute] 完成 (dry_run=%v, prefer=%s): 匹配=%d, 回填Managed=%d, 更新Bench=%d, 标记Manual=%d, 快照=%s",
			res.DryRun, res.Prefer, res.MatchedCount, res.BackfilledManagedCount, res.UpdatedBenchCount, res.ManualOrphanCount, res.SnapshotPath)

	case repomigrate.ModeRollback:
		if err := repomigrate.RunRollback(ctx, db, *snapshotPath); err != nil {
			log.Fatalf("[Rollback] 执行失败: %v", err)
		}
		log.Printf("[Rollback] 已从快照 %s 成功回滚。", *snapshotPath)

	default:
		log.Fatalf("未知模式 %q，仅支持 precheck | execute | rollback", *mode)
	}
}

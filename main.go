package main

import (
	"context"
	"embed"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"

	"code-bench/database"
	"code-bench/gateway"
	"code-bench/handlers"
	"code-bench/models"
	commonAudit "code-common/backend/audit"
	commonAuth "code-common/backend/auth"
	commonServer "code-common/backend/server"
	commonVersion "code-common/backend/version"

	"github.com/gin-gonic/gin"
)

//go:embed all:frontend/dist
var frontendFS embed.FS

func main() {
	configPath := flag.String("config", "config.yaml", "Path to config file")
	showVersion := flag.Bool("version", false, "显示版本信息并退出")
	flag.Parse()

	if *showVersion {
		commonVersion.PrintCLI("code-bench Portal")
		os.Exit(0)
	}

	commonVersion.LogStartup("Code-Bench", "启动微前端门户主服务")

	// 1. Load configuration
	if err := models.LoadConfig(*configPath); err != nil {
		log.Fatalf("Failed to load config: %v", err)
	}

	// 2. Initialize Database
	database.InitDB()

	// 初始化系统全局操作审计引擎
	commonAudit.Init(database.DB)

	// 初始化无锁热更新动态反向代理引擎（ADR-04 4.3）
	gwRouter := gateway.NewRouter(models.AppConfig.Server.GinLog)
	if err := gwRouter.ReloadFromDB(database.DB); err != nil {
		log.Fatalf("Failed to initialize dynamic gateway snapshot: %v", err)
	}
	handlers.SetGatewayRouter(gwRouter)

	// 3. 启动统一服务器
	err := commonServer.Run(commonServer.Options{
		ServiceName:       "code-bench Portal",
		Port:              models.AppConfig.Server.Port,
		GinLog:            models.AppConfig.Server.GinLog,
		ReadTimeout:       models.AppConfig.Server.ReadTimeout,
		ReadHeaderTimeout: models.AppConfig.Server.ReadHeaderTimeout,
		WriteTimeout:      models.AppConfig.Server.WriteTimeout,
		IdleTimeout:       models.AppConfig.Server.IdleTimeout,
		MaxHeaderBytes:    models.AppConfig.Server.MaxHeaderBytes,
		FrontendFS:        &frontendFS,
		ExtraNoRoute:      gwRouter.HandleNoRoute,
		CustomMiddlewares: []gin.HandlerFunc{
			commonAudit.Middleware("bench"),
			gin.CustomRecovery(func(c *gin.Context, err any) {
				if err == http.ErrAbortHandler {
					c.Abort()
					return
				}
				errStr := fmt.Sprintf("%v", err)
				if strings.Contains(errStr, "net/http: abort Handler") || strings.Contains(errStr, "broken pipe") {
					c.Abort()
					return
				}
				log.Printf("[Recovery] panic recovered: %v", err)
				c.AbortWithStatus(http.StatusInternalServerError)
			}),
		},
		OnShutdown: func(ctx context.Context) {
			_ = commonAudit.Close(ctx)
		},
		RegisterRoutes: func(r *gin.Engine) {
			// Register Core APIs (Unprotected)
			api := r.Group("/api")
			{
				api.POST("/login", handlers.Login)
				api.GET("/auth/config", handlers.GetAuthConfig)
				api.GET("/modules", handlers.GetModules)
				api.GET("/oauth2/authorize", handlers.StartOAuth2Flow)
				api.GET("/oauth2/callback", handlers.OAuth2Callback)
				api.GET("/docs/raw", handlers.GetDocRaw)
			}

			// Protected Core APIs
			apiProtected := r.Group("/api")
			apiProtected.Use(commonAuth.AuthMiddleware(commonAuth.AuthConfig{
				JWTSecretGetter: func() string { return models.AppConfig.Auth.JWTSecret },
				DB:              database.DB,
				PreloadAssocs:   []string{"Department"},
			}))
			{
				apiProtected.GET("/me", handlers.GetMe)
				apiProtected.PATCH("/password", handlers.UpdatePassword)
				apiProtected.POST("/me/department", handlers.UpdateMyDepartment)
				apiProtected.GET("/me/department-proxy", handlers.GetMyDepartmentProxy)

				// Developer Docs APIs
				apiProtected.GET("/docs/tree", handlers.GetDocsTree)
				apiProtected.GET("/docs/content", handlers.GetDocContent)
				apiProtected.GET("/docs/comments", handlers.GetDocComments)
				apiProtected.POST("/docs/comments", handlers.CreateDocComment)
				apiProtected.DELETE("/docs/comments/:id", handlers.DeleteDocComment)

				// Department APIs
				apiProtected.GET("/departments", handlers.GetDepartments)
				apiProtected.POST("/departments", handlers.CreateDepartment)
				apiProtected.PATCH("/departments/:id", handlers.UpdateDepartment)
				apiProtected.POST("/departments/:id/collapse", commonAuth.RequireAdmin("bench_admin"), handlers.CollapseDepartment)
				apiProtected.DELETE("/departments/:id", handlers.DeleteDepartment)
				apiProtected.POST("/departments/import", handlers.ImportDepartments)
				apiProtected.GET("/departments/export", handlers.ExportDepartments)

				// User APIs
				apiProtected.GET("/users", handlers.GetUsers)

				adminUsers := apiProtected.Group("/users")
				adminUsers.Use(commonAuth.RequireAdmin())
				{
					adminUsers.POST("", handlers.CreateUser)
					adminUsers.PUT("/:id", handlers.UpdateUser)
					adminUsers.PATCH("/:id/status", handlers.UpdateUserStatus)
					adminUsers.DELETE("/:id", handlers.DeleteUser)
					adminUsers.POST("/import", handlers.ImportUsers)
					adminUsers.GET("/export", handlers.ExportUsers)
					adminUsers.POST("/:id/sync-department", handlers.SyncUserDepartment)
				}

				syncUsers := apiProtected.Group("/users")
				syncUsers.Use(commonAuth.RequireAdmin(commonAuth.RoleBenchAdmin, commonAuth.RolePipelineAdmin))
				{
					syncUsers.POST("/sync-departments", handlers.BatchSyncUserDepartments)
				}

				// Repository APIs (只读与导出全员可用；手工兜底写操作仅限 super_admin；单向同步对 bench_admin/pipeline_admin 开放)
				apiProtected.GET("/repos", handlers.GetRepos)
				apiProtected.GET("/repos/export", handlers.ExportRepos)

				superAdminRepos := apiProtected.Group("/repos")
				superAdminRepos.Use(commonAuth.RequireAdmin())
				{
					superAdminRepos.POST("", handlers.CreateRepo)
					superAdminRepos.PATCH("/:id", handlers.UpdateRepo)
					superAdminRepos.DELETE("/:id", handlers.DeleteRepo)
					superAdminRepos.POST("/import", handlers.ImportRepos)
				}

				syncRepos := apiProtected.Group("/repos")
				syncRepos.Use(commonAuth.RequireAdmin(commonAuth.RoleBenchAdmin, commonAuth.RolePipelineAdmin))
				{
					syncRepos.POST("/sync-from-managed", handlers.SyncReposFromManaged)
					syncRepos.POST("/deactivate-from-managed", handlers.DeactivateReposFromManaged)
				}

				// Architecture Element APIs (全员可读，增删改限 bench_admin / super_admin)
				apiProtected.GET("/arch-elements", handlers.GetArchElements)
				adminArch := apiProtected.Group("/arch-elements")
				adminArch.Use(commonAuth.RequireAdmin(commonAuth.RoleBenchAdmin))
				{
					adminArch.POST("", handlers.CreateArchElement)
					adminArch.PATCH("/:id", handlers.UpdateArchElement)
					adminArch.DELETE("/:id", handlers.DeleteArchElement)
				}

				// Feedback APIs
				apiProtected.GET("/feedbacks", handlers.GetFeedbacks)
				apiProtected.POST("/feedbacks", handlers.CreateFeedback)
				apiProtected.POST("/feedbacks/upload", handlers.UploadFeedbackImage)
				apiProtected.PATCH("/feedbacks/:id", handlers.UpdateFeedback)

				// Dynamic Portal Modules Admin APIs (ADR-04)
				adminModules := apiProtected.Group("/admin/modules")
				{
					adminModules.GET("", handlers.ListAdminModules)
					adminModules.POST("", handlers.CreateAdminModule)
					adminModules.POST("/probe", handlers.ProbeModule)
					adminModules.PATCH("/:id", handlers.UpdateAdminModule)
					adminModules.PATCH("/:id/stage", handlers.UpdateAdminModuleStage)
					adminModules.DELETE("/:id", handlers.DeleteAdminModule)
					adminModules.POST("/:id/restore-baseline", handlers.RestoreBaselineModule)
				}

				// Global Operation Audit APIs
				apiProtected.GET("/audit-logs", handlers.GetAuditLogs)
				apiProtected.GET("/audit-logs/stats", handlers.GetAuditLogStats)
				apiProtected.GET("/audit-logs/:id", handlers.GetAuditLogDetail)

				adminAudit := apiProtected.Group("/audit-logs")
				adminAudit.Use(commonAuth.RequireAdmin())
				{
					adminAudit.GET("/export", handlers.ExportAuditLogs)
					adminAudit.DELETE("", handlers.ClearAuditLogs)
				}
			}

			// Serve uploaded images statically
			r.Static("/uploads", models.AppConfig.Docs.UploadsPath)
		},
	})
	if err != nil {
		log.Fatalf("Server error: %v", err)
	}
}

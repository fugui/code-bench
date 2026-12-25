package database

import (
	"code-common/backend/gormdb"
	"log"
	"sort"
	"strings"

	"code-bench/models"

	"golang.org/x/crypto/bcrypt"
	"gorm.io/datatypes"
	"gorm.io/gorm"
)

var DB *gorm.DB

func InitDB() {
	var err error
	DB, err = gormdb.Connect(models.AppConfig.Database, gormdb.Options{
		ServiceName: "Bench-DB",
	})
	if err != nil {
		log.Fatalf("[Database] Failed to connect database: %v", err)
	}

	if err := DropLegacyUniqueRepoNameIndex(DB); err != nil {
		log.Fatalf("[Database] Failed to drop legacy unique index on repositories.name: %v", err)
	}

	log.Println("[Database] AutoMigrating database schema...")
	err = DB.AutoMigrate(
		&models.User{},
		&models.Department{},
		&models.Repository{},
		&models.ArchitectureElement{},
		&models.Feedback{},
		&models.DocStat{},
		&models.DocComment{},
		&models.SysAuditLog{},
		&models.PortalModule{},
	)
	if err != nil {
		log.Fatalf("[Database] Migration failed: %v", err)
	}

	if err := EnsureDefaultProductAndMigrate(DB); err != nil {
		log.Fatalf("[Database] Default product migration failed: %v", err)
	}

	if err := SeedPortalModulesFromConfig(DB, models.AppConfig.Gateways); err != nil {
		log.Fatalf("[Database] Portal modules baseline seed failed: %v", err)
	}

	// Seed admin user
	var count int64
	DB.Model(&models.User{}).Where("email = ?", "admin@code-shield.com").Count(&count)
	if count == 0 {
		hashed, _ := bcrypt.GenerateFromPassword([]byte("admin123"), bcrypt.DefaultCost)
		admin := models.User{
			EmployeeID: "admin",
			Email:      "admin@code-shield.com",
			Name:       "管理员",
			Password:   string(hashed),
			Roles:      datatypes.JSON([]byte("[\"super_admin\"]")),
			IsActive:   true,
			IsAdmin:    true,
			RegMethod:  "local",
		}
		if err := DB.Create(&admin).Error; err != nil {
			log.Printf("[Database] Failed to seed default admin: %v", err)
		} else {
			log.Println("[Database] Seeded default admin user (email: admin@code-shield.com, password: admin123)")
		}
	}
}

// EnsureDefaultProductAndMigrate 幂等初始化默认顶层产品「产品 A」，将无父级存量子系统收拢至其下并回填代码仓 SubsystemID。
func EnsureDefaultProductAndMigrate(db *gorm.DB) error {
	if db == nil {
		return nil
	}
	return db.Transaction(func(tx *gorm.DB) error {
		var products []models.ArchitectureElement
		if err := tx.Where("type = ?", models.ArchTypeProduct).Order("id ASC").Find(&products).Error; err != nil {
			return err
		}

		var orphanSubCount int64
		if err := tx.Model(&models.ArchitectureElement{}).
			Where("type = ? AND parent_id IS NULL", models.ArchTypeSubsystem).
			Count(&orphanSubCount).Error; err != nil {
			return err
		}

		var targetProduct *models.ArchitectureElement
		if len(products) == 0 {
			defaultProd := models.ArchitectureElement{
				Identifier:  models.DefaultProductIdentifier,
				NameCn:      models.DefaultProductNameCn,
				NameEn:      models.DefaultProductNameEn,
				Type:        models.ArchTypeProduct,
				Description: "系统初始化默认产品，支持在架构管理中随时修改名称与标识",
			}
			if err := tx.Create(&defaultProd).Error; err != nil {
				return err
			}
			targetProduct = &defaultProd
		} else {
			for i := range products {
				if strings.EqualFold(products[i].Identifier, models.DefaultProductIdentifier) {
					targetProduct = &products[i]
					break
				}
			}
			if targetProduct == nil && orphanSubCount > 0 {
				if len(products) == 1 {
					targetProduct = &products[0]
				} else {
					defaultProd := models.ArchitectureElement{
						Identifier:  models.DefaultProductIdentifier,
						NameCn:      models.DefaultProductNameCn,
						NameEn:      models.DefaultProductNameEn,
						Type:        models.ArchTypeProduct,
						Description: "系统初始化默认产品，支持在架构管理中随时修改名称与标识",
					}
					if err := tx.Create(&defaultProd).Error; err != nil {
						return err
					}
					targetProduct = &defaultProd
				}
			}
		}

		if orphanSubCount > 0 && targetProduct != nil {
			if err := tx.Model(&models.ArchitectureElement{}).
				Where("type = ? AND parent_id IS NULL", models.ArchTypeSubsystem).
				Update("parent_id", targetProduct.ID).Error; err != nil {
				return err
			}
		}

		// 兼容历史库：若仍存在旧列 build_dir，则将单路径非空值迁移回填至空 subdirectory
		if tx.Migrator().HasColumn(&models.ArchitectureElement{}, "build_dir") {
			if err := tx.Exec(
				"UPDATE architecture_elements SET subdirectory = build_dir WHERE (subdirectory IS NULL OR subdirectory = '') AND build_dir IS NOT NULL AND build_dir != '' AND build_dir NOT LIKE '%;%'",
			).Error; err != nil {
				return err
			}
		}

		var pendingRepos []models.Repository
		if err := tx.Where("subsystem_id IS NULL AND service_group != ''").Find(&pendingRepos).Error; err != nil {
			return err
		}
		if len(pendingRepos) == 0 {
			return nil
		}

		var allSubsystems []models.ArchitectureElement
		if err := tx.Where("type = ?", models.ArchTypeSubsystem).Order("id ASC").Find(&allSubsystems).Error; err != nil {
			return err
		}

		preferredProductID := uint(0)
		if targetProduct != nil {
			preferredProductID = targetProduct.ID
		} else if len(products) == 1 {
			preferredProductID = products[0].ID
		}

		for _, r := range pendingRepos {
			sg := strings.TrimSpace(r.ServiceGroup)
			if sg == "" {
				continue
			}
			var candidates []models.ArchitectureElement
			for _, sub := range allSubsystems {
				if strings.EqualFold(sub.Identifier, sg) || strings.EqualFold(sub.NameCn, sg) || strings.EqualFold(sub.NameEn, sg) {
					candidates = append(candidates, sub)
				}
			}
			if len(candidates) == 0 {
				continue
			}
			matched := candidates[0]
			if len(candidates) > 1 && preferredProductID > 0 {
				for _, cand := range candidates {
					if cand.ParentID != nil && *cand.ParentID == preferredProductID {
						matched = cand
						break
					}
				}
			}
			if err := tx.Model(&models.Repository{}).Where("id = ?", r.ID).Update("subsystem_id", matched.ID).Error; err != nil {
				return err
			}
		}

		return nil
	})
}

// SeedPortalModulesFromConfig 将 config.yaml gateways 幂等导入 portal_modules 作为基线种子。
// 遵循 Q-2 决议：DB 为唯一事实源，若数据库中已存在相同 key 的记录，绝不覆盖。
func SeedPortalModulesFromConfig(db *gorm.DB, gateways map[string]models.GatewayItem) error {
	if db == nil || len(gateways) == 0 {
		return nil
	}

	keys := make([]string, 0, len(gateways))
	for k := range gateways {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var seededKeys []string
	var keptDBKeys []string

	for _, rawKey := range keys {
		key := strings.TrimSpace(strings.ToLower(rawKey))
		if key == "" {
			continue
		}
		item := gateways[rawKey]
		targetURL := strings.TrimSpace(item.URL)
		if targetURL == "" {
			continue
		}

		var count int64
		if err := db.Model(&models.PortalModule{}).Where("key = ?", key).Count(&count).Error; err != nil {
			return err
		}
		if count > 0 {
			keptDBKeys = append(keptDBKeys, key)
			continue
		}

		meta := models.BuildModuleMeta(key, item)
		rec := models.PortalModule{
			Key:            key,
			URL:            strings.TrimRight(targetURL, "/"),
			Title:          meta.Title,
			Icon:           meta.Icon,
			Description:    meta.Description,
			SortOrder:      meta.Order,
			DefaultPinned:  meta.DefaultPinned,
			SuperAdminOnly: meta.SuperAdminOnly,
			Stage:          models.ModuleStagePublished,
			Visibility:     models.ModuleVisibilityPublic,
			Source:         models.ModuleSourceConfig,
		}
		if err := db.Create(&rec).Error; err != nil {
			return err
		}
		seededKeys = append(seededKeys, key)
	}

	if len(seededKeys) > 0 {
		log.Printf("[Database] Seeded portal_modules baseline from config.yaml: %s", strings.Join(seededKeys, ", "))
	}
	if len(keptDBKeys) > 0 {
		log.Printf("[Database] Kept existing portal_modules DB records (config.yaml ignored per Q-2): %s", strings.Join(keptDBKeys, ", "))
	}
	return nil
}
